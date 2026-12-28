package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3t "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/dustin/go-humanize"
)

// A bucket's lifecycle and CORS rules as documents to edit. The JSON is the
// AWS CLI's (aws s3api get-/put-bucket-lifecycle-configuration, …-cors), so a
// document can be taken from one to the other. The types are written out
// rather than marshalling the SDK's, which would print every absent field as
// null and take any misspelt one without a word.

// Lifecycle is a bucket's lifecycle configuration.
type Lifecycle struct {
	Rules []LifecycleRule `json:"Rules"`
	// TransitionDefaultMinimumObjectSize is AWS's rule for objects too small
	// to be worth moving; kept so that a save does not reset it.
	TransitionDefaultMinimumObjectSize string `json:"TransitionDefaultMinimumObjectSize,omitempty"`
}

// LifecycleRule is one rule of it.
type LifecycleRule struct {
	ID     string           `json:"ID,omitempty"`
	Status string           `json:"Status"`
	Filter *LifecycleFilter `json:"Filter,omitempty"`
	// Prefix is the older way to say what Filter does; a bucket configured
	// that way still returns it.
	Prefix *string `json:"Prefix,omitempty"`

	Transitions                    []LifecycleTransition         `json:"Transitions,omitempty"`
	Expiration                     *LifecycleExpiration          `json:"Expiration,omitempty"`
	NoncurrentVersionTransitions   []NoncurrentTransition        `json:"NoncurrentVersionTransitions,omitempty"`
	NoncurrentVersionExpiration    *NoncurrentExpiration         `json:"NoncurrentVersionExpiration,omitempty"`
	AbortIncompleteMultipartUpload *AbortIncompleteMultipartRule `json:"AbortIncompleteMultipartUpload,omitempty"`
}

// LifecycleTag is an object tag a rule selects by.
type LifecycleTag struct {
	Key   string `json:"Key"`
	Value string `json:"Value"`
}

// LifecycleFilter selects objects by one thing, or with And by several.
type LifecycleFilter struct {
	Prefix                *string       `json:"Prefix,omitempty"`
	Tag                   *LifecycleTag `json:"Tag,omitempty"`
	ObjectSizeGreaterThan *int64        `json:"ObjectSizeGreaterThan,omitempty"`
	ObjectSizeLessThan    *int64        `json:"ObjectSizeLessThan,omitempty"`
	And                   *LifecycleAnd `json:"And,omitempty"`
}

// LifecycleAnd is a filter by several things.
type LifecycleAnd struct {
	Prefix                *string        `json:"Prefix,omitempty"`
	Tags                  []LifecycleTag `json:"Tags,omitempty"`
	ObjectSizeGreaterThan *int64         `json:"ObjectSizeGreaterThan,omitempty"`
	ObjectSizeLessThan    *int64         `json:"ObjectSizeLessThan,omitempty"`
}

// LifecycleTransition moves an object to another class.
type LifecycleTransition struct {
	Days         *int32     `json:"Days,omitempty"`
	Date         *time.Time `json:"Date,omitempty"`
	StorageClass string     `json:"StorageClass"`
}

// LifecycleExpiration deletes an object.
type LifecycleExpiration struct {
	Days                      *int32     `json:"Days,omitempty"`
	Date                      *time.Time `json:"Date,omitempty"`
	ExpiredObjectDeleteMarker *bool      `json:"ExpiredObjectDeleteMarker,omitempty"`
}

// NoncurrentTransition moves an old version to another class.
type NoncurrentTransition struct {
	NoncurrentDays          *int32 `json:"NoncurrentDays,omitempty"`
	NewerNoncurrentVersions *int32 `json:"NewerNoncurrentVersions,omitempty"`
	StorageClass            string `json:"StorageClass"`
}

// NoncurrentExpiration deletes an old version.
type NoncurrentExpiration struct {
	NoncurrentDays          *int32 `json:"NoncurrentDays,omitempty"`
	NewerNoncurrentVersions *int32 `json:"NewerNoncurrentVersions,omitempty"`
}

// AbortIncompleteMultipartRule discards the parts of unfinished uploads.
type AbortIncompleteMultipartRule struct {
	DaysAfterInitiation *int32 `json:"DaysAfterInitiation,omitempty"`
}

