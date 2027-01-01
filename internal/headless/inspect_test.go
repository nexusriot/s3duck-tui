package headless

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/smithy-go"
)

func TestParseWhen(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	if got, _ := parseWhen("7d", now); !got.Equal(now.Add(-7 * 24 * time.Hour)) {
		t.Errorf("7d: %v", got)
	}
	if got, _ := parseWhen("2025-01-31T12:00:00Z", now); !got.Equal(time.Date(2025, 1, 31, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("rfc3339: %v", got)
	}
	if got, err := parseWhen("2025-01-31", now); err != nil || got.Year() != 2025 || got.Day() != 31 {
		t.Errorf("date: %v %v", got, err)
	}
	if _, err := parseWhen("yesterday", now); err == nil {
		t.Error("yesterday accepted")
	}
}

func TestParseNewFlags(t *testing.T) {
	o, err := parse("find", []string{"s3://b/", "--name", "*.log", "--larger", "1k", "--older=2d", "--json"})
	if err != nil || o.name != "*.log" || len(o.preds) != 2 || o.preds[0].Text != "size:>1024" || !o.json {
		t.Errorf("%+v %v", o, err)
	}
	if _, err := parse("find", []string{"--name", "re:("}); err == nil {
		t.Error("broken regex accepted")
	}
	if _, err := parse("find", []string{"--where", "size:>big"}); err == nil || !strings.Contains(err.Error(), "want bytes") {
		t.Errorf("broken condition: %v", err)
	}
	if _, err := parse("ls", []string{"--name", "x"}); err == nil {
		t.Error("ls accepted --name")
	}
	if _, err := parse("cat", []string{"--json"}); err == nil {
		t.Error("cat accepted --json")
	}
	o, err = parse("du", []string{"-d", "0", "-H"})
	if err != nil || o.depth != 0 || !o.human {
		t.Errorf("%+v %v", o, err)
	}
	if o, _ := parse("du", nil); o.depth != 1 {
		t.Errorf("default depth %d", o.depth)
	}
	if _, err := parse("du", []string{"--depth", "-1"}); err == nil {
		t.Error("negative depth accepted")
	}
}

func TestDuFindStat(t *testing.T) {
	f := newFakeS3(t, "data")
	f.put("data", "top.txt", "12345")
	f.put("data", "logs/a.log", "aaaa")
	f.put("data", "logs/2024/b.log", "bbbbbbbbbb")
	f.put("data", "img/c.png", "cc")
	conf := writeConfig(t, prof("only", f.srv.URL))

	res := run(t, "du", "-c", conf, "s3://data/")
	if res.code != 0 {
		t.Fatalf("du: %+v", res)
	}
	for _, w := range []string{"14          2  s3://data/logs/", "2          1  s3://data/img/", "21          4  s3://data/  (total)"} {
		if !strings.Contains(res.stdout, w) {
			t.Errorf("du lacks %q:\n%s", w, res.stdout)
		}
	}
	res = run(t, "du", "-c", conf, "--json", "--depth", "2", "s3://data/logs")
	var rep duReport
	if err := json.Unmarshal([]byte(res.stdout), &rep); err != nil {
		t.Fatalf("du --json: %v\n%s", err, res.stdout)
	}
	if rep.Total.Size != 14 || rep.Total.Objects != 2 || len(rep.Folders) != 1 || rep.Folders[0].URI != "s3://data/logs/2024/" {
		t.Errorf("du report %+v", rep)
	}

	res = run(t, "find", "-c", conf, "s3://data/", "--name", "*.log", "--larger", "5")
	if res.code != 0 || !strings.Contains(res.stdout, "logs/2024/b.log") || strings.Contains(res.stdout, "a.log") {
		t.Errorf("find: %+v", res)
	}
	res = run(t, "find", "-c", conf, "-q", "--json", "s3://data/", "--smaller", "3")
	var rec lsRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.stdout)), &rec); err != nil || rec.Key != "img/c.png" || *rec.Size != 2 || rec.URI != "s3://data/img/c.png" {
		t.Errorf("find --json: %+v %v\n%s", rec, err, res.stdout)
	}
	res = run(t, "find", "-c", conf, "s3://data/", "--where", "size:4..9 type:file", "--name", "*.*")
	if strings.Count(res.stdout, "\n") != 2 || !strings.Contains(res.stdout, "top.txt") || !strings.Contains(res.stdout, "a.log") {
		t.Errorf("find --where: %+v", res)
	}
	res = run(t, "find", "-c", conf, "s3://data/", "--where", "*.log size:>4", "--smaller", "11")
	if strings.Count(res.stdout, "\n") != 1 || !strings.Contains(res.stdout, "b.log") {
		t.Errorf("find --where with a pattern and --smaller: %+v", res)
	}
	// The fake dates every object 2026-11-01 12:00 UTC.
	res = run(t, "find", "-c", conf, "s3://data/", "--newer", "2026-10-31T00:00:00Z")
	if strings.Count(res.stdout, "\n") != 4 {
		t.Errorf("--newer the day before should match all four:\n%s", res.stdout)
	}
	res = run(t, "find", "-c", conf, "s3://data/", "--older", "2026-10-31T00:00:00Z")
	if res.stdout != "" {
		t.Errorf("--older the day before should match none:\n%s", res.stdout)
	}

	res = run(t, "stat", "-c", conf, "s3://data/top.txt")
	for _, w := range []string{"Size:          5 (5 B)", "Storage class: STANDARD", "tag team:      data"} {
		if !strings.Contains(res.stdout, w) {
			t.Errorf("stat lacks %q:\n%s", w, res.stdout)
		}
	}
	res = run(t, "stat", "-c", conf, "--json", "s3://data/top.txt")
	var st statRecord
	if err := json.Unmarshal([]byte(res.stdout), &st); err != nil || st.Size != 5 || st.Tags["team"] != "data" {
		t.Errorf("stat --json: %+v %v", st, err)
	}
	if res = run(t, "stat", "-c", conf, "s3://data/nope"); res.code != exitFail || !strings.Contains(res.stderr, "no such object") {
		t.Errorf("stat missing: %+v", res)
	}
	if res = run(t, "stat", "-c", conf, "s3://data/logs/"); res.code != exitUsage {
		t.Errorf("stat folder: %+v", res)
	}
}

