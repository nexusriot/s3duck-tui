package model

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// SizeUnknown marks a copy whose source size the caller hasn't got. Resolving
// it costs one HeadObject, which is why every bulk path (a folder listing, a
// sync plan) passes the size it already knows instead.
const SizeUnknown int64 = -1

// A single-request CopyObject is capped at 5 GiB by S3; larger sources must be
// copied part by part with UploadPartCopy. Both knobs are variables rather
// than constants so the integration suite can exercise the multipart path
// without moving 5 GiB around — nothing else should write to them.
var (
	// MultipartCopyThreshold is the source size above which a copy is done as
	// a multipart part-copy.
	MultipartCopyThreshold int64 = 5 * 1024 * 1024 * 1024

	// MultipartCopyPartSize is the target part size. S3 requires every part
	// except the last to be at least 5 MiB and allows at most 10,000 parts;
	// 512 MiB × 10,000 covers the 5 TiB maximum object size.
	MultipartCopyPartSize int64 = 512 * 1024 * 1024
)

const (
	// copyPartMinSize is the smallest part S3 accepts (except the last one).
	copyPartMinSize = 5 * 1024 * 1024
	// copyMaxParts is the S3 limit on parts in one multipart upload.
	copyMaxParts = 10000
	// copyPartWorkers bounds the concurrent part-copies. The bytes move inside
	// S3, so this costs no local bandwidth — it only stops a 100 GiB object
	// from taking one round trip per 512 MiB in series.
	copyPartWorkers = 4
	// abortTimeout bounds the cleanup call after a failed multipart copy, so a
	// wedged endpoint can't hang the flow on its way out.
	abortTimeout = 30 * time.Second
)

// copyPart is one part of a multipart copy: its 1-based number and the
// inclusive byte range of the source it covers.
type copyPart struct {
	Number int32
	Start  int64
	End    int64
}

// copyPartSize picks the part size for a source of the given size: the
// configured size, grown when the source would otherwise need more than
// copyMaxParts parts.
func copyPartSize(size int64) int64 {
	part := MultipartCopyPartSize
	if part < copyPartMinSize {
		part = copyPartMinSize
	}
	// Round the minimum viable part size up to a whole MiB so the numbers stay
	// legible in logs and errors.
	if need := (size + copyMaxParts - 1) / copyMaxParts; need > part {
		const mib = 1 << 20
		part = ((need + mib - 1) / mib) * mib
	}
	return part
}

// planCopyParts splits a source of size bytes into part ranges. The last part
// absorbs the remainder, so it is the only one that may be under the 5 MiB
// minimum — which S3 allows precisely because it is last.
func planCopyParts(size int64) []copyPart {
	if size <= 0 {
		return nil
	}
	part := copyPartSize(size)

	var parts []copyPart
	for start, n := int64(0), int32(1); start < size; n++ {
		end := start + part - 1
		if end > size-1 {
			end = size - 1
		}
		parts = append(parts, copyPart{Number: n, Start: start, End: end})
		start = end + 1
	}
	return parts
}

// copySpec describes one server-side copy in enough detail to run it either
// way. The paths differ in more than mechanics: CopyObject inherits the
// source's attributes for free, while CreateMultipartUpload starts a fresh
// object and must be handed everything explicitly.
type copySpec struct {
	srcBucket  string
	srcKey     string
	srcVersion string // "" = current version
	dstBucket  string
	dstKey     string

	// srcSize is the source's size, or SizeUnknown.
	srcSize int64

	// meta, when non-nil, replaces the destination's attributes
	// (MetadataDirective=REPLACE). nil copies the source's through.
	meta *ObjectMeta
	// storageClass overrides the destination's storage class. Empty leaves it
	// to the copy — which means STANDARD, since that is what a CopyObject
	// without an explicit class produces.
	storageClass string
	// srcHead is a HEAD of the source the caller made a moment ago. It stands
	// in for the one runCopy would make for a small object (it carries the
	// encryption a same-bucket copy inherits); the multipart path still reads
	// the source itself, because it plans byte ranges from the size.
	srcHead *ObjectMeta
}

// copySourceValue is the x-amz-copy-source header for this spec.
func (sp copySpec) copySourceValue() string {
	if sp.srcVersion != "" {
		return versionCopySource(sp.srcBucket, sp.srcKey, sp.srcVersion)
	}
	return copySource(sp.srcBucket, sp.srcKey)
}