// CORS is a bucket's CORS configuration.
type CORS struct {
	CORSRules []CORSRule `json:"CORSRules"`
}

// CORSRule is one rule of it.
type CORSRule struct {
	ID             string   `json:"ID,omitempty"`
	AllowedHeaders []string `json:"AllowedHeaders,omitempty"`
	AllowedMethods []string `json:"AllowedMethods"`
	AllowedOrigins []string `json:"AllowedOrigins"`
	ExposeHeaders  []string `json:"ExposeHeaders,omitempty"`
	MaxAgeSeconds  *int32   `json:"MaxAgeSeconds,omitempty"`
}

// parseRules reads a document strictly: a misspelt field in a rule that
// deletes objects must not be dropped in silence.
func parseRules(data []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		var syn *json.SyntaxError
		if errors.As(err, &syn) {
			return fmt.Errorf("line %d: %w", 1+bytes.Count(data[:min(int(syn.Offset), len(data))], []byte("\n")), err)
		}
		return errors.New(strings.TrimPrefix(err.Error(), "json: "))
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("there is text after the end of the document")
	}
	return nil
}

// renderRules is the document to edit.
func renderRules(doc any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(doc) // plain data: it cannot fail
	return buf.Bytes()
}

// ParseLifecycle reads and checks an edited document.
func ParseLifecycle(data []byte) (Lifecycle, error) {
	var l Lifecycle
	if err := parseRules(data, &l); err != nil {
		return l, err
	}
	return l, l.Validate()
}

// JSON is the document as edited.
func (l Lifecycle) JSON() []byte { return renderRules(l) }

// ParseCORS reads and checks an edited document.
func ParseCORS(data []byte) (CORS, error) {
	var c CORS
	if err := parseRules(data, &c); err != nil {
		return c, err
	}
	return c, c.Validate()
}

// JSON is the document as edited.
func (c CORS) JSON() []byte { return renderRules(c) }

// classRank orders the storage classes from warm to cold; a lifecycle can only
// move an object down the list. A class it does not know — another vendor's
// tier — is not checked.
var classRank = map[string]int{
	"STANDARD_IA": 1, "INTELLIGENT_TIERING": 2, "ONEZONE_IA": 3,
	"GLACIER_IR": 4, "GLACIER": 5, "DEEP_ARCHIVE": 6,
}

// Validate finds the mistakes worth catching before they are sent. A lifecycle
// rule deletes data on a schedule, and the server accepts some that cannot
// mean what was intended.
func (l Lifecycle) Validate() error {
	if len(l.Rules) == 0 {
		return fmt.Errorf("there are no rules; to remove the configuration, delete it instead")
	}
	if len(l.Rules) > 1000 {
		return fmt.Errorf("%d rules is over S3's limit of 1000", len(l.Rules))
	}
	seen := map[string]bool{}
	for i, r := range l.Rules {
		name := fmt.Sprintf("rule %d", i+1)
		if r.ID != "" {
			name = fmt.Sprintf("rule %q", r.ID)
		}
		if err := r.validate(); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if seen[r.ID] {
			return fmt.Errorf("%s: another rule has the same ID", name)
		}
		seen[r.ID] = true
	}
	return nil
}

