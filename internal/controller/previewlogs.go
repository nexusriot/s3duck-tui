package controller

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Log formats the preview recognises and lays out as columns: the access logs
// AWS writes into buckets (S3 server access logs, ALB, CloudFront standard
// logs, CloudTrail) and the combined log format every web server speaks. A
// bucket full of these is the commonest reason to open a preview at all, and
// the raw lines — eighteen space-separated fields with quoted and bracketed
// ones among them — are unreadable at terminal width.
//
// Like the rest of the formatter this is a pure function of the head already
// read; r still toggles back to the raw text.

// logFormat is a recognised log shape.
type logFormat int

const (
	logNone logFormat = iota
	logS3Access
	logALB
	logCloudFront
	logCombined
	logCloudTrail
)

func (f logFormat) String() string {
	switch f {
	case logS3Access:
		return "S3 access log"
	case logALB:
		return "ALB access log"
	case logCloudFront:
		return "CloudFront access log"
	case logCombined:
		return "access log (combined format)"
	case logCloudTrail:
		return "CloudTrail log"
	}
	return "log"
}

// logTokens splits a space-separated log line, keeping a "quoted" or
// [bracketed] field whole and without its delimiters. A backslash escapes the
// next character inside quotes, which is how S3 and ALB write a quote that is
// part of a user agent.
func logTokens(line string) []string {
	var out []string
	i := 0
	for i < len(line) {
		for i < len(line) && line[i] == ' ' {
			i++
		}
		if i >= len(line) {
			break
		}
		switch line[i] {
		case '"':
			var b strings.Builder
			i++
			for i < len(line) && line[i] != '"' {
				if line[i] == '\\' && i+1 < len(line) {
					i++
				}
				b.WriteByte(line[i])
				i++
			}
			i++ // the closing quote, if any
			out = append(out, b.String())
		case '[':
			j := strings.IndexByte(line[i:], ']')
			if j < 0 {
				out = append(out, line[i+1:])
				i = len(line)
				continue
			}
			out = append(out, line[i+1:i+j])
			i += j + 1
		default:
			j := strings.IndexByte(line[i:], ' ')
			if j < 0 {
				out = append(out, line[i:])
				i = len(line)
				continue
			}
			out = append(out, line[i:i+j])
			i += j
		}
	}
	return out
}

