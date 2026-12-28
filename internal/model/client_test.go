package model

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func connConfig(url string) Config {
	region := "us-east-1"
	return NewConfig(url, &region, "k", "s", "", true, 0)
}

func mustModel(t *testing.T, cf Config) *Model {
	t.Helper()
	m, err := NewModel(cf)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestIsAWSEndpoint(t *testing.T) {
	for url, want := range map[string]bool{
		"": true, "https://s3.amazonaws.com": true, "s3.eu-west-1.amazonaws.com": true,
		"https://s3.cn-north-1.amazonaws.com.cn": true, "http://localhost:9000": false,
		"https://amazonaws.com.example.org": false, "https://minio.example.com/amazonaws.com": false,
	} {
		if got := IsAWSEndpoint(url); got != want {
			t.Errorf("IsAWSEndpoint(%q) = %v, want %v", url, got, want)
		}
	}
}

func TestValidateConnection(t *testing.T) {
	junk := filepath.Join(t.TempDir(), "junk.pem")
	if err := os.WriteFile(junk, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	const aws, custom = "https://s3.amazonaws.com", "http://minio:9000"
	for _, tt := range []struct {
		name string
		cf   Config
		want string // "" = valid
	}{
		{"zero value", Config{Url: custom}, ""},
		{"no proxy", Config{Url: custom, Proxy: "none"}, ""},
		{"socks", Config{Url: custom, Proxy: "socks5://p:1080"}, ""},
		{"proxy without a scheme", Config{Url: custom, Proxy: "proxy:3128"}, "proxy"},
		{"missing bundle", Config{Url: custom, CABundle: junk + ".gone"}, "CA bundle"},
		{"junk bundle", Config{Url: custom, CABundle: junk}, "no PEM certificate"},
		{"addressing", Config{Url: custom, Addressing: "sideways"}, "addressing"},
		{"accelerate off AWS", Config{Url: custom, Accelerate: true}, "AWS"},
		{"dual-stack off AWS", Config{Url: custom, DualStack: true}, "AWS"},
		{"accelerate path-style", Config{Url: aws, Accelerate: true, Addressing: "path"}, "path-style"},
		{"accelerate", Config{Url: aws, Accelerate: true, DualStack: true}, ""},
	} {
		err := tt.cf.ValidateConnection()
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
		}
	}
	// A proxy URL may carry a password, and errors end up in logs.
	err := Config{Proxy: "http://user:hunter2@bad host"}.ValidateConnection()
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("proxy error = %v", err)
	}
	if got := (Config{Url: custom, Proxy: "http://user:hunter2@p:3128"}).ProxyInUse(); got != "http://user:xxxxx@p:3128" {
		t.Errorf("ProxyInUse = %q", got)
	}
}

func TestRequestsGoThroughTheProxy(t *testing.T) {
	var hosts []string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hosts = append(hosts, r.URL.Host)
		_, _ = w.Write([]byte(`<ListBucketResult></ListBucketResult>`))
	}))
	defer proxy.Close()
	cf := connConfig("http://s3.internal.example")
	cf.Proxy = proxy.URL
	if _, err := mustModel(t, cf).HasPrefix(context.Background(), BucketObject("b"), "x"); err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 1 || hosts[0] != "s3.internal.example" {
		t.Errorf("the proxy saw %v", hosts)
	}
}

func TestCABundleTrustsAPrivateCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<ListBucketResult></ListBucketResult>`))
	}))
	defer srv.Close()
	srv.Config.ErrorLog = nil
	bundle := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	probe := func(cf Config) error {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, err := mustModel(t, cf).HasPrefix(ctx, BucketObject("b"), "x")
		return err
	}
	cf := connConfig(srv.URL)
	if err := probe(cf); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("without the bundle: %v, want a certificate error", err)
	}
	cf.CABundle = bundle
	if err := probe(cf); err != nil {
		t.Errorf("with the bundle: %v", err)
	}
	cf.CABundle, cf.SSl = "", false
	if err := probe(cf); err != nil {
		t.Errorf("with verification off: %v", err)
	}
}

func TestEndpointOptions(t *testing.T) {
	link := func(cf Config) string {
		t.Helper()
		m := mustModel(t, cf)
		m.rememberRegion("bkt", "eu-west-1")
		s, err := m.PresignGetURL(BucketObject("bkt"), "k.txt", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	awsCf := connConfig("https://s3.amazonaws.com")
	path, dual := awsCf, awsCf
	path.Addressing = AddressingPath
	dual.DualStack = true
	custom := connConfig("https://s3.example.com")
	virtual := custom
	virtual.Addressing = AddressingVirtual
	for _, tt := range []struct {
		name, got, want string
	}{
		{"aws", link(awsCf), "https://bkt.s3.eu-west-1.amazonaws.com/k.txt?"},
		{"aws path-style", link(path), "https://s3.eu-west-1.amazonaws.com/bkt/k.txt?"},
		{"aws dual-stack", link(dual), "https://bkt.s3.dualstack.eu-west-1.amazonaws.com/k.txt?"},
		{"custom", link(custom), "https://s3.example.com/bkt/k.txt?"},
		{"custom virtual", link(virtual), "https://bkt.s3.example.com/k.txt?"},
	} {
		if !strings.HasPrefix(tt.got, tt.want) {
			t.Errorf("%s: %s, want %s…", tt.name, tt.got, tt.want)
		}
		if strings.Contains(strings.ToLower(tt.got), "checksum") {
			t.Errorf("%s: a checksum parameter leaked into the link: %s", tt.name, tt.got)
		}
	}

	accel := awsCf
	accel.Accelerate = true
	m := mustModel(t, accel)
	m.rememberRegion("bkt", "eu-west-1")
	ctx := context.Background()
	if m.api(ctx, "bkt").Options().UseAccelerate || !m.transfer(ctx, "bkt").Options().UseAccelerate {
		t.Error("acceleration must cover transfers and nothing else")
	}
}

func TestRequestPayerIsOnEveryRequest(t *testing.T) {
	f := newFakeS3(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<ListBucketResult></ListBucketResult>`))
	})
	cf := connConfig(f.srv.URL)
	cf.RequestPayer = true
	m := mustModel(t, cf)
	ctx, b := context.Background(), BucketObject("b")
	_, _ = m.HasPrefix(ctx, b, "x")
	_, _ = m.CurrentETag(ctx, b, "k")
	_ = m.PutBytes(ctx, b, "k", []byte("x"), ObjectContent{})
	reqs := f.requests()
	if len(reqs) != 3 {
		t.Fatalf("%d requests, want 3", len(reqs))
	}
	for _, r := range reqs {
		if r.Header.Get(requestPayerHeader) != "requester" {
			t.Errorf("%s %s lacks the header", r.Method, r.URL)
		}
		if !strings.Contains(strings.ToLower(r.Header.Get("Authorization")), "x-amz-request-payer") {
			t.Errorf("%s %s: the header is not signed", r.Method, r.URL)
		}
	}
	link, err := m.PresignGetURL(b, "k", time.Hour)
	if err != nil || !strings.Contains(strings.ToLower(link), "x-amz-request-payer=requester") {
		t.Errorf("link = %s, %v: whoever opens it could not send the header", link, err)
	}
}

