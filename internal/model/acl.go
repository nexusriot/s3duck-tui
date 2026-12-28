package model

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// The two groups an ACL can open an object to.
const (
	allUsersURI  = "http://acs.amazonaws.com/groups/global/AllUsers"
	authUsersURI = "http://acs.amazonaws.com/groups/global/AuthenticatedUsers"
)

// ACLGrant is one line of an object's ACL.
type ACLGrant struct {
	Grantee    string
	Permission string
	// Public says the grantee is everyone, or everyone with an AWS account.
	Public bool
}

// ObjectACL is who an object's ACL lets in.
type ObjectACL struct {
	// State is ConfigSet when the ACL was read; the other states say why not.
	State ConfigState
	// Access is the ACL in a few words: "private", "public-read",
	// "custom (3 grants)".
	Access string
	Grants []ACLGrant
	Public bool
	Err    error
}

// Label is the one-line answer, whatever the state.
func (a ObjectACL) Label() string {
	switch a.State {
	case ConfigSet:
		return a.Access
	case ConfigUnsupported:
		return "not supported by this endpoint"
	case ConfigDenied:
		return "unknown (reading the ACL was denied)"
	}
	if a.Err != nil {
		return "unknown (" + ExplainShort(a.Err) + ")"
	}
	return "unknown"
}

// ErrACLsDisabled is what a write to an object's ACL returns when the bucket
// has ACLs turned off.
var ErrACLsDisabled = errors.New("ACLs are disabled on this bucket (bucket owner enforced): the bucket policy alone decides who has access")

// classifyACL reads a list of grants.
func classifyACL(owner *s3t.Owner, grants []s3t.Grant) ObjectACL {
	acl := ObjectACL{State: ConfigSet}
	ownerID := ""
	if owner != nil {
		ownerID = aws.ToString(owner.ID)
	}
	var read, write, auth, other int
	for _, g := range grants {
		line := ACLGrant{Permission: string(g.Permission)}
		if g.Grantee == nil {
			continue
		}
		switch uri := aws.ToString(g.Grantee.URI); uri {
		case allUsersURI:
			line.Grantee, line.Public = "everyone", true
			switch g.Permission {
			case s3t.PermissionRead:
				read++
			case s3t.PermissionWrite:
				write++
			default:
				other++
			}
		case authUsersURI:
			line.Grantee, line.Public = "anyone with an AWS account", true
			if g.Permission == s3t.PermissionRead {
				auth++
			} else {
				other++
			}
		case "":
			line.Grantee = aws.ToString(g.Grantee.DisplayName)
			if line.Grantee == "" {
				line.Grantee = aws.ToString(g.Grantee.ID)
			}
			if line.Grantee == "" {
				line.Grantee = aws.ToString(g.Grantee.EmailAddress)
			}
			// An endpoint without accounts names neither side.
			if aws.ToString(g.Grantee.ID) == ownerID && g.Permission == s3t.PermissionFullControl {
				line.Grantee = strings.TrimSpace("owner " + line.Grantee)
			} else {
				other++
			}
		default:
			line.Grantee = uri[strings.LastIndexByte(uri, '/')+1:]
			other++
		}
		acl.Public = acl.Public || line.Public
		acl.Grants = append(acl.Grants, line)
	}
	switch [4]int{read, write, auth, other} {
	case [4]int{}:
		acl.Access = "private"
	case [4]int{1}:
		acl.Access = "public-read"
	case [4]int{1, 1}:
		acl.Access = "public-read-write"
	case [4]int{0, 0, 1}:
		acl.Access = "authenticated-read"
	default:
		acl.Access = fmt.Sprintf("custom (%d grants)", len(acl.Grants))
	}
	return acl
}

// ObjectACL reads an object's ACL. It never fails: what went wrong is in the
// result, as for a section of BucketConfig.
func (m *Model) ObjectACL(ctx context.Context, bucket *Object, key string) ObjectACL {
	if bucket == nil || bucket.Key == nil {
		return ObjectACL{State: ConfigError, Err: fmt.Errorf("bucket is nil")}
	}
	out, err := m.api(ctx, *bucket.Key).GetObjectAcl(ctx, &s3.GetObjectAclInput{Bucket: bucket.Key, Key: &key})
	if err != nil {
		return ObjectACL{State: classifyConfigErr(err), Err: err}
	}
	return classifyACL(out.Owner, out.Grants)
}

// PutObjectCannedACL makes an object private or readable by everyone. Only the
// canned ACLs are written; they replace whatever grants there were.
func (m *Model) PutObjectCannedACL(ctx context.Context, bucket *Object, key string, public bool) error {
	if bucket == nil || bucket.Key == nil {
		return fmt.Errorf("bucket is nil")
	}
	acl := s3t.ObjectCannedACLPrivate
	if public {
		acl = s3t.ObjectCannedACLPublicRead
	}
	_, err := m.api(ctx, *bucket.Key).PutObjectAcl(ctx, &s3.PutObjectAclInput{Bucket: bucket.Key, Key: &key, ACL: acl})
	var api smithy.APIError
	switch {
	case errors.As(err, &api) && api.ErrorCode() == "AccessControlListNotSupported":
		return ErrACLsDisabled
	case err != nil && classifyConfigErr(err) == ConfigUnsupported:
		return fmt.Errorf("object ACLs are not supported by this endpoint: %w", err)
	}
	return err
}

// BucketExposure is what, other than object ACLs, decides whether a bucket's
// objects are public.
type BucketExposure struct {
	// ACLsDisabled says object ACLs have no effect.
	ACLsDisabled bool
	// Policy is PolicyPublic when the bucket policy lets everyone in, "" when
	// it does not, and otherwise why that is not known.
	Policy string
	// ACLsBlocked and PolicyBlocked say Block Public Access overrides public
	// ACLs and a public policy.
	ACLsBlocked, PolicyBlocked bool
}

