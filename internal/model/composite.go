package model

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/dustin/go-humanize"
)

// A multipart object's ETag is the MD5 of its parts' MD5s, and its checksum,
// unless it was asked for otherwise, the checksum of its parts' checksums. A
// local copy can be compared with either once the part boundaries are known.

// partCount reads the "-N" of a multipart ETag, 0 when there is none.
func partCount(etag string) int {
	i := strings.LastIndexByte(etag, '-')
	if i < 0 {
		return 0
	}
	n, err := strconv.Atoi(etag[i+1:])
	if err != nil || n < 1 {
		return 0
	}
	return n
}

// partLayout is how an object was cut up when it was uploaded.
type partLayout struct {
	sizes []int64
	// exact says the server gave every size; otherwise the first part's was
	// known (measured) or guessed, and the rest follow from it.
	exact, measured bool
}

// uniformParts cuts size into parts of part bytes, the last one shorter; nil
// unless that makes n of them.
func uniformParts(size, part int64, n int) []int64 {
	if part <= 0 || size <= 0 || (size+part-1)/part != int64(n) {
		return nil
	}
	out := make([]int64, n)
	for i := range out {
		out[i] = part
	}
	out[n-1] = size - part*int64(n-1)
	return out
}

// guessedPartSizes are the part sizes tools use by default. The last is this
// client's own.
func guessedPartSizes(size int64) []int64 {
	const mib = 1 << 20
	return []int64{8 * mib, 5 * mib, 16 * mib, 32 * mib, 64 * mib, 10 * mib, 15 * mib, 50 * mib, 100 * mib, uploadPartSize(size)}
}

// partLayouts finds how the object was cut, the certain answer first. When the
// server will not say, it returns every guess that fits.
func (m *Model) partLayouts(ctx context.Context, bucket, key string, size int64, n int) []partLayout {
	if sizes := m.listedParts(ctx, bucket, key, n); sizes != nil {
		var sum int64
		for _, s := range sizes {
			sum += s
		}
		if sum == size {
			return []partLayout{{sizes: sizes, exact: true}}
		}
	}
	if first, ok := m.partSize(ctx, bucket, key, 1, n); ok {
		if sizes := uniformParts(size, first, n); sizes != nil {
			return []partLayout{{sizes: sizes, measured: true}}
		}
	}
	var out []partLayout
	seen := map[int64]bool{}
	for _, p := range guessedPartSizes(size) {
		if sizes := uniformParts(size, p, n); sizes != nil && !seen[p] {
			seen[p] = true
			out = append(out, partLayout{sizes: sizes})
		}
	}
	return out
}

// listedParts asks for the part list, which AWS keeps for an object uploaded
// with checksums. nil when it is not there in full.
func (m *Model) listedParts(ctx context.Context, bucket, key string, n int) []int64 {
	var sizes []int64
	var marker *string
	for {
		out, err := m.api(ctx, bucket).GetObjectAttributes(ctx, &s3.GetObjectAttributesInput{
			Bucket: &bucket, Key: &key, PartNumberMarker: marker,
			ObjectAttributes: []s3t.ObjectAttributes{s3t.ObjectAttributesObjectParts},
		})
		if err != nil || out.ObjectParts == nil || len(out.ObjectParts.Parts) == 0 {
			return nil
		}
		for _, p := range out.ObjectParts.Parts {
			if int(aws.ToInt32(p.PartNumber)) != len(sizes)+1 {
				return nil // numbers skipped: legal, but the order is all we have
			}
			sizes = append(sizes, aws.ToInt64(p.Size))
		}
		next := out.ObjectParts.NextPartNumberMarker
		if !aws.ToBool(out.ObjectParts.IsTruncated) || next == nil || aws.ToString(next) == aws.ToString(marker) {
			break
		}
		marker = next
	}
	if len(sizes) != n {
		return nil
	}
	return sizes
}

// partSize asks for the length of one part of an n-part object. An endpoint
// that ignores the part number answers with the whole object, and no count.
func (m *Model) partSize(ctx context.Context, bucket, key string, part, n int) (int64, bool) {
	out, err := m.api(ctx, bucket).HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &key, PartNumber: aws.Int32(int32(part))})
	if err != nil || (out.PartsCount == nil && n > 1) || (out.PartsCount != nil && int(*out.PartsCount) != n) {
		return 0, false
	}
	return aws.ToInt64(out.ContentLength), true
}