func (r LifecycleRule) validate() error {
	switch {
	case r.ID == "":
		return fmt.Errorf("it needs an ID")
	case len(r.ID) > 255:
		return fmt.Errorf("the ID is over 255 characters")
	case r.Status != "Enabled" && r.Status != "Disabled":
		return fmt.Errorf(`its Status is %q, want "Enabled" or "Disabled"`, r.Status)
	case r.Filter == nil && r.Prefix == nil:
		return fmt.Errorf(`it needs a Filter; {"Prefix": ""} is the whole bucket`)
	case r.Filter != nil && r.Prefix != nil:
		return fmt.Errorf("it has both a Filter and the older Prefix; keep the Filter")
	case len(r.Transitions) == 0 && r.Expiration == nil && len(r.NoncurrentVersionTransitions) == 0 &&
		r.NoncurrentVersionExpiration == nil && r.AbortIncompleteMultipartUpload == nil:
		return fmt.Errorf("it does nothing: no transition, expiration or abort")
	}
	if f := r.Filter; f != nil {
		n := 0
		for _, set := range []bool{f.Prefix != nil, f.Tag != nil, f.ObjectSizeGreaterThan != nil, f.ObjectSizeLessThan != nil, f.And != nil} {
			if set {
				n++
			}
		}
		if n > 1 {
			return fmt.Errorf("a Filter takes one condition; put several inside And")
		}
	}

	type step struct {
		class string
		days  *int32
		date  *time.Time
	}
	inOrder := func(what string, steps []step) (last step, err error) {
		sort.SliceStable(steps, func(i, j int) bool { return classRank[steps[i].class] < classRank[steps[j].class] })
		seen := map[string]bool{}
		for _, s := range steps {
			switch {
			case s.class == "":
				return last, fmt.Errorf("%s has no StorageClass", what)
			case seen[s.class]:
				return last, fmt.Errorf("two of its transitions go to %s", s.class)
			case (s.days == nil) == (s.date == nil):
				return last, fmt.Errorf("the transition to %s needs either days or a date", s.class)
			case s.days != nil && *s.days < 0:
				return last, fmt.Errorf("the transition to %s is after %d days", s.class, *s.days)
			}
			seen[s.class] = true
			if classRank[s.class] == 0 {
				continue
			}
			if last.class != "" {
				if last.days != nil && s.days != nil && *s.days <= *last.days {
					return last, fmt.Errorf("%s after %d days is not later than %s after %d, and objects only move to colder classes", s.class, *s.days, last.class, *last.days)
				}
				if last.date != nil && s.date != nil && !s.date.After(*last.date) {
					return last, fmt.Errorf("the move to %s is not later than the one to %s", s.class, last.class)
				}
			}
			last = s
		}
		return last, nil
	}

	var steps []step
	for _, t := range r.Transitions {
		steps = append(steps, step{t.StorageClass, t.Days, t.Date})
	}
	last, err := inOrder("a transition", steps)
	if err != nil {
		return err
	}
	if e := r.Expiration; e != nil {
		n := 0
		for _, set := range []bool{e.Days != nil, e.Date != nil, e.ExpiredObjectDeleteMarker != nil} {
			if set {
				n++
			}
		}
		switch {
		case n != 1:
			return fmt.Errorf("its Expiration needs exactly one of Days, Date and ExpiredObjectDeleteMarker")
		case e.Days != nil && *e.Days < 1:
			return fmt.Errorf("it expires objects after %d days; the least is 1", *e.Days)
		case e.Days != nil && last.days != nil && *e.Days <= *last.days:
			return fmt.Errorf("objects expire after %d days, before or as they move to %s after %d", *e.Days, last.class, *last.days)
		case e.Date != nil && last.date != nil && !e.Date.After(*last.date):
			return fmt.Errorf("objects expire before or as they move to %s", last.class)
		}
	}

	steps = nil
	for _, t := range r.NoncurrentVersionTransitions {
		steps = append(steps, step{class: t.StorageClass, days: t.NoncurrentDays})
	}
	if last, err = inOrder("a noncurrent transition", steps); err != nil {
		return err
	}
	if e := r.NoncurrentVersionExpiration; e != nil {
		switch {
		case e.NoncurrentDays == nil && e.NewerNoncurrentVersions == nil:
			return fmt.Errorf("NoncurrentVersionExpiration needs NoncurrentDays")
		case e.NoncurrentDays != nil && *e.NoncurrentDays < 1:
			return fmt.Errorf("it expires old versions after %d days; the least is 1", *e.NoncurrentDays)
		case e.NoncurrentDays != nil && last.days != nil && *e.NoncurrentDays <= *last.days:
			return fmt.Errorf("old versions expire after %d days, before or as they move to %s after %d", *e.NoncurrentDays, last.class, *last.days)
		}
	}
	if a := r.AbortIncompleteMultipartUpload; a != nil && (a.DaysAfterInitiation == nil || *a.DaysAfterInitiation < 1) {
		return fmt.Errorf("AbortIncompleteMultipartUpload needs DaysAfterInitiation of 1 or more")
	}
	return nil
}

