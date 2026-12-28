package model

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

// An AccessDenied from S3 says only "Access Denied", and the SDK wraps it in a
// request-ID line. What a person needs is the action that was refused, who was
// refused, and the handful of places a refusal can come from. AuthProblem is
// that answer, derived from the error alone (plus, where the caller fetched
// it, the identity the request was signed as).

// AuthProblem explains a refused or unauthenticated request.
type AuthProblem struct {
	// Code is the S3 error code (AccessDenied, ExpiredToken, …), or "SSO" for
	// an SSO session the SDK could not refresh.
	Code string
	// Operation is the SDK operation that failed (GetObject), when known.
	Operation string
	// Actions are the IAM actions that operation needs.
	Actions []string
	// Principal and Resource are what AWS's own message names, when it does
	// ("User: arn:… is not authorized to perform: s3:GetObject on resource: …").
	Principal string
	Resource  string
	// Cause is the reason AWS gave ("because no identity-based policy allows
	// the s3:GetObject action"), when it gave one.
	Cause string
	// Hints are what to check, most likely first.
	Hints []string
}

// operationActions maps the S3 operations this app calls onto the IAM
// actions they are authorised by. Several operations share one action
// (HeadObject is s3:GetObject, a multipart upload is s3:PutObject); a few need
// more than one.
var operationActions = map[string][]string{
	"ListBuckets":                        {"s3:ListAllMyBuckets"},
	"ListObjectsV2":                      {"s3:ListBucket"},
	"ListObjects":                        {"s3:ListBucket"},
	"HeadBucket":                         {"s3:ListBucket"},
	"ListObjectVersions":                 {"s3:ListBucketVersions"},
	"ListMultipartUploads":               {"s3:ListBucketMultipartUploads"},
	"GetBucketLocation":                  {"s3:GetBucketLocation"},
	"GetObject":                          {"s3:GetObject"},
	"HeadObject":                         {"s3:GetObject"},
	"GetObjectAttributes":                {"s3:GetObject", "s3:GetObjectAttributes"},
	"GetObjectTagging":                   {"s3:GetObjectTagging"},
	"PutObjectTagging":                   {"s3:PutObjectTagging"},
	"PutObject":                          {"s3:PutObject"},
	"CreateMultipartUpload":              {"s3:PutObject"},
	"UploadPart":                         {"s3:PutObject"},
	"CompleteMultipartUpload":            {"s3:PutObject"},
	"AbortMultipartUpload":               {"s3:AbortMultipartUpload"},
	"UploadPartCopy":                     {"s3:GetObject (source)", "s3:PutObject (destination)"},
	"CopyObject":                         {"s3:GetObject (source)", "s3:PutObject (destination)"},
	"DeleteObject":                       {"s3:DeleteObject"},
	"DeleteObjects":                      {"s3:DeleteObject"},
	"RestoreObject":                      {"s3:RestoreObject"},
	"CreateBucket":                       {"s3:CreateBucket"},
	"DeleteBucket":                       {"s3:DeleteBucket"},
	"GetBucketVersioning":                {"s3:GetBucketVersioning"},
	"PutBucketVersioning":                {"s3:PutBucketVersioning"},
	"GetBucketTagging":                   {"s3:GetBucketTagging"},
	"PutBucketTagging":                   {"s3:PutBucketTagging"},
	"GetBucketPolicy":                    {"s3:GetBucketPolicy"},
	"PutBucketPolicy":                    {"s3:PutBucketPolicy"},
	"GetBucketEncryption":                {"s3:GetEncryptionConfiguration"},
	"GetBucketLifecycleConfiguration":    {"s3:GetLifecycleConfiguration"},
	"GetBucketCors":                      {"s3:GetBucketCORS"},
	"GetBucketWebsite":                   {"s3:GetBucketWebsite"},
	"GetBucketReplication":               {"s3:GetReplicationConfiguration"},
	"GetBucketLogging":                   {"s3:GetBucketLogging"},
	"GetPublicAccessBlock":               {"s3:GetBucketPublicAccessBlock"},
	"GetObjectLockConfiguration":         {"s3:GetBucketObjectLockConfiguration"},
	"GetBucketNotificationConfiguration": {"s3:GetBucketNotification"},
	"GetBucketPolicyStatus":              {"s3:GetBucketPolicyStatus"},
	"GetBucketOwnershipControls":         {"s3:GetBucketOwnershipControls"},
	"GetObjectAcl":                       {"s3:GetObjectAcl"},
	"PutObjectAcl":                       {"s3:PutObjectAcl"},
	"GetObjectRetention":                 {"s3:GetObjectRetention"},
	"PutObjectRetention":                 {"s3:PutObjectRetention"},
	"GetObjectLegalHold":                 {"s3:GetObjectLegalHold"},
	"PutObjectLegalHold":                 {"s3:PutObjectLegalHold"},
	"PutBucketLifecycleConfiguration":    {"s3:PutLifecycleConfiguration"},
	"DeleteBucketLifecycle":              {"s3:PutLifecycleConfiguration"},
	"PutBucketCors":                      {"s3:PutBucketCORS"},
	"DeleteBucketCors":                   {"s3:PutBucketCORS"},
	"ListParts":                          {"s3:ListMultipartUploadParts"},
}

