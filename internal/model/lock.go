package model

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// Retention modes, as S3 spells them.
const (
	LockGovernance = string(s3t.ObjectLockRetentionModeGovernance)
	LockCompliance = string(s3t.ObjectLockRetentionModeCompliance)
)

// ObjectLock is what protects one version from being deleted.
type ObjectLock struct {
	// Mode is LockGovernance, LockCompliance or "" for no retention.
	Mode string
	// Until is when the retention ends.
	Until     time.Time
	LegalHold bool
}

// Retained reports a retention that is still in force at now.
func (l ObjectLock) Retained(now time.Time) bool { return l.Mode != "" && l.Until.After(now) }

// Protected reports a version that cannot be deleted at now.
func (l ObjectLock) Protected(now time.Time) bool { return l.LegalHold || l.Retained(now) }

// Label says it in a few words, "" when nothing protects the version.
func (l ObjectLock) Label(now time.Time) string {
	var parts []string
	if l.Retained(now) {
		parts = append(parts, fmt.Sprintf("locked until %s (%s)", l.Until.UTC().Format(time.DateOnly), l.Mode))
	}
	if l.LegalHold {
		parts = append(parts, "legal hold")
	}
	return strings.Join(parts, ", ")
}

// CheckRetention reports why a retention may not be changed from l to mode and
// until, in terms of the rules S3 would refuse it by. bypass is the caller's
// explicit wish to override governance mode.
func (l ObjectLock) CheckRetention(mode string, until time.Time, bypass bool, now time.Time) error {
	if mode != "" && !until.After(now) {
		return fmt.Errorf("the date must be in the future")
	}
	if !l.Retained(now) {
		return nil
	}
	weaker := mode != l.Mode || until.Before(l.Until)
	was := l.Until.UTC().Format(time.DateOnly)
	switch {
	case !weaker:
		return nil
	case l.Mode == LockCompliance:
		return fmt.Errorf("it is under COMPLIANCE retention until %s, which can only be extended — by nobody, the root account included, can it be shortened or removed", was)
	case !bypass:
		return fmt.Errorf("it is under GOVERNANCE retention until %s: anything but a later date needs the bypass", was)
	}
	return nil
}

// noLockCodes are the answers for a version without retention or hold, and for
// a bucket without Object Lock at all.
var noLockCodes = map[string]bool{
	"NoSuchObjectLockConfiguration": true, "ObjectLockConfigurationNotFoundError": true, "InvalidRequest": true,
}

func noLock(err error) bool {
	var api smithy.APIError
	return errors.As(err, &api) && (noLockCodes[api.ErrorCode()] || notImplementedCodes[api.ErrorCode()])
}

// ErrNoObjectLock is a lock change on a bucket without Object Lock.
var ErrNoObjectLock = errors.New("Object Lock is not enabled on this bucket")

// BucketLockEnabled reports whether versions in the bucket can be locked at
// all. An endpoint without the feature answers false.
func (m *Model) BucketLockEnabled(ctx context.Context, bucket *Object) (bool, error) {
	if bucket == nil || bucket.Key == nil {
		return false, fmt.Errorf("bucket is nil")
	}
	out, err := m.api(ctx, *bucket.Key).GetObjectLockConfiguration(ctx, &s3.GetObjectLockConfigurationInput{Bucket: bucket.Key})
	if err != nil {
		switch classifyConfigErr(err, "ObjectLockConfigurationNotFoundError") {
		case ConfigUnset, ConfigUnsupported:
			return false, nil
		}
		return false, err
	}
	return out.ObjectLockConfiguration != nil && out.ObjectLockConfiguration.ObjectLockEnabled == s3t.ObjectLockEnabledEnabled, nil
}