// compositeHash is the hash of the parts' hashes, as S3 writes it, without the
// part count. It reads r once.
func compositeHash(ctx context.Context, r io.Reader, algo string, sizes []int64) (string, error) {
	total, err := newHash(algo)
	if err != nil {
		return "", err
	}
	part, _ := newHash(algo)
	for i, size := range sizes {
		part.Reset()
		n, err := io.Copy(part, io.LimitReader(ctxReader{ctx, r}, size))
		if err != nil {
			return "", err
		}
		if n != size {
			return "", fmt.Errorf("part %d: the file is shorter than expected", i+1)
		}
		total.Write(part.Sum(nil))
	}
	return encodeSum(algo, total.Sum(nil)), nil
}

// encodeSum writes a digest as S3 does: hex in an ETag, base64 in a checksum.
func encodeSum(algo string, sum []byte) string {
	if strings.EqualFold(algo, "MD5") {
		return hex.EncodeToString(sum)
	}
	return base64.StdEncoding.EncodeToString(sum)
}

// MatchesMultipartETag reports whether a local file of size bytes is what a
// multipart ETag was made from, without a request: the part count in the ETag
// leaves few part sizes that tools use, and one read of the file tries them
// all. True is proof. False is not: the object may have been cut up another
// way, or be encrypted so that its ETag is no MD5.
func MatchesMultipartETag(ctx context.Context, localPath, etag string, size int64) (bool, error) {
	n := partCount(etag)
	if n == 0 {
		return false, nil
	}
	var sums []*partSums
	seen := map[int64]bool{}
	for _, p := range guessedPartSizes(size) {
		if !seen[p] && uniformParts(size, p, n) != nil {
			seen[p] = true
			sums = append(sums, &partSums{size: p, left: p, part: md5.New(), total: md5.New()})
		}
	}
	if len(sums) == 0 {
		return false, nil
	}
	f, err := os.Open(localPath)
	if err != nil {
		return false, err
	}
	defer f.Close()
	to := make([]io.Writer, len(sums))
	for i, s := range sums {
		to[i] = s
	}
	got, err := io.CopyBuffer(io.MultiWriter(to...), ctxReader{ctx, f}, make([]byte, 1<<20))
	if err != nil || got != size {
		return false, err
	}
	for _, s := range sums {
		if s.etag(n) == etag {
			return true, nil
		}
	}
	return false, nil
}

// partSums makes the multipart ETag of what is written to it, for one part
// size.
type partSums struct {
	size, left  int64
	part, total hash.Hash
}

func (s *partSums) Write(b []byte) (int, error) {
	for n := len(b); ; {
		k := min(int64(len(b)), s.left)
		s.part.Write(b[:k])
		b, s.left = b[k:], s.left-k
		if len(b) == 0 {
			return n, nil
		}
		s.cut()
	}
}

func (s *partSums) cut() {
	s.total.Write(s.part.Sum(nil))
	s.part.Reset()
	s.left = s.size
}

// etag ends the last part, which always holds something.
func (s *partSums) etag(n int) string {
	s.cut()
	return fmt.Sprintf("%s-%d", hex.EncodeToString(s.total.Sum(nil)), n)
}

// ctxReader ends a long read when ctx does.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// verifyComposite compares a local file with a multipart object whose size it
// has. A mismatch is only reported when the part boundaries are certain: under
// a wrong guess every intact copy would differ.
func (m *Model) verifyComposite(ctx context.Context, bucket, key, localPath string, ci ChecksumInfo) (VerifyResult, error) {
	n := partCount(ci.ETag)
	algo, want, what := "MD5", ci.ETag, "multipart etag"
	if ci.Algorithm != "" {
		algo, want, what = ci.Algorithm, ci.Value, "multipart "+strings.ToLower(ci.Algorithm)
	}
	if i := strings.IndexByte(want, '-'); i >= 0 {
		want = want[:i]
	}
	unknown := VerifyResult{Method: "size only",
		Reason: fmt.Sprintf("the object was uploaded in %d parts whose sizes are not known; size matched", n)}
	if n == 0 {
		return unknown, nil
	}
	for _, l := range m.partLayouts(ctx, bucket, key, ci.Size, n) {
		f, err := os.Open(localPath)
		if err != nil {
			return VerifyResult{}, err
		}
		got, err := compositeHash(ctx, f, algo, l.sizes)
		_ = f.Close()
		if err != nil {
			return VerifyResult{}, err
		}
		res := VerifyResult{Algorithm: algo, Want: want, Got: got,
			Method: fmt.Sprintf("%s, %d × %s parts", what, n, humanize.IBytes(uint64(l.sizes[0])))}
		if got == want {
			res.Verified = true
			return res, nil
		}
		if !l.exact {
			// The first part was measured and the rest assumed alike. The last
			// one tells if they were not.
			last, ok := m.partSize(ctx, bucket, key, n, n)
			if !l.measured || !ok || last != l.sizes[n-1] {
				continue
			}
		}
		res.Mismatch = true
		return res, nil
	}
	return unknown, nil
}
