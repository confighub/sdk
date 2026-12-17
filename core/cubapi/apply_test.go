// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// applyServer answers an upload with units, the results of its Units, and records the request.
func applyServer(t *testing.T, units string) (*Client, *goclientnew.UploadRequest) {
	t.Helper()
	var req goclientnew.UploadRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || strings.TrimPrefix(r.URL.Path, "/api") != "/upload" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &req); err != nil {
			t.Errorf("upload request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"Components":[{"Spaces":[{"SpaceSlug":"policy","Units":[%s]}]}]}`, units)
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(ClientOptions{ServerURL: srv.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	return c, &req
}

type testDocument struct {
	EntityType string `json:"EntityType"`
	Slug       string `json:"Slug"`
}

// ApplyEntities sends its documents as one partial upload into the Space, under its source, and
// returns what became of each entity.
func TestApplyEntities(t *testing.T) {
	c, req := applyServer(t, `
		{"Role":"BackingUnit","Action":"Adopt","Entity":{"EntityType":"Trigger","Slug":"a","EntityID":"11111111-1111-1111-1111-111111111111","Action":"Update"}},
		{"Role":"BackingUnit","Action":"Create","Entity":{"EntityType":"Trigger","Slug":"b","EntityID":"22222222-2222-2222-2222-222222222222","Action":"Create"}}`)
	results, err := ApplyEntities(context.Background(), c, ApplyRequest{
		Space: "policy", Source: "guardrails-test", Client: "test", Description: "Install",
		Documents: []any{testDocument{"Trigger", "a"}, testDocument{"Trigger", "b"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].Slug != "a" || results[1].EntityID == nil {
		t.Errorf("results = %+v", results)
	}
	if !req.Partial || len(req.Components) != 1 || req.Components[0].Space != "policy" ||
		req.Components[0].SourceName != "guardrails-test" || req.Components[0].Name != "" {
		t.Errorf("request = %+v", req)
	}
	want := "---\nEntityType: Trigger\nSlug: a\n---\nEntityType: Trigger\nSlug: b\n"
	if len(req.Files) != 1 || req.Files[0].Content != want {
		t.Errorf("files = %+v, want one holding %q", req.Files, want)
	}
}

// An entity the upload did not write is an error naming it, whether its backing Unit was refused,
// its entity was, its Triggers had not finished, or one it names was not written.
func TestApplyEntitiesReportsEntitiesNotWritten(t *testing.T) {
	c, _ := applyServer(t, `
		{"Slug":"ida","Error":{"Message":"unit refused"},"Entity":{"EntityType":"Trigger","Slug":"a"}},
		{"Slug":"idb","Entity":{"EntityType":"Trigger","Slug":"b","Error":{"Message":"entity refused"}}},
		{"Slug":"idc","Entity":{"EntityType":"Trigger","Slug":"c","Action":"Pending"}},
		{"Slug":"idd","Entity":{"EntityType":"Trigger","Slug":"d","Action":"Skipped"}},
		{"Slug":"ide","Entity":{"EntityType":"Trigger","Slug":"e","Action":"Unchanged"}}`)
	docs := []any{}
	for _, slug := range []string{"a", "b", "c", "d", "e"} {
		docs = append(docs, testDocument{"Trigger", slug})
	}
	results, err := ApplyEntities(context.Background(), c, ApplyRequest{Space: "policy", Source: "s", Documents: docs})
	if len(results) != 5 {
		t.Errorf("results = %+v, want all five", results)
	}
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"Trigger a: its backing Unit ida: unit refused", "Trigger b: entity refused",
		"Trigger c: the Triggers of its backing Unit idc had not finished", "Trigger d: an entity it names was not written"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "Trigger e") {
		t.Errorf("error %q names e, which is unchanged", err)
	}
}

// A document the server reports nothing for is an error.
func TestApplyEntitiesReportsAMissingResult(t *testing.T) {
	c, _ := applyServer(t, `{"Entity":{"EntityType":"Trigger","Slug":"a","Action":"Update"}}`)
	_, err := ApplyEntities(context.Background(), c, ApplyRequest{Space: "policy", Source: "s",
		Documents: []any{testDocument{"Trigger", "a"}, testDocument{"Trigger", "b"}}})
	if err == nil || !strings.Contains(err.Error(), "reported 1 of the 2 documents") {
		t.Errorf("err = %v", err)
	}
}
