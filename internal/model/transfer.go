package model

//lint:file-ignore SA1019 feature/s3/manager is deprecated in favour of feature/s3/transfermanager, which is still pre-1.0. Everything that touches it is in this file, so replacing it is a change to this file.

import (
	"bufio"
	"context"
	"errors"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	s3m "github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// uploadMaxAttempts is the total number of tries (1 initial + 2 retries) the
// uploader makes per part before giving up.
const uploadMaxAttempts = 3

// uploadRetryer is the retry policy for uploads. Uploads previously ran with
// aws.NopRetryer{}, so a single transient network error failed the whole
// transfer — painful for a multi-file upload and worse for a sync run pushing
// hundreds of objects. The SDK's standard retryer backs off on throttling and
// transient 5xx/connection errors; retries are safe here because the uploader
// buffers each part of a non-seekable body before sending it, so a retry
// resends the buffered part rather than re-reading a consumed stream.
func uploadRetryer() aws.Retryer {
	return retry.NewStandard(func(o *retry.StandardOptions) {
		o.MaxAttempts = uploadMaxAttempts
	})
}

// newUploader builds the shared multipart uploader used by every upload path
// (UploadFile, and through it UploadTargets; CrossCopy), so they can't drift
// on part size or retry policy. size is the body's length, or <= 0 if unknown.
//
// It leaves a failed upload's parts in place (LeavePartsOnError): the SDK's own
// cleanup sends AbortMultipartUpload on the upload's context, which is
// already dead when the failure IS a cancel — so a cancelled upload left its
// parts on the server, billed, forever. uploadObject aborts on a detached
// context instead. size is the body's length, or negative if unknown. Use it rather than calling Upload on this directly.
func newUploader(client *s3.Client, size int64) *s3m.Uploader {
	return s3m.NewUploader(client, func(u *s3m.Uploader) {
		u.PartSize = uploadPartSize(size)
		u.LeavePartsOnError = true
		// The uploader has its own setting, which otherwise adds a CRC32 to
		// every multipart upload whatever the client says (see s3Options).
		u.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		u.ClientOptions = append(u.ClientOptions, func(o *s3.Options) {
			o.Retryer = uploadRetryer()
		})
	})
}

// uploadObject runs an upload through newUploader and, when a multipart upload
// fails or is cancelled after it started, aborts it so its parts do not stay
// behind. The abort gets its own short deadline, detached from ctx — the same
// rule abortMultipart follows for copies.
func uploadObject(ctx context.Context, client *s3.Client, up *s3m.Uploader, in *s3.PutObjectInput, size int64) error {
	if in.Body != nil {
		// The uploader reads the first part in small, growing pieces. Each read
		// of a throttled body waits out everything the bandwidth cap already
		// owes, so an upload beside a running download all but stopped. A
		// buffer makes it one read, as it is for every later part.
		buf := up.PartSize
		if size >= 0 && size < buf {
			buf = size + 1
		}
		in.Body = bufio.NewReaderSize(in.Body, int(buf))
	}
	_, err := up.Upload(ctx, in)
	var failure s3m.MultiUploadFailure
	if err != nil && errors.As(err, &failure) && failure.UploadID() != "" {
		abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
		defer cancel()
		if in.IfNoneMatch != nil && isNotImplemented(err) && ctx.Err() == nil {
			if err = completeAnyway(ctx, client, *in.Bucket, *in.Key, failure.UploadID()); err == nil {
				return nil
			}
		}
		_, _ = client.AbortMultipartUpload(abortCtx, &s3.AbortMultipartUploadInput{
			Bucket:   in.Bucket,
			Key:      in.Key,
			UploadId: aws.String(failure.UploadID()),
		})
	}
	return err
}

// uploadPartSize picks a part size that fits size into S3's 10 000-part limit.
//
// The SDK grows the part size itself only for a seekable body, and every body
// here is a progressReader, which is not one. At a fixed 5 MiB, anything over
// 10 000 × 5 MiB (48.8 GiB) ran to the last part and then failed with
// "exceeded total allowed configured MaxUploadParts", throwing the whole
// transfer away.
func uploadPartSize(size int64) int64 {
	const mib = 1 << 20
	ps := s3m.MinUploadPartSize
	if size <= 0 {
		return ps
	}
	if need := (size + int64(s3m.MaxUploadParts) - 1) / int64(s3m.MaxUploadParts); need > ps {
		ps = (need + mib - 1) / mib * mib
	}
	return ps
}

// downloader fetches one object in parallel ranges.
type downloader struct{ d *s3m.Downloader }

func newDownloader(client *s3.Client) *downloader {
	return &downloader{s3m.NewDownloader(client, func(d *s3m.Downloader) {
		d.BufferProvider = s3m.NewPooledBufferedWriterReadFromProvider(5 * 1024 * 1024)
	})}
}

// Download writes the object to w and returns the bytes written.
func (d *downloader) Download(ctx context.Context, w io.WriterAt, in *s3.GetObjectInput) (int64, error) {
	return d.d.Download(ctx, w, in)
}
