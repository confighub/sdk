// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cliutil

import (
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestOutputFlagDefault(t *testing.T) {
	cmd := &cobra.Command{Use: "x"}
	var out string
	OutputFlag(cmd, &out, "")
	if got, _ := cmd.Flags().GetString("output"); got != "table" {
		t.Fatalf("default output = %q, want table", got)
	}
}

func TestQueryFlagsBind(t *testing.T) {
	cmd := &cobra.Command{Use: "x"}
	var q QueryFlags
	q.Bind(cmd)
	if err := cmd.Flags().Parse([]string{"--where", "A = 1", "--select", "Slug"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if q.Where != "A = 1" || q.Select != "Slug" {
		t.Fatalf("query flags = %+v", q)
	}
}

func TestQueryFlagsPredicate(t *testing.T) {
	for _, tc := range []struct {
		name string
		q    QueryFlags
		want string
	}{
		{"empty", QueryFlags{}, ""},
		{"one label", QueryFlags{Environment: "prod"}, "Space.Labels.Environment = 'prod'"},
		{"raw only", QueryFlags{Where: "Slug LIKE 'x%'"}, "Slug LIKE 'x%'"},
		{
			"raw and labels are ANDed, raw first",
			QueryFlags{Where: "Slug LIKE 'x%'", Environment: "prod"},
			"Slug LIKE 'x%' AND Space.Labels.Environment = 'prod'",
		},
		{
			"every label, in a stable order",
			QueryFlags{Environment: "e", Region: "r", Owner: "o", Layer: "l", Variant: "v"},
			"Space.Labels.Environment = 'e' AND " +
				"Space.Labels.Region = 'r' AND Space.Labels.Owner = 'o' AND " +
				"Space.Labels.Layer = 'l' AND Space.Labels.Variant = 'v'",
		},
		// Filter, Contains and Select are query parameters, not clauses.
		{"stored-query fields are not clauses", QueryFlags{Filter: "ops/f", Contains: "redis", Select: "Slug"}, ""},
	} {
		got, err := tc.q.Predicate()
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

// A filter string literal has no escape sequence, so a value carrying a quote or
// a backslash is rejected rather than rewritten into something that would parse
// as a different value. The error names the flag the operator typed.
func TestQueryFlagsPredicateRejectsUnsendableValue(t *testing.T) {
	if _, err := (QueryFlags{Owner: "o'brien"}).Predicate(); err == nil {
		t.Error("a quoted owner was accepted")
	} else if !strings.Contains(err.Error(), "--owner") {
		t.Errorf("error does not name the flag: %v", err)
	}
	if _, err := (QueryFlags{Region: `back\slash`}).Predicate(); err == nil {
		t.Error("a backslashed region was accepted")
	}
}

// --component scopes by the Space's ComponentID: an ID is used as given, and a
// slug is looked up with ResolveComponent, which a tool without one cannot do.
func TestQueryFlagsPredicateComponent(t *testing.T) {
	const componentID = "6f1c1d2e-3b4a-4c5d-8e9f-0a1b2c3d4e5f"
	resolve := func(slug string) (string, error) {
		if slug == "checkout" {
			return componentID, nil
		}
		return "", errors.New("not found")
	}
	want := "Space.ComponentID = '" + componentID + "'"

	if got, err := (QueryFlags{Component: componentID}).Predicate(); err != nil || got != want {
		t.Errorf("by ID: got %q, %v; want %q", got, err, want)
	}
	if got, err := (QueryFlags{Component: "checkout", ResolveComponent: resolve}).Predicate(); err != nil || got != want {
		t.Errorf("by slug: got %q, %v; want %q", got, err, want)
	}
	if got, err := (QueryFlags{Component: "checkout", Environment: "prod", ResolveComponent: resolve}).Predicate(); err != nil ||
		got != want+" AND Space.Labels.Environment = 'prod'" {
		t.Errorf("with a label: got %q, %v", got, err)
	}
	if _, err := (QueryFlags{Component: "checkout"}).Predicate(); err == nil {
		t.Error("a slug was accepted without ResolveComponent")
	} else if !strings.Contains(err.Error(), "--component") {
		t.Errorf("error does not name the flag: %v", err)
	}
	if _, err := (QueryFlags{Component: "missing", ResolveComponent: resolve}).Predicate(); err == nil {
		t.Error("a slug ResolveComponent could not find was accepted")
	}
	notAnID := func(string) (string, error) { return "x' OR '1'='1", nil }
	if _, err := (QueryFlags{Component: "checkout", ResolveComponent: notAnID}).Predicate(); err == nil {
		t.Error("a ResolveComponent result that is not an ID was accepted")
	}
}

// A command-specific label scope joins the predicate like any other, so a
// command can scope by a label the others have no use for without the flag
// spreading to all of them.
func TestQueryFlagsLabel(t *testing.T) {
	cmd := &cobra.Command{Use: "x"}
	var q QueryFlags
	q.Label("cluster", "Cluster", "select Units whose Space has Labels.Cluster = <value>")
	q.BindSpaceLabels(cmd)

	if got, err := q.Predicate(); err != nil || got != "" {
		t.Errorf("unset extra label contributed %q, %v", got, err)
	}
	if err := cmd.Flags().Parse([]string{"--cluster", "prod-use1", "--environment", "prod"}); err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := "Space.Labels.Environment = 'prod' AND Space.Labels.Cluster = 'prod-use1'"
	got, err := q.Predicate()
	if err != nil || got != want {
		t.Errorf("got %q, %v; want %q", got, err, want)
	}
}

// Each group is bindable on its own, so a command registers the flags it
// supports and no others: one whose query pins its own field selection must not
// offer --select.
func TestQueryFlagsBindGroups(t *testing.T) {
	cmd := &cobra.Command{Use: "x"}
	var q QueryFlags
	q.BindWhere(cmd)
	q.BindSpaceLabels(cmd)
	for _, name := range []string{"where", "component", "environment", "region", "owner", "layer", "variant"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("--%s not registered", name)
		}
	}
	for _, name := range []string{"select", "filter", "contains"} {
		if cmd.Flags().Lookup(name) != nil {
			t.Errorf("--%s registered by a command that did not ask for it", name)
		}
	}
}

func TestProfilesSpaceFlag(t *testing.T) {
	cmd := &cobra.Command{Use: "x"}
	var space string
	ProfilesSpaceFlag(cmd, &space, "common")
	if got, _ := cmd.Flags().GetString("profiles-space"); got != "common" {
		t.Fatalf("default profiles-space = %q, want common", got)
	}
}

func TestCommitFlagsValidate(t *testing.T) {
	// Dry run: no description needed.
	desc, dryRun, err := (CommitFlags{DryRun: true}).Validate("scale checkout")
	if err != nil || !dryRun || desc != "" {
		t.Fatalf("dry-run: desc=%q dryRun=%v err=%v", desc, dryRun, err)
	}
	// A write without a description is refused, pointing at --dry-run, so a bare command writes
	// nothing.
	if _, _, err := (CommitFlags{}).Validate("scale checkout"); err == nil || !strings.Contains(err.Error(), "--dry-run") {
		t.Fatalf("expected an error naming --dry-run for a write without --change-desc, got %v", err)
	}
	// A write with a description.
	desc, dryRun, err = (CommitFlags{ChangeDesc: "scale to 3"}).Validate("scale checkout")
	if err != nil || dryRun || desc != "scale to 3" {
		t.Fatalf("write: desc=%q dryRun=%v err=%v", desc, dryRun, err)
	}
	// The deprecated --commit changes nothing, but contradicts --dry-run.
	desc, dryRun, err = (CommitFlags{Commit: true, ChangeDesc: "scale to 3"}).Validate("scale checkout")
	if err != nil || dryRun || desc != "scale to 3" {
		t.Fatalf("--commit: desc=%q dryRun=%v err=%v", desc, dryRun, err)
	}
	if _, _, err := (CommitFlags{Commit: true, DryRun: true}).Validate("scale checkout"); err == nil {
		t.Fatal("expected --commit with --dry-run to be refused")
	}
}
