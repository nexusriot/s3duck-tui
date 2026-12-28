package model

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	s3m "github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// regionClients is everything built for one region.
type regionClients struct {
	api *s3.Client
	// transfer carries object bodies. It is api, except with transfer
	// acceleration on: the accelerate endpoint refuses bucket-level calls and
	// cross-region copies, so only uploads and downloads go through it.
	transfer   *s3.Client
	downloader *downloader
}

// clientPool hands out one client per region, all sharing the profile's HTTP
// connections and credentials, and remembers which region each bucket is in.
//
// There used to be a single client, re-pointed at each bucket as it was
// entered. Anything aimed at another bucket — the destination of a copy, a
// restore being tracked, a new bucket — was then sent to whichever region was
// visited last.
type clientPool struct {
	base     aws.Config
	cf       Config
	mu       sync.Mutex
	byRegion map[string]*regionClients
	buckets  map[string]*bucketRegion
	// last is the region most recently resolved. A custom endpoint has only
	// one, so it is the best guess for a bucket not looked up yet.
	last string
}

// bucketRegion is one bucket's lookup. mu is held for the duration of the
// request, so eight workers starting on one bucket ask once.
type bucketRegion struct {
	mu       sync.Mutex
	region   string
	failedAt time.Time
}

// regionRetry is how long a failed lookup is not repeated by ordinary calls.
// A principal without s3:GetBucketLocation would otherwise pay for a refused
// request before each real one.
const regionRetry = time.Minute

// regionLookupTimeout bounds one region lookup.
const regionLookupTimeout = 30 * time.Second

func newClientPool(cfg aws.Config, cf Config) *clientPool {
	return &clientPool{
		base: cfg, cf: cf,
		byRegion: map[string]*regionClients{},
		buckets:  map[string]*bucketRegion{},
	}
}

// forRegion returns the region's clients, building them on first use.
func (p *clientPool) forRegion(region string) *regionClients {
	if region == "" {
		region = p.base.Region
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if rc := p.byRegion[region]; rc != nil {
		return rc
	}
	setRegion := func(o *s3.Options) { o.Region = region }
	rc := &regionClients{api: s3.NewFromConfig(p.base, s3Options(p.cf), setRegion)}
	rc.transfer = rc.api
	if p.cf.Accelerate {
		rc.transfer = s3.NewFromConfig(p.base, s3Options(p.cf), setRegion,
			func(o *s3.Options) { o.UseAccelerate = true })
	}
	rc.downloader = newDownloader(rc.transfer)
	p.byRegion[region] = rc
	return rc
}

func (p *clientPool) entry(bucket string) *bucketRegion {
	p.mu.Lock()
	defer p.mu.Unlock()
	e := p.buckets[bucket]
	if e == nil {
		e = &bucketRegion{}
		p.buckets[bucket] = e
	}
	return e
}

// remember records a bucket's region without a request.
func (p *clientPool) remember(bucket, region string) {
	e := p.entry(bucket)
	e.mu.Lock()
	e.region = region
	e.mu.Unlock()
	p.mu.Lock()
	p.last = region
	p.mu.Unlock()
}

// forget drops what is known about a bucket that no longer exists.
func (p *clientPool) forget(bucket string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.buckets, bucket)
}

// known returns the bucket's region if it was already established.
func (p *clientPool) known(bucket string) (string, bool) {
	e := p.entry(bucket)
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.region, e.region != ""
}

// forBucket returns the clients for the bucket's region. A failed lookup is
// not an error here: the caller's own request goes out on the profile's
// region and its answer says what is wrong better than the lookup's would.
func (p *clientPool) forBucket(ctx context.Context, bucket string, lookup func(context.Context, string) (string, error)) *regionClients {
	if !IsAWSEndpoint(p.cf.Url) {
		// One region per custom endpoint: never worth a request.
		if r, ok := p.known(bucket); ok {
			return p.forRegion(r)
		}
		p.mu.Lock()
		last := p.last
		p.mu.Unlock()
		return p.forRegion(last)
	}
	region, _ := p.resolve(ctx, bucket, lookup, false)
	return p.forRegion(region)
}