// authCodes are the error codes this explains.
var authCodes = map[string]bool{
	"AccessDenied": true, "Forbidden": true, "AllAccessDisabled": true,
	"InvalidAccessKeyId": true, "SignatureDoesNotMatch": true,
	"ExpiredToken": true, "TokenRefreshRequired": true, "InvalidToken": true,
	"RequestTimeTooSkewed": true, "AccountProblem": true, "KMS.AccessDeniedException": true,
}

// deniedMsgRe reads the wording AWS uses when it says more than "Access
// Denied": who, what, on what, and — since late 2023 for same-account
// requests — why.
var deniedMsgRe = regexp.MustCompile(`(?:User|Principal): (\S+) is not authorized to perform: (\S+)(?: on resource: "?([^"\s]+)"?)?(?: (because .+?))?\.?$`)

// ExplainAuth returns the explanation for err, or nil when err is not an
// authorisation or authentication failure.
func ExplainAuth(err error) *AuthProblem {
	if err == nil {
		return nil
	}
	p := &AuthProblem{}
	var op *smithy.OperationError
	if errors.As(err, &op) {
		p.Operation = op.Operation()
	}
	var api smithy.APIError
	msg := ""
	if errors.As(err, &api) {
		p.Code, msg = api.ErrorCode(), api.ErrorMessage()
	}
	text := err.Error()
	switch {
	case isLockDenial(p.Code, msg):
		p.Code = "ObjectLocked"
		p.Cause = "the version is protected by Object Lock"
		p.Hints = p.hints(msg)
		return p
	case authCodes[p.Code]:
	case p.Code == "" && isForbidden(err):
		// A HEAD carries no body, so its 403 arrives without a code.
		p.Code = "Forbidden"
	case p.Code == "" && strings.Contains(text, "SSO") &&
		(strings.Contains(strings.ToLower(text), "expired") || strings.Contains(text, "refresh")):
		p.Code = "SSO"
	default:
		return nil
	}
	p.Actions = operationActions[p.Operation]

	if m := deniedMsgRe.FindStringSubmatch(strings.TrimSpace(msg)); m != nil {
		p.Principal, p.Resource, p.Cause = m[1], m[3], strings.TrimSuffix(m[4], ".")
		if !containsString(p.Actions, m[2]) {
			p.Actions = append([]string{m[2]}, p.Actions...)
		}
	}
	p.Hints = p.hints(msg)
	return p
}

// isLockDenial reports a refusal that comes from Object Lock: AWS answers
// AccessDenied "… because object protected by object lock", MinIO an
// InvalidRequest about WORM protection. Neither is about permissions.
func isLockDenial(code, msg string) bool {
	msg = strings.ToLower(msg)
	switch code {
	case "AccessDenied", "InvalidRequest", "ObjectLocked":
		return strings.Contains(msg, "protected by object lock") || strings.Contains(msg, "worm protected")
	}
	return false
}