// Newer SDKs add a CRC32 to every upload unless told not to, which older
// S3-compatible stores reject. Only the profile's own algorithm is ever sent.
func TestUploadChecksumOnlyWhenAsked(t *testing.T) {
	file := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(file, make([]byte, 6<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, algo := range []string{"", "SHA256"} {
		f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
				_, _ = w.Write([]byte(`<InitiateMultipartUploadResult><UploadId>u</UploadId></InitiateMultipartUploadResult>`))
			case r.Method == http.MethodPost:
				_, _ = w.Write([]byte(`<CompleteMultipartUploadResult><ETag>"e"</ETag></CompleteMultipartUploadResult>`))
			default:
				w.Header().Set("ETag", `"e"`)
			}
		})
		cf := connConfig(f.srv.URL)
		cf.Write.ChecksumAlgorithm = algo
		m := mustModel(t, cf)
		ctx, b := context.Background(), BucketObject("b")
		if err := m.UploadFile(ctx, file, "big.bin", b, nil); err != nil {
			t.Fatal(err)
		}
		if err := m.PutBytes(ctx, b, "small", []byte("x"), ObjectContent{}); err != nil {
			t.Fatal(err)
		}
		seen := false
		for _, r := range f.requests() {
			for h, v := range r.Header {
				l := strings.ToLower(h)
				if strings.Contains(l, "checksum") || l == "x-amz-trailer" {
					seen = true
					if algo == "" {
						t.Errorf("%s %s sent %s: %v although no algorithm is set", r.Method, r.URL, h, v)
					}
				}
			}
		}
		if algo != "" && !seen {
			t.Errorf("checksum_algo %s sent no checksum", algo)
		}
	}
}

// S3-compatible stores that predate the flexible checksums want Content-MD5 on
// the calls S3 requires a body checksum for.
func TestBulkDeleteStillSendsContentMD5(t *testing.T) {
	f := newFakeS3(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`<DeleteResult/>`)) })
	m := mustModel(t, connConfig(f.srv.URL))
	if err := m.DeleteKeys(context.Background(), BucketObject("b"), []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if f.requests()[0].Header.Get("Content-MD5") == "" {
		t.Error("DeleteObjects carried no Content-MD5")
	}
}

func TestConfigWithoutRegionStillSends(t *testing.T) {
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "none"))
	cfg, err := GetConfig(Config{Url: "http://x", AccessKey: "a", SecretKey: "b"})
	if err != nil || cfg.Region != defaultRegion {
		t.Errorf("region = %q, %v", cfg.Region, err)
	}
}

// countingBody records how many reads the uploader makes of a body.
type countingBody struct {
	left, reads int
}

func (b *countingBody) Read(p []byte) (int, error) {
	if b.left == 0 {
		return 0, io.EOF
	}
	b.reads++
	n := min(len(p), b.left)
	b.left -= n
	return n, nil
}

// Every read of a throttled body pays the shared bandwidth debt in full, so a
// part must not be read in dribbles.
func TestUploaderReadsWholeParts(t *testing.T) {
	f := newFakeS3(t, func(http.ResponseWriter, *http.Request) {})
	m := mustModel(t, connConfig(f.srv.URL))
	body := &countingBody{left: 4 << 20}
	up := newUploader(m.Client, 4<<20)
	if err := uploadObject(context.Background(), m.Client, up, &s3.PutObjectInput{
		Bucket: aws.String("b"), Key: aws.String("k"), Body: body}, 4<<20); err != nil {
		t.Fatal(err)
	}
	if body.reads > 2 {
		t.Errorf("a 4 MiB body took %d reads", body.reads)
	}
}
