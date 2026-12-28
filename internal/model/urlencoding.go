package model

import (
	"context"
	"net/url"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Listings are asked for with encoding-type=url, the way the AWS CLI asks.
// A listing is XML, and XML 1.0 cannot carry most control characters: a key
// holding one (an ESC from a careless script, say) comes back mangled —
// MinIO substitutes U+FFFD — so the key the browser shows, and every GET,
// copy or delete made with it, names an object that does not exist. URL
// encoding carries any byte. Decoding happens only when the response says it
// was encoded: a backend that ignores the parameter returns raw keys, and
// unescaping those would corrupt any key with a '%' or '+' in it.

// unescape decodes one URL-encoded field in place. S3 encodes a space as '+'
// (and a literal '+' as %2B), which is query unescaping, not path unescaping.
func unescape(p *string) {
	if p == nil {
		return
	}
	if v, err := url.QueryUnescape(*p); err == nil {
		*p = v
	}
}

func decodeListV2(out *s3.ListObjectsV2Output) {
	if out == nil || out.EncodingType != s3t.EncodingTypeUrl {
		return
	}
	for i := range out.Contents {
		unescape(out.Contents[i].Key)
	}
	for i := range out.CommonPrefixes {
		unescape(out.CommonPrefixes[i].Prefix)
	}
	unescape(out.Prefix)
	unescape(out.Delimiter)
	unescape(out.StartAfter)
}

func decodeVersions(out *s3.ListObjectVersionsOutput) {
	if out == nil || out.EncodingType != s3t.EncodingTypeUrl {
		return
	}
	for i := range out.Versions {
		unescape(out.Versions[i].Key)
	}
	for i := range out.DeleteMarkers {
		unescape(out.DeleteMarkers[i].Key)
	}
	for i := range out.CommonPrefixes {
		unescape(out.CommonPrefixes[i].Prefix)
	}
	unescape(out.Prefix)
	unescape(out.Delimiter)
	unescape(out.KeyMarker)
	unescape(out.NextKeyMarker)
}

func decodeUploads(out *s3.ListMultipartUploadsOutput) {
	if out == nil || out.EncodingType != s3t.EncodingTypeUrl {
		return
	}
	for i := range out.Uploads {
		unescape(out.Uploads[i].Key)
	}
	for i := range out.CommonPrefixes {
		unescape(out.CommonPrefixes[i].Prefix)
	}
	unescape(out.Prefix)
	unescape(out.Delimiter)
	unescape(out.KeyMarker)
	unescape(out.NextKeyMarker)
}

// xmlUnsafe reports a key a DeleteObjects request cannot name. Its body is
// XML, and XML 1.0 has no way to write most control characters — not even as
// a character reference — so a server either rejects the request or, as
// MinIO does, reads a different key, deletes nothing (deleting a missing key
// is success) and reports success. AWS documents the same limit and points
// at DeleteObject, whose key travels in the URL. Such keys are rare, so the
// batch callers send them one at a time and everything else in bulk.
func xmlUnsafe(key string) bool {
	for _, r := range key {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
		case r < 0x20, r == utf8.RuneError, r == 0xFFFE, r == 0xFFFF:
			return true
		}
	}
	return false
}

// splitXMLUnsafe moves the ids a DeleteObjects body cannot carry out of ids.
func splitXMLUnsafe(ids []s3t.ObjectIdentifier) (bulk, single []s3t.ObjectIdentifier) {
	bulk = ids[:0:0]
	for _, id := range ids {
		if xmlUnsafe(aws.ToString(id.Key)) {
			single = append(single, id)
		} else {
			bulk = append(bulk, id)
		}
	}
	return bulk, single
}

// deleteOne removes one key (and version, when the id names one) with
// DeleteObject, for the keys splitXMLUnsafe set aside.
func (m *Model) deleteOne(ctx context.Context, bucket string, id s3t.ObjectIdentifier) error {
	_, err := m.api(ctx, bucket).DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket:    aws.String(bucket),
		Key:       id.Key,
		VersionId: id.VersionId,
	})
	return err
}
