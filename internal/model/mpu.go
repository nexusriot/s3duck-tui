package model

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// Upload resume. Uploading a large file sends it in parts, and the server
// keeps the parts it has until the upload is completed or aborted. A file big
// enough to be worth it is sent so that an upload cut short — cancelled,
// failed, or ended with the app — goes on where it stopped the next time the
// same file is sent to the same key:
//
//   - a record in the state directory remembers the upload's ID and which
//     file, of what size and modification time, it was for;
//   - the next upload asks the server which parts it holds, compares each with
//     the local file and sends the ones that are missing or differ. The
//     server's list is the truth; the record only says what it cannot;
//   - a file that changed meanwhile, or other write options, start over.

// ResumeUploadMinSize is the smallest file whose unfinished upload is kept.
// Below it, starting over costs little, and parts left behind are billed.
const ResumeUploadMinSize int64 = 64 << 20

// keepUploadsFor is how long an unfinished upload is worth keeping.
const keepUploadsFor = 7 * 24 * time.Hour

// uploadWorkers is how many parts of one file are sent at once.
const uploadWorkers = 5

// ErrUploadKept is in the error of an upload that was cut short and can be
// resumed.
var ErrUploadKept = errors.New("what was sent is kept, and uploading the file again resumes it")

// uploadState is the record of an unfinished upload.
type uploadState struct {
	Endpoint  string       `json:"endpoint"`
	Profile   string       `json:"profile"`
	Bucket    string       `json:"bucket"`
	Key       string       `json:"key"`
	UploadID  string       `json:"upload_id"`
	LocalPath string       `json:"local_path"`
	Size      int64        `json:"size"`
	ModTime   time.Time    `json:"mod_time"`
	PartSize  int64        `json:"part_size"`
	Write     WriteOptions `json:"write"`
	Started   time.Time    `json:"started"`
}

// same reports whether an upload recorded as s can be continued as want.
func (s uploadState) same(want uploadState) bool {
	return s.UploadID != "" && s.Endpoint == want.Endpoint && s.Bucket == want.Bucket && s.Key == want.Key &&
		s.LocalPath == want.LocalPath && s.Size == want.Size && s.ModTime.Equal(want.ModTime) &&
		s.PartSize == want.PartSize && s.Write == want.Write
}

// uploadsInFlight are the records in use by this process: the same file sent
// twice at once must not share one upload.
var uploadsInFlight sync.Map

// statePath names the record of an upload.
func (m *Model) statePath(st uploadState) string {
	h := sha256.Sum256([]byte(strings.Join([]string{st.Profile, st.Endpoint, st.Bucket, st.Key, st.LocalPath}, "\x00")))
	return filepath.Join(m.Cf.UploadState, hex.EncodeToString(h[:12])+".json")
}

func loadUploadState(path string) (st uploadState, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &st) != nil {
		return uploadState{}, false
	}
	return st, true
}

// save writes the record, whole or not at all.
func (s uploadState) save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".upload-*") // 0600
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// localPart is one part of the file: its bytes are at [off, off+size).
type localPart struct {
	num       int32
	off, size int64
}

// cutParts lists the parts of a file.
func cutParts(size, partSize int64) []localPart {
	var out []localPart
	for off := int64(0); off < size; off += partSize {
		out = append(out, localPart{int32(len(out) + 1), off, min(partSize, size-off)})
	}
	return out
}

// planResume splits the parts of the file into those the server may already
// hold, to be compared, and those to send. held is by part number.
func planResume(parts []localPart, held map[int32]s3t.Part) (compare, send []localPart) {
	for _, p := range parts {
		if h, ok := held[p.num]; ok && aws.ToInt64(h.Size) == p.size {
			compare = append(compare, p)
		} else {
			send = append(send, p)
		}
	}
	return compare, send
}

// heldPartIs reports whether the server's part has these bytes. A part's ETag
// is its MD5 except under SSE-KMS; then only a checksum can tell, and without
// one the part is sent again.
func heldPartIs(h s3t.Part, data []byte, sum [md5.Size]byte) bool {
	algo, want := pickChecksum(&s3t.Checksum{ChecksumCRC32: h.ChecksumCRC32, ChecksumCRC32C: h.ChecksumCRC32C,
		ChecksumSHA1: h.ChecksumSHA1, ChecksumSHA256: h.ChecksumSHA256, ChecksumCRC64NVME: h.ChecksumCRC64NVME})
	if algo != "" {
		hash, err := newHash(algo)
		if err != nil {
			return false
		}
		hash.Write(data)
		return encodeSum(algo, hash.Sum(nil)) == want
	}
	return strings.Trim(aws.ToString(h.ETag), `"`) == hex.EncodeToString(sum[:])
}

