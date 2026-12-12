// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/confighub/sdk/core/function/api"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// A Unit whose functions ran but whose result was not saved comes back with an Error, and from
// some servers with Success set as well. Either way the invocation failed there: the response
// says so instead of "Config data changed", and the command exits non-zero.
func TestFailedInvocationIsReported(t *testing.T) {
	ok := goclientnew.FunctionInvocationsResponse{UnitSlug: "web", Success: true, Mutators: []int{0}}
	notSaved := goclientnew.FunctionInvocationsResponse{UnitSlug: "api", Success: true, Mutators: []int{0},
		Error: &goclientnew.ResponseError{Message: "Failed to update unit: unit api changed while the functions ran"}}
	failed := goclientnew.FunctionInvocationsResponse{UnitSlug: "db",
		Error: &goclientnew.ResponseError{Message: "function failed"}}

	if err := failedInvocationsError(&[]goclientnew.FunctionInvocationsResponse{ok}); err != nil {
		t.Errorf("no Unit failed, got %v", err)
	}
	err := failedInvocationsError(&[]goclientnew.FunctionInvocationsResponse{ok, notSaved, failed})
	if err == nil || !strings.Contains(err.Error(), "2 of 3") {
		t.Errorf("want the invocation to fail on 2 of 3 units, got %v", err)
	}

	out := captureStdout(t, func() {
		outputFunctionInvocationResponse(&[]goclientnew.FunctionInvocationsResponse{notSaved})
	})
	if !strings.Contains(out, "Function(s) failed on unit") || !strings.Contains(out, "changed while the functions ran") {
		t.Errorf("want the failure and its reason, got:\n%s", out)
	}
	if strings.Contains(out, "Config data changed") {
		t.Errorf("a result that was not saved changed nothing, got:\n%s", out)
	}
}

// What the summary says about the data follows what the write did, not what the functions
// proposed: guards that withheld every change leave the data as it was, and a dry run only
// says what would happen.
func TestInvocationSummaryFollowsTheWrite(t *testing.T) {
	withheld := goclientnew.MutationConflictList{{Reason: "Guarded", Path: "spec.replicas"}}
	changed := goclientnew.FunctionInvocationsResponse{UnitSlug: "web", Success: true, Mutators: []int{0},
		HasNewMutations: true}
	partlyWithheld := changed
	partlyWithheld.Conflicts = &withheld
	allWithheld := goclientnew.FunctionInvocationsResponse{UnitSlug: "web", Success: true, Mutators: []int{0},
		Conflicts: &withheld}

	tests := []struct {
		name   string
		resp   goclientnew.FunctionInvocationsResponse
		dryRun bool
		want   string
	}{
		{"changed", changed, false, "Config data changed"},
		{"partly withheld", partlyWithheld, false, "Config data changed"},
		{"withheld entirely", allWithheld, false, "Config data not changed"},
		{"dry run", changed, true, "Config data would change"},
		{"dry run withheld entirely", allWithheld, true, "Config data would not change"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			savedDryRun := dryRun
			t.Cleanup(func() { dryRun = savedDryRun })
			dryRun = tc.dryRun

			out := captureStdout(t, func() {
				outputFunctionInvocationResponse(&[]goclientnew.FunctionInvocationsResponse{tc.resp})
			})
			lines := strings.Split(out, "\n")
			if len(lines) < 2 || lines[1] != tc.want {
				t.Errorf("want %q after the status line, got:\n%s", tc.want, out)
			}
		})
	}
}

// Nothing was written to wait on after a dry run, a write the guards withheld entirely, or a
// failed invocation, so none of them says it is awaiting triggers or reaches the server, which
// this test has none of.
func TestAwaitInvocationTriggersSkipsUnwrittenUnits(t *testing.T) {
	withheld := goclientnew.MutationConflictList{{Reason: "Guarded", Path: "spec.replicas"}}
	changed := goclientnew.FunctionInvocationsResponse{UnitSlug: "web", Success: true, Mutators: []int{0},
		HasNewMutations: true}
	allWithheld := goclientnew.FunctionInvocationsResponse{UnitSlug: "web", Success: true, Mutators: []int{0},
		Conflicts: &withheld}
	unchanged := goclientnew.FunctionInvocationsResponse{UnitSlug: "web", Success: true}
	failed := changed
	failed.Error = &goclientnew.ResponseError{Message: "function failed"}

	tests := []struct {
		name   string
		resps  []goclientnew.FunctionInvocationsResponse
		dryRun bool
	}{
		{"dry run", []goclientnew.FunctionInvocationsResponse{changed}, true},
		{"withheld entirely", []goclientnew.FunctionInvocationsResponse{allWithheld}, false},
		{"unchanged", []goclientnew.FunctionInvocationsResponse{unchanged}, false},
		{"failed", []goclientnew.FunctionInvocationsResponse{failed}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			savedDryRun, savedWait := dryRun, wait
			t.Cleanup(func() { dryRun, wait = savedDryRun, savedWait })
			dryRun, wait = tc.dryRun, true

			out := captureStdout(t, func() { awaitInvocationTriggers(&tc.resps) })
			if out != "" {
				t.Errorf("want nothing awaited, got output %q", out)
			}
		})
	}
}

