package model

import (
	"crypto/md5"
	"encoding/hex"
	"path/filepath"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

func TestPlanResume(t *testing.T) {
	parts := cutParts(23, 10)
	if len(parts) != 3 || parts[2] != (localPart{3, 20, 3}) {
		t.Fatalf("parts %v", parts)
	}
	size := func(n int64) s3t.Part { return s3t.Part{Size: aws.Int64(n)} }
	for name, c := range map[string]struct {
		held          map[int32]s3t.Part
		compare, send []int32
	}{
		"nothing there":          {nil, nil, []int32{1, 2, 3}},
		"a gap":                  {map[int32]s3t.Part{1: size(10), 3: size(3)}, []int32{1, 3}, []int32{2}},
		"all there":              {map[int32]s3t.Part{1: size(10), 2: size(10), 3: size(3)}, []int32{1, 2, 3}, nil},
		"cut short":              {map[int32]s3t.Part{1: size(9)}, nil, []int32{1, 2, 3}},
		"parts the file has not": {map[int32]s3t.Part{9: size(10)}, nil, []int32{1, 2, 3}},
	} {
		compare, send := planResume(parts, c.held)
		nums := func(ps []localPart) (out []int32) {
			for _, p := range ps {
				out = append(out, p.num)
			}
			return out
		}
		if !equalNums(nums(compare), c.compare) || !equalNums(nums(send), c.send) {
			t.Errorf("%s: compare %v, send %v", name, nums(compare), nums(send))
		}
	}
}

func equalNums(a, b []int32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestHeldPartIs(t *testing.T) {
	data := []byte("123456789")
	sum := md5.Sum(data)
	etag := aws.String(`"` + hex.EncodeToString(sum[:]) + `"`)
	for name, c := range map[string]struct {
		part s3t.Part
		want bool
	}{
		"its ETag":               {s3t.Part{ETag: etag}, true},
		"another ETag":           {s3t.Part{ETag: aws.String("x")}, false},
		"its checksum":           {s3t.Part{ETag: aws.String("kms"), ChecksumCRC32C: aws.String("4waSgw==")}, true},
		"another checksum":       {s3t.Part{ETag: etag, ChecksumCRC32C: aws.String("AAAAAA==")}, false},
		"AWS's default checksum": {s3t.Part{ChecksumCRC64NVME: aws.String("rosUhgp5mIg=")}, true},
	} {
		if got := heldPartIs(c.part, data, sum); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestUploadStateIsForOneFile(t *testing.T) {
	now := time.Now()
	st := uploadState{Endpoint: "e", Bucket: "b", Key: "k", UploadID: "u", LocalPath: "/f", Size: 9, ModTime: now, PartSize: 5}
	path := filepath.Join(t.TempDir(), "deep", "x.json")
	if err := st.save(path); err != nil {
		t.Fatal(err)
	}
	got, ok := loadUploadState(path)
	if !ok || !got.same(st) {
		t.Fatalf("read back %+v", got)
	}
	for name, change := range map[string]func(*uploadState){
		"touched":           func(s *uploadState) { s.ModTime = now.Add(time.Second) },
		"grown":             func(s *uploadState) { s.Size++ },
		"other options":     func(s *uploadState) { s.Write.SSE = "AES256" },
		"another part size": func(s *uploadState) { s.PartSize = 6 },
		"another key":       func(s *uploadState) { s.Key = "k2" },
	} {
		want := st
		change(&want)
		if got.same(want) {
			t.Errorf("%s: taken for the same upload", name)
		}
	}
}
