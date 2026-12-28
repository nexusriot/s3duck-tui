package model

import (
	"context"
	"errors"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/middleware"
)

// ErrReadOnly is what every S3 call that would change something returns on a
// read-only profile.
var ErrReadOnly = errors.New("profile is read-only")

// isReadOperation reports an S3 operation that cannot change anything. It
// names what is allowed, not what is refused, so an operation nobody thought
// about here is refused.
func isReadOperation(name string) bool {
	return strings.HasPrefix(name, "Get") || strings.HasPrefix(name, "Head") ||
		strings.HasPrefix(name, "List") || name == "SelectObjectContent"
}

// refuseWrites makes a client that cannot write: the check is the first step
// of every request, so nothing is signed or sent, and a link that would let
// somebody else write is not made either.
//
// The controller and the headless commands refuse a write up front, with a
// better message. This is what stands behind a flow that forgets to: it sits
// in the client itself, below every method of Model, so there is no path
// around it.
func refuseWrites(stack *middleware.Stack) error {
	op := stack.ID()
	if isReadOperation(op) {
		return nil
	}
	return stack.Initialize.Add(middleware.InitializeMiddlewareFunc("s3duckReadOnly",
		func(context.Context, middleware.InitializeInput, middleware.InitializeHandler) (middleware.InitializeOutput, middleware.Metadata, error) {
			return middleware.InitializeOutput{}, middleware.Metadata{}, ErrReadOnly
		}), middleware.Before)
}

// guardOptions applies the read-only rule to a client.
func guardOptions(cf Config) func(*s3.Options) {
	return func(o *s3.Options) {
		if cf.ReadOnly {
			o.APIOptions = append(o.APIOptions, refuseWrites)
		}
	}
}
