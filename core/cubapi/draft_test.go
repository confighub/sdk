// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

func TestLinkHasPending(t *testing.T) {
	for _, tc := range []struct {
		name string
		link goclientnew.Link
		head int64
		want bool
	}{
		{"level", goclientnew.Link{UpstreamLastMergedRevisionNum: 3}, 3, false},
		{"behind", goclientnew.Link{UpstreamLastMergedRevisionNum: 3}, 5, true},
		{"taken above", goclientnew.Link{UpstreamLastMergedRevisionNum: 3, UpstreamMergedAbove: []int64{4, 5}}, 5, false},
		{"skipped above", goclientnew.Link{UpstreamLastMergedRevisionNum: 3,
			UpstreamSkipped: []goclientnew.LinkSkippedRevisions{{FromRevisionNum: 4, ToRevisionNum: 5}}}, 5, false},
		{"one left", goclientnew.Link{UpstreamLastMergedRevisionNum: 3, UpstreamMergedAbove: []int64{5}}, 5, true},
	} {
		if got := linkHasPending(&tc.link, tc.head); got != tc.want {
			t.Errorf("%s: linkHasPending = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestValidateDraftName(t *testing.T) {
	for _, name := range []string{"memory", "raise-web-memory", "v2"} {
		if err := ValidateDraftName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []string{"", "-x", "x-", "Upper", "a/b", "a_b"} {
		if err := ValidateDraftName(name); err == nil {
			t.Errorf("%q: want an error", name)
		}
	}
}

func TestDraftNames(t *testing.T) {
	if got := DraftSpaceSlug("acme-base", "fix"); got != "acme-base-draft-fix" {
		t.Errorf("DraftSpaceSlug = %q", got)
	}
	if got := draftVariantLabel("base", "fix"); got != "base-draft-fix" {
		t.Errorf("draftVariantLabel = %q", got)
	}
	if got := draftVariantLabel("", "fix"); got != "draft-fix" {
		t.Errorf("draftVariantLabel with no variant = %q", got)
	}
}

func TestLandingChanges(t *testing.T) {
	guarded := goclientnew.PathAnnotationList{{
		PathAnnotationMap: map[string]goclientnew.PathAnnotations{"spec.replicas": {"Guard": {"Scale": "Manual"}}},
	}}
	empty := goclientnew.PathAnnotationList{}
	for _, tc := range []struct {
		name          string
		before, after goclientnew.Unit
		want          bool
	}{
		{"same data, no guards", goclientnew.Unit{DataHash: "a"}, goclientnew.Unit{DataHash: "a"}, false},
		{"same data, no guards either way", goclientnew.Unit{DataHash: "a"}, goclientnew.Unit{DataHash: "a", PathAnnotations: &empty}, false},
		{"data changes", goclientnew.Unit{DataHash: "a"}, goclientnew.Unit{DataHash: "b"}, true},
		{"a guard lands", goclientnew.Unit{DataHash: "a"}, goclientnew.Unit{DataHash: "a", PathAnnotations: &guarded}, true},
		{"a guard is removed", goclientnew.Unit{DataHash: "a", PathAnnotations: &guarded}, goclientnew.Unit{DataHash: "a"}, true},
		{"the same guard", goclientnew.Unit{DataHash: "a", PathAnnotations: &guarded}, goclientnew.Unit{DataHash: "a", PathAnnotations: &guarded}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := landingChanges(&tc.before, &tc.after); got != tc.want {
				t.Errorf("landingChanges = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestCloseDraftChangeSetUnsettled checks that a close the server refuses with a 409, because the
// triggers and link resolves that follow the landing had not finished, leaves the change set open
// and names each unit still waiting, rather than failing the landing.
func TestCloseDraftChangeSetUnsettled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.URL.Path != "/api/unit" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"Error":{"Message":"cannot close change set 'draft-web' yet","Status":409,"Type":"Conflict",` +
			`"ErrorMetadata":{"Items":[{"Item":"web","Description":"1 Link resolve(s) queued"}]}}}`))
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(ClientOptions{ServerURL: srv.URL, Token: "t"})
	if err != nil {
		t.Fatalf("client: %v", err)
	}

	result := &DraftLandResult{}
	cs := &goclientnew.ChangeSet{ChangeSetID: uuid.New(), Slug: "draft-web"}
	if err := closeDraftChangeSet(context.Background(), c, cs, "", result); err != nil {
		t.Fatalf("closeDraftChangeSet: %v", err)
	}
	if result.Closed {
		t.Errorf("the change set should be left open")
	}
	if result.CloseError != "cannot close change set 'draft-web' yet" {
		t.Errorf("CloseError = %q", result.CloseError)
	}
	if len(result.Unsettled) != 1 || result.Unsettled[0] != "web: 1 Link resolve(s) queued" {
		t.Errorf("Unsettled = %q", result.Unsettled)
	}
}

func TestDraftNotReadyError(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  DraftNotReadyError
		want []string
		not  []string
	}{
		{"behind", DraftNotReadyError{Draft: "d", Behind: []string{"app: syncing would change it"}},
			[]string{"app: syncing would change it", `"cub draft sync"`}, []string{"conflicts outstanding", "holds the original"}},
		{"conflicted", DraftNotReadyError{Draft: "d", Conflicted: []string{"app: Guarded at spec.replicas"}},
			[]string{"app: Guarded at spec.replicas", `"cub unit conflicts"`}, []string{"cub draft sync"}},
		{"both, held", DraftNotReadyError{Draft: "d", Behind: []string{"a: x"}, Conflicted: []string{"b: y"}, HeldIn: "draft-d"},
			[]string{"a: x", "b: y", "resolve the conflicts", "change set draft-d now holds"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.err.Error()
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("%q does not contain %q", got, want)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(got, not) {
					t.Errorf("%q contains %q", got, not)
				}
			}
		})
	}
}

func TestDescribeConflicts(t *testing.T) {
	conflicts := goclientnew.MutationConflictList{
		{Reason: "Guarded", Path: "spec.replicas"},
		{Reason: "Guarded", Path: "spec.replicas"},
		{Reason: "ProtectedPath", Path: "metadata.labels.a"},
		{Reason: "Subtracted"},
	}
	if got, want := describeConflicts(conflicts), "Guarded at spec.replicas, ProtectedPath at metadata.labels.a, Subtracted"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
