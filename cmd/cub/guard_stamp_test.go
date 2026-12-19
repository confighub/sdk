// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/spf13/cobra"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

func TestGuardEdits(t *testing.T) {
	stored := goclientnew.GuardStamp{"A": "1", "B": "2"}
	tests := []struct {
		name      string
		specs     []string
		wantWhole goclientnew.GuardStamp
		wantPatch string
	}{
		{name: "not given", wantWhole: goclientnew.GuardStamp{"A": "1", "B": "2"}, wantPatch: `{}`},
		{name: "one set", specs: []string{"A=3"}, wantWhole: goclientnew.GuardStamp{"A": "3", "B": "2"}, wantPatch: `{"Guards":{"A":"3"}}`},
		{name: "one removed", specs: []string{"A=-"}, wantWhole: goclientnew.GuardStamp{"B": "2"}, wantPatch: `{"Guards":{"A":null}}`},
		{name: "one set and one removed", specs: []string{"C=3", "A=-"}, wantWhole: goclientnew.GuardStamp{"B": "2", "C": "3"}, wantPatch: `{"Guards":{"A":null,"C":"3"}}`},
		{name: "cleared", specs: []string{"-"}, wantWhole: goclientnew.GuardStamp{}, wantPatch: `{"Guards":null}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			edits, err := parseGuardEdits(tt.specs)
			if err != nil {
				t.Fatal(err)
			}
			if got := edits.apply(&stored); !reflect.DeepEqual(*got, tt.wantWhole) {
				t.Errorf("whole = %v, want %v", *got, tt.wantWhole)
			}
			patch := map[string]any{}
			edits.addToPatch(patch)
			got, err := json.Marshal(patch)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.wantPatch {
				t.Errorf("patch = %s, want %s", got, tt.wantPatch)
			}
		})
	}
	for _, specs := range [][]string{{"-", "A=1"}, {"novalue"}, {""}, {"", "A=1"}} {
		if _, err := parseGuardEdits(specs); err == nil {
			t.Errorf("%v was accepted", specs)
		}
	}
}

func TestLinkPatchGuards(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "both cleared", args: []string{"--guard", "-", "--clearance", "-"}, want: `{"Clearance":[],"Guards":null}`},
		{name: "no-protect beside another guard", args: []string{"--no-protect", "--guard", "A=1"}, want: `{"Guards":{"A":"1","Link":null}}`},
		{name: "no-protect beside a new value of its guard", args: []string{"--no-protect", "--guard", "Link=x"}, want: `{"Guards":{"Link":"x"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enhancer, err := linkFieldsEnhancer(linkUpdateFlags(t, tt.args...))
			if err != nil {
				t.Fatal(err)
			}
			patch, err := BuildPatchDataWithPermissions(enhancer, nil)
			if err != nil {
				t.Fatal(err)
			}
			if string(patch) != tt.want {
				t.Errorf("patch = %s, want %s", patch, tt.want)
			}
		})
	}
}

// linkUpdateFlags parses args into a command with the link field flags, and restores their values
// after the test.
func linkUpdateFlags(t *testing.T, args ...string) *cobra.Command {
	t.Helper()
	previousClearance, previousGuards, previousNoProtect := linkClearance, linkGuardSpecs, linkNoProtect
	t.Cleanup(func() {
		linkClearance, linkGuardSpecs, linkNoProtect = previousClearance, previousGuards, previousNoProtect
	})
	cmd := &cobra.Command{Use: "update"}
	addLinkFieldFlags(cmd)
	if err := cmd.ParseFlags(args); err != nil {
		t.Fatal(err)
	}
	return cmd
}

func TestLinkPatchRefusesMalformedFlags(t *testing.T) {
	for _, args := range [][]string{{"--guard", "novalue"}, {"--clearance", "owner="}} {
		if _, err := linkFieldsEnhancer(linkUpdateFlags(t, args...)); err == nil {
			t.Errorf("%v was left out of the patch without an error", args)
		}
	}
}
