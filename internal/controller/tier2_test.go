package controller

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

func TestPlanLock(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	gov := model.ObjectLock{Mode: model.LockGovernance, Until: now.AddDate(0, 0, 30)}
	for name, c := range map[string]struct {
		cur          model.ObjectLock
		mode, until  string
		hold, bypass bool
		want         string // the change, or part of the error
	}{
		"nothing":                    {model.ObjectLock{}, lockNone, "", false, false, "-"},
		"only a hold":                {model.ObjectLock{}, lockNone, "", true, false, "hold=true"},
		"a retention":                {model.ObjectLock{}, model.LockCompliance, "2027-02-01", false, false, "COMPLIANCE 2027-02-01"},
		"kept through the day named": {model.ObjectLock{}, model.LockGovernance, "2027-01-01", false, false, "GOVERNANCE 2027-01-01"},
		"no date":                    {model.ObjectLock{}, model.LockCompliance, "", false, false, "not a date"},
		"unchanged":                  {gov, model.LockGovernance, "2027-01-31", false, true, "-"},
		"extended, no bypass needed": {gov, model.LockGovernance, "2027-03-01", false, true, "GOVERNANCE 2027-03-01"},
		"shortened":                  {gov, model.LockGovernance, "2027-01-05", false, false, "needs the bypass"},
		"shortened with the bypass":  {gov, model.LockGovernance, "2027-01-05", false, true, "GOVERNANCE 2027-01-05 bypass"},
		"lifted with the bypass":     {gov, lockNone, "", false, true, " 0001-01-01 bypass"},
		"a hold released":            {model.ObjectLock{LegalHold: true}, lockNone, "", false, false, "hold=false"},
	} {
		ch, err := planLock(c.cur, c.mode, c.until, c.hold, c.bypass, now)
		got := "-"
		switch {
		case err != nil:
			got = err.Error()
			if strings.Contains(got, c.want) {
				continue
			}
		case ch.retain:
			got = ch.mode + " " + ch.until.Format(time.DateOnly)
			if ch.bypass {
				got += " bypass"
			}
		case ch.hold != nil:
			got = fmt.Sprintf("hold=%v", *ch.hold)
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	comp := lockChange{retain: true, mode: model.LockCompliance, until: now}
	if s := comp.describe("k"); !strings.Contains(s, "CANNOT BE UNDONE") {
		t.Error(s)
	}
}

func TestLockChangeAgainstWhatIsThere(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	at := now.AddDate(0, 0, 30)
	on := true
	ch := lockChange{retain: true, mode: model.LockGovernance, until: at, bypass: true, hold: &on}
	if one, err := ch.against(model.ObjectLock{Mode: model.LockGovernance, Until: at, LegalHold: true}, now); err != nil || !one.empty() {
		t.Errorf("already so: %+v %v", one, err)
	}
	if one, err := ch.against(model.ObjectLock{}, now); err != nil || !one.retain || one.bypass || one.hold == nil {
		t.Errorf("nothing there: %+v %v", one, err)
	}
	if _, err := ch.against(model.ObjectLock{Mode: model.LockCompliance, Until: at.AddDate(1, 0, 0)}, now); err == nil {
		t.Error("a compliance lock would be shortened")
	}
}

func TestLockWarning(t *testing.T) {
	now := time.Now()
	var refs []model.VersionRef
	for i := range 10 {
		refs = append(refs, model.VersionRef{Key: fmt.Sprint(i), IsDeleteMark: i%2 == 1})
	}
	if s := lockSample(refs, 3); len(s) != 3 || s[0].Key != "0" || s[2].Key != "6" {
		t.Errorf("sample %v", s)
	}
	locks := map[model.VersionRef]model.ObjectLock{refs[0]: {LegalHold: true}, refs[2]: {}}
	if got := lockWarningText(locks, lockSample(refs, 9), refs, now); got != "1 version(s) are under retention or legal hold and will be refused." {
		t.Error(got)
	}
	if got := lockWarningText(locks, lockSample(refs, 3), refs, now); !strings.HasPrefix(got, "1 of the 3 version(s) looked at, out of 5,") {
		t.Error(got)
	}
	if got := lockWarningText(nil, nil, refs, now); got != "" {
		t.Error(got)
	}
}

func TestPublicNotesNameThePolicy(t *testing.T) {
	s := strings.Join(publicNotes(model.BucketExposure{Policy: model.PolicyPublic}, 3, fmt.Errorf("no")), "\n")
	if !strings.Contains(s, "POLICY GRANTS ACCESS TO EVERYONE") || !strings.Contains(s, "3 object(s) could not be checked") {
		t.Error(s)
	}
}

func TestRulesReview(t *testing.T) {
	doc := []byte(`{"Rules":[{"ID":"a[b]","Status":"Enabled","Filter":{"Prefix":""},"Expiration":{"Days":3}}]}`)
	l, err := model.ParseLifecycle(doc)
	if err != nil {
		t.Fatal(err)
	}
	s := rulesReview(nil, l.JSON(), l.Effects())
	if !strings.Contains(s, "[red]objects in the WHOLE BUCKET are DELETED after 3 days") || !strings.Contains(s, "a[b[]") {
		t.Error(s)
	}
}