func TestLsJSON(t *testing.T) {
	f := newFakeS3(t, "data")
	f.put("data", "dir/a.txt", "aaa")
	f.put("data", "b.txt", "b")
	conf := writeConfig(t, prof("only", f.srv.URL))
	res := run(t, "ls", "-c", conf, "--json", "s3://data/")
	lines := strings.Split(strings.TrimSpace(res.stdout), "\n")
	if len(lines) != 2 {
		t.Fatalf("ls --json:\n%s", res.stdout)
	}
	types := map[string]string{}
	for _, l := range lines {
		var r lsRecord
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		types[r.Name] = r.Type
	}
	if types["dir/"] != "folder" || types["b.txt"] != "object" {
		t.Errorf("types %v", types)
	}
	res = run(t, "ls", "-c", conf, "--json")
	if !strings.Contains(res.stdout, `"bucket":"data"`) {
		t.Errorf("bucket json: %s", res.stdout)
	}
}

func TestMv(t *testing.T) {
	f := newFakeS3(t, "data", "other")
	f.put("data", "a.txt", "A")
	f.put("data", "dir/x.txt", "X")
	f.put("data", "dir/y.txt", "Y")
	f.put("other", "moved/y.txt", "KEEP")
	conf := writeConfig(t, prof("only", f.srv.URL))

	if res := run(t, "mv", "-c", conf, "s3://data/a.txt", "s3://other/"); res.code != 0 {
		t.Fatalf("mv: %+v", res)
	}
	if h := f.count("HEAD"); h != 1 {
		t.Errorf("moving one object took %d HEADs, want 1", h)
	}
	if v, ok := f.get("other", "a.txt"); !ok || v != "A" {
		t.Error("object not at destination")
	}
	if _, ok := f.get("data", "a.txt"); ok {
		t.Error("source survived mv")
	}
	res := run(t, "mv", "-c", conf, "-r", "-n", "s3://data/dir/", "s3://other/moved/")
	if res.code != 0 {
		t.Fatalf("mv -r -n: %+v", res)
	}
	if v, _ := f.get("other", "moved/y.txt"); v != "KEEP" {
		t.Errorf("-n replaced an existing object: %q", v)
	}
	if _, ok := f.get("data", "dir/y.txt"); !ok {
		t.Error("a skipped source was deleted")
	}
	if _, ok := f.get("data", "dir/x.txt"); ok {
		t.Error("a moved source survived")
	}
	if res := run(t, "mv", "-c", conf, "s3://data/dir/y.txt", "local.txt"); res.code != exitUsage {
		t.Errorf("mv to local: %+v", res)
	}
	ro := writeConfig(t, prof("ro", f.srv.URL, "read_only", true))
	if res := run(t, "mv", "-c", ro, "s3://data/dir/y.txt", "s3://other/"); res.code != exitFail || !strings.Contains(res.stderr, "read-only") {
		t.Errorf("read-only mv: %+v", res)
	}
	if res := run(t, "mv", "-c", conf, "-r", "s3://data/", "s3://other/x/"); res.code != exitFail {
		t.Errorf("mv bucket root: %+v", res)
	}
}

func TestDeniedReasonNamesTheAction(t *testing.T) {
	err := &smithy.OperationError{ServiceID: "S3", OperationName: "GetObject", Err: &smithy.GenericAPIError{
		Code:    "AccessDenied",
		Message: `User: arn:aws:iam::1:user/a is not authorized to perform: s3:GetObject on resource: "arn:aws:s3:::b/k" because no identity-based policy allows the s3:GetObject action`,
	}}
	got := explain(err)
	if !strings.Contains(got, "access denied (needs s3:GetObject; because no identity-based policy allows") {
		t.Errorf("explain: %q", got)
	}
	plain := &smithy.OperationError{ServiceID: "S3", OperationName: "PutObject", Err: &smithy.GenericAPIError{Code: "AccessDenied"}}
	if got := explain(plain); got != "access denied (needs s3:PutObject)" {
		t.Errorf("explain plain: %q", got)
	}
}