// uploadResumable sends f to key, continuing an earlier attempt if there is
// one. started is false when nothing was tried, and the caller should send the
// file the ordinary way.
func (m *Model) uploadResumable(ctx context.Context, f *os.File, st uploadState, contentType *string, progress func(written, total int64), ifNoneMatch *string) (started bool, err error) {
	path := m.statePath(st)
	if _, busy := uploadsInFlight.LoadOrStore(path, true); busy {
		return false, nil
	}
	defer uploadsInFlight.Delete(path)

	client := m.transfer(ctx, st.Bucket)
	var held map[int32]s3t.Part
	if old, ok := loadUploadState(path); ok {
		if old.same(st) {
			held, err = heldParts(ctx, client, old)
			if ctx.Err() != nil {
				return true, fmt.Errorf("%w; %w", ctx.Err(), ErrUploadKept)
			}
			if err != nil && !isNoSuchUpload(err) && classifyConfigErr(err) != ConfigUnsupported {
				return true, fmt.Errorf("resuming the upload: %w; %w", err, ErrUploadKept)
			}
		}
		if held != nil {
			st = old
		} else {
			abortUpload(ctx, client, old)
			_ = os.Remove(path)
		}
	}
	if held == nil {
		in := &s3.CreateMultipartUploadInput{Bucket: &st.Bucket, Key: &st.Key, ContentType: contentType}
		st.Write.applyCreateMultipart(in)
		out, err := client.CreateMultipartUpload(ctx, in)
		if err != nil {
			return true, err
		}
		st.UploadID, st.Started = aws.ToString(out.UploadId), time.Now().UTC()
		if err := st.save(path); err != nil {
			// Without a record nothing could resume it.
			abortUpload(ctx, client, st)
			return false, nil
		}
	}

	up := &partUploader{m: m, client: client, f: f, st: st, progress: progress, done: map[int32]s3t.CompletedPart{}}
	if err := up.run(ctx, held); err != nil {
		if up.sentAny() && !isNoSuchUpload(err) {
			return true, fmt.Errorf("%w; %w", err, ErrUploadKept)
		}
		abortUpload(ctx, client, st)
		_ = os.Remove(path)
		return true, err
	}
	err = up.complete(ctx, ifNoneMatch)
	if err != nil && (ctx.Err() != nil || !isFinal(err)) {
		return true, fmt.Errorf("%w; %w", err, ErrUploadKept)
	}
	if err != nil {
		abortUpload(ctx, client, st)
	}
	_ = os.Remove(path)
	return true, err
}

// isFinal reports an answer to CompleteMultipartUpload that asking again
// cannot change, as opposed to a connection or a server that failed.
func isFinal(err error) bool {
	if errors.Is(err, ErrExists) || errors.Is(err, errUploadDiffers) || isPreconditionFailed(err) {
		return true
	}
	var api smithy.APIError
	return errors.As(err, &api) && (isNoSuchUpload(err) || api.ErrorCode() == "InvalidPart" ||
		api.ErrorCode() == "InvalidPartOrder" || api.ErrorCode() == "EntityTooSmall")
}

func isNoSuchUpload(err error) bool {
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == "NoSuchUpload"
}

// abortUpload discards an upload's parts, on a deadline of its own: the usual
// reason to be here is that ctx is over.
func abortUpload(ctx context.Context, client *s3.Client, st uploadState) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
	defer cancel()
	_, err := client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: &st.Bucket, Key: &st.Key, UploadId: &st.UploadID})
	if isNoSuchUpload(err) {
		return nil
	}
	return err
}

// heldParts asks which parts of an upload the server has.
func heldParts(ctx context.Context, client *s3.Client, st uploadState) (map[int32]s3t.Part, error) {
	held := map[int32]s3t.Part{}
	pages := s3.NewListPartsPaginator(client, &s3.ListPartsInput{Bucket: &st.Bucket, Key: &st.Key, UploadId: &st.UploadID})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range page.Parts {
			held[aws.ToInt32(p.PartNumber)] = p
		}
	}
	return held, nil
}

