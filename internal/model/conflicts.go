package model

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

const (
	// conflictHeadLimit is how many candidates are probed individually with
	// HeadObject before a listing is tried instead. On AWS a LIST is billed
	// like about twelve HEADs, so from twelve keys one listing page is the
	// cheaper answer as well as the single round trip; below that the HEADs
	// (concurrent, so a round trip or two) win. A rename checks one key and
	// must not pay for a listing of the whole folder.
	conflictHeadLimit = 12
	// conflictHeadWorkers bounds those concurrent probes.
	conflictHeadWorkers = 8
)

// CommonPrefix is the longest S3 prefix shared by every key, cut at a "/" so
// it is a real prefix and not half a name. Listing it is what lets one request
// answer "which of these keys exist" for a whole batch.
func CommonPrefix(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	prefix := keys[0]
	for _, k := range keys[1:] {
		for !strings.HasPrefix(k, prefix) {
			cut := strings.LastIndex(strings.TrimSuffix(prefix, "/"), "/")
			if cut < 0 {
				return ""
			}
			prefix = prefix[:cut+1]
		}
	}
	// Trim a partial final segment: "a/b.txt" as the only key would otherwise
	// be its own prefix, which is fine for listing, but "a/report" shared by
	// "a/report1" and "a/report2" is not a prefix boundary.
	if i := strings.LastIndex(prefix, "/"); i >= 0 {
		return prefix[:i+1]
	}
	return ""
}

// PlannedCopyKeys returns the destination keys a copy or move would write,
// expanding a folder into the concrete objects underneath it. It runs the
// same planFolderCopy/remapKey mapping CopyKeys does, so what the overwrite
// confirmation lists is exactly what the transfer would write.
func (m *Model) PlannedCopyKeys(ctx context.Context, srcBucket, dstBucket *Object, srcKey, dstKey string, isFolder bool) ([]string, error) {
	if srcBucket == nil || srcBucket.Key == nil || dstBucket == nil || dstBucket.Key == nil {
		return nil, errors.New("bucket is nil")
	}
	if !isFolder {
		return []string{dstKey}, nil
	}

	sameBucket := *srcBucket.Key == *dstBucket.Key
	src, dst, err := planFolderCopy(sameBucket, srcKey, dstKey)
	if err != nil {
		return nil, err
	}
	objs, err := m.ListObjects(ctx, src, srcBucket)
	if err != nil {
		return nil, err
	}
	// Refused here too, so the user hears it before the overwrite prompt
	// rather than after confirming it.
	if err := checkSelfOverlap(sameBucket, src, dst, objs); err != nil {
		return nil, err
	}

	keys := make([]string, 0, len(objs))
	for _, o := range objs {
		if o.Key == nil {
			continue
		}
		keys = append(keys, remapKey(src, dst, *o.Key))
	}
	return keys, nil
}

// Conflicts reports which of the candidate destination keys already hold
// objects, so a write can say what it is about to overwrite instead of doing
// it silently. A candidate ending in "/" is a folder: it conflicts when
// anything at all exists beneath it.
//
// The result is sorted, so the confirmation dialog reads the same way twice.
func (m *Model) Conflicts(ctx context.Context, bucket *Object, keys []string) ([]string, error) {
	if bucket == nil || bucket.Key == nil {
		return nil, errors.New("bucket is nil")
	}
	if len(keys) == 0 {
		return nil, nil
	}

	var files, folders []string
	for _, k := range keys {
		switch {
		case k == "":
		case strings.HasSuffix(k, "/"):
			folders = append(folders, k)
		default:
			files = append(files, k)
		}
	}

	found, err := m.conflictingFolders(ctx, bucket, folders)
	if err != nil {
		return nil, err
	}

	fileHits, err := m.conflictingFiles(ctx, bucket, files)
	if err != nil {
		return nil, err
	}

	found = append(found, fileHits...)
	sort.Strings(found)
	return found, nil
}

// conflictingFolders reports which destination prefixes already hold anything.
// One MaxKeys=1 listing answers that per folder — enumerating the prefix in
// full would be the same answer at arbitrary cost.
func (m *Model) conflictingFolders(ctx context.Context, bucket *Object, folders []string) ([]string, error) {
	return probeKeys(ctx, folders, func(ctx context.Context, prefix string) (bool, error) {
		return m.HasPrefix(ctx, bucket, prefix)
	})
}

// conflictsByHead probes each key directly. Cheap and exact for a handful of
// keys, and it never lists a prefix that could hold a million objects. The
// probes run concurrently because they are pure latency: the user is waiting
// behind a modal for the answer.
func (m *Model) conflictsByHead(ctx context.Context, bucket *Object, keys []string) ([]string, error) {
	return probeKeys(ctx, keys, func(ctx context.Context, k string) (bool, error) {
		_, err := m.api(ctx, *bucket.Key).HeadObject(ctx, &s3.HeadObjectInput{
			Bucket: aws.String(*bucket.Key),
			Key:    aws.String(k),
		})
		if isNotFound(err) {
			return false, nil
		}
		return err == nil, err
	})
}

// probeKeys asks probe about every key, conflictHeadWorkers at a time, and
// returns the ones it is true for, sorted. The first error ends it.
func probeKeys(ctx context.Context, keys []string, probe func(ctx context.Context, key string) (bool, error)) ([]string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	exists := make([]bool, len(keys))
	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)
	sem := make(chan struct{}, conflictHeadWorkers)

	for i, k := range keys {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, k string) {
			defer wg.Done()
			defer func() { <-sem }()

			ok, err := probe(ctx, k)
			exists[i] = ok
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				mu.Unlock()
			}
		}(i, k)
	}
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	var found []string
	for i, ok := range exists {
		if ok {
			found = append(found, keys[i])
		}
	}
	sort.Strings(found)
	return found, nil
}

