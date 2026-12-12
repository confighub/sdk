// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// sharedFlags are the flags that mean the same on every command that takes them, such as
// --quiet and --where, by name: a copy of the first one shareFlag was given under each name.
// An agent reads a command's help to learn what that command does, so its help names the
// command's shared flags on one line, and `cub help flags <flag>` describes each of them once.
var sharedFlags = map[string]*pflag.Flag{}

// shareFlag marks the flag name, which a helper has just added to cmd with its standard
// description, as one that means the same on every command. A command that describes the flag
// its own way afterwards, or gives it another default, shows it in full. Two helpers that share
// a flag under one name have to describe it alike, since `cub help flags` prints one description.
func shareFlag(cmd *cobra.Command, name string) {
	f := cmd.Flags().Lookup(name)
	if f == nil {
		panic(fmt.Sprintf("shareFlag: %s has no --%s flag", cmd.Name(), name))
	}
	if standard, ok := sharedFlags[name]; ok {
		if !sameFlag(f, standard) {
			panic(fmt.Sprintf("shareFlag: --%s on %s is not the --%s already shared: %q, not %q",
				name, cmd.Name(), name, f.Usage, standard.Usage))
		}
		return
	}
	// A copy, so that a command changing its own flag's description later changes only its own.
	standard := *f
	sharedFlags[name] = &standard
}

func sameFlag(f, standard *pflag.Flag) bool {
	return f.Usage == standard.Usage && f.DefValue == standard.DefValue &&
		f.NoOptDefVal == standard.NoOptDefVal && f.Shorthand == standard.Shorthand &&
		f.Value.Type() == standard.Value.Type()
}

// isSharedFlag says whether f, on some command, is a shared flag as it was shared.
func isSharedFlag(f *pflag.Flag) bool {
	standard, ok := sharedFlags[f.Name]
	return ok && sameFlag(f, standard)
}

// shownFlagName is how a line of flag names names f: --quiet, or -o/--output.
func shownFlagName(f *pflag.Flag) string {
	if f.Shorthand != "" {
		return "-" + f.Shorthand + "/--" + f.Name
	}
	return "--" + f.Name
}

// flagNamesPointer ends the lines of agent help that name flags without describing them.
const flagNamesPointer = " (cub help flags <flag>)"

// agentFlagSections are the flag sections of a command's help for an agent: the flags the
// command describes its own way, each by its first sentence; its flag groups, a line each; then
// the shared flags it takes, on one line; and the flags it inherits, such as --space and
// --context, on another. A deprecated flag is hidden, as it is from people, and so is --help,
// which the agent has just used. With --help-full, they are the sections people get.
func agentFlagSections(cmd *cobra.Command) string {
	if helpFull {
		return fullFlagSections(cmd)
	}
	own := pflag.NewFlagSet(cmd.Name(), pflag.ContinueOnError)
	var shared []string
	grouped := map[string][]string{}
	cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
		switch {
		case f.Hidden || f.Name == "help":
		case isSharedFlag(f):
			shared = append(shared, shownFlagName(f))
		case flagGroup(f) != "":
			grouped[flagGroup(f)] = append(grouped[flagGroup(f)], shownFlagName(f))
		default:
			short := *f
			short.Usage = flagFirstSentence(f.Usage)
			if short.Usage != f.Usage {
				agentHelpOmitted = true
			}
			own.AddFlag(&short)
		}
	})
	var global []string
	cmd.InheritedFlags().VisitAll(func(f *pflag.Flag) {
		if !f.Hidden {
			global = append(global, shownFlagName(f))
		}
	})

	var b strings.Builder
	if own.HasAvailableFlags() || len(grouped) > 0 {
		b.WriteString("\n\nFlags:\n")
		b.WriteString(strings.TrimRight(own.FlagUsages(), " \n"))
	}
	if len(grouped) > 0 {
		if own.HasAvailableFlags() {
			b.WriteString("\n")
		}
		b.WriteString("Groups of flags:")
		for _, group := range flagGroups(cmd) {
			if names := grouped[group]; len(names) > 0 {
				b.WriteString("\n" + flagGroupLine(cmd, group, names))
			}
		}
	}
	if len(shared) > 0 || len(global) > 0 {
		b.WriteString("\n")
	}
	if len(shared) > 0 {
		b.WriteString("\nAlso: " + strings.Join(shared, " ") + flagNamesPointer)
	}
	if len(global) > 0 {
		b.WriteString("\nGlobal: " + strings.Join(global, " ") + flagNamesPointer)
	}
	return b.String()
}

// fullFlagSections are the Flags and Global Flags sections of cobra's usage template.
func fullFlagSections(cmd *cobra.Command) string {
	var b strings.Builder
	if cmd.HasAvailableLocalFlags() {
		b.WriteString("\n\nFlags:\n" + strings.TrimRight(cmd.LocalFlags().FlagUsages(), " \n"))
	}
	if cmd.HasAvailableInheritedFlags() {
		b.WriteString("\n\nGlobal Flags:\n" + strings.TrimRight(cmd.InheritedFlags().FlagUsages(), " \n"))
	}
	return b.String()
}

// The flag sections of cobra's usage template, which agentUsageTemplate replaces.
const (
	usageTemplateFlagsStart = "{{if .HasAvailableLocalFlags}}"
	usageTemplateFlagsEnd   = "{{.InheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}"
)

// agentUsageTemplate is template, cobra's usage template, with agentFlagSections in place of
// its Flags and Global Flags sections, and agentMore at its end. ok is false when template has
// no such sections.
func agentUsageTemplate(template string) (string, bool) {
	start := strings.Index(template, usageTemplateFlagsStart)
	end := strings.Index(template, usageTemplateFlagsEnd)
	if start < 0 || end < start {
		return template, false
	}
	template = template[:start] + "{{agentFlagSections .}}" + template[end+len(usageTemplateFlagsEnd):]
	return strings.TrimSuffix(template, "\n") + "{{agentMore .}}\n", true
}

// sharedOrGlobalFlag finds the flag `cub help flags <name>` describes when it has no page: a
// shared flag, or one a command gives its subcommands, such as --context or --component. A name
// of one letter is a shorthand, as o is for --output.
func sharedOrGlobalFlag(root *cobra.Command, name string) *pflag.Flag {
	name = strings.TrimLeft(name, "-")
	matches := func(f *pflag.Flag) bool {
		return f.Name == name || (len(name) == 1 && f.Shorthand == name)
	}
	for _, f := range sharedFlags {
		if matches(f) {
			return f
		}
	}
	var found *pflag.Flag
	var visit func(cmd *cobra.Command)
	visit = func(cmd *cobra.Command) {
		cmd.PersistentFlags().VisitAll(func(f *pflag.Flag) {
			if found == nil && !f.Hidden && matches(f) {
				found = f
			}
		})
		for _, child := range cmd.Commands() {
			if found == nil {
				visit(child)
			}
		}
	}
	visit(root)
	return found
}

// flagUsageText is f's line of help, as a command's help prints it.
func flagUsageText(f *pflag.Flag) string {
	fs := pflag.NewFlagSet(f.Name, pflag.ContinueOnError)
	fs.AddFlag(f)
	return fs.FlagUsages()
}

func init() {
	cobra.AddTemplateFunc("agentFlagSections", agentFlagSections)
	if IsAgent {
		if template, ok := agentUsageTemplate(rootCmd.UsageTemplate()); ok {
			rootCmd.SetUsageTemplate(template)
		}
	}
}
