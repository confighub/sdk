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
	"net/url"
	"strings"
	"sync"
	"testing"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
)

const testHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// hashServer serves a dry-run create that returns testHash, a Space with space's trigger
// selection, and lists that return one entity. It records the slug of each create and the query of
// each list.
func hashServer(t *testing.T, space string) (*Client, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost:
			if r.URL.Query().Get("dry_run") != "true" {
				t.Errorf("a create to hash a description is not a dry run: %s", r.URL)
			}
			body, _ := io.ReadAll(r.Body)
			var created map[string]any
			_ = json.Unmarshal(body, &created)
			requests = append(requests, fmt.Sprintf("create %s", created["Slug"]))
			created["Hash"] = testHash
			_ = json.NewEncoder(w).Encode(created)
		case r.Method == http.MethodGet && path == "/space":
			requests = append(requests, "space "+r.URL.Query().Get("where"))
			_, _ = fmt.Fprintf(w, `[{"Space":%s}]`, space)
		case r.Method == http.MethodGet:
			entityType := strings.TrimPrefix(path, "/")
			requests = append(requests, fmt.Sprintf("list %s %s", entityType, listQuery(r.URL.Query())))
			_, _ = fmt.Fprintf(w, `[{%q:{"Slug":"found","Hash":%q}}]`, strings.ToUpper(entityType[:1])+entityType[1:], testHash)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(ClientOptions{ServerURL: srv.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	return c, &requests
}

// listQuery is the where, filter and include_hidden of a list, those set.
func listQuery(query url.Values) string {
	var parts []string
	for _, name := range []string{"where", "filter", "include_hidden"} {
		if value := query.Get(name); value != "" {
			parts = append(parts, name+"="+value)
		}
	}
	return strings.Join(parts, " ")
}

// A description is hashed by a dry-run create under a Slug of its own, so one named after an
// existing entity is not refused as a duplicate, and the entities with the Hash are listed.
func TestFindInvocations(t *testing.T) {
	c, requests := hashServer(t, `{}`)
	spaceID := uuid.New()
	found, err := FindInvocations(context.Background(), c, goclientnew.Invocation{SpaceID: spaceID, Slug: "existing"}, &spaceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].Slug != "found" {
		t.Fatalf("found %v, want the one listed", found)
	}
	if len(*requests) != 2 || !strings.HasPrefix((*requests)[0], "create hash-") {
		t.Fatalf("requests %q, want a dry-run create under a probe slug, then a list", *requests)
	}
	want := fmt.Sprintf("list invocation where=Hash = '%s' AND SpaceID = '%s'", testHash, spaceID)
	if (*requests)[1] != want {
		t.Errorf("list %q, want %q", (*requests)[1], want)
	}
}

// Without a Space, every Space the caller can view is searched.
func TestFindFiltersByHash_EverySpace(t *testing.T) {
	c, requests := hashServer(t, `{}`)
	if _, err := FindFiltersByHash(context.Background(), c, testHash, nil); err != nil {
		t.Fatal(err)
	}
	want := []string{fmt.Sprintf("list filter where=Hash = '%s'", testHash)}
	if strings.Join(*requests, "|") != strings.Join(want, "|") {
		t.Errorf("requests %q, want %q", *requests, want)
	}
}

// A Trigger is found for a Space as the Space selects its Triggers.
func TestFindTriggersByHash_AsTheSpaceSelects(t *testing.T) {
	spaceID, filterID := uuid.New(), uuid.New()
	hashTerm := fmt.Sprintf("Hash = '%s'", testHash)
	for name, tc := range map[string]struct {
		space string
		want  string
	}{
		"the Triggers in it, hidden or not, when it selects none": {
			space: `{}`,
			want:  fmt.Sprintf("list trigger where=%s AND SpaceID = '%s' include_hidden=*", hashTerm, spaceID),
		},
		"with its WhereTrigger": {
			space: `{"WhereTrigger":"Space.Labels.policy = 'base'"}`,
			want:  fmt.Sprintf("list trigger where=%s AND Space.Labels.policy = 'base'", hashTerm),
		},
		"with its TriggerFilterID": {
			space: fmt.Sprintf(`{"TriggerFilterID":%q}`, filterID),
			want:  fmt.Sprintf("list trigger where=%s filter=%s", hashTerm, filterID),
		},
		"with both": {
			space: fmt.Sprintf(`{"WhereTrigger":"Event = 'Mutation'","TriggerFilterID":%q}`, filterID),
			want:  fmt.Sprintf("list trigger where=%s AND Event = 'Mutation' filter=%s", hashTerm, filterID),
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, requests := hashServer(t, tc.space)
			found, err := FindTriggersByHash(context.Background(), c, testHash, &spaceID)
			if err != nil {
				t.Fatal(err)
			}
			if len(found) != 1 {
				t.Fatalf("found %d Triggers, want 1", len(found))
			}
			want := []string{fmt.Sprintf("space SpaceID = '%s'", spaceID), tc.want}
			if strings.Join(*requests, "|") != strings.Join(want, "|") {
				t.Errorf("requests\n %q\nwant\n %q", *requests, want)
			}
		})
	}
}

func TestFindByHash_RefusesNoHash(t *testing.T) {
	c, requests := hashServer(t, `{}`)
	if _, err := FindTriggersByHash(context.Background(), c, "", nil); err == nil {
		t.Error("finding by an empty Hash succeeds")
	}
	if len(*requests) != 0 {
		t.Errorf("requests %q, want none", *requests)
	}
}