// partUploader sends the parts of one file.
type partUploader struct {
	m        *Model
	client   *s3.Client
	f        *os.File
	st       uploadState
	progress func(written, total int64)

	mu      sync.Mutex
	written int64
	done    map[int32]s3t.CompletedPart
	sums    map[int32][md5.Size]byte
	// opaque says the server's ETags are not MD5s, so the object's cannot be
	// checked against ours.
	opaque bool
}

func (u *partUploader) sentAny() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.done) > 0
}

func (u *partUploader) advance(n int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.written += n
	if u.progress != nil {
		u.progress(u.written, u.st.Size)
	}
}

func (u *partUploader) finish(p localPart, sum [md5.Size]byte, c s3t.CompletedPart) {
	u.mu.Lock()
	defer u.mu.Unlock()
	c.PartNumber = aws.Int32(p.num)
	u.done[p.num], u.sums[p.num] = c, sum
	u.opaque = u.opaque || strings.Trim(aws.ToString(c.ETag), `"`) != hex.EncodeToString(sum[:])
}

// run brings every part to the server.
func (u *partUploader) run(ctx context.Context, held map[int32]s3t.Part) error {
	u.sums = map[int32][md5.Size]byte{}
	parts := cutParts(u.st.Size, u.st.PartSize)
	compare, send := planResume(parts, held)

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	queue := make(chan localPart)
	var wg sync.WaitGroup
	for range min(uploadWorkers, len(parts)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, u.st.PartSize)
			for p := range queue {
				h, have := held[p.num]
				if err := u.part(ctx, p, buf[:p.size], h, have); err != nil {
					cancel(err)
					return
				}
			}
		}()
	}
	// What the server has comes first: that is what shows how far it is.
feed:
	for _, p := range append(compare, send...) {
		select {
		case queue <- p:
		case <-ctx.Done():
			break feed
		}
	}
	close(queue)
	wg.Wait()
	return context.Cause(ctx)
}

// part sends one part, unless the server's has the same bytes.
func (u *partUploader) part(ctx context.Context, p localPart, buf []byte, h s3t.Part, have bool) error {
	have = have && aws.ToInt64(h.Size) == p.size
	if have {
		// Only read, so not throttled.
		if err := u.read(ctx, p, buf, nil); err != nil {
			return err
		}
		if sum := md5.Sum(buf); heldPartIs(h, buf, sum) {
			u.finish(p, sum, s3t.CompletedPart{ETag: h.ETag, ChecksumCRC32: h.ChecksumCRC32, ChecksumCRC32C: h.ChecksumCRC32C,
				ChecksumCRC64NVME: h.ChecksumCRC64NVME, ChecksumSHA1: h.ChecksumSHA1, ChecksumSHA256: h.ChecksumSHA256})
			u.advance(p.size)
			return nil
		}
	}
	// The bandwidth cap is paid while reading: the part is then sent from
	// memory, so a retry neither reads the file again nor counts twice.
	if err := u.read(ctx, p, buf, u.advance); err != nil {
		return err
	}
	sum := md5.Sum(buf)
	in := &s3.UploadPartInput{Bucket: &u.st.Bucket, Key: &u.st.Key, UploadId: &u.st.UploadID,
		PartNumber: aws.Int32(p.num), Body: bytes.NewReader(buf)}
	if a := u.st.Write.ChecksumAlgorithm; a != "" {
		in.ChecksumAlgorithm = s3t.ChecksumAlgorithm(a)
	}
	out, err := u.client.UploadPart(ctx, in, func(o *s3.Options) { o.Retryer = uploadRetryer() })
	if err != nil {
		return err
	}
	u.finish(p, sum, s3t.CompletedPart{ETag: out.ETag, ChecksumCRC32: out.ChecksumCRC32, ChecksumCRC32C: out.ChecksumCRC32C,
		ChecksumCRC64NVME: out.ChecksumCRC64NVME, ChecksumSHA1: out.ChecksumSHA1, ChecksumSHA256: out.ChecksumSHA256})
	return nil
}

