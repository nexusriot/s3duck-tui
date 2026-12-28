//go:build e2e

package e2e

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// script writes an executable to stand in for $EDITOR.
func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "editor")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// The dashboard's e edits the lifecycle rules in $EDITOR: a mistake is refused
// and can be corrected, what the rules mean is shown before they are saved,
// and d deletes them.
func TestLifecycleEditor(t *testing.T) {
	s := newStore(t)
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, ""))
	// The first run makes a mistake, the second mends it.
	ed := script(t, `if grep -q '"Days": 30' "$1"; then sed -i 's/"Days": 30/"Days": 0/' "$1"; else sed -i 's/"Days": 0/"Days": 45/' "$1"; fi`)
	u := startTUIWith(t, h, []string{"EDITOR=" + ed})
	u.openProfile(s.name, "")
	u.typeText(",b")
	u.waitFor("Bucket config", "Lifecycle")
	u.typeText("e")
	u.waitFor("Edit which rules?")
	u.press("Enter")
	u.waitFor("No Lifecycle rules yet", "Expire objects")
	u.press("Enter")
	u.waitFor("cannot be saved", "after 0 days; the least")
	u.press("Enter")
	u.waitFor("under tmp/ are DELETED after 45 days", `"expire-after-30-days"`)
	u.typeText("y")
	u.waitFor("expire after 45d")
	l, err := s.m.BucketLifecycle(context.Background(), s.bucket)
	if err != nil || l == nil || aws.ToInt32(l.Rules[0].Expiration.Days) != 45 {
		t.Fatalf("saved %+v, %v", l, err)
	}
	u.typeText("d")
	u.waitFor("Delete which rules?")
	u.press("Enter")
	u.waitFor("Delete every Lifecycle rule")
	u.press("Enter")
	u.waitUntil("the rules to be gone", func(string) bool {
		l, err := s.m.BucketLifecycle(context.Background(), s.bucket)
		return err == nil && l == nil
	})
}

// leader l sets a legal hold and a retention; the history shows them, and a
// purge says what it will be refused.
func TestObjectLock(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	name := s.name + "-l"
	if _, err := s.m.Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &name, ObjectLockEnabledForBucket: aws.Bool(true)}); err != nil {
		t.Skipf("no Object Lock here: %v", err)
	}
	locked := &store{t: t, m: s.m, name: name, bucket: &model.Object{Key: &name, Ot: model.Bucket}}
	locked.put("doc.txt", "body")
	vs, err := s.m.ListVersions(ctx, locked.bucket, "doc.txt")
	if err != nil || len(vs) != 1 {
		t.Fatal(vs, err)
	}
	t.Cleanup(func() {
		_ = s.m.PutObjectLegalHold(ctx, locked.bucket, "doc.txt", vs[0].VersionID, false)
		_ = s.m.PutObjectRetention(ctx, locked.bucket, "doc.txt", vs[0].VersionID, "", time.Time{}, true)
		_ = s.m.EmptyBucket(ctx, locked.bucket)
		_ = s.m.DeleteBucket(&name)
	})
	h := newHome(t)
	h.writeProfiles(h.profile(name, ""))
	u := startTUI(t, h)
	u.openProfile(name, "")
	u.highlight("doc.txt")
	u.typeText(",l")
	u.waitFor("Object Lock", "not protected")
	u.press("Enter", "Down", "Enter") // GOVERNANCE
	u.press("Tab")
	u.typeText("2099-01-01")
	u.press("Tab", "Space", "Tab", "Enter")
	u.waitFor("Change the lock of doc.txt?", "before 2099-01-01", "Legal hold on")
	u.press("Enter")
	u.waitFor("Lock changed")
	l, err := s.m.ObjectLock(ctx, locked.bucket, "doc.txt", "")
	if err != nil || l.Mode != model.LockGovernance || !l.LegalHold || l.Until.Year() != 2099 {
		t.Fatalf("locked as %+v, %v", l, err)
	}
	u.press("Enter")
	u.typeText("v")
	u.waitFor("locked until 2099-01-01 (GOVERNANCE), legal hold")
	u.press("Escape")
	u.waitGone("Versions of")
	u.typeText(",X")
	u.waitFor("Every version")
	u.press("Enter")
	u.waitFor("1 version(s) are under retention or legal hold")
}

