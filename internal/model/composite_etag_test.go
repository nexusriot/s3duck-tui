package model

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// etagOf is the ETag S3 gives data uploaded in parts of part bytes.
func etagOf(data []byte, part int) string {
	all, n := md5.New(), 0
	for ; len(data) > 0; n++ {
		k := min(part, len(data))
		sum := md5.Sum(data[:k])
		all.Write(sum[:])
		data = data[k:]
	}
	return fmt.Sprintf("%s-%d", hex.EncodeToString(all.Sum(nil)), n)
}

func TestMatchesMultipartETag(t *testing.T) {
	const mib = 1 << 20
	data := make([]byte, 17*mib+123)
	rand.New(rand.NewSource(1)).Read(data)
	whole := data[:16*mib] // ends on a part border
	path := filepath.Join(t.TempDir(), "f")
	other := bytes.Clone(data)
	other[len(other)-1]++
	for _, tc := range []struct {
		name string
		file []byte
		etag string
		want bool
	}{
		{"this client's parts", data, etagOf(data, 5*mib), true},
		{"aws cli's parts", data, etagOf(data, 8*mib), true},
		{"a border at the end", whole, etagOf(whole, 8*mib), true},
		{"one part", whole, etagOf(whole, 16*mib), true},
		{"unusual parts", data, etagOf(data, 7*mib), false},
		{"the last byte differs", other, etagOf(data, 5*mib), false},
		{"not multipart", data, "0123456789abcdef0123456789abcdef", false},
	} {
		if err := os.WriteFile(path, tc.file, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := MatchesMultipartETag(context.Background(), path, tc.etag, int64(len(tc.file)))
		if err != nil || got != tc.want {
			t.Errorf("%s: %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	// Cut short since it was listed.
	if got, _ := MatchesMultipartETag(context.Background(), path, etagOf(data, 5*mib), int64(len(data))+1); got {
		t.Error("a file of another size matches")
	}
}