// scope says which objects a rule is about.
func (r LifecycleRule) scope() string {
	f := LifecycleAnd{Prefix: r.Prefix}
	if r.Filter != nil {
		f = LifecycleAnd{Prefix: r.Filter.Prefix, ObjectSizeGreaterThan: r.Filter.ObjectSizeGreaterThan, ObjectSizeLessThan: r.Filter.ObjectSizeLessThan}
		if r.Filter.Tag != nil {
			f.Tags = []LifecycleTag{*r.Filter.Tag}
		}
		if r.Filter.And != nil {
			f = *r.Filter.And
		}
	}
	out := "in the WHOLE BUCKET"
	if p := aws.ToString(f.Prefix); p != "" {
		out = "under " + p
	}
	var cond []string
	for _, t := range f.Tags {
		cond = append(cond, fmt.Sprintf("tagged %s=%s", t.Key, t.Value))
	}
	if f.ObjectSizeGreaterThan != nil {
		cond = append(cond, "over "+humanize.IBytes(uint64(max(0, *f.ObjectSizeGreaterThan))))
	}
	if f.ObjectSizeLessThan != nil {
		cond = append(cond, "under "+humanize.IBytes(uint64(max(0, *f.ObjectSizeLessThan))))
	}
	if len(cond) > 0 {
		out += " " + strings.Join(cond, " and ")
	}
	return out
}

// Effects says in plain words what the rules in force will do, deletions
// first.
func (l Lifecycle) Effects() []string {
	var deletes, rest []string
	when := func(days *int32, date *time.Time) string {
		if date != nil {
			return "on " + date.UTC().Format(time.DateOnly)
		}
		return fmt.Sprintf("after %d days", aws.ToInt32(days))
	}
	off := 0
	for _, r := range l.Rules {
		if r.Status != "Enabled" {
			off++
			continue
		}
		in := r.scope()
		if e := r.Expiration; e != nil {
			if e.Days != nil || e.Date != nil {
				deletes = append(deletes, fmt.Sprintf("objects %s are DELETED %s", in, when(e.Days, e.Date)))
			} else if aws.ToBool(e.ExpiredObjectDeleteMarker) {
				rest = append(rest, "delete markers with nothing under them are removed, "+in)
			}
		}
		if e := r.NoncurrentVersionExpiration; e != nil {
			s := fmt.Sprintf("old versions %s are DELETED %s", in, when(e.NoncurrentDays, nil))
			if n := aws.ToInt32(e.NewerNoncurrentVersions); n > 0 {
				s += fmt.Sprintf(", except the newest %d", n)
			}
			deletes = append(deletes, s)
		}
		for _, t := range r.Transitions {
			rest = append(rest, fmt.Sprintf("objects %s move to %s %s", in, t.StorageClass, when(t.Days, t.Date)))
		}
		for _, t := range r.NoncurrentVersionTransitions {
			rest = append(rest, fmt.Sprintf("old versions %s move to %s %s", in, t.StorageClass, when(t.NoncurrentDays, nil)))
		}
		if a := r.AbortIncompleteMultipartUpload; a != nil {
			rest = append(rest, fmt.Sprintf("unfinished uploads %s are aborted %s", in, when(a.DaysAfterInitiation, nil)))
		}
	}
	out := append(deletes, rest...)
	if off > 0 {
		out = append(out, fmt.Sprintf("%d rule(s) are disabled and do nothing", off))
	}
	return out
}

// corsMethods are the methods S3 accepts in a rule.
var corsMethods = []string{"GET", "PUT", "POST", "DELETE", "HEAD"}

// Validate finds the mistakes worth catching before they are sent.
func (c CORS) Validate() error {
	if len(c.CORSRules) == 0 {
		return fmt.Errorf("there are no rules; to remove the configuration, delete it instead")
	}
	if len(c.CORSRules) > 100 {
		return fmt.Errorf("%d rules is over S3's limit of 100", len(c.CORSRules))
	}
	seen := map[string]bool{}
	for i, r := range c.CORSRules {
		fail := func(format string, args ...any) error {
			return fmt.Errorf("rule %d: %s", i+1, fmt.Sprintf(format, args...))
		}
		if len(r.AllowedMethods) == 0 || len(r.AllowedOrigins) == 0 {
			return fail("it needs AllowedMethods and AllowedOrigins")
		}
		for _, m := range r.AllowedMethods {
			if !containsString(corsMethods, m) {
				return fail("method %q: S3 takes %s, in capitals", m, strings.Join(corsMethods, ", "))
			}
		}
		for _, o := range r.AllowedOrigins {
			if strings.Count(o, "*") > 1 {
				return fail("origin %q has more than one *", o)
			}
			if o != "*" && strings.HasSuffix(o, "/") {
				return fail("origin %q ends in a slash, which no browser sends, so it would never match", o)
			}
		}
		if r.MaxAgeSeconds != nil && *r.MaxAgeSeconds < 0 {
			return fail("MaxAgeSeconds is negative")
		}
		if r.ID != "" && seen[r.ID] {
			return fail("another rule has the ID %q", r.ID)
		}
		seen[r.ID] = true
	}
	return nil
}

