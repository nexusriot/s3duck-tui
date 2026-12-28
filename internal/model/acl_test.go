package model

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func aclDoc(grants ...string) string {
	return `<AccessControlPolicy xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><Owner><ID>me</ID></Owner><AccessControlList>` +
		strings.Join(grants, "") + `</AccessControlList></AccessControlPolicy>`
}

const (
	ownerGrant = `<Grant><Grantee xsi:type="CanonicalUser"><ID>me</ID></Grantee><Permission>FULL_CONTROL</Permission></Grant>`
	otherGrant = `<Grant><Grantee xsi:type="CanonicalUser"><ID>you</ID></Grantee><Permission>READ</Permission></Grant>`
	everyone   = `<Grant><Grantee xsi:type="Group"><URI>` + allUsersURI + `</URI></Grantee><Permission>READ</Permission></Grant>`
	authed     = `<Grant><Grantee xsi:type="Group"><URI>` + authUsersURI + `</URI></Grantee><Permission>READ</Permission></Grant>`
)

func TestObjectACL(t *testing.T) {
	answers := map[string]struct {
		status      int
		body, label string
		public      bool
	}{
		"private": {200, aclDoc(ownerGrant), "private", false},
		"public":  {200, aclDoc(ownerGrant, everyone), "public-read", true},
		"authed":  {200, aclDoc(ownerGrant, authed), "authenticated-read", true},
		"custom":  {200, aclDoc(ownerGrant, everyone, otherGrant), "custom (3 grants)", true},
		"shared":  {200, aclDoc(ownerGrant, otherGrant), "custom (2 grants)", false},
		"denied":  {403, `<Error><Code>AccessDenied</Code></Error>`, "unknown (reading the ACL was denied)", false},
		"none":    {501, `<Error><Code>NotImplemented</Code></Error>`, "not supported by this endpoint", false},
	}
	f := newFakeS3(t, func(w http.ResponseWriter, r *http.Request) {
		a := answers[strings.TrimPrefix(r.URL.Path, "/b/")]
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	})
	m := fakeModel(t, f, false)
	ctx := context.Background()
	for key, want := range answers {
		if key == "none" {
			continue // retried by the SDK; covered by the scan below
		}
		got := m.ObjectACL(ctx, BucketObject("b"), key)
		if got.Label() != want.label || got.Public != want.public {
			t.Errorf("%s: %q, public %v", key, got.Label(), got.Public)
		}
	}
	found, unread, first, err := m.PublicObjects(ctx, BucketObject("b"), []string{"private", "custom", "denied", "public"}, nil)
	if err != nil || unread != 1 || first == nil || len(found) != 2 || found[0].Key != "custom" || found[1].Key != "public" {
		t.Errorf("scan: %v, %d unread (%v), %v", found, unread, first, err)
	}
	if _, _, _, err := m.PublicObjects(ctx, BucketObject("b"), []string{"none", "public"}, nil); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Errorf("an endpoint without ACLs: %v", err)
	}
}

func TestACLsDisabled(t *testing.T) {
	f := newFakeS3(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`<Error><Code>AccessControlListNotSupported</Code><Message>The bucket does not allow ACLs</Message></Error>`))
	})
	if err := fakeModel(t, f, false).PutObjectCannedACL(context.Background(), BucketObject("b"), "k", true); !errors.Is(err, ErrACLsDisabled) {
		t.Errorf("got %v", err)
	}
}

func TestPolicyIsPublic(t *testing.T) {
	for doc, want := range map[string]bool{
		`{"Statement":[{"Effect":"Allow","Principal":"*"}]}`:                           true,
		`{"Statement":{"Effect":"Allow","Principal":{"AWS":"*"}}}`:                     true,
		`{"Statement":[{"Effect":"Allow","Principal":{"AWS":["arn:x","*"]}}]}`:         true,
		`{"Statement":[{"Effect":"Deny","Principal":"*"}]}`:                            false,
		`{"Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::1:root"}}]}`: false,
		`nonsense`: false,
	} {
		if got := policyIsPublic(doc); got != want {
			t.Errorf("%s: %v", doc, got)
		}
	}
	lines := strings.Join(BucketExposure{Policy: PolicyPublic}.Lines(), " ")
	if !strings.Contains(lines, "GRANTS ACCESS TO EVERYONE") {
		t.Error(lines)
	}
}