// runCopy executes a copy, choosing the single-request or multipart path by
// the source's size.
func (m *Model) runCopy(ctx context.Context, sp copySpec) error {
	size := sp.srcSize
	var head *ObjectMeta

	if size == SizeUnknown && sp.srcHead != nil {
		head, size = sp.srcHead, sp.srcHead.Size
	} else if size == SizeUnknown {
		h, err := m.headForCopy(ctx, sp)
		if err != nil {
			return fmt.Errorf("reading %s: %w", sp.srcKey, err)
		}
		head, size = &h, h.Size
	}

	if size <= MultipartCopyThreshold {
		return m.copySingle(ctx, sp, head)
	}

	// The multipart path plans byte ranges, so it must plan them from the
	// object as it is now. A caller's size comes from a listing, a sync plan
	// or the metadata editor's HEAD — any of which can be hours old — and
	// ranges planned from a stale size complete "successfully" with the tail
	// missing: a move then deleted the whole source, and a metadata save
	// truncated the object in place. So this path always reads the source
	// itself and plans from that size.
	if head == nil || head == sp.srcHead {
		h, err := m.headForCopy(ctx, sp)
		if err != nil {
			return fmt.Errorf("reading %s: %w", sp.srcKey, err)
		}
		head = &h
	}
	if head.Size <= MultipartCopyThreshold {
		// It shrank below the limit since it was listed.
		return m.copySingle(ctx, sp, head)
	}

	// The multipart path builds a brand-new object, so whatever the single
	// path would have inherited has to be re-applied: the caller's attributes
	// when it is rewriting them, the source's otherwise.
	attrs := sp.meta
	if attrs == nil {
		attrs = head
	}
	return m.copyMultipart(ctx, sp, head.Size, head.ETag, *attrs)
}

// headForCopy reads the source's attributes, honoring the source version.
func (m *Model) headForCopy(ctx context.Context, sp copySpec) (ObjectMeta, error) {
	in := &s3.HeadObjectInput{
		Bucket: aws.String(sp.srcBucket),
		Key:    aws.String(sp.srcKey),
	}
	if sp.srcVersion != "" {
		in.VersionId = aws.String(sp.srcVersion)
	}
	out, err := m.api(ctx, sp.srcBucket).HeadObject(ctx, in)
	if err != nil {
		return ObjectMeta{}, err
	}
	return metaFromHead(out), nil
}

// copySingle is the ordinary one-request copy. head is the source's HEAD when
// the caller already made one (nil otherwise); it supplies the source's
// encryption when the profile names none.
func (m *Model) copySingle(ctx context.Context, sp copySpec, head *ObjectMeta) error {
	in := &s3.CopyObjectInput{
		Bucket:     aws.String(sp.dstBucket),
		Key:        aws.String(sp.dstKey),
		CopySource: aws.String(sp.copySourceValue()),
	}
	src := head
	if sp.meta != nil {
		src = sp.meta
	}
	sse, kmsKey := m.copyEncryption(sp, src)
	if sse != "" {
		in.ServerSideEncryption = s3t.ServerSideEncryption(sse)
		if kmsKey != "" {
			in.SSEKMSKeyId = aws.String(kmsKey)
		}
	}
	if algo := m.writeOpts().ChecksumAlgorithm; algo != "" {
		in.ChecksumAlgorithm = s3t.ChecksumAlgorithm(algo)
	}
	if sp.meta != nil {
		in.MetadataDirective = s3t.MetadataDirectiveReplace
		in.Metadata = sp.meta.UserMetadata
		if sp.meta.ContentType != "" {
			in.ContentType = aws.String(sp.meta.ContentType)
		}
		if sp.meta.CacheControl != "" {
			in.CacheControl = aws.String(sp.meta.CacheControl)
		}
		if sp.meta.ContentDisposition != "" {
			in.ContentDisposition = aws.String(sp.meta.ContentDisposition)
		}
		if sp.meta.ContentEncoding != "" {
			in.ContentEncoding = aws.String(sp.meta.ContentEncoding)
		}
		if sp.meta.ContentLanguage != "" {
			in.ContentLanguage = aws.String(sp.meta.ContentLanguage)
		}
		if sp.meta.WebsiteRedirectLocation != "" {
			in.WebsiteRedirectLocation = aws.String(sp.meta.WebsiteRedirectLocation)
		}
		in.Expires = sp.meta.Expires
	}
	if class := sp.destinationClass(); class != "" {
		in.StorageClass = s3t.StorageClass(class)
	}

	_, err := m.api(ctx, sp.dstBucket).CopyObject(ctx, in)
	return err
}

