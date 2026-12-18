// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package write

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/confighub/sdk/core/cubapi"
)

const (
	editedUnitID  = "11111111-1111-1111-1111-111111111111"
	createdUnitID = "22222222-2222-2222-2222-222222222222"
	spaceID       = "33333333-3333-3333-3333-333333333333"
)

// fakeValidationServer answers the reads AwaitValidation makes: the Units written, of which
// frontend awaits its Triggers on the first read; the listing of Units awaiting their Triggers
// again; the Revision before the write; and, for frontend once a resolve has written it again
// (resolvedHead), the Revision the write left it at.
type fakeValidationServer struct {
	mu           sync.Mutex
	unitReads    int
	revisionQry  []string
	resolvedHead int64
	// failBefore fails the read of the Revisions before the write.
	failBefore bool
}

func (s *fakeValidationServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	where := r.URL.Query().Get("where")
	switch {
	case strings.HasSuffix(r.URL.Path, "/unit") && strings.Contains(where, "awaiting/triggers"):
		encode(w, []map[string]any{})
	case strings.HasSuffix(r.URL.Path, "/unit"):
		s.unitReads++
		edited := map[string]any{"UnitID": editedUnitID, "SpaceID": spaceID, "Slug": "frontend", "HeadRevisionNum": 6}
		created := map[string]any{"UnitID": createdUnitID, "SpaceID": spaceID, "Slug": "frontend-pdb", "HeadRevisionNum": 1,
			"ValidationWarnings": map[string]bool{"policy/pdb-min/vet-cel": true}}
		if s.unitReads == 1 {
			edited["ValidationErrors"] = map[string]bool{cubapi.AwaitingTriggersGate: true}
		} else {
			edited["ValidationErrors"] = map[string]bool{"policy/no-root/vet-cel": true}
			edited["ValidationWarnings"] = map[string]bool{"policy/label-value/vet-cel": true, "policy/probes/vet-cel": true}
			edited["ValidationResults"] = map[string]any{
				"policy/label-value/vet-cel": []map[string]any{{"Index": 0, "Passed": false,
					"Issues": []map[string]string{{"Identifier": "label-value", "Message": "app.kubernetes.io/part-of has spaces"}}}},
			}
			if s.resolvedHead > 0 {
				edited["HeadRevisionNum"] = s.resolvedHead
				edited["Conflicts"] = []map[string]any{
					{"Reason": "Guarded", "Path": "metadata.labels.team"},
					{"Reason": "Guarded", "Path": "spec.replicas"},
				}
			}
		}
		encode(w, []map[string]any{{"Unit": edited}, {"Unit": created}})
	case strings.HasSuffix(r.URL.Path, "/unit/"+editedUnitID+"/revision"):
		// The Revision the write left frontend at already held the older conflict.
		s.revisionQry = append(s.revisionQry, r.URL.Path+"?"+where)
		encode(w, []map[string]any{{"Revision": map[string]any{
			"RevisionNum": 6, "Conflicts": []map[string]any{{"Reason": "Guarded", "Path": "metadata.labels.team"}},
		}}})
	case strings.HasSuffix(r.URL.Path, "/revision"):
		s.revisionQry = append(s.revisionQry, where)
		if s.failBefore {
			http.Error(w, `{"message":"unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		encode(w, []map[string]any{{"Revision": map[string]any{
			"UnitID": editedUnitID, "RevisionNum": 4,
			"ValidationWarnings": map[string]bool{"policy/probes/vet-cel": true},
		}}})
	default:
		http.NotFound(w, r)
	}
}

func encode(w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

var (
	yes = func() *bool { v := true; return &v }()
	no  = func() *bool { v := false; return &v }()
)

func newFakeClient(t *testing.T, h http.Handler) *cubapi.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := cubapi.NewClient(cubapi.ClientOptions{ServerURL: srv.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func contains(t *testing.T, out, want string) {
	t.Helper()
	if !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
}

func writtenResults(dryRun bool) *cubapi.Result {
	return &cubapi.Result{DryRun: dryRun, Outcomes: []cubapi.UnitOutcome{
		// Two invocations changed frontend, making Revisions 5 and 6.
		{UnitID: editedUnitID, SpaceID: spaceID, SpaceSlug: "prod", UnitSlug: "frontend", Success: true, HasMutations: true, HeadRevisionNum: 6},
		{UnitID: editedUnitID, SpaceID: spaceID, SpaceSlug: "prod", UnitSlug: "frontend", Success: true, HasMutations: true, HeadRevisionNum: 5},
		{UnitID: createdUnitID, SpaceID: spaceID, SpaceSlug: "prod", UnitSlug: "frontend-pdb", Success: true, HasMutations: true, HeadRevisionNum: 1},
	}}
}

func TestAwaitValidationMarksWhatTheWriteAdded(t *testing.T) {
	fake := &fakeValidationServer{}
	c := newFakeClient(t, fake)

	rep := Summarize("harden", "prod", false, writtenResults(false))
	AwaitValidation(t.Context(), c, &rep, time.Minute)
	if len(rep.ValidationUnread) > 0 {
		t.Fatal(rep.ValidationUnread)
	}
	if fake.unitReads != 2 {
		t.Errorf("read the Units %d times; frontend is read again once its Triggers finish", fake.unitReads)
	}
	// Only frontend has a Revision before the write, and it is the one before the first the
	// write made.
	if len(fake.revisionQry) != 1 || !strings.Contains(fake.revisionQry[0], "RevisionNum = 4") {
		t.Errorf("revision reads = %q", fake.revisionQry)
	}

	byUnit := map[string]*Validation{}
	for _, o := range rep.Outcomes {
		byUnit[o.Unit] = o.Validation
	}
	edited := byUnit["frontend"]
	if edited == nil || edited.TriggersPending {
		t.Fatalf("frontend validation = %+v", edited)
	}
	if want := []Finding{{Gate: "policy/no-root/vet-cel", New: yes}}; !reflect.DeepEqual(edited.Errors, want) {
		t.Errorf("errors = %+v, want %+v", edited.Errors, want)
	}
	if want := []Finding{
		{Gate: "policy/label-value/vet-cel", New: yes, Details: []string{"label-value: app.kubernetes.io/part-of has spaces"}},
		{Gate: "policy/probes/vet-cel", New: no},
	}; !reflect.DeepEqual(edited.Warnings, want) {
		t.Errorf("warnings = %+v, want %+v", edited.Warnings, want)
	}
	// Every finding on a Unit the write created is new.
	if want := []Finding{{Gate: "policy/pdb-min/vet-cel", New: yes}}; !reflect.DeepEqual(byUnit["frontend-pdb"].Warnings, want) {
		t.Errorf("created Unit's warnings = %+v, want %+v", byUnit["frontend-pdb"].Warnings, want)
	}

	var buf bytes.Buffer
	WriteValidation(&buf, rep)
	out := buf.String()
	contains(t, out, "Validation of prod/frontend after the change:")
	contains(t, out, "Warning (new): policy/label-value/vet-cel\n      label-value: app.kubernetes.io/part-of has spaces")
	contains(t, out, "Warning (was there before): policy/probes/vet-cel")
	if strings.Index(out, "Error (new)") > strings.Index(out, "was there before") {
		t.Errorf("new findings should come first:\n%s", out)
	}
}

func TestAwaitValidationReportsTriggersStillRunning(t *testing.T) {
	fake := &fakeValidationServer{}
	c := newFakeClient(t, fake)

	rep := Summarize("harden", "prod", false, writtenResults(false))
	AwaitValidation(t.Context(), c, &rep, 0)
	if fake.unitReads != 1 {
		t.Errorf("read the Units %d times; a wait that has run out still reads each Unit once", fake.unitReads)
	}
	for _, o := range rep.Outcomes {
		if o.Unit == "frontend" && (!o.Validation.TriggersPending || len(o.Validation.Errors) > 0) {
			t.Errorf("frontend validation = %+v: Triggers pending, and the awaiting gate is not a finding", o.Validation)
		}
	}
	var buf bytes.Buffer
	WriteValidation(&buf, rep)
	contains(t, buf.String(), "Triggers still running")
}

func TestAwaitValidationSkipsDryRuns(t *testing.T) {
	fake := &fakeValidationServer{}
	c := newFakeClient(t, fake)

	rep := Summarize("harden", "prod", true, writtenResults(true))
	AwaitValidation(t.Context(), c, &rep, time.Minute)
	if fake.unitReads != 0 {
		t.Errorf("a dry run read the Units %d times", fake.unitReads)
	}
	for _, o := range rep.Outcomes {
		if o.Validation != nil {
			t.Errorf("%s: a dry run has no validation, got %+v", o.Unit, o.Validation)
		}
	}
}

func TestReportMutationsShowsValidation(t *testing.T) {
	c := newFakeClient(t, &fakeValidationServer{})

	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&buf)
	cmd.SetContext(t.Context())
	if err := ReportMutations(cmd, c, "harden", "prod", false, "table", writtenResults(false)); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	contains(t, out, "Error (new): policy/no-root/vet-cel")
	if strings.Index(out, "Validation of") > strings.Index(out, "Not released") {
		t.Errorf("the release note should stay last:\n%s", out)
	}

	buf.Reset()
	if err := ReportMutations(cmd, c, "harden", "prod", false, "json", writtenResults(false)); err != nil {
		t.Fatal(err)
	}
	var rep struct {
		Outcomes []struct {
			Unit       string      `json:"unit"`
			Validation *Validation `json:"validation"`
		} `json:"outcomes"`
	}
	if err := json.Unmarshal(buf.Bytes(), &rep); err != nil || len(rep.Outcomes) == 0 {
		t.Fatalf("decode %s: %v", buf.String(), err)
	}
	for _, o := range rep.Outcomes {
		if o.Validation == nil {
			t.Errorf("%s: no validation in the JSON report", o.Unit)
		}
	}
}

func TestAwaitValidationReportsWhatResolvesWithheldAfterTheWrite(t *testing.T) {
	fake := &fakeValidationServer{resolvedHead: 7}
	c := newFakeClient(t, fake)

	rep := Summarize("harden", "prod", false, writtenResults(false))
	AwaitValidation(t.Context(), c, &rep, time.Minute)
	if len(rep.ValidationUnread) > 0 {
		t.Fatal(rep.ValidationUnread)
	}
	for _, o := range rep.Outcomes {
		if o.Unit != "frontend" {
			if len(o.WithheldAfterWrite) > 0 {
				t.Errorf("%s: nothing wrote it after the write, got %+v", o.Unit, o.WithheldAfterWrite)
			}
			continue
		}
		// Only the conflict the Revision the write left it at (6) did not hold.
		if len(o.WithheldAfterWrite) != 1 || o.WithheldAfterWrite[0].Path != "spec.replicas" {
			t.Errorf("withheld after the write = %+v, want spec.replicas only", o.WithheldAfterWrite)
		}
	}
	var buf bytes.Buffer
	WriteValidation(&buf, rep)
	contains(t, buf.String(), "After the write, 1 change(s) withheld on prod/frontend:")
	contains(t, buf.String(), "cub unit conflicts --space prod frontend")
}

// When the Revision before the write cannot be read, whether a finding is new is not known, and
// the report says so rather than calling it new; the closing note names the read that failed.
func TestAwaitValidationDoesNotCallFindingsNewWhenItCannotTell(t *testing.T) {
	c := newFakeClient(t, &fakeValidationServer{failBefore: true})

	rep := Summarize("harden", "prod", false, writtenResults(false))
	AwaitValidation(t.Context(), c, &rep, time.Minute)
	for _, o := range rep.Outcomes {
		if o.Validation == nil {
			t.Fatalf("%s: no validation", o.Unit)
		}
		for _, f := range append(o.Validation.Errors, o.Validation.Warnings...) {
			switch o.Unit {
			case "frontend":
				if f.New != nil {
					t.Errorf("frontend %s: new = %v, want not known", f.Gate, *f.New)
				}
			case "frontend-pdb":
				// Created by the write, so it needs no Revision before.
				if f.New == nil || !*f.New {
					t.Errorf("frontend-pdb %s: want new", f.Gate)
				}
			}
		}
	}
	if len(rep.ValidationUnread) != 1 || !strings.Contains(rep.ValidationUnread[0], "revision 4 of prod/frontend, so which of its findings are new is not known") {
		t.Errorf("unread = %q", rep.ValidationUnread)
	}

	var buf bytes.Buffer
	WriteValidation(&buf, rep)
	out := buf.String()
	contains(t, out, "Warning (new or there before: not known): policy/probes/vet-cel")
	contains(t, out, "Not everything after the write could be read; the write is saved:")
	if strings.Contains(out, "Warning (new): policy/probes/vet-cel") {
		t.Errorf("a finding it cannot tell about is called new:\n%s", out)
	}

	buf.Reset()
	cmd := &cobra.Command{}
	cmd.SetOut(&buf)
	cmd.SetContext(t.Context())
	if err := ReportMutations(cmd, c, "harden", "prod", false, "json", writtenResults(false)); err != nil {
		t.Fatal(err)
	}
	contains(t, buf.String(), `"new": null`)
}
