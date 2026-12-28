package model

import (
	"strings"
	"testing"
	"time"

	"github.com/aws/smithy-go"
)

func TestCheckRetention(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	day := func(n int) time.Time { return now.AddDate(0, 0, n) }
	comp, gov := ObjectLock{Mode: LockCompliance, Until: day(30)}, ObjectLock{Mode: LockGovernance, Until: day(30)}
	for name, c := range map[string]struct {
		cur    ObjectLock
		mode   string
		until  time.Time
		bypass bool
		want   string
	}{
		"new":                          {ObjectLock{}, LockCompliance, day(1), false, ""},
		"in the past":                  {ObjectLock{}, LockGovernance, day(-1), false, "future"},
		"compliance extended":          {comp, LockCompliance, day(31), false, ""},
		"compliance shortened":         {comp, LockCompliance, day(29), true, "only be extended"},
		"compliance to governance":     {comp, LockGovernance, day(60), true, "only be extended"},
		"compliance removed":           {comp, "", time.Time{}, true, "only be extended"},
		"governance extended":          {gov, LockGovernance, day(31), false, ""},
		"governance shortened":         {gov, LockGovernance, day(5), false, "bypass"},
		"governance shortened, bypass": {gov, LockGovernance, day(5), true, ""},
		"governance removed":           {gov, "", time.Time{}, false, "bypass"},
		"after it ran out":             {ObjectLock{Mode: LockCompliance, Until: day(-1)}, LockGovernance, day(1), false, ""},
	} {
		err := c.cur.CheckRetention(c.mode, c.until, c.bypass, now)
		if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	comp.LegalHold = true
	if got := comp.Label(now); got != "locked until 2027-01-31 (COMPLIANCE), legal hold" {
		t.Errorf("label %q", got)
	}
	if got := (ObjectLock{Mode: LockCompliance, Until: day(-1)}).Label(now); got != "" {
		t.Errorf("a retention that ran out: %q", got)
	}
}

func TestExplainLockDenial(t *testing.T) {
	for _, err := range []error{
		&smithy.GenericAPIError{Code: "AccessDenied", Message: "Access Denied because object protected by object lock."},
		&smithy.GenericAPIError{Code: "InvalidRequest", Message: "Object is WORM protected and cannot be overwritten"},
	} {
		p := ExplainAuth(err)
		if p == nil || !strings.Contains(p.Text("", false), "Object Lock") || strings.Contains(p.Text("", false), "IAM policy") {
			t.Errorf("%v: %+v", err, p)
		}
	}
	if p := ExplainAuth(&smithy.GenericAPIError{Code: "InvalidRequest", Message: "something else"}); p != nil {
		t.Errorf("an invalid request explained as a denial: %+v", p)
	}
}
