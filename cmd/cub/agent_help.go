// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// An agent reads the help of each command it runs, so with CONFIGHUB_AGENT set, `--help` prints
// what is needed to run the command and says how to get the rest: the description's first
// paragraph, its first examples, the first sentence of each of the command's own flags, its
// flag groups and shared flags named on one line each, and `--help-full` for everything.

// agentExampleCount is how many of a command's examples its help shows an agent. A command whose
// first examples are not the ones to show reorders them.
const agentExampleCount = 4

// helpFullFlag asks for the whole of a command's help, as people get it, with CONFIGHUB_AGENT set.
const helpFullFlag = "--help-full"

// helpFull says that --help-full asked for the help being printed.
var helpFull bool

// expandHelpFull replaces --help-full in args, cub's arguments, with --help, which is what makes
// cobra print help rather than run the command, and records that the whole help was asked for.
// Arguments after "--" are left alone, since they are not cub's.
func expandHelpFull(args []string) []string {
	out := make([]string, 0, len(args))
	for i, arg := range args {
		if arg == "--" {
			return append(out, args[i:]...)
		}
		if arg == helpFullFlag {
			helpFull = true
			arg = "--help"
		}
		out = append(out, arg)
	}
	return out
}

// agentHelpOmitted says that the help being printed for an agent left something out that
// --help-full shows, so that it ends by saying so.
var agentHelpOmitted bool

// fencedBlockRegexp matches a block of examples: a heading such as "Examples:" or "Bulk Create
// Examples:", then the examples between ``` fences.
var fencedBlockRegexp = regexp.MustCompile("(?m)^[A-Za-z ]*Examples:\n```[a-z]*\n((?s:.*?))\n?```")

// agentDescription is the part of a command's description that its help shows an agent: the
// first paragraph, then the first examples. omitted says that it leaves something out.
func agentDescription(long string) (description string, omitted bool) {
	long = strings.TrimSpace(long)
	paragraph, rest, _ := strings.Cut(long, "\n\n")
	if strings.HasSuffix(paragraph, "Examples:") || strings.HasPrefix(paragraph, "```") {
		// The description is only examples.
		paragraph, rest = "", long
	}
	var b strings.Builder
	b.WriteString(paragraph)
	match := fencedBlockRegexp.FindStringSubmatch(rest)
	examples, shown := firstExamples(match)
	if examples != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("Examples:\n```\n" + examples + "\n```")
	}
	rest = strings.TrimSpace(rest)
	omitted = rest != "" && (match == nil || strings.TrimSpace(strings.Replace(rest, match[0], "", 1)) != "" || shown < countExamples(match[1]))
	return b.String(), omitted
}

// firstExamples are the first agentExampleCount examples of a block fencedBlockRegexp matched,
// and how many they are. Examples are separated by blank lines.
func firstExamples(match []string) (string, int) {
	if match == nil {
		return "", 0
	}
	examples := splitExamples(match[1])
	if len(examples) > agentExampleCount {
		examples = examples[:agentExampleCount]
	}
	return strings.Join(examples, "\n\n"), len(examples)
}

func splitExamples(block string) []string {
	var examples []string
	for _, example := range strings.Split(strings.Trim(block, "\n"), "\n\n") {
		if strings.TrimSpace(example) != "" {
			examples = append(examples, strings.TrimRight(example, " \n"))
		}
	}
	return examples
}

func countExamples(block string) int {
	return len(splitExamples(block))
}

// agentExample is the cobra Example of a command, cut to its first examples for an agent.
func agentExample(example string) (string, bool) {
	examples := splitExamples(example)
	if len(examples) <= agentExampleCount {
		return example, false
	}
	return strings.Join(examples[:agentExampleCount], "\n\n"), true
}

// helpPointerRegexp matches a pointer that ends a flag's description, such as (cub help hidden).
var helpPointerRegexp = regexp.MustCompile(`\(cub help [^()]*\)$`)

// flagFirstSentence is the first sentence of a flag's description, as agent help shows it: up to
// a period that ends a sentence, or a semicolon that joins another clause to it, outside
// parentheses, brackets and quotes. The pointer that ends the description, such as
// (cub help guards), is kept when the sentence does not reach it.
func flagFirstSentence(usage string) string {
	depth := 0
	var quote byte
	for i := 0; i < len(usage)-1; i++ {
		c := usage[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
			continue
		case c == '"' || c == '\'':
			// An apostrophe within a word, as in "unit's", opens no quote.
			if c == '"' || i == 0 || usage[i-1] == ' ' || usage[i-1] == '(' {
				quote = c
			}
			continue
		case c == '(' || c == '[' || c == '{':
			depth++
			continue
		case c == ')' || c == ']' || c == '}':
			depth--
			continue
		}
		if depth > 0 || (usage[i+1] != ' ' && usage[i+1] != '\n') {
			continue
		}
		var sentence string
		switch c {
		case ';':
			sentence = usage[:i]
		case '.':
			before := strings.ToLower(usage[:i+1])
			if strings.HasSuffix(before, "e.g.") || strings.HasSuffix(before, "i.e.") || strings.HasSuffix(before, "etc.") || strings.HasSuffix(before, " vs.") {
				continue
			}
			next, _ := utf8.DecodeRuneInString(strings.TrimLeft(usage[i+1:], " \n"))
			if !unicode.IsUpper(next) && !unicode.IsDigit(next) {
				continue
			}
			sentence = usage[:i+1]
		default:
			continue
		}
		if pointer := helpPointerRegexp.FindString(usage); pointer != "" && !strings.Contains(sentence, pointer) {
			sentence = strings.TrimSuffix(sentence, ".") + " " + pointer
		}
		return sentence
	}
	return usage
}