// The access dialog and the scan. MinIO has no object ACLs worth the name, so
// this covers a private object and a bucket made public by its policy.
func TestObjectAccess(t *testing.T) {
	s := newStore(t)
	s.put("a.txt", "a")
	s.put("d/b.txt", "b")
	if err := s.m.MakeBucketPublic(s.name); err != nil {
		t.Fatal(err)
	}
	h := newHome(t)
	h.writeProfiles(h.profile(s.name, ""))
	u := startTUI(t, h)
	u.openProfile(s.name, "")
	u.highlight("a.txt")
	u.waitFor("Access (ACL):")
	u.typeText(",A")
	u.waitFor("ACL: private", "THE BUCKET POLICY GRANTS ACCESS TO EVERYONE", "Copy URL")
	u.press("Enter")
	u.waitGone("ACL: private")
	u.press("C-k")
	u.typeText("find public")
	u.press("Enter")
	u.waitFor("Look for public objects", "for each of 2")
	u.press("Enter")
	u.waitFor("No object ACL", "THE BUCKET POLICY GRANTS ACCESS")
}

// Quitting under the upload of a large file keeps what was sent; the list of
// unfinished uploads says so, and sending the file again finishes it.
func TestLargeUploadResumesAfterQuit(t *testing.T) {
	s := newStore(t)
	h := newHome(t)
	body := strings.Repeat("0123456789abcdef", 65<<16)
	h.file("Downloads/up.bin", body)
	p := h.profile(s.name, "")
	p.MaxBytesPerSec = 24 << 20
	h.writeProfiles(p)

	upload := func(u *tui) {
		u.press("l")
		u.waitFor("[local]", "up.bin")
		u.press("/")
		u.typeText("up.bin")
		u.press("Enter")
		u.waitUntil("the filter to show up.bin", func(scr string) bool { return strings.Contains(scr, "up.bin") })
		u.press("C-y")
	}
	u := startTUIWith(t, h, noClipboard)
	u.openProfile(s.name, "")
	upload(u)
	u.waitFor("Background")
	u.waitUntil("some parts to be sent", func(string) bool {
		ups, err := s.m.ListMultipartUploads(s.bucket)
		if err != nil || len(ups) == 0 {
			return false
		}
		out, err := s.m.Client.ListParts(context.Background(), &s3.ListPartsInput{Bucket: &s.name, Key: &ups[0].Key, UploadId: &ups[0].UploadID})
		return err == nil && len(out.Parts) >= 2
	})
	u.press("Enter") // Background
	u.press("C-q")
	u.waitFor("1 transfer(s) still running")
	u.press("Enter")
	u.waitForExit()
	ups, err := s.m.ListMultipartUploads(s.bucket)
	if err != nil || len(ups) != 1 {
		t.Fatalf("after quitting: %v %v", ups, err)
	}

	p.MaxBytesPerSec = 0
	h.writeProfiles(p)
	u = startTUIWith(t, h, noClipboard)
	u.openProfile(s.name, "")
	u.typeText(",m")
	u.waitFor("paused, resumes on")
	u.press("Escape")
	upload(u)
	u.waitFor("Done: 1 of 1")
	if after, err := s.m.ListMultipartUploads(s.bucket); err != nil || len(after) != 0 {
		t.Errorf("left open: %v %v", after, err)
	}
	got, err := s.m.GetObjectContent(context.Background(), s.bucket, "up.bin", int64(len(body))+1)
	if err != nil || string(got.Data) != body {
		t.Errorf("the object is not the file (%v)", err)
	}
	if left, _ := filepath.Glob(filepath.Join(h.stateDir(), "s3duck-tui", "uploads", "*")); len(left) != 0 {
		t.Errorf("records left: %v", left)
	}
}