// copyEncryption is the encryption a server-side copy asks for. A copy that
// sends none gets the destination bucket's default — not the source's — so
// without this every copy, move, rename, trash, metadata save and version
// restore up to 5 GiB dropped the profile's SSE (failing outright under a
// bucket policy that requires the header, the case the option exists for)
// and re-encrypted an SSE-KMS object under the bucket default.
//
// The profile's choice wins, as on every other write. Without one, a copy
// within the same bucket (a rewrite in place, a rename, trash and restore)
// keeps the source's encryption when it is known (src, from a HEAD). A copy
// into another bucket — or one whose caller skipped the HEAD — gets that
// bucket's default, which is S3's own rule for a copy and avoids depending on
// the source's KMS key being usable over there.
func (m *Model) copyEncryption(sp copySpec, src *ObjectMeta) (sse, kmsKey string) {
	if w := m.writeOpts(); w.SSE != "" {
		return w.SSE, w.SSEKMSKeyID
	}
	if sp.srcBucket == sp.dstBucket && src != nil && src.SSE != "" {
		return src.SSE, src.SSEKMSKeyID
	}
	return "", ""
}

// destinationClass is the storage class to write, if any was asked for.
func (sp copySpec) destinationClass() string {
	if sp.storageClass != "" {
		return sp.storageClass
	}
	if sp.meta != nil {
		return sp.meta.StorageClass
	}
	return ""
}

// copyMultipart copies a source larger than the single-request limit by
// part-copying byte ranges server-side. attrs supplies the destination's
// attributes, which CreateMultipartUpload needs up front — after the parts are
// in flight there is no way to add them.
//
// srcETag is the ETag the ranges were planned from. Every part-copy is
// conditional on it, so a source replaced while its parts are in flight fails
// the copy instead of assembling an object out of two versions.
func (m *Model) copyMultipart(ctx context.Context, sp copySpec, size int64, srcETag string, attrs ObjectMeta) error {
	parts := planCopyParts(size)
	if len(parts) == 0 {
		return fmt.Errorf("nothing to copy: %s is %d bytes", sp.srcKey, size)
	}

	create := &s3.CreateMultipartUploadInput{
		Bucket:   aws.String(sp.dstBucket),
		Key:      aws.String(sp.dstKey),
		Metadata: attrs.UserMetadata,
	}
	if attrs.ContentType != "" {
		create.ContentType = aws.String(attrs.ContentType)
	}
	if attrs.CacheControl != "" {
		create.CacheControl = aws.String(attrs.CacheControl)
	}
	if attrs.ContentDisposition != "" {
		create.ContentDisposition = aws.String(attrs.ContentDisposition)
	}
	if attrs.ContentEncoding != "" {
		create.ContentEncoding = aws.String(attrs.ContentEncoding)
	}
	if attrs.ContentLanguage != "" {
		create.ContentLanguage = aws.String(attrs.ContentLanguage)
	}
	if attrs.WebsiteRedirectLocation != "" {
		create.WebsiteRedirectLocation = aws.String(attrs.WebsiteRedirectLocation)
	}
	create.Expires = attrs.Expires
	if class := sp.destinationClass(); class != "" {
		create.StorageClass = s3t.StorageClass(class)
	}
	// A single-request copy carries the source's tags along whatever else it
	// does — TaggingDirective defaults to COPY even under
	// MetadataDirective=REPLACE — while a fresh multipart upload starts with
	// none. So the tags are re-applied on every multipart copy, including a
	// metadata save, and are read from the source *version* being copied.
	// Tagging is optional on S3-compatible backends, so a failure degrades to
	// "no tags" rather than failing a multi-gigabyte copy outright — the same
	// trade the metadata editor makes.
	if tagging, err := getObjectTagging(ctx, m.api(ctx, sp.srcBucket), sp.srcBucket, sp.srcKey, sp.srcVersion); err == nil && tagging != "" {
		create.Tagging = aws.String(tagging)
	}
	// A fresh multipart upload starts with no encryption of its own, so the
	// profile's choice — or, without one, the source's — is applied here, the
	// same rule copySingle follows.
	m.writeOpts().applyCreateMultipart(create)
	// No additional checksum, though: an upload that declares one needs a
	// checksum with every part, and UploadPartCopy has no way to send one —
	// MinIO refuses each part and AWS the completion, so with checksum_algo
	// set every copy above the threshold failed. The copy carries no
	// additional checksum instead, which verification reports honestly.
	create.ChecksumAlgorithm = ""
	if create.ServerSideEncryption == "" {
		if sse, kmsKey := m.copyEncryption(sp, &attrs); sse != "" {
			create.ServerSideEncryption = s3t.ServerSideEncryption(sse)
			if kmsKey != "" {
				create.SSEKMSKeyId = aws.String(kmsKey)
			}
		}
	}

	started, err := m.api(ctx, sp.dstBucket).CreateMultipartUpload(ctx, create)
	if err != nil {
		return fmt.Errorf("starting multipart copy of %s: %w", sp.srcKey, err)
	}
	uploadID := aws.ToString(started.UploadId)

	done, err := m.copyParts(ctx, sp, parts, uploadID, srcETag)
	if err != nil {
		m.abortMultipart(ctx, sp, uploadID)
		return err
	}

	if _, err := m.api(ctx, sp.dstBucket).CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String(sp.dstBucket),
		Key:             aws.String(sp.dstKey),
		UploadId:        aws.String(uploadID),
		MultipartUpload: &s3t.CompletedMultipartUpload{Parts: done},
	}); err != nil {
		// Completion can fail on its own (a rejected part list, a dead
		// connection) and leaves the upload just as open as a failed part
		// does, so it gets the same cleanup.
		m.abortMultipart(ctx, sp, uploadID)
		return fmt.Errorf("completing multipart copy of %s: %w", sp.dstKey, err)
	}
	return nil
}

