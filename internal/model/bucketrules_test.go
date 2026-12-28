package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLifecycleValidation(t *testing.T) {
	rule := func(rest string) string {
		return `{"Rules":[{"ID":"a","Status":"Enabled","Filter":{"Prefix":"logs/"},` + rest + `}]}`
	}
	for name, c := range map[string]struct{ doc, want string }{
		"fine":                      {rule(`"Expiration":{"Days":30}`), ""},
		"in order":                  {rule(`"Transitions":[{"Days":90,"StorageClass":"GLACIER"},{"Days":30,"StorageClass":"STANDARD_IA"}],"Expiration":{"Days":365}`), ""},
		"another vendor's tier":     {rule(`"Transitions":[{"Days":0,"StorageClass":"MYTIER"}]`), ""},
		"warmer later":              {rule(`"Transitions":[{"Days":30,"StorageClass":"GLACIER"},{"Days":90,"StorageClass":"STANDARD_IA"}]`), "colder"},
		"expires before it moves":   {rule(`"Transitions":[{"Days":90,"StorageClass":"GLACIER"}],"Expiration":{"Days":30}`), "before or as they move"},
		"does nothing":              {rule(`"Transitions":[]`), "does nothing"},
		"a misspelt field":          {rule(`"Expiraton":{"Days":30}`), "Expiraton"},
		"two kinds of expiry":       {rule(`"Expiration":{"Days":30,"Date":"2030-01-01T00:00:00Z"}`), "exactly one"},
		"zero days":                 {rule(`"Expiration":{"Days":0}`), "least is 1"},
		"abort without days":        {rule(`"AbortIncompleteMultipartUpload":{}`), "DaysAfterInitiation"},
		"no rules":                  {`{"Rules":[]}`, "delete it instead"},
		"no ID":                     {`{"Rules":[{"Status":"Enabled","Filter":{},"Expiration":{"Days":1}}]}`, "needs an ID"},
		"no filter":                 {`{"Rules":[{"ID":"a","Status":"Enabled","Expiration":{"Days":1}}]}`, "needs a Filter"},
		"a filter by two things":    {`{"Rules":[{"ID":"a","Status":"Enabled","Filter":{"Prefix":"a","ObjectSizeLessThan":5},"Expiration":{"Days":1}}]}`, "inside And"},
		"on":                        {`{"Rules":[{"ID":"a","Status":"on","Filter":{},"Expiration":{"Days":1}}]}`, "Status"},
		"one ID twice":              {`{"Rules":[{"ID":"a","Status":"Enabled","Filter":{},"Expiration":{"Days":1}},{"ID":"a","Status":"Enabled","Filter":{},"Expiration":{"Days":2}}]}`, "same ID"},
		"not JSON":                  {"{\n\"Rules\": [,]}", "line 2"},
		"more after it":             {rule(`"Expiration":{"Days":30}`) + "}", "after the end"},
		"old versions out of order": {rule(`"NoncurrentVersionTransitions":[{"NoncurrentDays":30,"StorageClass":"GLACIER"}],"NoncurrentVersionExpiration":{"NoncurrentDays":10}`), "old versions expire"},
	} {
		_, err := ParseLifecycle([]byte(c.doc))
		if (c.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func TestLifecycleEffects(t *testing.T) {
	l, err := ParseLifecycle([]byte(`{"Rules":[
	 {"ID":"m","Status":"Enabled","Filter":{"Prefix":"a/"},"Transitions":[{"Days":30,"StorageClass":"GLACIER"}]},
	 {"ID":"d","Status":"Enabled","Filter":{"And":{"Prefix":"logs/","Tags":[{"Key":"k","Value":"v"}],"ObjectSizeGreaterThan":1024}},"Expiration":{"Days":30}},
	 {"ID":"n","Status":"Enabled","Filter":{},"NoncurrentVersionExpiration":{"NoncurrentDays":7,"NewerNoncurrentVersions":3}},
	 {"ID":"x","Status":"Disabled","Filter":{},"Expiration":{"Days":1}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"objects under logs/ tagged k=v and over 1.0 KiB are DELETED after 30 days",
		"old versions in the WHOLE BUCKET are DELETED after 7 days, except the newest 3",
		"objects under a/ move to GLACIER after 30 days",
		"1 rule(s) are disabled and do nothing",
	}
	if got := strings.Join(l.Effects(), "\n"); got != strings.Join(want, "\n") {
		t.Errorf("effects:\n%s", got)
	}
}

// Every field survives the trip to the SDK's types and back.
func TestLifecycleMapping(t *testing.T) {
	doc := `{"Rules":[
	 {"ID":"a","Status":"Enabled","Filter":{"Tag":{"Key":"k","Value":"v"}},
	  "Transitions":[{"Days":30,"StorageClass":"STANDARD_IA"},{"Date":"2031-01-01T00:00:00Z","StorageClass":"GLACIER"}],
	  "Expiration":{"Date":"2032-01-01T00:00:00Z"},
	  "NoncurrentVersionTransitions":[{"NoncurrentDays":5,"NewerNoncurrentVersions":2,"StorageClass":"GLACIER"}],
	  "NoncurrentVersionExpiration":{"NoncurrentDays":9,"NewerNoncurrentVersions":2},
	  "AbortIncompleteMultipartUpload":{"DaysAfterInitiation":7}},
	 {"ID":"b","Status":"Disabled","Filter":{"And":{"Prefix":"p","Tags":[{"Key":"k","Value":"v"}],"ObjectSizeGreaterThan":1,"ObjectSizeLessThan":9}},"Expiration":{"ExpiredObjectDeleteMarker":true}},
	 {"ID":"c","Status":"Enabled","Prefix":"old/","Expiration":{"Days":3}}]}`
	l, err := ParseLifecycle([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	var back Lifecycle
	for _, r := range l.Rules {
		back.Rules = append(back.Rules, lifecycleFromSDK(r.toSDK()))
	}
	var a, b any
	_ = json.Unmarshal([]byte(doc), &a)
	_ = json.Unmarshal(back.JSON(), &b)
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	if string(x) != string(y) {
		t.Errorf("went in as\n%s\ncame out as\n%s", x, y)
	}
}

func TestCORSValidation(t *testing.T) {
	for doc, want := range map[string]string{
		`{"CORSRules":[{"AllowedMethods":["GET"],"AllowedOrigins":["https://*.example.com"]}]}`: "",
		`{"CORSRules":[]}`: "delete it instead",
		`{"CORSRules":[{"AllowedMethods":["get"],"AllowedOrigins":["*"]}]}`:              "in capitals",
		`{"CORSRules":[{"AllowedMethods":["GET"]}]}`:                                     "AllowedOrigins",
		`{"CORSRules":[{"AllowedMethods":["GET"],"AllowedOrigins":["https://*.a.*"]}]}`:  "more than one",
		`{"CORSRules":[{"AllowedMethods":["GET"],"AllowedOrigins":["https://a.com/"]}]}`: "slash",
	} {
		_, err := ParseCORS([]byte(doc))
		if (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", doc, err, want)
		}
	}
}

func TestRuleTemplatesAreValid(t *testing.T) {
	for _, tpl := range LifecycleTemplates() {
		if _, err := ParseLifecycle(tpl.Doc); err != nil {
			t.Errorf("%s: %v", tpl.Name, err)
		}
	}
	for _, tpl := range CORSTemplates() {
		if _, err := ParseCORS(tpl.Doc); err != nil {
			t.Errorf("%s: %v", tpl.Name, err)
		}
	}
}
