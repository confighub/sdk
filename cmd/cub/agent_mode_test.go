// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"strings"
	"testing"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

// setAgent sets IsAgent for one test, as CONFIGHUB_AGENT would for a run.
func setAgent(t *testing.T, agent bool) {
	t.Helper()
	orig := IsAgent
	t.Cleanup(func() { IsAgent = orig })
	IsAgent = agent
}

func TestCheckRequiredForAgents(t *testing.T) {
	tests := []struct {
		name    string
		agent   bool
		args    []string
		wantErr string
	}{
		{name: "a person need not describe", args: nil},
		{name: "an agent must", agent: true, args: nil, wantErr: "--change-desc is required when CONFIGHUB_AGENT is set"},
		{name: "an empty description is none", agent: true, args: []string{"--change-desc", ""}, wantErr: "--change-desc is required"},
		{name: "a blank description is none", agent: true, args: []string{"--change-desc", "  "}, wantErr: "--change-desc is required"},
		{name: "a description satisfies it", agent: true, args: []string{"--change-desc", "Raise replicas for the launch"}},
		{name: "a dry run records nothing", agent: true, args: []string{"--dry-run"}},
		{name: "--dry-run=false writes", agent: true, args: []string{"--dry-run=false"}, wantErr: "--change-desc is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setAgent(t, tt.agent)
			cmd := &cobra.Command{Use: "write"}
			var desc string
			var dry bool
			cmd.Flags().StringVar(&desc, "change-desc", "", "change description")
			cmd.Flags().BoolVar(&dry, "dry-run", false, "dry run")
			requireForAgents(cmd, "change-desc")
			if err := cmd.ParseFlags(tt.args); err != nil {
				t.Fatal(err)
			}
			err := checkRequiredForAgents(cmd, nil)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// A create that clones without a slug requires the description only of an agent creating one.
func TestRequireForAgentsOfOne(t *testing.T) {
	setAgent(t, true)
	cmd := &cobra.Command{Use: "create"}
	var desc string
	cmd.Flags().StringVar(&desc, "description", "", "description")
	requireForAgentsOfOne(cmd, "description", noPositionalArgs)
	t.Cleanup(func() { delete(bulkCreateModes, cmd) })
	if err := checkRequiredForAgents(cmd, nil); err != nil {
		t.Errorf("cloning: err = %v", err)
	}
	if err := checkRequiredForAgents(cmd, []string{"my-slug"}); err == nil || !strings.Contains(err.Error(), "--description is required") {
		t.Errorf("creating one: err = %v", err)
	}
	if usage := cmd.Flags().Lookup("description").Usage; !strings.HasSuffix(usage, "unless cloning)") {
		t.Errorf("usage %q does not say cloning needs no description", usage)
	}
}

// The usage line says the flag is required only when an agent reads it.
func TestRequireForAgentsUsage(t *testing.T) {
	for _, agent := range []bool{false, true} {
		setAgent(t, agent)
		cmd := &cobra.Command{Use: "create"}
		var desc string
		cmd.Flags().StringVar(&desc, "description", "", "description")
		requireForAgents(cmd, "description")
		usage := cmd.Flags().Lookup("description").Usage
		if got := strings.HasSuffix(usage, requiredForAgentsSuffix); got != agent {
			t.Errorf("agent=%v: usage %q", agent, usage)
		}
	}
}

// The writes that record a description require it of agents. Keeping the list
// here makes dropping one a visible change.
func TestCommandsRequiringDescriptions(t *testing.T) {
	want := map[string]string{
		"unit create":                 "change-desc",
		"unit update":                 "change-desc",
		"unit set-guard":              "change-desc",
		"unit set-protection":         "change-desc",
		"unit revert":                 "change-desc",
		"unit restore":                "change-desc",
		"unit upgrade":                "change-desc",
		"unit merge":                  "change-desc",
		"unit resolve":                "change-desc",
		"function set":                "change-desc",
		"invocation invoke set":       "change-desc",
		"variant create":              "change-desc",
		"variant upload":              "change-desc",
		"variant demote":              "change-desc",
		"variant revert":              "change-desc",
		"k8s refresh":                 "change-desc",
		"k8s appconfig extract":       "change-desc",
		"draft create":                "change-desc",
		"changeset create":            "description",
		"changeorder create":          "description",
		"trigger create":              "description",
		"attribute create":            "description",
		"serviceaccount token create": "description",
		"serviceaccount key add":      "description",
	}
	for path, flag := range want {
		cmd := findCommand(t, path)
		if got := cmd.Annotations[requiredForAgentsAnnotation]; got != flag {
			t.Errorf("cub %s requires %q of agents, want %q", path, got, flag)
		}
	}
	// Promote and sync carry changes described where they were made.
	for _, path := range []string{"variant promote", "variant sync", "function do", "function exec", "function get", "function vet"} {
		if flag, ok := findCommand(t, path).Annotations[requiredForAgentsAnnotation]; ok {
			t.Errorf("cub %s requires --%s of agents; it should not", path, flag)
		}
	}
}

func TestNoEditorForAgents(t *testing.T) {
	setAgent(t, false)
	if err := noEditorForAgents("cub unit data-edit", "use files"); err != nil {
		t.Fatalf("a person gets an editor: %v", err)
	}
	setAgent(t, true)
	err := noEditorForAgents("cub unit data-edit", "use files")
	if err == nil || !strings.Contains(err.Error(), "CONFIGHUB_AGENT") || !strings.Contains(err.Error(), "use files") {
		t.Fatalf("err = %v", err)
	}
	if reason := noPromptReason(); !strings.Contains(reason, "CONFIGHUB_AGENT") {
		t.Errorf("noPromptReason() = %q for an agent", reason)
	}
}

// An upload that would empty Units does not ask an agent: it refuses, as a
// safeguard, and names --yes.
func TestConfirmUploadEmptiesRefusesAgents(t *testing.T) {
	setAgent(t, true)
	preview := &goclientnew.UploadResult{Components: []goclientnew.UploadComponentResult{{
		Spaces: []goclientnew.UploadSpaceResult{{Units: []goclientnew.UploadUnitResult{{Slug: "gone", Action: "Empty"}}}},
	}}}
	err := confirmUploadEmpties(preview, false)
	if err == nil || !strings.Contains(err.Error(), "--yes") || !strings.Contains(err.Error(), "CONFIGHUB_AGENT") {
		t.Fatalf("err = %v", err)
	}
	if got := cubapi.RefusalOf(err); got != cubapi.RefusedBySafeguard {
		t.Errorf("refusal = %v, want a safeguard's", got)
	}
}
