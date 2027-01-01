package model

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// How buckets are addressed (Config.Addressing). Auto is path-style on a
// custom endpoint and the SDK's own choice (virtual-hosted) on AWS.
const (
	AddressingAuto    = "auto"
	AddressingPath    = "path"
	AddressingVirtual = "virtual"
)

// ProxyNone is the Config.Proxy value that ignores HTTPS_PROXY and friends.
const ProxyNone = "none"

// defaultRegion signs for a profile that names no region. The SDK refuses to
// send a request with none at all.
const defaultRegion = "us-east-1"

// AddressingOptions lists the values the profile form offers.
func AddressingOptions() []string {
	return []string{AddressingAuto, AddressingPath, AddressingVirtual}
}

// IsAWSEndpoint reports an endpoint URL aimed at AWS itself, where the SDK
// derives the address from the region and an explicit one would only pin it.
func IsAWSEndpoint(rawURL string) bool {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return true
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return strings.HasSuffix(h, ".amazonaws.com") || strings.HasSuffix(h, ".amazonaws.com.cn") || h == "amazonaws.com"
}

// ValidateConnection checks the connectivity options without touching the
// network, so a profile form can name the field that is wrong.
func (c Config) ValidateConnection() error {
	if _, err := proxyFunc(c.Proxy); err != nil {
		return err
	}
	if _, err := loadCABundle(c.CABundle); err != nil {
		return err
	}
	aws := IsAWSEndpoint(c.Url)
	switch c.Addressing {
	case "", AddressingAuto, AddressingVirtual:
	case AddressingPath:
		if c.Accelerate {
			return errors.New("transfer acceleration needs virtual-hosted addressing, not path-style")
		}
	default:
		return fmt.Errorf("addressing %q: want auto, path or virtual", c.Addressing)
	}
	if c.Accelerate && !aws {
		return errors.New("transfer acceleration only exists on AWS endpoints")
	}
	if c.DualStack && !aws {
		return errors.New("dual-stack endpoints only exist on AWS")
	}
	return nil
}

// proxyFunc picks the transport's proxy: the environment's, none, or a fixed
// one.
func proxyFunc(proxy string) (func(*http.Request) (*url.URL, error), error) {
	switch proxy = strings.TrimSpace(proxy); proxy {
	case "":
		return http.ProxyFromEnvironment, nil
	case ProxyNone:
		return nil, nil
	}
	u, err := url.Parse(proxy)
	if err != nil {
		// The parse error quotes the URL, which may carry a password.
		return nil, errors.New("proxy: not a valid URL")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, errors.New(`proxy: want an http://, https:// or socks5:// URL, or "none"`)
	}
	if u.Host == "" {
		return nil, errors.New("proxy: the URL names no host")
	}
	return http.ProxyURL(u), nil
}

// ProxyInUse describes the proxy requests to this endpoint go through, with
// any password masked; "" means a direct connection.
func (c Config) ProxyInUse() string {
	f, err := proxyFunc(c.Proxy)
	if err != nil || f == nil {
		return ""
	}
	target := c.Url
	if strings.TrimSpace(target) == "" {
		target = "https://s3.amazonaws.com"
	}
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return ""
	}
	u, err := f(req)
	if err != nil || u == nil {
		return ""
	}
	return u.Redacted()
}

// loadCABundle returns the system pool with the PEM file's certificates added,
// or nil (Go's default: the system pool) when no file is named.
func loadCABundle(path string) (*x509.CertPool, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	if path == "~" || strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("CA bundle: %w", err)
		}
		path = filepath.Join(home, strings.TrimPrefix(path, "~"))
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("CA bundle: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("CA bundle %s holds no PEM certificate", path)
	}
	return pool, nil
}

// newTransport builds the HTTP transport for a profile.
//
// Timeouts are per phase, NOT http.Client.Timeout: that one spans the whole
// exchange including the body, so a 5 MiB part on a link slower than
// ~1.4 Mbit/s would be killed mid-transfer (and the bandwidth throttle could
// trigger it on any link). Hung connections are still bounded — dial, TLS
// and first-response-byte each get their own deadline — while a healthy
// transfer may take as long as it takes.
func newTransport(cf Config) (*http.Transport, error) {
	proxy, err := proxyFunc(cf.Proxy)
	if err != nil {
		return nil, err
	}
	pool, err := loadCABundle(cf.CABundle)
	if err != nil {
		return nil, err
	}
	return &http.Transport{
		Proxy:           proxy,
		TLSClientConfig: &tls.Config{RootCAs: pool, InsecureSkipVerify: !cf.SSl},
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		// Go keeps two idle connections per host unless told otherwise. All
		// requests of a profile go to one or two hosts and up to 16 objects
		// move at once, so most workers found no connection to reuse and paid
		// for a TCP and a TLS handshake before a request that is often
		// smaller than either.
		MaxIdleConnsPerHost: idleConnsPerHost,
		IdleConnTimeout:     90 * time.Second,
	}, nil
}

// idleConnsPerHost covers two jobs at the widest transfer_workers the form
// takes, with some left for the browser's own requests.
const idleConnsPerHost = 40