func isForbidden(err error) bool {
	var re *awshttp.ResponseError
	return errors.As(err, &re) && re.HTTPStatusCode() == 403
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// hints lists what to check, the most specific first.
func (p *AuthProblem) hints(msg string) []string {
	lower := strings.ToLower(p.Cause + " " + msg)
	var h []string
	add := func(s string) { h = append(h, s) }

	switch p.Code {
	case "ObjectLocked":
		return []string{
			"the version's retention date and legal hold (the version history shows them, and l there changes them)",
			"COMPLIANCE retention cannot be lifted by anyone before its date; GOVERNANCE can, by a caller with s3:BypassGovernanceRetention",
		}
	case "InvalidAccessKeyId":
		return []string{
			"the access key does not exist on this endpoint: deleted, mistyped, or issued for another endpoint or partition",
		}
	case "SignatureDoesNotMatch":
		return []string{
			"the secret key does not belong to the access key (check for a stray space or a rotated secret)",
			"a proxy that rewrites the request, or a wrong endpoint URL, also breaks the signature",
		}
	case "ExpiredToken", "TokenRefreshRequired", "InvalidToken":
		return []string{
			"the session token has expired; a stored token is never refreshed",
			"set the profile's AWS profile (aws_profile) instead, so the SDK re-resolves credentials when they expire",
		}
	case "SSO":
		return []string{"the SSO session has expired: run `aws sso login` for the profile's AWS profile, then retry"}
	case "RequestTimeTooSkewed":
		return []string{"this machine's clock is more than 15 minutes off; sync it (NTP) and retry"}
	case "AllAccessDisabled":
		return []string{"AWS has disabled all access to this bucket; only the account owner (via AWS support) can change that"}
	case "AccountProblem":
		return []string{"the account has a problem (billing or suspension); see the AWS console"}
	}

	switch {
	case strings.Contains(lower, "explicit deny in a service control policy"):
		add("an organization service control policy (SCP) denies it; only the organization's admins can change that")
	case strings.Contains(lower, "explicit deny in a resource-based policy"):
		add("the bucket policy has a Deny that matches: look for conditions such as aws:SecureTransport, aws:SourceIp, aws:SourceVpce or s3:x-amz-server-side-encryption")
	case strings.Contains(lower, "explicit deny in an identity-based policy"):
		add("a policy attached to your user or role explicitly denies it")
	case strings.Contains(lower, "permissions boundary"):
		add("your permissions boundary does not allow it")
	case strings.Contains(lower, "session policy"):
		add("the session policy passed when the role was assumed does not allow it")
	case strings.Contains(lower, "vpc endpoint policy"):
		add("the VPC endpoint's policy does not allow it")
	case strings.Contains(lower, "no identity-based policy allows"):
		add("grant the action to your user or role in IAM")
	case strings.Contains(lower, "no resource-based policy allows"):
		add("cross-account access needs the bucket policy to allow you as well as your own IAM policy")
	case strings.Contains(lower, "kms:") || p.Code == "KMS.AccessDeniedException":
		add("the object is encrypted with a KMS key you may not use: the key policy or your IAM policy must allow kms:Decrypt (reads) or kms:GenerateDataKey (writes)")
	default:
		add("your IAM policy may not allow the action on this bucket or key")
		add("the bucket policy may deny it (or, for another account's bucket, not allow it)")
		if p.Operation == "GetObject" || p.Operation == "HeadObject" || p.Operation == "CopyObject" || p.Operation == "UploadPartCopy" {
			add("SSE-KMS objects also need kms:Decrypt on their key")
		}
		if p.Operation == "PutObject" || p.Operation == "CreateMultipartUpload" {
			add("a bucket default of SSE-KMS also needs kms:GenerateDataKey on its key")
		}
	}
	if p.Operation == "HeadObject" || p.Operation == "GetObject" {
		add("without s3:ListBucket, S3 answers 403 rather than 404 for a key that does not exist")
	}
	return h
}

// Text renders the explanation as the lines an error dialog appends. caller
// is the identity the request was signed as ("" when unknown); anonymous
// says the profile sends unsigned requests.
func (p *AuthProblem) Text(caller string, anonymous bool) string {
	var b strings.Builder
	if len(p.Actions) > 0 {
		fmt.Fprintf(&b, "Needs: %s\n", strings.Join(p.Actions, ", "))
	}
	switch {
	case anonymous:
		b.WriteString("As: anonymous (this profile sends unsigned requests, so only public objects are reachable)\n")
	case p.Principal != "":
		fmt.Fprintf(&b, "As: %s\n", p.Principal)
	case caller != "":
		fmt.Fprintf(&b, "As: %s\n", caller)
	}
	if p.Resource != "" {
		fmt.Fprintf(&b, "On: %s\n", p.Resource)
	}
	if p.Cause != "" {
		fmt.Fprintf(&b, "Why: %s\n", p.Cause)
	}
	hints := p.Hints
	if anonymous && (p.Code == "AccessDenied" || p.Code == "Forbidden") {
		hints = []string{"the bucket or object is not public, or Block Public Access is on for it"}
	}
	for i, h := range hints {
		if i == 0 {
			b.WriteString("Check: ")
		} else {
			b.WriteString("       ")
		}
		b.WriteString(h + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// identityCache remembers each model's caller identity: it does not change
// while a profile is open, and a denial is often followed by several more.
var identityCache sync.Map // *Model -> identityResult

type identityResult struct {
	arn string
	err error
}

// IsAWSEndpoint reports whether the profile talks to AWS itself, where STS
// can say who the caller is. Other S3 implementations rarely offer
// GetCallerIdentity.
func (m *Model) IsAWSEndpoint() bool {
	return IsAWSEndpoint(m.Cf.Url)
}

// CallerIdentity returns the ARN the profile's requests are signed as, asking
// STS once per model. It is empty, with an error, for an anonymous profile
// and for an endpoint that is not AWS.
func (m *Model) CallerIdentity(ctx context.Context) (string, error) {
	if m.Cf.Anonymous {
		return "", fmt.Errorf("anonymous profile")
	}
	if !m.IsAWSEndpoint() {
		return "", fmt.Errorf("not an AWS endpoint")
	}
	if v, ok := identityCache.Load(m); ok {
		r := v.(identityResult)
		return r.arn, r.err
	}
	cfg := m.Config.Copy()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	r := identityResult{err: err}
	if err == nil {
		r.arn = aws.ToString(out.Arn)
	}
	// A timeout is not remembered: the next denial may find STS reachable.
	if err == nil || ctx.Err() == nil {
		identityCache.Store(m, r)
	}
	return r.arn, r.err
}

// sortedOperations lists the operations ExplainAuth knows, for tests.
func sortedOperations() []string {
	out := make([]string, 0, len(operationActions))
	for k := range operationActions {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
