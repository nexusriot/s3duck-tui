package headless

import (
	"errors"
	"strings"

	"github.com/aws/smithy-go"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// explain turns an error into the line a command prints. An SDK error reads
// "operation error S3: GetObject, https response error StatusCode: 404,
// RequestID: …, HostID: …, NoSuchKey: " — accurate and useless in a script's
// log. The S3 part is replaced by what it means; anything the command
// wrapped around it ("s3://b/k: …") is kept.
func explain(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	var op *smithy.OperationError
	if !errors.As(err, &op) {
		return text
	}
	short := s3Reason(err)
	if short == "" {
		return text
	}
	if i := strings.Index(text, op.Error()); i >= 0 {
		return text[:i] + short + text[i+len(op.Error()):]
	}
	return short
}

// s3Reason is the meaning of an S3 failure in a few words, or "" when there
// is nothing better to say than the SDK's own text.
func s3Reason(err error) string {
	var api smithy.APIError
	code, msg := "", ""
	if errors.As(err, &api) {
		code, msg = api.ErrorCode(), api.ErrorMessage()
	}
	switch code {
	case "NoSuchBucket":
		return "no such bucket"
	case "AccessDenied", "Forbidden":
		return deniedReason(err)
	case "InvalidAccessKeyId", "SignatureDoesNotMatch":
		return "the profile's credentials were refused (" + code + ")"
	}
	if model.IsNotFound(err) {
		return "no such object"
	}
	if code == "" {
		return ""
	}
	if msg != "" {
		return code + ": " + msg
	}
	return code
}

// deniedReason is "access denied" plus, in brackets, the IAM action that was
// refused and AWS's own reason when it gave one — enough for a script's log
// to say what to grant without rerunning anything.
func deniedReason(err error) string {
	p := model.ExplainAuth(err)
	if p == nil {
		return "access denied"
	}
	var extra []string
	if len(p.Actions) > 0 {
		extra = append(extra, "needs "+strings.Join(p.Actions, ", "))
	}
	if p.Cause != "" {
		extra = append(extra, p.Cause)
	}
	if len(extra) == 0 {
		return "access denied"
	}
	return "access denied (" + strings.Join(extra, "; ") + ")"
}