// GetConfig resolves a profile's credentials, region and HTTP client. Where
// S3 requests go is not in it: that is s3Options, set on the S3 client alone,
// so a client for another service built from this config (STS, in CallerARN)
// reaches that service's real endpoint.
func GetConfig(cf Config) (aws.Config, error) {
	if err := cf.ValidateConnection(); err != nil {
		return aws.Config{}, err
	}
	var opts []optsFunc

	// Static keys suit a long-lived MinIO key; anything temporary wants the
	// SDK's own resolution chain, which runs the SSO flow, assumes the role or
	// invokes credential_process — and re-resolves when what it handed out
	// expires. Naming a shared-config profile stores no key material here.
	switch {
	case cf.Anonymous:
		// The SDK's documented way to send unsigned requests; it also stops
		// LoadDefaultConfig resolving (and failing on) a credential chain.
		opts = append(opts, config.WithCredentialsProvider(aws.AnonymousCredentials{}))
	case cf.AWSProfile != "":
		opts = append(opts, config.WithSharedConfigProfile(cf.AWSProfile))
	case cf.Credentials != nil:
		opts = append(opts, config.WithCredentialsProvider(aws.NewCredentialsCache(cf.Credentials,
			func(o *aws.CredentialsCacheOptions) { o.ExpiryWindow = time.Minute })))
	default:
		opts = append(opts, config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cf.AccessKey, cf.SecretKey, cf.SessionToken)))
	}

	transport, err := newTransport(cf)
	if err != nil {
		return aws.Config{}, err
	}
	opts = append(opts, config.WithHTTPClient(&http.Client{Transport: transport}))

	cfg, err := config.LoadDefaultConfig(context.TODO(), opts...)
	if err != nil {
		return cfg, err
	}
	if r := strings.TrimSpace(aws.ToString(cf.Region)); r != "" {
		cfg.Region = r
	}
	if cfg.Region == "" {
		cfg.Region = defaultRegion
	}
	// A delegating profile that resolves to nothing would be worth catching
	// here, while the message can still name the profile. This check is only a
	// backstop: the SDK normally falls back to its default chain, ending at
	// EC2 IMDS, so the usual symptom is an opaque credential error on the
	// first request. Catching it properly means retrieving once at open,
	// which would run SSO / credential_process / STS right there.
	if cf.AWSProfile != "" && cfg.Credentials == nil {
		return cfg, fmt.Errorf("aws profile %q resolved no credentials", cf.AWSProfile)
	}
	return cfg, nil
}

// CurrentCredentials returns the keys requests are being signed with, from
// wherever the profile gets them.
func (m *Model) CurrentCredentials(ctx context.Context) (aws.Credentials, error) {
	if m.Config == nil || m.Config.Credentials == nil {
		return aws.Credentials{}, errors.New("no credentials")
	}
	return m.Config.Credentials.Retrieve(ctx)
}

// s3Options applies everything about a profile that is specific to S3:
// the endpoint, how buckets are addressed, checksums and requester-pays.
func s3Options(cf Config) func(*s3.Options) {
	return func(o *s3.Options) {
		onAWS := IsAWSEndpoint(cf.Url)
		o.UsePathStyle = cf.Addressing == AddressingPath
		if !onAWS {
			o.BaseEndpoint = aws.String(cf.Url)
			o.UsePathStyle = cf.Addressing != AddressingVirtual
			o.APIOptions = append(o.APIOptions, addLegacyContentMD5)
		} else if cf.DualStack {
			o.EndpointOptions.UseDualStackEndpoint = aws.DualStackEndpointStateEnabled
		}
		// Third-party stores often reject the trailer checksums the SDK sends
		// by default; only send what the profile asked for.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		guardOptions(cf)(o)
		if cf.RequestPayer {
			o.APIOptions = append(o.APIOptions, addRequestPayer)
		}
	}
}

// md5Operations are the calls S3 requires a body checksum on. The SDK now
// satisfies that with x-amz-checksum-crc32, which S3-compatible stores that
// predate it do not count: they answer MissingContentMD5, and a bulk delete
// that used to work stops working.
var md5Operations = map[string]bool{
	"DeleteObjects":                   true,
	"PutBucketCors":                   true,
	"PutBucketLifecycleConfiguration": true,
	"PutBucketPolicy":                 true,
	"PutBucketTagging":                true,
	"PutBucketVersioning":             true,
	"PutObjectAcl":                    true,
	"PutObjectLegalHold":              true,
	"PutObjectRetention":              true,
	"PutObjectTagging":                true,
}

// addLegacyContentMD5 sends Content-MD5 beside the newer checksum on a custom
// endpoint.
func addLegacyContentMD5(stack *middleware.Stack) error {
	if !md5Operations[stack.ID()] {
		return nil
	}
	return smithyhttp.AddContentChecksumMiddleware(stack)
}

const requestPayerHeader = "X-Amz-Request-Payer"

// addRequestPayer accepts the charges on every request. It is a middleware
// because the field exists on some forty input structs, and one forgotten
// call would be an AccessDenied nobody could explain.
func addRequestPayer(stack *middleware.Stack) error {
	return stack.Build.Add(middleware.BuildMiddlewareFunc("s3duckRequestPayer",
		func(ctx context.Context, in middleware.BuildInput, next middleware.BuildHandler) (middleware.BuildOutput, middleware.Metadata, error) {
			if req, ok := in.Request.(*smithyhttp.Request); ok {
				req.Header.Set(requestPayerHeader, "requester")
			}
			return next.HandleBuild(ctx, in)
		}), middleware.After)
}
