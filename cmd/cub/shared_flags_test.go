// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func TestAgentUsageTemplateReplacesFlagSections(t *testing.T) {
	template, ok := agentUsageTemplate((&cobra.Command{}).UsageTemplate())
	if !ok {
		t.Fatal("cobra's usage template has no Flags and Global Flags sections where agentUsageTemplate looks for them")
	}
	if strings.Contains(template, "Global Flags") || !strings.Contains(template, "{{agentFlagSections .}}") {
		t.Errorf("agentUsageTemplate did not replace the flag sections:\n%s", template)
	}
}

func TestAgentFlagSectionsNameSharedAndGlobalFlagsOnOneLine(t *testing.T) {
	parent := &cobra.Command{Use: "thing"}
	parent.PersistentFlags().String("scope", "", "the scope")
	cmd := &cobra.Command{Use: "list", Run: func(*cobra.Command, []string) {}}
	parent.AddCommand(cmd)
	addStandardListFlags(cmd)
	cmd.Flags().Bool("own", false, "a flag of this command alone")
	cmd.Flags().Lookup("contains").Usage = "text to find in this command's own way"
	cmd.InitDefaultHelpFlag()

	got := agentFlagSections(cmd)
	flags, rest, _ := strings.Cut(got, "\n\nAlso: ")
	for _, want := range []string{"--own", "a flag of this command alone", "--contains", "in this command's own way"} {
		if !strings.Contains(flags, want) {
			t.Errorf("the Flags section has no %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"--quiet", "--help", "--json"} {
		if strings.Contains(flags, unwanted) {
			t.Errorf("the Flags section has %s:\n%s", unwanted, got)
		}
	}
	also, global, _ := strings.Cut(rest, "\nGlobal: ")
	for _, want := range []string{"--where", "--include-hidden", "--quiet", "-o/--output", "--select"} {
		if !strings.Contains(also, want+" ") {
			t.Errorf("the Also line has no %s:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"--contains", "--json", "--help"} {
		if strings.Contains(also, unwanted) {
			t.Errorf("the Also line has %s:\n%s", unwanted, got)
		}
	}
	if global != "--scope"+flagNamesPointer {
		t.Errorf("the Global line is %q, want --scope and the pointer", global)
	}
}

// Agent help names a shared or global flag without describing it, and says that
// `cub help flags <flag>` does; so it has to, for every flag any command names that way.
func TestHelpFlagsDescribesEveryFlagAgentHelpNames(t *testing.T) {
	var problems []string
	check := func(c *cobra.Command, f *pflag.Flag) {
		if _, ok := flagHelpText(f.Name); ok {
			return
		}
		described := sharedOrGlobalFlag(rootCmd, f.Name)
		switch {
		case described == nil:
			problems = append(problems, c.CommandPath()+" --"+f.Name+": not described")
		case !sameFlag(f, described):
			// cub help flags prints the first copy it finds of a global flag, so every copy
			// has to say the same.
			problems = append(problems, c.CommandPath()+" --"+f.Name+": described as "+
				strconv.Quote(f.Usage)+", but cub help flags prints "+strconv.Quote(described.Usage))
		}
	}
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		c.LocalFlags().VisitAll(func(f *pflag.Flag) {
			if !f.Hidden && isSharedFlag(f) {
				check(c, f)
			}
		})
		c.InheritedFlags().VisitAll(func(f *pflag.Flag) {
			if !f.Hidden {
				check(c, f)
			}
		})
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(rootCmd)
	if len(problems) > 0 {
		t.Errorf("cub help flags does not describe these flags as the agent help that names them does:\n    %s", strings.Join(problems, "\n    "))
	}
	if f := sharedOrGlobalFlag(rootCmd, "o"); f == nil || f.Name != "output" {
		t.Errorf("cub help flags o: got %v, want --output", f)
	}
}

func TestShareFlagRefusesAnotherDescription(t *testing.T) {
	a := &cobra.Command{Use: "a"}
	a.Flags().Bool("shared-in-test", false, "one description")
	shareFlag(a, "shared-in-test")
	defer delete(sharedFlags, "shared-in-test")
	b := &cobra.Command{Use: "b"}
	b.Flags().Bool("shared-in-test", false, "another description")
	defer func() {
		if recover() == nil {
			t.Error("shareFlag accepted a flag described differently from the one already shared")
		}
	}()
	shareFlag(b, "shared-in-test")
}