// abortMultipart discards an upload whose parts will never be completed, so
// they stop accruing storage charges. It runs on a context detached from the
// caller's: a cancelled copy leaves ctx already dead, and the cleanup request
// would be dropped before it was ever sent.
func (m *Model) abortMultipart(ctx context.Context, sp copySpec, uploadID string) {
	abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
	defer cancel()
	_, _ = m.api(ctx, sp.dstBucket).AbortMultipartUpload(abortCtx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(sp.dstBucket),
		Key:      aws.String(sp.dstKey),
		UploadId: aws.String(uploadID),
	})
}

// copyParts runs the part-copies through a bounded worker pool and returns
// them ordered by part number, as CompleteMultipartUpload requires.
func (m *Model) copyParts(ctx context.Context, sp copySpec, parts []copyPart, uploadID, srcETag string) ([]s3t.CompletedPart, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	source := sp.copySourceValue()
	done := make([]s3t.CompletedPart, len(parts))

	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)
	sem := make(chan struct{}, copyPartWorkers)

	for i, p := range parts {
		select {
		case <-ctx.Done():
		case sem <- struct{}{}:
			wg.Add(1)
			go func(i int, p copyPart) {
				defer wg.Done()
				defer func() { <-sem }()

				in := &s3.UploadPartCopyInput{
					Bucket:          aws.String(sp.dstBucket),
					Key:             aws.String(sp.dstKey),
					UploadId:        aws.String(uploadID),
					PartNumber:      aws.Int32(p.Number),
					CopySource:      aws.String(source),
					CopySourceRange: aws.String(fmt.Sprintf("bytes=%d-%d", p.Start, p.End)),
				}
				if srcETag != "" {
					in.CopySourceIfMatch = aws.String(`"` + srcETag + `"`) // HEAD trimmed the quotes
				}
				out, err := m.api(ctx, sp.dstBucket).UploadPartCopy(ctx, in)

				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					if firstErr == nil {
						firstErr = fmt.Errorf("copying part %d of %s: %w", p.Number, sp.srcKey, err)
						// Stop the parts still in flight; the caller aborts
						// the upload so none of them are worth finishing.
						cancel()
					}
					return
				}
				var etag *string
				if out.CopyPartResult != nil {
					etag = out.CopyPartResult.ETag
				}
				done[i] = s3t.CompletedPart{ETag: etag, PartNumber: aws.Int32(p.Number)}
			}(i, p)
			continue
		}
		break
	}
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i, d := range done {
		if d.ETag == nil {
			return nil, fmt.Errorf("multipart copy of %s: part %d returned no ETag", sp.srcKey, parts[i].Number)
		}
	}
	return done, nil
}