// Effects says in plain words what the rules allow.
func (c CORS) Effects() []string {
	var out []string
	for _, r := range c.CORSRules {
		from := strings.Join(r.AllowedOrigins, ", ")
		if containsString(r.AllowedOrigins, "*") {
			from = "ANY website"
		}
		out = append(out, fmt.Sprintf("pages of %s may send %s", from, strings.Join(r.AllowedMethods, ", ")))
	}
	return out
}

// RuleTemplate is a starting point for a bucket with nothing configured.
type RuleTemplate struct {
	Name string
	Doc  []byte
}

// LifecycleTemplates are the rules people come here for.
func LifecycleTemplates() []RuleTemplate {
	whole := func(prefix string) *LifecycleFilter { return &LifecycleFilter{Prefix: aws.String(prefix)} }
	one := func(r LifecycleRule) []byte {
		r.Status = "Enabled"
		return Lifecycle{Rules: []LifecycleRule{r}}.JSON()
	}
	return []RuleTemplate{
		{"Expire objects under a prefix after 30 days", one(LifecycleRule{
			ID: "expire-after-30-days", Filter: whole("tmp/"), Expiration: &LifecycleExpiration{Days: aws.Int32(30)}})},
		{"Abort incomplete multipart uploads after 7 days", one(LifecycleRule{
			ID: "abort-incomplete-uploads", Filter: whole(""), AbortIncompleteMultipartUpload: &AbortIncompleteMultipartRule{DaysAfterInitiation: aws.Int32(7)}})},
		{"Move to Standard-IA, then to Glacier", one(LifecycleRule{
			ID: "archive", Filter: whole("archive/"), Transitions: []LifecycleTransition{
				{Days: aws.Int32(30), StorageClass: "STANDARD_IA"}, {Days: aws.Int32(90), StorageClass: "GLACIER"}}})},
	}
}

// CORSTemplates are a rule for one site and one for any.
func CORSTemplates() []RuleTemplate {
	return []RuleTemplate{
		{"One site may read and upload", CORS{[]CORSRule{{
			AllowedHeaders: []string{"*"}, AllowedMethods: []string{"GET", "HEAD", "PUT"},
			AllowedOrigins: []string{"https://www.example.com"}, ExposeHeaders: []string{"ETag"}, MaxAgeSeconds: aws.Int32(3000)}}}.JSON()},
		{"Any site may read", CORS{[]CORSRule{{
			AllowedMethods: []string{"GET", "HEAD"}, AllowedOrigins: []string{"*"}, MaxAgeSeconds: aws.Int32(3000)}}}.JSON()},
	}
}

// rulesReadErr turns a failed read into "none" (nil), or an error that says
// what an editor should.
func rulesReadErr(what string, err error, unset string) error {
	switch classifyConfigErr(err, unset) {
	case ConfigUnset:
		return nil
	case ConfigUnsupported:
		return fmt.Errorf("%s rules are not supported by this endpoint", what)
	}
	return err
}

// BucketLifecycle reads the rules; nil when the bucket has none.
func (m *Model) BucketLifecycle(ctx context.Context, bucket *Object) (*Lifecycle, error) {
	if bucket == nil || bucket.Key == nil {
		return nil, fmt.Errorf("bucket is nil")
	}
	out, err := m.api(ctx, *bucket.Key).GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: bucket.Key})
	if err != nil {
		return nil, rulesReadErr("lifecycle", err, "NoSuchLifecycleConfiguration")
	}
	if len(out.Rules) == 0 {
		return nil, nil
	}
	l := &Lifecycle{TransitionDefaultMinimumObjectSize: string(out.TransitionDefaultMinimumObjectSize)}
	for _, r := range out.Rules {
		l.Rules = append(l.Rules, lifecycleFromSDK(r))
	}
	return l, nil
}