// read fills buf with the part's bytes. With count, it does so through the
// bandwidth limiter and reports each piece.
func (u *partUploader) read(ctx context.Context, p localPart, buf []byte, count func(int64)) error {
	const piece = 256 << 10
	for at := 0; at < len(buf); {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := u.f.ReadAt(buf[at:min(at+piece, len(buf))], p.off+int64(at))
		if err != nil && (err != io.EOF || n == 0) {
			if err == io.EOF {
				return fmt.Errorf("%s became shorter while it was being uploaded", u.st.LocalPath)
			}
			return err
		}
		at += n
		if count != nil {
			count(int64(n))
			if err := u.m.Limiter.wait(ctx, n); err != nil {
				return err
			}
		}
	}
	return nil
}

// errUploadDiffers is an upload the server put together into something else
// than was sent.
var errUploadDiffers = errors.New("the uploaded object is not the file that was sent; it has to be uploaded again")

// complete makes the parts an object, and checks that it is the right one: its
// ETag must be the MD5 of the parts' MD5s where ETags are MD5s at all.
func (u *partUploader) complete(ctx context.Context, ifNoneMatch *string) error {
	parts := make([]s3t.CompletedPart, 0, len(u.done))
	all := md5.New()
	for n := int32(1); int(n) <= len(u.done); n++ {
		parts = append(parts, u.done[n])
		sum := u.sums[n]
		all.Write(sum[:])
	}
	out, err := u.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: &u.st.Bucket, Key: &u.st.Key, UploadId: &u.st.UploadID, IfNoneMatch: ifNoneMatch,
		MultipartUpload: &s3t.CompletedMultipartUpload{Parts: parts},
	})
	if err != nil {
		if ifNoneMatch != nil && isNotImplemented(err) && ctx.Err() == nil {
			return completeAnyway(ctx, u.client, u.st.Bucket, u.st.Key, u.st.UploadID)
		}
		return err
	}
	want := fmt.Sprintf("%s-%d", hex.EncodeToString(all.Sum(nil)), len(parts))
	if got := strings.Trim(aws.ToString(out.ETag), `"`); !u.opaque && partCount(got) == len(parts) && got != want {
		return fmt.Errorf("%s: %w (ETag %s, expected %s)", u.st.Key, errUploadDiffers, got, want)
	}
	return nil
}

// KeptUpload is an unfinished upload this app can resume.
type KeptUpload struct {
	Bucket, Key, UploadID string
	LocalPath             string
	Size                  int64
	Started               time.Time
}

// eachUploadState visits this profile's records.
func (m *Model) eachUploadState(visit func(path string, st uploadState)) {
	if m.Cf == nil || m.Cf.UploadState == "" {
		return
	}
	paths, _ := filepath.Glob(filepath.Join(m.Cf.UploadState, "*.json"))
	for _, p := range paths {
		if st, ok := loadUploadState(p); ok && st.Endpoint == m.Cf.Url && st.Profile == m.Cf.Name {
			visit(p, st)
		}
	}
}

// KeptUploads lists the unfinished uploads to a bucket that can be resumed, by
// upload ID.
func (m *Model) KeptUploads(bucket *Object) map[string]KeptUpload {
	out := map[string]KeptUpload{}
	if bucket == nil || bucket.Key == nil {
		return out
	}
	m.eachUploadState(func(_ string, st uploadState) {
		if st.Bucket == *bucket.Key {
			out[st.UploadID] = KeptUpload{st.Bucket, st.Key, st.UploadID, st.LocalPath, st.Size, st.Started}
		}
	})
	return out
}

// forgetUpload drops the record of an upload that no longer exists.
func (m *Model) forgetUpload(uploadID string) {
	m.eachUploadState(func(path string, st uploadState) {
		if st.UploadID == uploadID {
			_ = os.Remove(path)
		}
	})
}

// DropStaleUploads aborts this profile's unfinished uploads that are too old to
// be coming back, and returns how many. One that cannot be aborted now is left
// for the next time.
func (m *Model) DropStaleUploads(ctx context.Context) (dropped int, err error) {
	m.eachUploadState(func(path string, st uploadState) {
		if time.Since(st.Started) < keepUploadsFor || ctx.Err() != nil {
			return
		}
		if _, busy := uploadsInFlight.Load(path); busy {
			return
		}
		if aerr := abortUpload(ctx, m.api(ctx, st.Bucket), st); aerr != nil && !IsNotFound(aerr) {
			err = aerr
			return
		}
		if rerr := os.Remove(path); rerr == nil {
			dropped++
		}
	})
	return dropped, err
}
