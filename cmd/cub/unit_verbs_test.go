// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"slices"
	"testing"
)

func TestSplitUnitVerbArgs(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		operands  int
		where     string
		units     []string
		wantUnit  []string
		wantRest  []string
		wantError bool
	}{
		{name: "unit and revision", args: []string{"web", "5"}, operands: 1, wantUnit: []string{"web"}, wantRest: []string{"5"}},
		{name: "revision with --where", args: []string{"Tag:v1"}, operands: 1, where: "Slug != ''", wantRest: []string{"Tag:v1"}},
		{name: "revision with --unit", args: []string{"Tag:v1"}, operands: 1, units: []string{"a", "b"}, wantRest: []string{"Tag:v1"}},
		{name: "unit or revision alone", args: []string{"web"}, operands: 1, wantError: true},
		{name: "unit and --where", args: []string{"web", "5"}, operands: 1, where: "Slug != ''", wantError: true},
		{name: "unit to upgrade", args: []string{"web"}, wantUnit: []string{"web"}, wantRest: []string{}},
		{name: "upgrade with --where", where: "UpstreamRevisionNum > 0"},
		{name: "upgrade of nothing", wantError: true},
	}
	defer func(savedWhere string, savedUnits []string) { where, unitIdentifiers = savedWhere, savedUnits }(where, unitIdentifiers)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			where, unitIdentifiers = test.where, test.units
			unitArgs, rest, err := splitUnitVerbArgs("restore", test.args, test.operands, "revision")
			if (err != nil) != test.wantError {
				t.Fatalf("error = %v, want error %v", err, test.wantError)
			}
			if err != nil {
				return
			}
			if !slices.Equal(unitArgs, test.wantUnit) || !slices.Equal(rest, test.wantRest) {
				t.Errorf("got unit %q and operands %q, want %q and %q", unitArgs, rest, test.wantUnit, test.wantRest)
			}
		})
	}
}

func TestCheckBulkRestoreRevision(t *testing.T) {
	// Revision:<uuid> names one unit's revision, but is accepted: the restore fails on the units it
	// does not belong to, and cub unit update has always taken it.
	for _, revision := range []string{
		"LastReleasedRevisionNum", "Before:LastReleasedRevisionNum", "Tag:v1", "ChangeSet:dev/fix",
		"Before:ChangeOrder:base/release-42", "Release:3", "Revision:550e8400-e29b-41d4-a716-446655440000",
	} {
		if err := checkBulkRestoreRevision(revision); err != nil {
			t.Errorf("%s: %v", revision, err)
		}
	}
	for _, revision := range []string{"5", "-2", "550e8400-e29b-41d4-a716-446655440000", "Before:5", "Link:x"} {
		if err := checkBulkRestoreRevision(revision); err == nil {
			t.Errorf("%s names one unit's revision, and was accepted", revision)
		}
	}
}

func TestUnitVerbResult(t *testing.T) {
	defer func(saved bool) { dryRun = saved }(dryRun)
	restoreTo := &unitVerbOutput{name: "restore", object: func(priorHead int64) string {
		return " to " + revisionText("-2", priorHead)
	}}
	upgrade := &unitVerbOutput{name: "upgrade", object: objectText(" from its upstream unit")}
	tests := []struct {
		verb        *unitVerbOutput
		dryRun      bool
		prior, head int64
		want        string
	}{
		{restoreTo, true, 7, 7, "Dry run: would restore unit dev/web to revision 5; nothing was written"},
		{restoreTo, false, 7, 8, "Restored unit dev/web to revision 5 as revision 8"},
		{upgrade, false, 7, 10, "Upgraded unit dev/web from its upstream unit as revisions 8 to 10"},
		{upgrade, false, 7, 7, "Upgrading unit dev/web from its upstream unit left its configuration as it was"},
	}
	for _, test := range tests {
		dryRun = test.dryRun
		if got := test.verb.result("dev/web", test.prior, test.head); got != test.want {
			t.Errorf("got %q, want %q", got, test.want)
		}
	}
}

func TestResolveLinkSelector(t *testing.T) {
	tests := []struct{ link, selector, object string }{
		{"", "Link:*", " over its links"},
		{"*", "Link:*", " over its links"},
		{"app-to-ns", "app-to-ns", " over link app-to-ns"},
		{"dev/app-to-ns", "dev/app-to-ns", " over link dev/app-to-ns"},
		{"Link:app-to-ns", "Link:app-to-ns", " over link app-to-ns"},
		{"UpdateType = 'MergeUnits'", "Link:UpdateType = 'MergeUnits'", " over its links where UpdateType = 'MergeUnits'"},
		{"Link:UpdateType = 'MergeUnits'", "Link:UpdateType = 'MergeUnits'", " over its links where UpdateType = 'MergeUnits'"},
	}
	for _, test := range tests {
		selector := resolveLinkSelector(test.link)
		if selector != test.selector {
			t.Errorf("resolveLinkSelector(%q) = %q, want %q", test.link, selector, test.selector)
		}
		if object := resolveObjectText(test.link, selector); object != test.object {
			t.Errorf("resolveObjectText(%q) = %q, want %q", test.link, object, test.object)
		}
	}
}
