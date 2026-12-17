// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package guardrails

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

func appliedTrigger(slug, action, unitAction string, changes ...goclientnew.PathChange) cubapi.AppliedEntity {
	e := cubapi.AppliedEntity{
		UploadEntityResult: goclientnew.UploadEntityResult{EntityType: "Trigger", Slug: slug, Action: action},
		BackingUnitAction:  unitAction,
	}
	if len(changes) > 0 {
		e.Diff = &goclientnew.ConfigDiff{Resources: []goclientnew.ResourceDiff{{Changes: changes}}}
	}
	return e
}

// The plan lists each Trigger an install creates, and each field it changes in those it updates,
// with the values on both sides when they fit, and counts the rest. A comment on a backing Unit is
// no change to its Trigger, and a Trigger whose backing Unit is adopted with no field changing is
// counted unchanged.
func TestPrintTriggerChanges(t *testing.T) {
	expression := "object.kind == 'RoleBinding'\n  && has(object.roleRef)"
	changes := triggerChanges([]cubapi.AppliedEntity{
		appliedTrigger("moved", "Update", "Update",
			goclientnew.PathChange{DisplayPath: "Event", ChangeType: "Update", FromValue: "Mutation", ToValue: "Release"},
			goclientnew.PathChange{DisplayPath: "Arguments.?ParameterName=expression.Value", ChangeType: "Update", FromValue: expression, ToValue: expression + "\n"},
			goclientnew.PathChange{DisplayPath: "Labels.Tier", ChangeType: "Add", ToValue: "high"},
			goclientnew.PathChange{DisplayPath: "WhereResource", ChangeType: "Delete", FromValue: "kind = 'Pod'"},
		),
		appliedTrigger("adopted", "Update", "Adopt",
			goclientnew.PathChange{Path: "$comment$head$", Comment: "Head", ChangeType: "Add", ToValue: "null"}),
		appliedTrigger("new", "Create", "Create"),
		appliedTrigger("same", "Unchanged", "Unchanged"),
		{UploadEntityResult: goclientnew.UploadEntityResult{EntityType: "Unit", Slug: "library", Action: "Update"}},
	})
	if len(changes) != 4 || len(changes[1].Fields) != 0 {
		t.Fatalf("changes = %+v, want the four Triggers, the adopted one changing no field", changes)
	}
	var out bytes.Buffer
	printTriggerChanges(&out, changes, false)
	got := out.String()
	for _, want := range []string{
		"moved    Event: Mutation → Release",
		"Arguments.?ParameterName=expression.Value: changed (-o yaml shows the values)",
		"Labels.Tier: added high",
		"WhereResource: removed (was kind = 'Pod')",
		"new      create",
		"2 trigger(s) would be unchanged",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output does not say %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "adopted") || strings.Contains(got, "same") {
		t.Errorf("output lists a Trigger that does not change:\n%s", got)
	}
}

// A dry run names the Units of each library a rule runs in the rule's document, as installing
// does once it has written them, so that the preview does not report them removed.
func TestPreviewNamesLibraryUnits(t *testing.T) {
	c, sent := fakeServer(t)
	pack := Pack{Group: "test", Libraries: []PolicyLibrary{testLibrary()},
		Rules: []Rule{{Slug: "new", Library: "testlib", Expression: "true"}, {Slug: "warned", Expression: "true"}}}
	if _, err := pack.previewRules(context.Background(), c, Plan{PolicySpace: "common", PolicySpaceExists: true}); err != nil {
		t.Fatalf("previewRules: %v", err)
	}
	want := map[string]any{PolicyOtherData: "guardrails-test-testlib", ParamsOtherData: "guardrails-testlib-params"}
	if got := sent["new"]["OtherUnits"]; !reflect.DeepEqual(got, want) {
		t.Errorf("OtherUnits of the library rule = %v, want %v", got, want)
	}
	if got, ok := sent["warned"]["OtherUnits"]; ok {
		t.Errorf("OtherUnits of a rule running no library = %v", got)
	}
}

// A rule of a library whose Units install has yet to write is reported without the apply, which
// would refuse its document: created, or for a Trigger that exists, given the library's Units.
func TestPreviewOfALibraryNotYetWritten(t *testing.T) {
	c, sent := fakeServerWith(t, false)
	pack := Pack{Group: "test", Libraries: []PolicyLibrary{testLibrary()}, Rules: []Rule{
		{Slug: "new", Library: "testlib", Expression: "true"},
		{Slug: "warned", Library: "testlib", Expression: "true"},
		{Slug: "promoted", Expression: "true"},
	}}
	changes, err := pack.previewRules(context.Background(), c, Plan{PolicySpace: "common", PolicySpaceExists: true})
	if err != nil {
		t.Fatalf("previewRules: %v", err)
	}
	if _, ok := sent["new"]; ok || sent["promoted"] == nil {
		t.Errorf("sent %v, want the rule running no library alone", sent)
	}
	if len(changes) != 3 || changes[0].Trigger != "new" || changes[0].Action != actionCreate ||
		changes[1].Trigger != "warned" || len(changes[1].Fields) != 1 || changes[1].Fields[0].Path != "OtherUnits" ||
		changes[2].Trigger != "promoted" {
		t.Errorf("changes = %+v", changes)
	}
}