// PutBucketLifecycle replaces the rules.
func (m *Model) PutBucketLifecycle(ctx context.Context, bucket *Object, l Lifecycle) error {
	if bucket == nil || bucket.Key == nil {
		return fmt.Errorf("bucket is nil")
	}
	conf := &s3t.BucketLifecycleConfiguration{}
	for _, r := range l.Rules {
		conf.Rules = append(conf.Rules, r.toSDK())
	}
	_, err := m.api(ctx, *bucket.Key).PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{
		Bucket: bucket.Key, LifecycleConfiguration: conf,
		TransitionDefaultMinimumObjectSize: s3t.TransitionDefaultMinimumObjectSize(l.TransitionDefaultMinimumObjectSize),
	})
	return err
}

// DeleteBucketLifecycle removes every rule.
func (m *Model) DeleteBucketLifecycle(ctx context.Context, bucket *Object) error {
	if bucket == nil || bucket.Key == nil {
		return fmt.Errorf("bucket is nil")
	}
	_, err := m.api(ctx, *bucket.Key).DeleteBucketLifecycle(ctx, &s3.DeleteBucketLifecycleInput{Bucket: bucket.Key})
	return err
}

// BucketCORS reads the rules; nil when the bucket has none.
func (m *Model) BucketCORS(ctx context.Context, bucket *Object) (*CORS, error) {
	if bucket == nil || bucket.Key == nil {
		return nil, fmt.Errorf("bucket is nil")
	}
	out, err := m.api(ctx, *bucket.Key).GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: bucket.Key})
	if err != nil {
		return nil, rulesReadErr("CORS", err, "NoSuchCORSConfiguration")
	}
	if len(out.CORSRules) == 0 {
		return nil, nil
	}
	c := &CORS{}
	for _, r := range out.CORSRules {
		c.CORSRules = append(c.CORSRules, CORSRule{
			ID: aws.ToString(r.ID), AllowedHeaders: r.AllowedHeaders, AllowedMethods: r.AllowedMethods,
			AllowedOrigins: r.AllowedOrigins, ExposeHeaders: r.ExposeHeaders, MaxAgeSeconds: r.MaxAgeSeconds,
		})
	}
	return c, nil
}

// PutBucketCORS replaces the rules.
func (m *Model) PutBucketCORS(ctx context.Context, bucket *Object, c CORS) error {
	if bucket == nil || bucket.Key == nil {
		return fmt.Errorf("bucket is nil")
	}
	conf := &s3t.CORSConfiguration{}
	for _, r := range c.CORSRules {
		conf.CORSRules = append(conf.CORSRules, s3t.CORSRule{
			ID: optional(r.ID), AllowedHeaders: r.AllowedHeaders, AllowedMethods: r.AllowedMethods,
			AllowedOrigins: r.AllowedOrigins, ExposeHeaders: r.ExposeHeaders, MaxAgeSeconds: r.MaxAgeSeconds,
		})
	}
	_, err := m.api(ctx, *bucket.Key).PutBucketCors(ctx, &s3.PutBucketCorsInput{Bucket: bucket.Key, CORSConfiguration: conf})
	return err
}

// DeleteBucketCORS removes every rule.
func (m *Model) DeleteBucketCORS(ctx context.Context, bucket *Object) error {
	if bucket == nil || bucket.Key == nil {
		return fmt.Errorf("bucket is nil")
	}
	_, err := m.api(ctx, *bucket.Key).DeleteBucketCors(ctx, &s3.DeleteBucketCorsInput{Bucket: bucket.Key})
	return err
}

func tagsFromSDK(in []s3t.Tag) (out []LifecycleTag) {
	for _, t := range in {
		out = append(out, LifecycleTag{aws.ToString(t.Key), aws.ToString(t.Value)})
	}
	return out
}

func (t LifecycleTag) toSDK() s3t.Tag {
	return s3t.Tag{Key: aws.String(t.Key), Value: aws.String(t.Value)}
}

