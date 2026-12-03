package controller

import (
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
)

const s3AccessLine = `79a59df900b949e55d96a1e698fbacedfd6e09d98eacf8f8d5218e7cd47ef2be awsexamplebucket1 [06/Feb/2019:00:00:38 +0000] 192.0.2.3 arn:aws:iam::123456789012:user/alice 3E57427F3EXAMPLE REST.GET.OBJECT photos/cat.jpg "GET /awsexamplebucket1/photos/cat.jpg HTTP/1.1" 200 - 113 113 7 6 "-" "S3Console/0.4 \"quoted\"" - s9lzHYrFp76ZVxRcpX9+5cjAnEH2ROuNkd2BHfIa6UkFVdtjf5mKR3/eTPFvsiP/XV/VLi31234= SigV4 ECDHE-RSA-AES128-GCM-SHA256 AuthHeader awsexamplebucket1.s3.us-west-1.amazonaws.com TLSV1.2 - -`

const s3DeniedLine = `79a5 awsexamplebucket1 [06/Feb/2019:00:01:00 +0000] 192.0.2.4 - 3E57427F3EXAMPLF REST.PUT.OBJECT secret.txt "PUT /awsexamplebucket1/secret.txt HTTP/1.1" 403 AccessDenied 243 - 5 - "-" "curl/8" - id= SigV4 x AuthHeader host TLSV1.2 - -`

func TestLogTokensKeepsQuotedAndBracketedFields(t *testing.T) {
	got := logTokens(`a [b c] "d \"e\" f" g`)
	want := []string{"a", "b c", `d "e" f`, "g"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q", got)
	}
	if got := logTokens(`x "unterminated`); len(got) != 2 || got[1] != "unterminated" {
		t.Errorf("unterminated quote: %q", got)
	}
}

func TestRenderS3AccessLog(t *testing.T) {
	data := []byte(s3AccessLine + "\n" + s3DeniedLine + "\n")
	body, what, ok := renderLog(data, true)
	if !ok {
		t.Fatal("not recognised")
	}
	for _, w := range []string{"S3 access log, 2 request(s)", "4xx: 1"} {
		if !strings.Contains(what, w) {
			t.Errorf("label %q lacks %q", what, w)
		}
	}
	for _, w := range []string{"REST.GET.OBJECT", "photos/cat.jpg", "alice", "AccessDenied", "Requester"} {
		if !strings.Contains(body, w) {
			t.Errorf("body lacks %q:\n%s", w, body)
		}
	}
	if strings.Contains(body, "123456789012") {
		t.Error("requester ARN not shortened")
	}
}

func TestRenderS3AccessLogDropsTheCutLine(t *testing.T) {
	data := []byte(s3AccessLine + "\n" + s3DeniedLine[:60])
	_, what, ok := renderLog(data, false)
	if !ok || !strings.Contains(what, "1 request(s)") || strings.Contains(what, "another format") {
		t.Errorf("ok %v label %q", ok, what)
	}
}

func TestRenderALBLog(t *testing.T) {
	line := `https 2018-07-02T22:23:00.186641Z app/my-loadbalancer/50dc6c495c0c9188 192.168.131.39:2817 10.0.0.1:80 0.086 0.048 0.037 502 200 0 57 "GET https://www.example.com:443/ HTTP/1.1" "curl/7.46.0" ECDHE-RSA-AES128-GCM-SHA256 TLSv1.2 arn:aws:elasticloadbalancing:us-east-2:123456789012:targetgroup/my-targets/73e2d6bc24d8a067 "Root=1-58337281-1d84f3d73c47ec4e58577259" "www.example.com" "arn:aws:acm:us-east-2:123456789012:certificate/12345678" 1 2018-07-02T22:22:48.364000Z "authenticate,forward" "-" "-" "10.0.0.1:80" "200" "-" "-"`
	body, what, ok := renderLog([]byte(line+"\n"), true)
	if !ok || !strings.Contains(what, "ALB access log, 1 request(s)") || !strings.Contains(what, "5xx: 1") {
		t.Fatalf("ok %v label %q", ok, what)
	}
	if !strings.Contains(body, "GET https://www.example.com") {
		t.Errorf("body:\n%s", body)
	}
}