var (
	clfTimeRe  = regexp.MustCompile(`^\d{2}/[A-Za-z]{3}/\d{4}:\d{2}:\d{2}:\d{2} [+-]\d{4}$`)
	isoTimeRe  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}`)
	statusRe   = regexp.MustCompile(`^(\d{3}|-)$`)
	albTypes   = map[string]bool{"http": true, "https": true, "h2": true, "grpcs": true, "ws": true, "wss": true}
	s3OpPrefix = []string{"REST.", "WEBSITE.", "BATCH.", "S3.", "SOAP."}
)

// classifyLogLine decides which format a tokenised line is in.
func classifyLogLine(t []string) logFormat {
	switch {
	case len(t) >= 18 && clfTimeRe.MatchString(t[2]) && hasAnyPrefix(t[6], s3OpPrefix):
		return logS3Access
	case len(t) >= 13 && albTypes[t[0]] && isoTimeRe.MatchString(t[1]):
		return logALB
	case len(t) >= 7 && clfTimeRe.MatchString(t[3]) && statusRe.MatchString(t[5]):
		return logCombined
	}
	return logNone
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// splitLogLines splits the head into lines. A head that stopped mid-file almost
// certainly cut its last line in half, so that line is dropped.
func splitLogLines(data []byte, whole bool) []string {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if !whole && !strings.HasSuffix(text, "\n") && len(lines) > 1 {
		lines = lines[:len(lines)-1]
	}
	out := lines[:0]
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// shortPrincipal keeps the readable end of an ARN: the user or role session
// name rather than the account prefix every row shares.
func shortPrincipal(s string) string {
	if !strings.HasPrefix(s, "arn:") {
		return s
	}
	if i := strings.LastIndexByte(s, '/'); i >= 0 && i < len(s)-1 {
		return s[i+1:]
	}
	if i := strings.LastIndexByte(s, ':'); i >= 0 && i < len(s)-1 {
		return s[i+1:]
	}
	return s
}

// statusTally counts the 4xx and 5xx answers for the label.
type statusTally struct{ c4, c5 int }

func (s *statusTally) add(code string) {
	if len(code) == 3 {
		switch code[0] {
		case '4':
			s.c4++
		case '5':
			s.c5++
		}
	}
}

func (s statusTally) String() string {
	var parts []string
	if s.c4 > 0 {
		parts = append(parts, fmt.Sprintf("4xx: %d", s.c4))
	}
	if s.c5 > 0 {
		parts = append(parts, fmt.Sprintf("5xx: %d", s.c5))
	}
	return strings.Join(parts, ", ")
}

// renderLog lays out the head of a log as a table, or reports ok=false when
// it is not one of the formats above. what is the preview label's text.
func renderLog(data []byte, whole bool) (body, what string, ok bool) {
	trimmed := bytes.TrimLeft(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), " \t\r\n")
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return renderCloudTrail(trimmed)
	}
	lines := splitLogLines(data, whole)
	if len(lines) == 0 {
		return "", "", false
	}
	if strings.HasPrefix(lines[0], "#Version:") || strings.HasPrefix(lines[0], "#Fields:") {
		return renderCloudFront(lines)
	}
	format := classifyLogLine(logTokens(lines[0]))
	if format == logNone {
		return "", "", false
	}

	var header []string
	var row func(t []string) ([]string, string)
	switch format {
	case logS3Access:
		header = []string{"Time", "Remote IP", "Requester", "Operation", "Key", "Status", "Error", "Bytes", "ms"}
		row = func(t []string) ([]string, string) {
			return []string{t[2], t[3], shortPrincipal(t[4]), t[6], t[7], t[9], t[10], t[11], t[13]}, t[9]
		}
	case logALB:
		header = []string{"Time", "Client", "Status", "Target", "Request", "Target s", "Sent"}
		row = func(t []string) ([]string, string) {
			return []string{t[1], t[3], t[8], t[9], t[12], t[6], t[11]}, t[8]
		}
	default: // logCombined
		header = []string{"Time", "Client", "Request", "Status", "Bytes", "User agent"}
		row = func(t []string) ([]string, string) {
			ua := ""
			if len(t) > 8 {
				ua = t[8]
			}
			return []string{t[3], t[0], t[4], t[5], t[6], ua}, t[5]
		}
	}

	records := [][]string{header}
	var tally statusTally
	other := 0
	for _, l := range lines {
		t := logTokens(l)
		if classifyLogLine(t) != format {
			other++
			continue
		}
		if len(records) > csvMaxRows {
			continue // counted for the label, not drawn
		}
		cells, status := row(t)
		tally.add(status)
		records = append(records, cells)
	}
	body, rows, ok := renderTable(records)
	if !ok {
		return "", "", false
	}
	what = fmt.Sprintf("%s, %d request(s)", format, rows)
	if s := tally.String(); s != "" {
		what += " · " + s
	}
	if other > 0 {
		what += fmt.Sprintf(" · %d line(s) in another format not shown", other)
	}
	return body, what, true
}

// cloudFrontColumns are the fields worth a column, in display order. A file
// without any of them is shown with every field it has.
var cloudFrontColumns = []string{
	"date", "time", "c-ip", "cs-method", "cs(Host)", "cs-uri-stem", "sc-status",
	"sc-bytes", "x-edge-result-type", "time-taken",
}

// renderCloudFront reads the W3C extended format CloudFront writes: comment
// lines naming the fields, then tab-separated rows.
func renderCloudFront(lines []string) (body, what string, ok bool) {
	var fields []string
	var rows [][]string
	for _, l := range lines {
		if strings.HasPrefix(l, "#Fields:") {
			fields = strings.Fields(strings.TrimPrefix(l, "#Fields:"))
			continue
		}
		if strings.HasPrefix(l, "#") {
			continue
		}
		rows = append(rows, strings.Split(l, "\t"))
	}
	if len(fields) == 0 {
		return "", "", false
	}
	idx := map[string]int{}
	for i, f := range fields {
		idx[f] = i
	}
	var cols []int
	var header []string
	for _, want := range cloudFrontColumns {
		if i, ok := idx[want]; ok {
			cols = append(cols, i)
			header = append(header, want)
		}
	}
	if len(cols) == 0 {
		for i, f := range fields {
			cols = append(cols, i)
			header = append(header, f)
		}
	}
	status := -1
	if i, ok := idx["sc-status"]; ok {
		status = i
	}
	records := [][]string{header}
	var tally statusTally
	for _, r := range rows {
		if len(records) > csvMaxRows {
			break
		}
		cells := make([]string, len(cols))
		for j, c := range cols {
			if c < len(r) {
				cells[j] = r[c]
			}
		}
		if status >= 0 && status < len(r) {
			tally.add(r[status])
		}
		records = append(records, cells)
	}
	body, n, ok := renderTable(records)
	if !ok {
		return "", "", false
	}
	what = fmt.Sprintf("%s, %d request(s)", logCloudFront, n)
	if s := tally.String(); s != "" {
		what += " · " + s
	}
	return body, what, true
}

// cloudTrailRecord is the part of an event the table shows.
type cloudTrailRecord struct {
	EventTime    string `json:"eventTime"`
	EventSource  string `json:"eventSource"`
	EventName    string `json:"eventName"`
	SourceIP     string `json:"sourceIPAddress"`
	ErrorCode    string `json:"errorCode"`
	UserIdentity struct {
		Type           string `json:"type"`
		ARN            string `json:"arn"`
		UserName       string `json:"userName"`
		InvokedBy      string `json:"invokedBy"`
		SessionContext struct {
			SessionIssuer struct {
				UserName string `json:"userName"`
			} `json:"sessionIssuer"`
		} `json:"sessionContext"`
	} `json:"userIdentity"`
}

func (r cloudTrailRecord) principal() string {
	u := r.UserIdentity
	switch {
	case u.ARN != "":
		return shortPrincipal(u.ARN)
	case u.UserName != "":
		return u.UserName
	case u.SessionContext.SessionIssuer.UserName != "":
		return u.SessionContext.SessionIssuer.UserName
	case u.InvokedBy != "":
		return u.InvokedBy
	}
	return u.Type
}

// renderCloudTrail reads {"Records":[…]} token by token, so a head cut
// mid-file still yields every event that arrived whole. A JSON document
// without a Records array of events is not CloudTrail and is left to the
// JSON formatter.
func renderCloudTrail(data []byte) (body, what string, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return "", "", false
	}
	var recs []cloudTrailRecord
	found := false
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			break
		}
		if key, _ := t.(string); key != "Records" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				break
			}
			continue
		}
		if t, err := dec.Token(); err != nil || t != json.Delim('[') {
			return "", "", false
		}
		found = true
		for dec.More() && len(recs) <= csvMaxRows {
			var r cloudTrailRecord
			if err := dec.Decode(&r); err != nil {
				break
			}
			recs = append(recs, r)
		}
		break
	}
	if !found || len(recs) == 0 || recs[0].EventName == "" {
		return "", "", false
	}
	records := [][]string{{"Time", "Source", "Event", "Principal", "Source IP", "Error"}}
	errs := map[string]int{}
	for _, r := range recs {
		if r.ErrorCode != "" {
			errs[r.ErrorCode]++
		}
		records = append(records, []string{
			r.EventTime, strings.TrimSuffix(r.EventSource, ".amazonaws.com"), r.EventName,
			r.principal(), r.SourceIP, r.ErrorCode,
		})
	}
	body, n, ok := renderTable(records)
	if !ok {
		return "", "", false
	}
	what = fmt.Sprintf("%s, %d event(s)", logCloudTrail, n)
	if len(errs) > 0 {
		codes := make([]string, 0, len(errs))
		for c := range errs {
			codes = append(codes, c)
		}
		sort.Slice(codes, func(i, j int) bool {
			if errs[codes[i]] != errs[codes[j]] {
				return errs[codes[i]] > errs[codes[j]]
			}
			return codes[i] < codes[j]
		})
		if len(codes) > 3 {
			codes = codes[:3]
		}
		parts := make([]string, len(codes))
		for i, c := range codes {
			parts[i] = fmt.Sprintf("%s: %d", c, errs[c])
		}
		what += " · errors " + strings.Join(parts, ", ")
	}
	return body, what, true
}