// flagGroupAnnotation names, on a flag, the group of a command's flags it belongs to.
const flagGroupAnnotation = "cub_flag_group"

// flagGroupCommandAnnotation prefixes, on a command, the annotation naming the command that does
// what a group of its flags does on its own, such as cub unit restore for unit update's --restore.
const flagGroupCommandAnnotation = "cub_flag_group_command:"

// groupFlags puts flags, registered on cmd, in a group, which a command's help names on one line
// for an agent, and which `cub <command> --help <group>` describes. A command with many flags
// groups those used together for one purpose, such as merging, so that its help leads with the
// flags most runs of it use. A flag an agent must pass is never grouped.
func groupFlags(cmd *cobra.Command, group string, flags ...string) {
	for _, name := range flags {
		if cmd.Annotations[requiredForAgentsAnnotation] == name {
			panic(fmt.Sprintf("groupFlags: --%s of %s is required of agents, so it cannot be grouped", name, cmd.Name()))
		}
	}
	groupFlagSet(cmd.Flags(), group, flags...)
}

// groupFlagSet is groupFlags for a helper that adds flags to a flag set.
func groupFlagSet(fs *pflag.FlagSet, group string, flags ...string) {
	for _, name := range flags {
		if fs.Lookup(name) == nil {
			panic(fmt.Sprintf("groupFlags: no --%s flag to put in the %s group", name, group))
		}
		if err := fs.SetAnnotation(name, flagGroupAnnotation, []string{group}); err != nil {
			panic(err)
		}
	}
}

// noPositionalArgs is the bulkCreateMode of a create that clones when given no slug.
func noPositionalArgs(args []string, _ func(string) bool) bool {
	return len(args) == 0
}

// groupFlagsOf is groupFlags for a group that command does on its own, which the group's line
// names instead of --help <group>.
func groupFlagsOf(cmd *cobra.Command, group, command string, flags ...string) {
	groupFlags(cmd, group, flags...)
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[flagGroupCommandAnnotation+group] = command
}

func flagGroup(f *pflag.Flag) string {
	if group := f.Annotations[flagGroupAnnotation]; len(group) > 0 {
		return group[0]
	}
	return ""
}

// flagGroups are the groups of cmd's flags, in alphabetical order.
func flagGroups(cmd *cobra.Command) []string {
	var groups []string
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if group := flagGroup(f); group != "" && !slices.Contains(groups, group) {
			groups = append(groups, group)
		}
	})
	slices.Sort(groups)
	return groups
}

// requestedFlagGroup is the group `cub <command> --help <group>` names, or "".
func requestedFlagGroup(cmd *cobra.Command) string {
	words := cmd.Flags().Args()
	if len(words) == 1 && slices.Contains(flagGroups(cmd), words[0]) {
		return words[0]
	}
	return ""
}

// flagGroupHelp is what `cub <command> --help <group>` prints: the group's flags, in full.
func flagGroupHelp(cmd *cobra.Command, group string) string {
	fs := pflag.NewFlagSet(group, pflag.ContinueOnError)
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if flagGroup(f) == group && !f.Hidden {
			fs.AddFlag(f)
		}
	})
	text := fmt.Sprintf("The %s flags of %s:\n%s", group, cmd.CommandPath(), fs.FlagUsages())
	if command := cmd.Annotations[flagGroupCommandAnnotation+group]; command != "" {
		text += fmt.Sprintf("\n%s does this on its own: %s --help\n", command, command)
	}
	return text
}

// flagGroupLine is the line a command's help gives a group of its flags for an agent.
func flagGroupLine(cmd *cobra.Command, group string, names []string) string {
	pointer := fmt.Sprintf("(%s --help %s)", cmd.CommandPath(), group)
	if command := cmd.Annotations[flagGroupCommandAnnotation+group]; command != "" {
		pointer = fmt.Sprintf("(%s --help)", command)
	}
	return fmt.Sprintf("  %s: %s %s", group, strings.Join(names, " "), pointer)
}

// agentMore ends a command's help for an agent with how to see what it left out.
func agentMore(cmd *cobra.Command) string {
	if !IsAgent || helpFull || !agentHelpOmitted {
		return ""
	}
	return fmt.Sprintf("\n\nMore: %s %s", cmd.CommandPath(), helpFullFlag)
}

// printAgentHelp prints cmd's help for an agent with help, cobra's help function, showing the
// parts of its description agentDescription keeps.
func printAgentHelp(cmd *cobra.Command, args []string, help func(*cobra.Command, []string)) {
	long, example := cmd.Long, cmd.Example
	defer func() { cmd.Long, cmd.Example = long, example }()
	var omittedLong, omittedExample bool
	if cmd.Long != "" {
		cmd.Long, omittedLong = agentDescription(cmd.Long)
	}
	cmd.Example, omittedExample = agentExample(cmd.Example)
	agentHelpOmitted = omittedLong || omittedExample
	help(cmd, args)
}

func init() {
	cobra.AddTemplateFunc("agentMore", agentMore)
}

// bulkCreateFlags are the flags with which a create clones entities rather than creating one.
var bulkCreateFlags = []string{"dest-space", "where-space", "filter-space", "name-prefix", "variant-labels", "name-pattern"}

// groupBulkCreateFlags puts the bulk-create flags cmd has, and selection, the flags that select
// the entities to clone, in its bulk group.
func groupBulkCreateFlags(cmd *cobra.Command, selection ...string) {
	var names []string
	for _, name := range bulkCreateFlags {
		if cmd.Flags().Lookup(name) != nil {
			names = append(names, name)
		}
	}
	groupFlags(cmd, "bulk", append(names, selection...)...)
}
