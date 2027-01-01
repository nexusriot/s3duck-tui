package model

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"fmt"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// ChecksumInfo is what the server can tell us about an object's integrity.
type ChecksumInfo struct {
	// Algorithm is "CRC32C", "SHA256", … or "" when the object carries no
	// additional checksum.
	Algorithm string
	// Value is the base64 checksum as S3 reports it.
	Value string
	// Composite marks a checksum-of-checksums (a multipart object's), which
	// cannot be compared against a whole-file hash.
	Composite bool
	// kind is the server's own word for it, when it gives one.
	kind s3t.ChecksumType
	// ETag is the object's ETag with quotes stripped.
	ETag string
	// SinglePartETag reports that the ETag is a plain MD5 of the body — true
	// when it carries no "-N" part-count suffix and the object is not
	// SSE-KMS encrypted (whose ETags are not an MD5 of the content).
	SinglePartETag bool
	// KMSETag records that the ETag was ruled out because of SSE-KMS, so the
	// report can say why rather than blaming multipart.
	KMSETag bool
	// Size is the object's size as the server reports it.
	Size int64
}

// Verifiable reports whether anything here can be compared against a local
// file's contents.
func (ci ChecksumInfo) Verifiable() bool {
	return (ci.Algorithm != "" && !ci.Composite) || ci.SinglePartETag
}

// ObjectChecksum reads an object's checksum, ETag and size in one call.
//
// GetObjectAttributes is the only API that reports a stored checksum;
// HeadObject returns one only when asked with ChecksumMode and even then not
// on every backend. A backend that does not implement it at all yields a
// zero ChecksumInfo and no error, so callers treat it as "nothing to compare"
// rather than as a failure.
func (m *Model) ObjectChecksum(ctx context.Context, bucket *Object, key string) (ChecksumInfo, error) {
	if bucket == nil || bucket.Key == nil {
		return ChecksumInfo{}, fmt.Errorf("bucket is nil")
	}
	out, err := m.api(ctx, *bucket.Key).GetObjectAttributes(ctx, &s3.GetObjectAttributesInput{
		Bucket: aws.String(*bucket.Key),
		Key:    aws.String(key),
		ObjectAttributes: []s3t.ObjectAttributes{
			s3t.ObjectAttributesChecksum,
			s3t.ObjectAttributesEtag,
			s3t.ObjectAttributesObjectSize,
		},
	})
	if err != nil {
		// Fall back to a HEAD: every backend implements that, and its ETag is
		// still usable for single-part objects.
		meta, herr := m.HeadObject(ctx, bucket, key)
		if herr != nil {
			return ChecksumInfo{}, herr
		}
		ci := checksumFromETag(meta.ETag, meta.Size)
		ci.ruleOutKMS(meta.SSE)
		return ci, nil
	}

	ci := checksumFromETag(aws.ToString(out.ETag), aws.ToInt64(out.ObjectSize))
	if out.Checksum != nil {
		ci.Algorithm, ci.Value = pickChecksum(out.Checksum)
		ci.kind = out.Checksum.ChecksumType
		// GetObjectAttributes reports a multipart object's checksum-of-parts
		// WITHOUT the "-N" suffix HeadObject shows, so the value alone cannot
		// tell. The ETag can: a multipart upload's carries the part count.
		// (Looking for "-" in a base64 value never matched, and every
		// multipart download with a checksum was reported as a MISMATCH.)
		ci.setComposite()
	}
	if ci.SinglePartETag && (ci.Algorithm == "" || ci.Composite) {
		// The ETag is the only thing left to compare, and it is an MD5 only
		// for SSE-S3 / unencrypted objects. GetObjectAttributes does not say
		// which, so a HEAD does. A failed HEAD keeps the ETag: no worse than
		// before, and the common case.
		if meta, herr := m.HeadObject(ctx, bucket, key); herr == nil {
			ci.ruleOutKMS(meta.SSE)
		}
	}
	return ci, nil
}

// setComposite decides whether the checksum is one of the parts' checksums: by
// the server's word if it gave one, else by the look of the value and the ETag.
func (ci *ChecksumInfo) setComposite() {
	switch ci.kind {
	case s3t.ChecksumTypeFullObject:
		ci.Composite = false
	case s3t.ChecksumTypeComposite:
		ci.Composite = true
	default:
		ci.Composite = strings.Contains(ci.Value, "-") || isMultipartETag(ci.ETag)
	}
}

// isMultipartETag reports a multipart upload's ETag ("<hash>-<parts>").
func isMultipartETag(etag string) bool {
	return strings.Contains(strings.Trim(etag, "\""), "-")
}

// ruleOutKMS drops the ETag as a content hash for an SSE-KMS object: AWS
// documents that its ETag is not the MD5 of the body, so comparing would
// report every intact download as corrupt.
func (ci *ChecksumInfo) ruleOutKMS(sse string) {
	if strings.HasPrefix(sse, "aws:kms") {
		ci.SinglePartETag = false
		ci.KMSETag = true
	}
}