// ObjectLock reads a version's retention and legal hold. versionID "" is the
// current version.
func (m *Model) ObjectLock(ctx context.Context, bucket *Object, key, versionID string) (ObjectLock, error) {
	if bucket == nil || bucket.Key == nil {
		return ObjectLock{}, fmt.Errorf("bucket is nil")
	}
	api := m.api(ctx, *bucket.Key)
	var (
		l          ObjectLock
		rerr, herr error
		wg         sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		var out *s3.GetObjectRetentionOutput
		if out, rerr = api.GetObjectRetention(ctx, &s3.GetObjectRetentionInput{Bucket: bucket.Key, Key: &key, VersionId: optional(versionID)}); rerr == nil && out.Retention != nil {
			l.Mode, l.Until = string(out.Retention.Mode), aws.ToTime(out.Retention.RetainUntilDate)
		}
	}()
	out, herr := api.GetObjectLegalHold(ctx, &s3.GetObjectLegalHoldInput{Bucket: bucket.Key, Key: &key, VersionId: optional(versionID)})
	wg.Wait()
	if herr == nil && out.LegalHold != nil {
		l.LegalHold = out.LegalHold.Status == s3t.ObjectLockLegalHoldStatusOn
	}
	for _, err := range []error{rerr, herr} {
		if err != nil && !noLock(err) {
			return ObjectLock{}, err
		}
	}
	return l, nil
}

// optional is s as an SDK parameter: absent when empty.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ObjectLocks reads the locks of many versions at once. A version whose lock
// cannot be read is left out, and the first reason returned.
func (m *Model) ObjectLocks(ctx context.Context, bucket *Object, refs []VersionRef) (map[VersionRef]ObjectLock, error) {
	out := make(map[VersionRef]ObjectLock, len(refs))
	var (
		mu    sync.Mutex
		first error
		wg    sync.WaitGroup
	)
	sem := make(chan struct{}, remoteChecksumWorkers)
	for _, r := range refs {
		if r.IsDeleteMark {
			continue
		}
		sem <- struct{}{}
		if ctx.Err() != nil {
			<-sem
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			l, err := m.ObjectLock(ctx, bucket, r.Key, r.VersionID)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if first == nil {
					first = err
				}
				return
			}
			out[r] = l
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, first
}

// PutObjectRetention sets a version's retention, or with mode "" removes it.
// bypass overrides governance mode, for a caller allowed to. The rules are
// CheckRetention's; the server has the last word on them.
func (m *Model) PutObjectRetention(ctx context.Context, bucket *Object, key, versionID, mode string, until time.Time, bypass bool) error {
	if bucket == nil || bucket.Key == nil {
		return fmt.Errorf("bucket is nil")
	}
	in := &s3.PutObjectRetentionInput{
		Bucket: bucket.Key, Key: &key, VersionId: optional(versionID),
		Retention: &s3t.ObjectLockRetention{},
	}
	if mode != "" {
		in.Retention.Mode = s3t.ObjectLockRetentionMode(mode)
		in.Retention.RetainUntilDate = aws.Time(until.UTC())
	}
	if bypass {
		in.BypassGovernanceRetention = aws.Bool(true)
	}
	_, err := m.api(ctx, *bucket.Key).PutObjectRetention(ctx, in)
	return lockWriteErr(err)
}

// PutObjectLegalHold puts a version under legal hold or releases it.
func (m *Model) PutObjectLegalHold(ctx context.Context, bucket *Object, key, versionID string, on bool) error {
	if bucket == nil || bucket.Key == nil {
		return fmt.Errorf("bucket is nil")
	}
	status := s3t.ObjectLockLegalHoldStatusOff
	if on {
		status = s3t.ObjectLockLegalHoldStatusOn
	}
	_, err := m.api(ctx, *bucket.Key).PutObjectLegalHold(ctx, &s3.PutObjectLegalHoldInput{
		Bucket: bucket.Key, Key: &key, VersionId: optional(versionID),
		LegalHold: &s3t.ObjectLockLegalHold{Status: status},
	})
	return lockWriteErr(err)
}

// lockWriteErr names a bucket without Object Lock, which S3 reports as an
// invalid request.
func lockWriteErr(err error) error {
	var api smithy.APIError
	if !errors.As(err, &api) {
		return err
	}
	if notImplementedCodes[api.ErrorCode()] {
		return fmt.Errorf("Object Lock is not supported by this endpoint: %w", err)
	}
	if noLockCodes[api.ErrorCode()] && strings.Contains(strings.ToLower(strings.ReplaceAll(api.ErrorMessage(), " ", "")), "missingobjectlock") {
		return ErrNoObjectLock
	}
	return err
}
