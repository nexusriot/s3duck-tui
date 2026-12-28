package model

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// ErrExists is returned by the Create* methods when the key is taken.
var ErrExists = errors.New("the key already exists")

// create runs send so that it only ever creates key. The server enforces it
// (If-None-Match: *), which a check before the write cannot: something may
// write the key in between. An endpoint without conditional writes says
// NotImplemented; it gets the check, and is not asked again this session. One
// that ignores the header cannot be told apart, so callers still look first.
func (m *Model) create(ctx context.Context, bucket *Object, key string, send func(ifNoneMatch *string) error) error {
	if bucket == nil || bucket.Key == nil {
		return fmt.Errorf("bucket is nil")
	}
	if !m.noConditionalWrites.Load() {
		err := send(aws.String("*"))
		switch {
		case isPreconditionFailed(err):
			return fmt.Errorf("%s: %w", key, ErrExists)
		case !isNotImplemented(err):
			return err
		}
		m.noConditionalWrites.Store(true)
	}
	if err := m.checkFree(ctx, bucket, key); err != nil {
		return err
	}
	return send(nil)
}

// checkFree fails with ErrExists when key is taken.
func (m *Model) checkFree(ctx context.Context, bucket *Object, key string) error {
	_, err := m.HeadObject(ctx, bucket, key)
	switch {
	case err == nil:
		return fmt.Errorf("%s: %w", key, ErrExists)
	case IsNotFound(err):
		return nil
	}
	return fmt.Errorf("checking whether %s exists: %w", key, err)
}

// CreateFile is UploadFile that fails with ErrExists rather than replace.
func (m *Model) CreateFile(ctx context.Context, localPath, key string, bucket *Object, progressCb func(written, total int64)) error {
	return uploadErr(localPath, m.create(ctx, bucket, key, func(cond *string) error {
		return m.putFile(ctx, localPath, key, bucket, progressCb, cond)
	}))
}

// CreateBytes is PutBytes that fails with ErrExists rather than replace.
func (m *Model) CreateBytes(ctx context.Context, bucket *Object, key string, data []byte, attrs ObjectContent) error {
	return m.create(ctx, bucket, key, func(cond *string) error {
		return m.putBytes(ctx, bucket, key, data, attrs, cond)
	})
}

// CreateReader is UploadReader that fails with ErrExists rather than replace.
func (m *Model) CreateReader(ctx context.Context, body io.Reader, key string, bucket *Object) error {
	// What fits in one request is read first, so that it can be sent again if
	// the endpoint turns out not to have conditional writes. A longer body is
	// a multipart upload, whose parts are kept in that case (completeAnyway).
	head, err := io.ReadAll(io.LimitReader(body, streamPartSize))
	if err != nil {
		return err
	}
	if len(head) < streamPartSize {
		return m.create(ctx, bucket, key, func(cond *string) error {
			return m.putReader(ctx, bytes.NewReader(head), key, bucket, cond)
		})
	}
	var cond *string
	if m.noConditionalWrites.Load() {
		if err := m.checkFree(ctx, bucket, key); err != nil {
			return err
		}
	} else {
		cond = aws.String("*")
	}
	err = m.putReader(ctx, io.MultiReader(bytes.NewReader(head), body), key, bucket, cond)
	if isPreconditionFailed(err) {
		return fmt.Errorf("%s: %w", key, ErrExists)
	}
	return err
}

// completeAnyway finishes a conditional multipart upload on an endpoint that
// refused the condition, after everything had been sent: it checks the key
// itself and completes the parts the server already has.
func completeAnyway(ctx context.Context, client *s3.Client, bucket, key, uploadID string) error {
	_, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &bucket, Key: &key})
	if err == nil {
		return fmt.Errorf("%s: %w", key, ErrExists)
	}
	if !IsNotFound(err) {
		return err
	}
	var parts []s3t.CompletedPart
	pages := s3.NewListPartsPaginator(client, &s3.ListPartsInput{Bucket: &bucket, Key: &key, UploadId: &uploadID})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, p := range page.Parts {
			parts = append(parts, s3t.CompletedPart{
				PartNumber: p.PartNumber, ETag: p.ETag,
				ChecksumCRC32: p.ChecksumCRC32, ChecksumCRC32C: p.ChecksumCRC32C, ChecksumCRC64NVME: p.ChecksumCRC64NVME,
				ChecksumSHA1: p.ChecksumSHA1, ChecksumSHA256: p.ChecksumSHA256,
			})
		}
	}
	_, err = client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: &bucket, Key: &key, UploadId: &uploadID,
		MultipartUpload: &s3t.CompletedMultipartUpload{Parts: parts},
	})
	return err
}