// checksumFromETag builds the ETag-only half of a ChecksumInfo.
func checksumFromETag(etag string, size int64) ChecksumInfo {
	e := strings.Trim(etag, "\"")
	return ChecksumInfo{
		ETag: e,
		// A multipart ETag carries "-<partcount>"; anything else is the MD5
		// of the body.
		SinglePartETag: e != "" && !isMultipartETag(e),
		Size:           size,
	}
}

// pickChecksum reads whichever algorithm the object actually carries.
func pickChecksum(c *s3t.Checksum) (algo, value string) {
	switch {
	case aws.ToString(c.ChecksumCRC32C) != "":
		return "CRC32C", aws.ToString(c.ChecksumCRC32C)
	case aws.ToString(c.ChecksumCRC32) != "":
		return "CRC32", aws.ToString(c.ChecksumCRC32)
	case aws.ToString(c.ChecksumSHA256) != "":
		return "SHA256", aws.ToString(c.ChecksumSHA256)
	case aws.ToString(c.ChecksumSHA1) != "":
		return "SHA1", aws.ToString(c.ChecksumSHA1)
	case aws.ToString(c.ChecksumCRC64NVME) != "":
		return "CRC64NVME", aws.ToString(c.ChecksumCRC64NVME)
	}
	return "", ""
}

// crc64NVME is the NVMe polynomial, bit-reversed as hash/crc64 wants it.
const crc64NVME = 0x9a6c9329ac4bc9b5

// newHash builds the hasher for an S3 checksum algorithm name. CRC32C uses
// the Castagnoli polynomial, which is the whole difference from CRC32 and the
// easiest thing to get wrong.
func newHash(algo string) (hash.Hash, error) {
	switch strings.ToUpper(algo) {
	case "CRC32C":
		return crc32.New(crc32.MakeTable(crc32.Castagnoli)), nil
	case "CRC32":
		return crc32.NewIEEE(), nil
	case "SHA256":
		return sha256.New(), nil
	case "SHA1":
		return sha1.New(), nil
	case "MD5":
		return md5.New(), nil
	case "CRC64NVME": // what AWS's own tools store by default
		return crc64.New(crc64.MakeTable(crc64NVME)), nil
	}
	return nil, fmt.Errorf("unsupported checksum algorithm %q", algo)
}

// LocalChecksum computes a file's checksum in the encoding S3 uses for that
// algorithm: base64 for the additional checksums, hex for MD5 (which is only
// ever compared against an ETag).
func LocalChecksum(path, algo string) (string, error) {
	h, err := newHash(algo)
	if err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return encodeSum(algo, h.Sum(nil)), nil
}

// VerifyResult is the outcome of comparing a local file with an object.
type VerifyResult struct {
	// Verified is true only when a comparison actually happened and matched.
	Verified bool
	// Algorithm names what was compared ("CRC32C", "MD5 (ETag)", …).
	Algorithm string
	// Method says what was compared, so that a pass states what it is worth:
	// "whole-object crc32c", "multipart etag, 12 × 8.0 MiB parts", "size only".
	Method string
	// Reason explains a result that is neither a match nor a mismatch — a
	// multipart object cut up in an unknown way, or a backend that reports
	// neither.
	Reason string
	// Mismatch is set when both sides produced a value and they differ. This
	// is the case worth shouting about: the transfer completed and the bytes
	// are wrong.
	Mismatch bool
	// Want / Got are the two values, for the report.
	Want, Got string
}

// String renders the result for a report line.
func (v VerifyResult) String() string {
	how := v.Method
	if how == "" {
		how = v.Algorithm
	}
	switch {
	case v.Mismatch:
		return fmt.Sprintf("MISMATCH (%s): object %s, local %s", how, v.Want, v.Got)
	case v.Verified:
		return fmt.Sprintf("verified (%s)", how)
	default:
		return "not verified: " + v.Reason
	}
}

