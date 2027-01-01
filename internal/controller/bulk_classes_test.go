package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/nexusriot/s3duck-tui/internal/model"
)

// The classes come from the folder's fresh listing, never from a marked row.
func TestBulkTargetsReportsListedClasses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<ListBucketResult><KeyCount>2</KeyCount><IsTruncated>false</IsTruncated>`+
			`<Contents><Key>d/a</Key><Size>1</Size><StorageClass>GLACIER</StorageClass></Contents>`+
			`<Contents><Key>d/b</Key><Size>1</Size></Contents></ListBucketResult>`)
	}))
	defer srv.Close()
	region := "us-east-1"
	m, err := model.NewModel(model.NewConfig(srv.URL, &region, "AKIDEXAMPLE", "secret", "", true, 0))
	if err != nil {
		t.Fatal(err)
	}
	folder, file := "d/", "f"
	classes := map[string]string{}
	keys, err := bulkTargets(context.Background(), m, model.BucketObject("b"), []*model.Object{
		{FullPath: &file, Ot: model.File}, {FullPath: &folder, Ot: model.Folder},
	}, "", classes)
	if err != nil || !reflect.DeepEqual(keys, []string{"f", "d/a", "d/b"}) {
		t.Errorf("keys %v, %v", keys, err)
	}
	if !reflect.DeepEqual(classes, map[string]string{"d/a": "GLACIER"}) {
		t.Errorf("classes %v", classes)
	}
}
