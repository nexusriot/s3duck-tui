package model

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

const locationXML = `<?xml version="1.0" encoding="UTF-8"?><LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/">%s</LocationConstraint>`

// signedRegion is the region in a request's SigV4 credential scope.
func signedRegion(r *http.Request) string {
	_, scope, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
	if parts := strings.Split(scope, "/"); len(parts) > 2 {
		return parts[2]
	}
	return ""
}

func locationRequests(f *fakeS3) int {
	n := 0
	for _, r := range f.requests() {
		if r.URL.Query().Has("location") {
			n++
		}
	}
	return n
}

// Entering a bucket asks GetBucketLocation once per bucket for the life of a
// Model, and calls about a bucket are signed for that bucket's region whichever
// one was entered last. One client re-pointed at each bucket used to send a
// copy's destination to the region of the last bucket visited.
func TestBucketsKeepTheirOwnRegion(t *testing.T) {
	regions := map[string]string{"a": "us-east-1", "b": "us-east-1", "c": "eu-west-1"}
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("location") {
			loc := regions[strings.Trim(r.URL.Path, "/")]
			if loc == "us-east-1" {
				loc = "" // as S3 reports it
			}
			_, _ = w.Write([]byte(strings.Replace(locationXML, "%s", loc, 1)))
			return
		}
		_, _ = w.Write([]byte(`<ListBucketResult></ListBucketResult>`))
	})
	m := fakeModel(t, f, false)
	for _, b := range []string{"a", "a", "b", "a", "c", "a", "c"} {
		name := b
		if err := m.RefreshClient(&name); err != nil {
			t.Fatalf("RefreshClient(%s): %v", b, err)
		}
	}
	if n := locationRequests(f); n != 3 {
		t.Errorf("GetBucketLocation sent %d times for 3 buckets, want 3", n)
	}
	for _, b := range []string{"a", "c", "b"} {
		if _, err := m.HasPrefix(context.Background(), BucketObject(b), "x/"); err != nil {
			t.Fatal(err)
		}
		reqs := f.requests()
		if got := signedRegion(reqs[len(reqs)-1]); got != regions[b] {
			t.Errorf("a request about %s was signed for %q, want %q", b, got, regions[b])
		}
	}
	ctx := context.Background()
	if m.api(ctx, "a") != m.api(ctx, "b") {
		t.Error("two buckets in one region got two clients")
	}
	if m.api(ctx, "a") == m.api(ctx, "c") {
		t.Error("two regions share one client")
	}
}

// A custom endpoint has one region, so an ordinary call never spends a request
// on finding it.
func TestCustomEndpointLooksNothingUp(t *testing.T) {
	f := newFakeS3(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<ListBucketResult></ListBucketResult>`))
	})
	m := fakeModel(t, f, false)
	if _, err := m.HasPrefix(context.Background(), BucketObject("new"), "x/"); err != nil {
		t.Fatal(err)
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("%d requests for one listing, want 1", n)
	}
}

func awsPool(t *testing.T) *clientPool {
	t.Helper()
	cfg, err := config.LoadDefaultConfig(context.Background(), config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("a", "b", "")))
	if err != nil {
		t.Fatal(err)
	}
	return newClientPool(cfg, Config{Url: "https://s3.amazonaws.com"})
}

func TestPoolAsksOncePerBucketUnderConcurrency(t *testing.T) {
	p := awsPool(t)
	var mu sync.Mutex
	asked := map[string]int{}
	lookup := func(_ context.Context, b string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		asked[b]++
		return map[string]string{"x": "eu-west-1", "y": "ap-south-1"}[b], nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		b := []string{"x", "y"}[i%2]
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := p.forBucket(context.Background(), b, lookup).api.Options().Region
			if want := map[string]string{"x": "eu-west-1", "y": "ap-south-1"}[b]; got != want {
				t.Errorf("%s resolved to %s, want %s", b, got, want)
			}
		}()
	}
	wg.Wait()
	if asked["x"] != 1 || asked["y"] != 1 {
		t.Errorf("lookups = %v, want one per bucket", asked)
	}
}

// A refused lookup falls back to the profile's region, is not repeated before
// every call, and is retried when the bucket is entered.
func TestPoolFailedLookup(t *testing.T) {
	p := awsPool(t)
	calls := 0
	fail := true
	lookup := func(context.Context, string) (string, error) {
		calls++
		if fail {
			return "", http.ErrServerClosed
		}
		return "eu-west-1", nil
	}
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if got := p.forBucket(ctx, "b", lookup).api.Options().Region; got != "us-east-1" {
			t.Fatalf("fallback region = %s", got)
		}
	}
	if calls != 1 {
		t.Errorf("a refused lookup was sent %d times, want 1", calls)
	}
	fail = false
	if r, err := p.resolve(ctx, "b", lookup, true); err != nil || r != "eu-west-1" {
		t.Errorf("retry = %q, %v", r, err)
	}
	p.forget("b")
	if _, ok := p.known("b"); ok {
		t.Error("a deleted bucket kept its region")
	}
}

func TestCreateBucketNamesItsRegion(t *testing.T) {
	f := newFakeS3(t, func(http.ResponseWriter, *http.Request) {})
	m := fakeModel(t, f, false)
	name := "fresh"
	if err := m.CreateBucket(&name, "eu-west-3", false); err != nil {
		t.Fatal(err)
	}
	if got := signedRegion(f.requests()[0]); got != "eu-west-3" {
		t.Errorf("CreateBucket signed for %q", got)
	}
	if got := regionOf(m, name); got != "eu-west-3" {
		t.Errorf("the new bucket's region is on record as %q", got)
	}
	if got := aws.ToString(m.Cf.Region); got != "us-east-1" {
		t.Errorf("creating a bucket changed the profile's region to %q", got)
	}
}
