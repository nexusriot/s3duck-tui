package model

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// ObjectRange is a piece of an object and what the reply said about the whole.
type ObjectRange struct {
	Data []byte
	// ETag names the version it was read from (quotes trimmed).
	ETag string
	// Size is the whole object's, or -1 when the reply did not say.
	Size        int64
	ContentType string
}

// ReadRange reads up to n bytes from off with a ranged GET. ifMatch pins it to
// the version with that ETag — two pages of one object must never come from
// two versions — and "" takes whatever is there now. A range that starts at
// or past the end is empty, not an error.
//
// A backend that ignores the Range header sends the whole body from the
// start. That is recognised by the missing Content-Range, and read past.
func (m *Model) ReadRange(ctx context.Context, bucket *Object, key string, off, n int64, ifMatch string) (ObjectRange, error) {
	if bucket == nil || bucket.Key == nil {
		return ObjectRange{}, fmt.Errorf("bucket is nil")
	}
	if key == "" {
		return ObjectRange{}, fmt.Errorf("key is empty")
	}
	if off < 0 || n <= 0 {
		return ObjectRange{}, fmt.Errorf("bad range: %d bytes at %d", n, off)
	}
	in := &s3.GetObjectInput{
		Bucket: aws.String(*bucket.Key),
		Key:    aws.String(key),
		Range:  aws.String(fmt.Sprintf("bytes=%d-%d", off, off+n-1)),
	}
	if ifMatch != "" {
		in.IfMatch = aws.String(`"` + ifMatch + `"`)
	}
	out, err := m.transfer(ctx, *bucket.Key).GetObject(ctx, in)
	switch {
	case err == nil:
	case isInvalidRange(err):
		// Also how S3 answers any range of a zero-byte object.
		return ObjectRange{Size: -1, ETag: ifMatch}, nil
	case isPreconditionFailed(err):
		return ObjectRange{}, ErrObjectChanged
	default:
		return ObjectRange{}, err
	}
	defer out.Body.Close()
	r := ObjectRange{ETag: trimETag(out.ETag), Size: -1, ContentType: aws.ToString(out.ContentType)}
	if cr := aws.ToString(out.ContentRange); cr != "" {
		if _, total, ok := strings.Cut(cr, "/"); ok {
			if v, err := strconv.ParseInt(total, 10, 64); err == nil {
				r.Size = v
			}
		}
	} else {
		if out.ContentLength != nil {
			r.Size = *out.ContentLength
		}
		if _, err := io.CopyN(io.Discard, out.Body, off); err == io.EOF {
			return r, nil
		} else if err != nil {
			return ObjectRange{}, err
		}
	}
	r.Data, err = io.ReadAll(io.LimitReader(out.Body, n))
	return r, err
}
