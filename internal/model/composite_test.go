package model

import (
	"bytes"
	"context"
	"testing"
)

func TestCompositeHash(t *testing.T) {
	// Worked out with another implementation.
	for algo, want := range map[string]string{
		"MD5":    "065947336a2f2a95ba8899f3675c3be6",
		"SHA256": "cwXbmyq8zXBsJW2z2X5f9I1nfP5NOlkEr7faDjlQ4eI=",
	} {
		got, err := compositeHash(context.Background(), bytes.NewReader([]byte("helloworld")), algo, []int64{5, 5})
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: %s, want %s", algo, got, want)
		}
	}
	if _, err := compositeHash(context.Background(), bytes.NewReader([]byte("short")), "MD5", []int64{5, 5}); err == nil {
		t.Error("a file shorter than its parts was hashed")
	}
}

func TestUniformParts(t *testing.T) {
	for _, c := range []struct {
		size, part int64
		n          int
		want       int64 // the last part; 0 for no fit
	}{{25, 10, 3, 5}, {30, 10, 3, 10}, {31, 10, 3, 0}, {5, 10, 1, 5}, {20, 10, 3, 0}, {0, 10, 0, 0}, {5, 0, 1, 0}} {
		got := uniformParts(c.size, c.part, c.n)
		if (c.want == 0) != (got == nil) || got != nil && got[len(got)-1] != c.want {
			t.Errorf("%d in %d parts of %d: %v", c.size, c.n, c.part, got)
		}
	}
	for etag, want := range map[string]int{"abc-12": 12, "abc": 0, "abc-": 0, "abc-0": 0, "abc-x": 0} {
		if got := partCount(etag); got != want {
			t.Errorf("%s: %d parts, want %d", etag, got, want)
		}
	}
}