// The Units an invocation has nothing to say about are named together on one line, not each given
// an entry: those it neither changed nor returned anything for. A failure, a withheld change and a
// path with no value are all something to say.
func TestInvocationSummaryNamesUnitsWithNothingToReportTogether(t *testing.T) {
	output := func(outputType api.OutputType, content string) map[string]string {
		return map[string]string{string(outputType): base64.StdEncoding.EncodeToString([]byte(content))}
	}
	response := func(slug string, outputs map[string]string) goclientnew.FunctionInvocationsResponse {
		return goclientnew.FunctionInvocationsResponse{SpaceSlug: "prod", UnitSlug: slug, Success: true, Outputs: outputs}
	}
	withheld := response("withheld", nil)
	withheld.Mutators = []int{0}
	withheld.Conflicts = &goclientnew.MutationConflictList{{Reason: "Guarded", Path: "spec.replicas"}}
	failed := response("failed", nil)
	failed.Success = false
	resps := []goclientnew.FunctionInvocationsResponse{
		response("none", nil),
		response("empty-yaml", output(api.OutputTypeYAML, `{"Payload":""}`)),
		response("replicas", output(api.OutputTypeYAML, `{"Payload":"3\n"}`)),
		response("empty-list", output(api.OutputTypeAttributeValueList, `[]`)),
		response("no-value", output(api.OutputTypeYAML, `{"Payload":"null\n"}`)),
		withheld,
		failed,
	}
	display := func() string {
		return captureStdout(t, func() { outputFunctionInvocationResponse(&resps) })
	}

	out := display()
	if want := "No output or change from 3 units: prod/none, prod/empty-yaml, prod/empty-list\n"; !strings.HasSuffix(out, want) {
		t.Errorf("want the output to end with %q, got:\n%s", want, out)
	}
	for _, slug := range []string{"replicas", "no-value", "withheld", "failed"} {
		if !strings.Contains(out, "on unit prod/"+slug+" (") {
			t.Errorf("want an entry for %s, got:\n%s", slug, out)
		}
	}
	if strings.Contains(out, "on unit prod/none (") {
		t.Errorf("want no entry for a unit with nothing to report, got:\n%s", out)
	}

	out = captureStdout(t, func() { renderFunctionOutputs(&resps, OutputSpec{}, false) })
	if strings.Contains(out, "No output or change") || strings.Contains(out, "prod/none") || !strings.Contains(out, "Unit prod/failed (") {
		t.Errorf("--show output leaves out the units with no output, but not the failed one, got:\n%s", out)
	}
	if !strings.HasPrefix(out, "3\n---\nnull\n") {
		t.Errorf("want YAML documents separated, with none before the first, got:\n%s", out)
	}

	savedVerbose := verbose
	t.Cleanup(func() { verbose = savedVerbose })
	verbose = true
	if strings.Contains(captureStdout(t, func() { displayUnreportedUnits(nil) }), "No output") {
		t.Error("with nothing left out there is no line")
	}
	if nothingToReport(&resps[0]) {
		t.Error("--verbose reports on every unit")
	}
	verbose = savedVerbose

	names := make([]string, 13)
	for i := range names {
		names[i] = fmt.Sprintf("prod/u%d", i)
	}
	out = captureStdout(t, func() { displayUnreportedUnits(names) })
	if !strings.HasPrefix(out, "No output or change from 13 units: prod/u0, ") || !strings.HasSuffix(out, "prod/u9, and 3 more (--verbose lists each)\n") {
		t.Errorf("want the first 10 of 13 named, got: %s", out)
	}
}

// --show values prints what get-yq selected, one value after another, as it prints the values of
// a function that returns an AttributeValueList.
func TestShowValuesPrintsYAMLOutput(t *testing.T) {
	var resps []goclientnew.FunctionInvocationsResponse
	for _, payload := range []string{`{"Payload":"3\n"}`, `{"Payload":""}`, `{"Payload":"2\n"}`} {
		resps = append(resps, goclientnew.FunctionInvocationsResponse{Success: true,
			Outputs: map[string]string{string(api.OutputTypeYAML): base64.StdEncoding.EncodeToString([]byte(payload))}})
	}
	if out := captureStdout(t, func() { renderFunctionValues(&resps) }); out != "3\n2\n" {
		t.Errorf("want the values alone, got: %q", out)
	}
}