func TestRenderCombinedLog(t *testing.T) {
	data := `203.0.113.9 - - [10/Oct/2000:13:55:36 -0700] "GET /apache_pb.gif HTTP/1.0" 200 2326 "http://www.example.com/start.html" "Mozilla/4.08"
203.0.113.9 - - [10/Oct/2000:13:55:37 -0700] "GET /missing HTTP/1.0" 404 0 "-" "Mozilla/4.08"
not a log line at all
`
	_, what, ok := renderLog([]byte(data), true)
	if !ok {
		t.Fatal("not recognised")
	}
	for _, w := range []string{"combined format", "2 request(s)", "4xx: 1", "1 line(s) in another format"} {
		if !strings.Contains(what, w) {
			t.Errorf("label %q lacks %q", what, w)
		}
	}
}

func TestRenderCloudFrontLog(t *testing.T) {
	data := "#Version: 1.0\n#Fields: date time x-edge-location sc-bytes c-ip cs-method cs(Host) cs-uri-stem sc-status\n" +
		"2019-12-04\t21:02:31\tLAX1\t392\t192.0.2.100\tGET\td111111abcdef8.cloudfront.net\t/index.html\t200\n" +
		"2019-12-04\t21:02:32\tLAX1\t392\t192.0.2.100\tGET\td111111abcdef8.cloudfront.net\t/nope\t503\n"
	body, what, ok := renderLog([]byte(data), true)
	if !ok || !strings.Contains(what, "CloudFront access log, 2 request(s)") || !strings.Contains(what, "5xx: 1") {
		t.Fatalf("ok %v label %q", ok, what)
	}
	if strings.Contains(body, "LAX1") {
		t.Error("an uninteresting field was shown")
	}
	if !strings.Contains(body, "/index.html") {
		t.Errorf("body:\n%s", body)
	}
}

func TestRenderCloudTrailTruncated(t *testing.T) {
	full := `{"Records":[{"eventTime":"2024-01-01T00:00:00Z","eventSource":"s3.amazonaws.com","eventName":"GetObject","sourceIPAddress":"1.2.3.4","userIdentity":{"type":"IAMUser","arn":"arn:aws:iam::1:user/bob"}},` +
		`{"eventTime":"2024-01-01T00:00:01Z","eventSource":"iam.amazonaws.com","eventName":"CreateUser","errorCode":"AccessDenied","userIdentity":{"type":"AssumedRole","sessionContext":{"sessionIssuer":{"userName":"deployer"}}}},` +
		`{"eventTime":"2024-01-01T00:00:02Z","eventName":"Cut`
	body, what, ok := renderLog([]byte(full), false)
	if !ok {
		t.Fatal("not recognised")
	}
	if !strings.Contains(what, "CloudTrail log, 2 event(s)") || !strings.Contains(what, "AccessDenied: 1") {
		t.Errorf("label %q", what)
	}
	for _, w := range []string{"GetObject", "bob", "deployer", "iam", "CreateUser"} {
		if !strings.Contains(body, w) {
			t.Errorf("body lacks %q:\n%s", w, body)
		}
	}
}

func TestPlainJSONIsNotCloudTrail(t *testing.T) {
	for _, doc := range []string{`{"a":1}`, `{"Records":[{"x":1}]}`, `{"Records":5}`} {
		if _, _, ok := renderLog([]byte(doc), true); ok {
			t.Errorf("%s taken for CloudTrail", doc)
		}
	}
	out := renderPreview(previewInput{key: "x.json", data: []byte(`{"a":1}`), whole: true})
	if !strings.Contains(out.label, "JSON") {
		t.Errorf("label %q", out.label)
	}
}

func TestRenderPreviewDecodesAndFormatsGzippedLog(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write([]byte(s3AccessLine + "\n"))
	zw.Close()
	out := renderPreview(previewInput{key: "logs/2019-02-06-00-00-38-ABC", data: buf.Bytes(), whole: true})
	if !strings.Contains(out.label, "gzip") || !strings.Contains(out.label, "S3 access log") {
		t.Errorf("label %q", out.label)
	}
	if out.raw == "" {
		t.Error("no raw text to toggle to")
	}
}

func TestOrdinaryTextIsNotALog(t *testing.T) {
	for _, s := range []string{"hello world\n", "[INFO] started\n", "a b c d e f g h\n"} {
		if _, _, ok := renderLog([]byte(s), true); ok {
			t.Errorf("%q taken for a log", s)
		}
	}
}