// VerifyLocalFile compares a local file against an object's stored integrity
// data, preferring a whole-object additional checksum and falling back to the
// ETag for single-part objects.
//
// A multipart object is compared part by part (verifyComposite). When its part
// boundaries cannot be established it is reported honestly as unverifiable:
// a false alarm is worse than no answer.
//
// The object is read with one HEAD (headChecksum), which answers for the common
// cases — single-part objects and whole-object checksums — and only goes on to
// GetObjectAttributes when that leaves nothing to compare. ObjectChecksum
// asked GetObjectAttributes first and then, for a single-part object, a HEAD
// as well: two requests per file, which a verified download of a folder paid
// for every file in it.
func (m *Model) VerifyLocalFile(ctx context.Context, bucket *Object, key, localPath string) (VerifyResult, error) {
	ci, err := m.headChecksum(ctx, bucket, key)
	if err != nil {
		return VerifyResult{}, err
	}

	st, err := os.Stat(localPath)
	if err != nil {
		return VerifyResult{}, err
	}
	// Size is the cheapest possible mismatch and worth reporting on its own:
	// the checksum would disagree anyway, but "1.2 GiB vs 900 MiB" says more.
	if ci.Size > 0 && st.Size() != ci.Size {
		return VerifyResult{
			Mismatch:  true,
			Algorithm: "size",
			Want:      fmt.Sprintf("%d bytes", ci.Size),
			Got:       fmt.Sprintf("%d bytes", st.Size()),
		}, nil
	}

	switch {
	case ci.Algorithm != "" && !ci.Composite:
		got, err := LocalChecksum(localPath, ci.Algorithm)
		if err != nil {
			return VerifyResult{}, err
		}
		return VerifyResult{
			Verified:  got == ci.Value,
			Mismatch:  got != ci.Value,
			Algorithm: ci.Algorithm,
			Method:    "whole-object " + strings.ToLower(ci.Algorithm),
			Want:      ci.Value,
			Got:       got,
		}, nil
	case ci.SinglePartETag:
		got, err := LocalChecksum(localPath, "MD5")
		if err != nil {
			return VerifyResult{}, err
		}
		return VerifyResult{
			Verified:  got == ci.ETag,
			Mismatch:  got != ci.ETag,
			Algorithm: "MD5 (ETag)",
			Want:      ci.ETag,
			Got:       got,
		}, nil
	case ci.Composite, isMultipartETag(ci.ETag) && !ci.KMSETag:
		return m.verifyComposite(ctx, *bucket.Key, key, localPath, ci)
	case ci.KMSETag:
		return VerifyResult{Method: "size only", Reason: "the object is SSE-KMS encrypted, so its ETag is not an MD5 of the content and it carries no additional checksum; size matched"}, nil
	default:
		return VerifyResult{Method: "size only", Reason: "the server gives neither a checksum nor an ETag; size matched"}, nil
	}
}

// RemoteChecksums resolves checksums for a batch of keys, for the sync
// content-compare mode. Keys whose checksum cannot be established are absent
// from the result rather than present with an empty value, so the caller can
// tell "no answer" from "the empty answer".
//
// It costs one request per key in the common case: a HEAD with ChecksumMode
// carries the ETag, the encryption (to rule out an SSE-KMS ETag) and, where
// the backend reports it, the stored checksum. Only an object the HEAD leaves
// uncomparable — multipart with no checksum on the HEAD — is asked again
// through GetObjectAttributes. Keys are resolved remoteChecksumWorkers at a
// time: each answer is a small round trip, so a sync over many common files
// is bound by latency, not bandwidth.
func (m *Model) RemoteChecksums(ctx context.Context, bucket *Object, keys []string) (map[string]string, error) {
	if bucket == nil || bucket.Key == nil {
		return nil, fmt.Errorf("bucket is nil")
	}
	out := make(map[string]string, len(keys))
	var mu sync.Mutex
	sem := make(chan struct{}, remoteChecksumWorkers)
	var wg sync.WaitGroup
	for _, k := range keys {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(k string) {
			defer wg.Done()
			defer func() { <-sem }()
			ci, err := m.headChecksum(ctx, bucket, k)
			if err != nil {
				return // a per-object failure degrades to size+mtime for that key
			}
			var v string
			switch {
			case ci.Algorithm != "" && !ci.Composite:
				v = ci.Algorithm + ":" + ci.Value
			case ci.SinglePartETag:
				v = "MD5:" + ci.ETag
			default:
				return
			}
			mu.Lock()
			out[k] = v
			mu.Unlock()
		}(k)
	}
	wg.Wait()
	return out, ctx.Err()
}

// remoteChecksumWorkers bounds RemoteChecksums' concurrent lookups.
const remoteChecksumWorkers = 8

// headChecksum is ObjectChecksum for bulk use: one HEAD (with ChecksumMode)
// answers for single-part objects and for anything whose HEAD reports a
// checksum, composite ones included; GetObjectAttributes, which reports the
// same one, is asked only when the HEAD had none and the ETag is no help.
func (m *Model) headChecksum(ctx context.Context, bucket *Object, key string) (ChecksumInfo, error) {
	h, err := m.api(ctx, *bucket.Key).HeadObject(ctx, &s3.HeadObjectInput{
		Bucket:       aws.String(*bucket.Key),
		Key:          aws.String(key),
		ChecksumMode: s3t.ChecksumModeEnabled,
	})
	if err != nil {
		return ChecksumInfo{}, err
	}
	ci := checksumFromETag(aws.ToString(h.ETag), aws.ToInt64(h.ContentLength))
	ci.Algorithm, ci.Value = pickChecksum(&s3t.Checksum{
		ChecksumCRC32C: h.ChecksumCRC32C,
		ChecksumCRC32:  h.ChecksumCRC32,
		ChecksumSHA256: h.ChecksumSHA256,
		ChecksumSHA1:   h.ChecksumSHA1,

		ChecksumCRC64NVME: h.ChecksumCRC64NVME,
	})
	if ci.kind = h.ChecksumType; ci.Algorithm != "" {
		ci.setComposite()
	}
	ci.ruleOutKMS(string(h.ServerSideEncryption))
	if ci.Algorithm != "" || ci.SinglePartETag || ci.KMSETag {
		return ci, nil
	}
	return m.ObjectChecksum(ctx, bucket, key)
}
