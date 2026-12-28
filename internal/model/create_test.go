package model

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// condServer is a bucket in memory. refuse makes it answer 501 to any use
// of If-None-Match.
type condServer struct {
	mu     sync.Mutex
	refuse bool
	objs   map[string][]byte
	parts  map[string][]byte
	log    []string
}

func (s *condServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/b/")
	q := r.URL.Query()
	cond := r.Header.Get("If-None-Match") == "*"
	s.log = append(s.log, fmt.Sprintf("%s cond=%v", r.Method, cond))
	fail := func(status int, code string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, `<Error><Code>%s</Code><Message>no</Message></Error>`, code)
	}
	w.Header().Set("ETag", `"e"`)
	checked := func() bool {
		if cond && s.refuse {
			fail(501, "NotImplemented")
			return false
		}
		if _, taken := s.objs[key]; cond && taken {
			fail(412, "PreconditionFailed")
			return false
		}
		return true
	}
	switch {
	case r.Method == http.MethodHead:
		if _, ok := s.objs[key]; !ok {
			w.WriteHeader(404)
		}
	case r.Method == http.MethodPost && q.Has("uploads"):
		s.parts = map[string][]byte{}
		fmt.Fprint(w, `<InitiateMultipartUploadResult><UploadId>u</UploadId></InitiateMultipartUploadResult>`)
	case r.Method == http.MethodPut && q.Has("partNumber"):
		s.parts[q.Get("partNumber")] = body
	case r.Method == http.MethodGet && q.Has("uploadId"):
		fmt.Fprint(w, `<ListPartsResult><IsTruncated>false</IsTruncated>`)
		for i := 1; i <= len(s.parts); i++ {
			fmt.Fprintf(w, `<Part><PartNumber>%d</PartNumber><ETag>"e"</ETag></Part>`, i)
		}
		fmt.Fprint(w, `</ListPartsResult>`)
	case r.Method == http.MethodPost && q.Has("uploadId"):
		if checked() {
			var all []byte
			for i := 1; i <= bytes.Count(body, []byte("<Part>")); i++ {
				all = append(all, s.parts[fmt.Sprint(i)]...)
			}
			s.objs[key] = all
			fmt.Fprint(w, `<CompleteMultipartUploadResult><ETag>"e"</ETag></CompleteMultipartUploadResult>`)
		}
	case r.Method == http.MethodPut:
		if checked() {
			s.objs[key] = body
		}
	case r.Method == http.MethodDelete:
		s.log = append(s.log, "abort")
		w.WriteHeader(204)
	}
}

func condModel(t *testing.T, refuse bool, taken ...string) (*Model, *condServer) {
	t.Helper()
	s := &condServer{refuse: refuse, objs: map[string][]byte{}}
	for _, k := range taken {
		s.objs[k] = []byte("theirs")
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	region := "us-east-1"
	m, err := NewModel(NewConfig(srv.URL, &region, "k", "s", "", true, 0))
	if err != nil {
		t.Fatal(err)
	}
	return m, s
}

// Each way of creating, in a small and a multipart size, against an endpoint
// with conditional writes and one without.
func TestCreateNeverReplaces(t *testing.T) {
	ctx, b := context.Background(), BucketObject("b")
	for _, refuse := range []bool{false, true} {
		for _, size := range []int{5, streamPartSize + 100} {
			data := bytes.Repeat([]byte("0123456789abcdef"), size/16+1)[:size]
			file := filepath.Join(t.TempDir(), "f")
			if err := os.WriteFile(file, data, 0o600); err != nil {
				t.Fatal(err)
			}
			for name, create := range map[string]func(m *Model, key string) error{
				"CreateFile":   func(m *Model, key string) error { return m.CreateFile(ctx, file, key, b, nil) },
				"CreateReader": func(m *Model, key string) error { return m.CreateReader(ctx, bytes.NewReader(data), key, b) },
				"CreateBytes":  func(m *Model, key string) error { return m.CreateBytes(ctx, b, key, data, ObjectContent{}) },
			} {
				t.Run(fmt.Sprintf("%s/refuse=%v/%d", name, refuse, size), func(t *testing.T) {
					m, s := condModel(t, refuse, "taken")
					if err := create(m, "new"); err != nil {
						t.Fatalf("creating a free key: %v\n%v", err, s.log)
					}
					if !bytes.Equal(s.objs["new"], data) {
						t.Errorf("stored %d bytes, want %d", len(s.objs["new"]), len(data))
					}
					if err := create(m, "taken"); !errors.Is(err, ErrExists) {
						t.Errorf("a taken key: %v, want ErrExists", err)
					}
					if string(s.objs["taken"]) != "theirs" {
						t.Error("the existing object was replaced")
					}
				})
			}
		}
	}
}

// The endpoint is asked about conditional writes once.
func TestCreateRemembersARefusal(t *testing.T) {
	m, s := condModel(t, true)
	for i := range 3 {
		if err := m.CreateBytes(context.Background(), BucketObject("b"), fmt.Sprint(i), []byte("x"), ObjectContent{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(strings.Join(s.log, ","), "cond=true"); n != 1 {
		t.Errorf("%d conditional requests, want 1: %v", n, s.log)
	}
}