func lifecycleFromSDK(r s3t.LifecycleRule) LifecycleRule {
	out := LifecycleRule{ID: aws.ToString(r.ID), Status: string(r.Status)}
	if f := r.Filter; f != nil {
		out.Filter = &LifecycleFilter{Prefix: f.Prefix, ObjectSizeGreaterThan: f.ObjectSizeGreaterThan, ObjectSizeLessThan: f.ObjectSizeLessThan}
		if f.Tag != nil {
			out.Filter.Tag = &tagsFromSDK([]s3t.Tag{*f.Tag})[0]
		}
		if a := f.And; a != nil {
			out.Filter.And = &LifecycleAnd{Prefix: a.Prefix, Tags: tagsFromSDK(a.Tags), ObjectSizeGreaterThan: a.ObjectSizeGreaterThan, ObjectSizeLessThan: a.ObjectSizeLessThan}
		}
	} else {
		//lint:ignore SA1019 a bucket configured the old way still returns it
		out.Prefix = r.Prefix
	}
	for _, t := range r.Transitions {
		out.Transitions = append(out.Transitions, LifecycleTransition{Days: t.Days, Date: t.Date, StorageClass: string(t.StorageClass)})
	}
	if e := r.Expiration; e != nil {
		out.Expiration = &LifecycleExpiration{Days: e.Days, Date: e.Date, ExpiredObjectDeleteMarker: e.ExpiredObjectDeleteMarker}
	}
	for _, t := range r.NoncurrentVersionTransitions {
		out.NoncurrentVersionTransitions = append(out.NoncurrentVersionTransitions, NoncurrentTransition{t.NoncurrentDays, t.NewerNoncurrentVersions, string(t.StorageClass)})
	}
	if e := r.NoncurrentVersionExpiration; e != nil {
		out.NoncurrentVersionExpiration = &NoncurrentExpiration{e.NoncurrentDays, e.NewerNoncurrentVersions}
	}
	if a := r.AbortIncompleteMultipartUpload; a != nil {
		out.AbortIncompleteMultipartUpload = &AbortIncompleteMultipartRule{a.DaysAfterInitiation}
	}
	return out
}

func (r LifecycleRule) toSDK() s3t.LifecycleRule {
	//lint:ignore SA1019 written back only to a bucket that had it
	out := s3t.LifecycleRule{ID: optional(r.ID), Status: s3t.ExpirationStatus(r.Status), Prefix: r.Prefix}
	if f := r.Filter; f != nil {
		out.Filter = &s3t.LifecycleRuleFilter{Prefix: f.Prefix, ObjectSizeGreaterThan: f.ObjectSizeGreaterThan, ObjectSizeLessThan: f.ObjectSizeLessThan}
		if f.Tag != nil {
			t := f.Tag.toSDK()
			out.Filter.Tag = &t
		}
		if a := f.And; a != nil {
			and := &s3t.LifecycleRuleAndOperator{Prefix: a.Prefix, ObjectSizeGreaterThan: a.ObjectSizeGreaterThan, ObjectSizeLessThan: a.ObjectSizeLessThan}
			for _, t := range a.Tags {
				and.Tags = append(and.Tags, t.toSDK())
			}
			out.Filter.And = and
		}
	}
	for _, t := range r.Transitions {
		out.Transitions = append(out.Transitions, s3t.Transition{Days: t.Days, Date: t.Date, StorageClass: s3t.TransitionStorageClass(t.StorageClass)})
	}
	if e := r.Expiration; e != nil {
		out.Expiration = &s3t.LifecycleExpiration{Days: e.Days, Date: e.Date, ExpiredObjectDeleteMarker: e.ExpiredObjectDeleteMarker}
	}
	for _, t := range r.NoncurrentVersionTransitions {
		out.NoncurrentVersionTransitions = append(out.NoncurrentVersionTransitions, s3t.NoncurrentVersionTransition{NoncurrentDays: t.NoncurrentDays, NewerNoncurrentVersions: t.NewerNoncurrentVersions, StorageClass: s3t.TransitionStorageClass(t.StorageClass)})
	}
	if e := r.NoncurrentVersionExpiration; e != nil {
		out.NoncurrentVersionExpiration = &s3t.NoncurrentVersionExpiration{NoncurrentDays: e.NoncurrentDays, NewerNoncurrentVersions: e.NewerNoncurrentVersions}
	}
	if a := r.AbortIncompleteMultipartUpload; a != nil {
		out.AbortIncompleteMultipartUpload = &s3t.AbortIncompleteMultipartUpload{DaysAfterInitiation: a.DaysAfterInitiation}
	}
	return out
}