// PolicyPublic is BucketExposure.Policy for a policy that lets everyone in.
const PolicyPublic = "public"

// Lines says it in sentences, the one that matters most first.
func (e BucketExposure) Lines() []string {
	var out []string
	switch {
	case e.Policy == PolicyPublic && e.PolicyBlocked:
		out = append(out, "The bucket policy grants access to everyone, but Block Public Access overrides it.")
	case e.Policy == PolicyPublic:
		out = append(out, "THE BUCKET POLICY GRANTS ACCESS TO EVERYONE: objects can be public whatever their ACLs say.")
	case e.Policy != "":
		out = append(out, "Whether the bucket policy makes objects public is not known: "+e.Policy+".")
	default:
		out = append(out, "The bucket policy does not grant access to everyone.")
	}
	switch {
	case e.ACLsDisabled:
		out = append(out, "ACLs are disabled on this bucket (bucket owner enforced), so none of them has any effect.")
	case e.ACLsBlocked:
		out = append(out, "Block Public Access ignores public ACLs on this bucket, so the ones listed have no effect now.")
	}
	return out
}

// BucketExposure reads the bucket's side of the question. A part that cannot
// be read is reported as unknown, never as closed.
func (m *Model) BucketExposure(ctx context.Context, bucket *Object) BucketExposure {
	var e BucketExposure
	if bucket == nil || bucket.Key == nil {
		return e
	}
	api := m.api(ctx, *bucket.Key)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		if out, err := api.GetBucketOwnershipControls(ctx, &s3.GetBucketOwnershipControlsInput{Bucket: bucket.Key}); err == nil && out.OwnershipControls != nil {
			for _, r := range out.OwnershipControls.Rules {
				e.ACLsDisabled = e.ACLsDisabled || r.ObjectOwnership == s3t.ObjectOwnershipBucketOwnerEnforced
			}
		}
	}()
	go func() {
		defer wg.Done()
		if out, err := api.GetPublicAccessBlock(ctx, &s3.GetPublicAccessBlockInput{Bucket: bucket.Key}); err == nil && out.PublicAccessBlockConfiguration != nil {
			c := out.PublicAccessBlockConfiguration
			e.ACLsBlocked, e.PolicyBlocked = aws.ToBool(c.IgnorePublicAcls), aws.ToBool(c.RestrictPublicBuckets)
		}
	}()
	go func() {
		defer wg.Done()
		out, err := api.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: bucket.Key})
		switch {
		case err == nil:
			if policyIsPublic(aws.ToString(out.Policy)) {
				e.Policy = PolicyPublic
			}
		case classifyConfigErr(err, "NoSuchBucketPolicy") == ConfigUnset:
		case classifyConfigErr(err) == ConfigUnsupported:
			e.Policy = "this endpoint does not support bucket policies"
		default:
			e.Policy = ExplainShort(err)
		}
	}()
	wg.Wait()
	return e
}

// policyIsPublic reports a policy that allows something to every principal. A
// condition may narrow it — to an address range, say — but reading conditions
// is a policy evaluator's work, so it still counts.
func policyIsPublic(doc string) bool {
	type statement struct {
		Effect    string
		Principal json.RawMessage
	}
	var p struct{ Statement json.RawMessage }
	if json.Unmarshal([]byte(doc), &p) != nil {
		return false
	}
	var list []statement
	if json.Unmarshal(p.Statement, &list) != nil {
		var one statement
		if json.Unmarshal(p.Statement, &one) != nil {
			return false
		}
		list = []statement{one}
	}
	everyone := func(raw json.RawMessage) bool {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s == "*"
		}
		var many []string
		if json.Unmarshal(raw, &many) == nil {
			return containsString(many, "*")
		}
		return false
	}
	for _, s := range list {
		if s.Effect != "Allow" {
			continue
		}
		var by map[string]json.RawMessage
		if everyone(s.Principal) || json.Unmarshal(s.Principal, &by) == nil && everyone(by["AWS"]) {
			return true
		}
	}
	return false
}

// PublicObject is an object whose ACL lets everyone in.
type PublicObject struct {
	Key string
	ACL ObjectACL
}

// aclScanWorkers bounds PublicObjects' concurrent requests: there is no call
// that reads more than one ACL.
const aclScanWorkers = 16

// PublicObjects reads the ACL of each key and returns the public ones, in the
// order given, with how many could not be read and the first reason. progress
// is called, one call at a time, with how many are done. An endpoint without
// ACLs ends the scan with an error.
func (m *Model) PublicObjects(ctx context.Context, bucket *Object, keys []string, progress func(done, public int)) (found []PublicObject, unread int, firstErr, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	results := make([]*ObjectACL, len(keys))
	var (
		mu           sync.Mutex
		done, public int
		wg           sync.WaitGroup
	)
	sem := make(chan struct{}, aclScanWorkers)
	for i, key := range keys {
		sem <- struct{}{}
		if ctx.Err() != nil {
			<-sem
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			acl := m.ObjectACL(ctx, bucket, key)
			if ctx.Err() != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			done++
			switch {
			case acl.State == ConfigUnsupported:
				cancel(fmt.Errorf("object ACLs are not supported by this endpoint"))
			case acl.State != ConfigSet && !IsNotFound(acl.Err):
				unread++
				if firstErr == nil {
					firstErr = acl.Err
				}
			case acl.Public:
				public++
				results[i] = &acl
			}
			if progress != nil {
				progress(done, public)
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, 0, nil, context.Cause(ctx)
	}
	for i, r := range results {
		if r != nil {
			found = append(found, PublicObject{keys[i], *r})
		}
	}
	return found, unread, firstErr, nil
}