// conflictingFiles reports which of the plain object keys exist, choosing
// the cheapest answer that stays bounded however big the destination is:
//
//   - a handful of keys: HEAD each (conflictsByHead);
//   - otherwise one recursive listing of the keys' longest common prefix — a
//     copied folder's destination subtree, a batch of names sharing a stem —
//     abandoned once it runs past a few pages more than the keys could fill,
//     because then the prefix holds far more than the keys (the bucket root,
//     a parent full of other folders). It used to list that prefix in full:
//     renaming a few dozen files at the root of a large bucket listed the
//     whole bucket before asking anything;
//   - then one delimited listing per parent folder, of just the names'
//     common stem, capped the same way;
//   - and HEADs for whatever a capped listing could not answer.
func (m *Model) conflictingFiles(ctx context.Context, bucket *Object, files []string) ([]string, error) {
	if len(files) == 0 {
		return nil, nil
	}
	if len(files) < conflictHeadLimit {
		return m.conflictsByHead(ctx, bucket, files)
	}
	if found, ok, err := m.conflictsByListing(ctx, bucket, longestCommonPrefix(files), "", files); err != nil || ok {
		return found, err
	}

	groups := map[string][]string{}
	var dirs []string
	for _, k := range files {
		d := k[:strings.LastIndex(k, "/")+1]
		if groups[d] == nil {
			dirs = append(dirs, d)
		}
		groups[d] = append(groups[d], k)
	}
	var found, probe []string
	for _, d := range dirs {
		keys := groups[d]
		if len(keys) < conflictHeadLimit {
			probe = append(probe, keys...)
			continue
		}
		hits, ok, err := m.conflictsByListing(ctx, bucket, longestCommonPrefix(keys), "/", keys)
		if err != nil {
			return nil, err
		}
		if !ok {
			probe = append(probe, keys...)
			continue
		}
		found = append(found, hits...)
	}
	if len(probe) > 0 {
		hits, err := m.conflictsByHead(ctx, bucket, probe)
		if err != nil {
			return nil, err
		}
		found = append(found, hits...)
	}
	sort.Strings(found)
	return found, nil
}

// conflictListPages is how many listing pages conflictsByListing reads for n
// keys before it concludes the prefix holds too much else to be worth
// reading: the pages the keys themselves could fill, plus two.
func conflictListPages(n int) int { return (n+999)/1000 + 2 }

// conflictsByListing lists prefix (with delimiter, if set) and intersects it
// with keys. ok is false when it stopped at conflictListPages without reaching
// the end — the caller then asks another way, having spent at most that many
// requests. Plain object keys only; folders are conflictingFolders'.
func (m *Model) conflictsByListing(ctx context.Context, bucket *Object, prefix, delimiter string, keys []string) (found []string, ok bool, err error) {
	want := make(map[string]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	in := &s3.ListObjectsV2Input{
		Bucket:       aws.String(*bucket.Key),
		Prefix:       aws.String(prefix),
		EncodingType: s3t.EncodingTypeUrl,
	}
	if delimiter != "" {
		in.Delimiter = aws.String(delimiter)
	}
	for page := 0; ; page++ {
		if page == conflictListPages(len(keys)) {
			return nil, false, nil
		}
		out, err := m.api(ctx, *bucket.Key).ListObjectsV2(ctx, in)
		if err != nil {
			return nil, false, err
		}
		decodeListV2(out)
		for _, o := range out.Contents {
			if k := aws.ToString(o.Key); want[k] {
				found = append(found, k)
			}
		}
		if !aws.ToBool(out.IsTruncated) || out.NextContinuationToken == nil {
			break
		}
		in.ContinuationToken = out.NextContinuationToken
	}
	sort.Strings(found)
	return found, true, nil
}

// longestCommonPrefix is the longest string every key starts with — not cut
// at a "/" like CommonPrefix, because a listing's prefix need not end at one,
// and the narrower it is the less there is to read.
func longestCommonPrefix(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	p := keys[0]
	for _, k := range keys[1:] {
		for !strings.HasPrefix(k, p) {
			p = p[:len(p)-1]
		}
	}
	// Never end inside a multi-byte character: the prefix travels as text.
	for len(p) > 0 && !utf8.ValidString(p) {
		p = p[:len(p)-1]
	}
	return p
}

// IsNotFound is isNotFound for callers outside the package: the restore
// tracker tells "the object is gone" from "the check failed" with it.
func IsNotFound(err error) bool { return isNotFound(err) }

// isNotFound reports whether an error is S3's "this key does not exist".
//
// It has to be generous. A HEAD response carries no body, so there is nothing
// for the SDK to parse an error shape out of: against MinIO a missing key
// arrives as an untyped API error with code "NotFound", not as *s3t.NotFound.
// Since a failed conflict scan deliberately blocks the write, missing one of
// these spellings would turn "the destination is free" into "the operation
// cannot proceed" for every rename and copy on that backend.
func isNotFound(err error) bool {
	var nf *s3t.NotFound
	if errors.As(err, &nf) {
		return true
	}
	var nsk *s3t.NoSuchKey
	if errors.As(err, &nsk) {
		return true
	}
	var re *awshttp.ResponseError
	if errors.As(err, &re) && re.HTTPStatusCode() == http.StatusNotFound {
		return true
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NotFound", "NoSuchKey", "404":
			return true
		}
	}
	return false
}
