package model

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

func opErr(op string, err error) error {
	return &smithy.OperationError{ServiceID: "S3", OperationName: op, Err: err}
}

func authAPIErr(code, msg string) error {
	return &smithy.GenericAPIError{Code: code, Message: msg}
}

func TestExplainAuthIgnoresOtherErrors(t *testing.T) {
	for _, err := range []error{nil, errors.New("boom"), opErr("GetObject", authAPIErr("NoSuchKey", "x"))} {
		if p := ExplainAuth(err); p != nil {
			t.Errorf("%v explained as %+v", err, p)
		}
	}
}

func TestExplainAuthParsesAWSDetailedMessage(t *testing.T) {
	msg := `User: arn:aws:iam::123456789012:user/alice is not authorized to perform: s3:GetObject on resource: "arn:aws:s3:::b/k" because no identity-based policy allows the s3:GetObject action`
	p := ExplainAuth(opErr("GetObject", authAPIErr("AccessDenied", msg)))
	if p == nil {
		t.Fatal("not explained")
	}
	if p.Principal != "arn:aws:iam::123456789012:user/alice" || p.Resource != "arn:aws:s3:::b/k" {
		t.Errorf("principal %q resource %q", p.Principal, p.Resource)
	}
	if !strings.HasPrefix(p.Cause, "because no identity-based policy") {
		t.Errorf("cause %q", p.Cause)
	}
	text := p.Text("ignored", false)
	for _, w := range []string{"Needs: s3:GetObject", "As: arn:aws:iam::123456789012:user/alice", "grant the action", "403 rather than 404"} {
		if !strings.Contains(text, w) {
			t.Errorf("text lacks %q:\n%s", w, text)
		}
	}
}

func TestExplainAuthCauses(t *testing.T) {
	cases := map[string]string{
		"with an explicit deny in a resource-based policy":  "bucket policy has a Deny",
		"with an explicit deny in a service control policy": "service control policy",
		"with an explicit deny in an identity-based policy": "attached to your user or role",
		"because no VPC endpoint policy allows the action":  "VPC endpoint",
	}
	for cause, want := range cases {
		msg := "User: arn:aws:sts::1:assumed-role/r/s is not authorized to perform: s3:PutObject on resource: \"arn:aws:s3:::b/k\" " + cause
		p := ExplainAuth(opErr("PutObject", authAPIErr("AccessDenied", msg)))
		if p == nil || !strings.Contains(strings.Join(p.Hints, "\n"), want) {
			t.Errorf("%s: hints %v", cause, p)
		}
	}
}

func TestExplainAuthPlainAccessDenied(t *testing.T) {
	p := ExplainAuth(opErr("PutObject", authAPIErr("AccessDenied", "Access Denied")))
	text := p.Text("arn:aws:iam::1:user/bob", false)
	for _, w := range []string{"Needs: s3:PutObject", "As: arn:aws:iam::1:user/bob", "kms:GenerateDataKey"} {
		if !strings.Contains(text, w) {
			t.Errorf("text lacks %q:\n%s", w, text)
		}
	}
	anon := p.Text("", true)
	if !strings.Contains(anon, "anonymous") || !strings.Contains(anon, "Block Public Access") {
		t.Errorf("anonymous text:\n%s", anon)
	}
}

func TestExplainAuthCredentialCodes(t *testing.T) {
	for code, want := range map[string]string{
		"InvalidAccessKeyId":    "does not exist on this endpoint",
		"SignatureDoesNotMatch": "secret key",
		"ExpiredToken":          "aws_profile",
		"RequestTimeTooSkewed":  "clock",
	} {
		p := ExplainAuth(opErr("ListBuckets", authAPIErr(code, "")))
		if p == nil || !strings.Contains(p.Text("", false), want) {
			t.Errorf("%s: %+v", code, p)
		}
		if !strings.Contains(p.Text("", false), "s3:ListAllMyBuckets") {
			t.Errorf("%s: action missing", code)
		}
	}
}

func TestExplainAuthHeadWithoutBody(t *testing.T) {
	resp := &smithyhttp.Response{Response: &http.Response{StatusCode: 403}}
	err := opErr("HeadObject", &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{Response: resp, Err: fmt.Errorf("forbidden")}})
	p := ExplainAuth(err)
	if p == nil || p.Code != "Forbidden" || !containsString(p.Actions, "s3:GetObject") {
		t.Fatalf("%+v", p)
	}
}

func TestExplainAuthSSO(t *testing.T) {
	p := ExplainAuth(errors.New("failed to refresh cached credentials, the SSO session has expired or is invalid"))
	if p == nil || !strings.Contains(p.Text("", false), "aws sso login") {
		t.Fatalf("%+v", p)
	}
}

func TestEveryOperationHasAnAction(t *testing.T) {
	for _, op := range sortedOperations() {
		if len(operationActions[op]) == 0 {
			t.Errorf("%s maps to nothing", op)
		}
	}
}

func TestCallerIdentitySkipsNonAWS(t *testing.T) {
	m := &Model{Cf: &Config{Url: "http://minio:9000"}}
	if _, err := m.CallerIdentity(context.Background()); err == nil {
		t.Error("asked STS on a non-AWS endpoint")
	}
	m = &Model{Cf: &Config{Anonymous: true}}
	if _, err := m.CallerIdentity(context.Background()); err == nil {
		t.Error("asked STS for an anonymous profile")
	}
}
