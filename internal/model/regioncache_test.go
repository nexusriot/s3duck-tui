package model

import (
	"net/http"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// Entering a bucket asks GetBucketLocation once per bucket for the life of a
// Model, and a re-entry in the region the client is already pinned to
// rebuilds nothing: it used to cost a request, a fresh connection pool and (for
// an assume-role profile) a trip to STS on every bucket entry and every
// back/forward step.
func TestRefreshClientCachesRegions(t *testing.T) {
	regions := map[string]string{"a": "us-east-1", "b": "us-east-1", "c": "eu-west-1"}
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		bucket := r.URL.Path[1:]
		loc := regions[bucket]
		if loc == "us-east-1" {
			loc = "" // as S3 reports it
		}
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/">` + loc + `</LocationConstraint>`))
	})
	m := fakeModel(t, f, false)
	locations := func() int {
		n := 0
		for _, r := range f.requests() {
			if r.URL.Query().Has("location") {
				n++
			}
		}
		return n
	}

	for _, b := range []string{"a", "a", "b", "a", "c", "a", "c"} {
		name := b
		if err := m.RefreshClient(&name); err != nil {
			t.Fatalf("RefreshClient(%s): %v", b, err)
		}
		want := regions[b]
		if got := aws.ToString(m.Cf.Region); got != want && !(want == "us-east-1" && got == "") {
			t.Fatalf("after entering %s the client is in %q, want %q", b, got, want)
		}
	}
	if n := locations(); n != 3 {
		t.Errorf("GetBucketLocation sent %d times for 3 buckets, want 3", n)
	}

	client := m.Client
	name := "b" // same region as "a"; c was last, so this one rebuilds
	_ = m.RefreshClient(&name)
	if m.Client == client {
		t.Error("moving from eu-west-1 to us-east-1 kept the old client")
	}
	client = m.Client
	name = "a"
	_ = m.RefreshClient(&name)
	if m.Client != client {
		t.Error("re-entering a bucket in the pinned region rebuilt the client")
	}
}