// resolve looks a bucket's region up once. retry repeats a lookup that
// failed recently.
func (p *clientPool) resolve(ctx context.Context, bucket string, lookup func(context.Context, string) (string, error), retry bool) (string, error) {
	e := p.entry(bucket)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.region != "" {
		return e.region, nil
	}
	if !retry && !e.failedAt.IsZero() && time.Since(e.failedAt) < regionRetry {
		return "", errors.New("the region lookup failed recently")
	}
	region, err := lookup(ctx, bucket)
	if err != nil {
		if ctx.Err() == nil { // a cancelled caller says nothing about the bucket
			e.failedAt = time.Now()
		}
		return "", err
	}
	e.region = region
	p.mu.Lock()
	p.last = region
	p.mu.Unlock()
	return region, nil
}

// clients resolves the clients for a bucket. A Model assembled by hand
// (tests) has no pool and only its one client.
func (m *Model) clients(ctx context.Context, bucket string) *regionClients {
	if m.pool == nil {
		return &regionClients{api: m.Client, transfer: m.Client, downloader: m.Downloader}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return m.pool.forBucket(ctx, bucket, m.lookupRegion)
}

// api is the client for calls about a bucket or its objects' metadata.
func (m *Model) api(ctx context.Context, bucket string) *s3.Client {
	return m.clients(ctx, bucket).api
}

// transfer is the client for sending object bodies.
func (m *Model) transfer(ctx context.Context, bucket string) *s3.Client {
	return m.clients(ctx, bucket).transfer
}

func (m *Model) downloader(ctx context.Context, bucket string) *downloader {
	return m.clients(ctx, bucket).downloader
}

// lookupRegion asks where a bucket is. No default on failure: guessing
// us-east-1 for a refused lookup used to pin every later call to the wrong
// region.
func (m *Model) lookupRegion(ctx context.Context, bucket string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, regionLookupTimeout)
	defer cancel()
	if m.Cf.Anonymous {
		return m.headBucketRegion(ctx, bucket)
	}
	out, err := m.Client.GetBucketLocation(ctx, &s3.GetBucketLocationInput{Bucket: aws.String(bucket)})
	if err == nil {
		return normalizeBucketLocation(string(out.LocationConstraint)), nil
	}
	if IsAWSEndpoint(m.Cf.Url) {
		// AWS names the region in a header even on a refusal or a redirect.
		if region, herr := m.headBucketRegion(ctx, bucket); herr == nil {
			return region, nil
		}
	}
	return "", err
}

// headBucketRegion finds a bucket's region without GetBucketLocation, which
// needs s3:GetBucketLocation and so is refused to every anonymous caller —
// even on a public bucket. HEAD on the bucket answers with an
// x-amz-bucket-region header whatever the access decision, which is what the
// SDK's GetBucketRegion reads.
func (m *Model) headBucketRegion(ctx context.Context, bucket string) (string, error) {
	region, err := s3m.GetBucketRegion(ctx, m.Client, bucket)
	if err != nil {
		return "", err
	}
	if region == "" {
		if !IsAWSEndpoint(m.Cf.Url) {
			// S3-compatible stores need not send the header; the profile's
			// own region is the only one they have.
			return m.Region(), nil
		}
		return "", fmt.Errorf("the endpoint did not name a region for %s", bucket)
	}
	return region, nil
}

// RefreshClient establishes the bucket's region, so later calls about the
// bucket go to (and are signed for) that region. It costs one request per
// bucket for the life of a Model. On failure nothing is recorded and calls
// keep using the profile's region.
func (m *Model) RefreshClient(bucket *string) error {
	name := aws.ToString(bucket)
	if m.pool == nil {
		return nil
	}
	if _, err := m.pool.resolve(context.Background(), name, m.lookupRegion, true); err != nil {
		return fmt.Errorf("resolving region of %s: %w", name, err)
	}
	return nil
}

// cachedRegion returns the bucket's region if it is already known, without a
// request.
func (m *Model) cachedRegion(bucket string) (string, bool) {
	if m.pool == nil {
		return "", false
	}
	return m.pool.known(bucket)
}

// rememberRegion records a region some other call reported.
func (m *Model) rememberRegion(bucket, region string) {
	if m.pool != nil && region != "" {
		m.pool.remember(bucket, region)
	}
}

// Region is the profile's own region: where its buckets are created unless
// another is named.
func (m *Model) Region() string {
	if m.Config != nil && m.Config.Region != "" {
		return m.Config.Region
	}
	return defaultRegion
}
