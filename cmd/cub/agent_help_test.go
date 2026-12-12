// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// agentCommandHelpBudget is the most a command's help may print for an agent. A command over it
// groups its flags, or leads with fewer examples.
const agentCommandHelpBudget = 4096

// renderAgentHelp is what `cub <command> --help` prints for cmd with CONFIGHUB_AGENT set.
func renderAgentHelp(t *testing.T, cmd *cobra.Command) string {
	t.Helper()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	defer cmd.SetOut(nil)
	cmd.InitDefaultHelpFlag()
	printAgentHelp(cmd, nil, cmd.HelpFunc())
	return buf.String()
}

// asAgent says whether the test is running with CONFIGHUB_AGENT set, as cub reads it when it
// starts. If it is not, asAgent runs the test again in a process of its own that has it set, and
// reports its result: help is decided while cub starts, so setting IsAgent later would not show
// what an agent reads.
func asAgent(t *testing.T) bool {
	t.Helper()
	if IsAgent {
		return true
	}
	run := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	run.Env = append(os.Environ(), "CONFIGHUB_AGENT=test")
	out, err := run.CombinedOutput()
	if err != nil {
		t.Errorf("as an agent: %v\n%s", err, out)
	}
	return false
}

func walkCommands(cmd *cobra.Command, visit func(*cobra.Command)) {
	visit(cmd)
	for _, sub := range cmd.Commands() {
		walkCommands(sub, visit)
	}
}

func TestAgentCommandHelpStaysWithinBudget(t *testing.T) {
	if !asAgent(t) {
		return
	}
	walkCommands(rootCmd, func(cmd *cobra.Command) {
		if cmd.Hidden {
			return
		}
		if n := len(renderAgentHelp(t, cmd)); n > agentCommandHelpBudget {
			t.Errorf("%s --help is %d bytes for an agent, over the budget of %d; group its flags (groupFlags), or lead with fewer examples",
				cmd.CommandPath(), n, agentCommandHelpBudget)
		}
	})
}

func TestAgentCommandHelpSaysHowToSeeTheRest(t *testing.T) {
	if !asAgent(t) {
		return
	}
	cmd, _, err := rootCmd.Find([]string{"unit", "update"})
	if err != nil {
		t.Fatal(err)
	}
	help := renderAgentHelp(t, cmd)
	for _, want := range []string{
		"Examples:",
		"--change-desc string",
		"  merge: --",
		"(cub unit update --help merge)",
		"  restore: --restore (cub unit restore --help)",
		"\nAlso: ",
		"\nMore: cub unit update --help-full",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("cub unit update --help for an agent has no %q:\n%s", want, help)
		}
	}
	if strings.Contains(help, "--merge-base string") {
		t.Errorf("cub unit update --help for an agent describes a flag of its merge group:\n%s", help)
	}
}

func TestFlagGroupsNameCommandsThatExist(t *testing.T) {
	walkCommands(rootCmd, func(cmd *cobra.Command) {
		for _, group := range flagGroups(cmd) {
			if !strings.Contains(flagGroupHelp(cmd, group), "--") {
				t.Errorf("%s --help %s describes no flag", cmd.CommandPath(), group)
			}
			command := cmd.Annotations[flagGroupCommandAnnotation+group]
			if command == "" {
				continue
			}
			target, _, err := rootCmd.Find(strings.Fields(strings.TrimPrefix(command, "cub "))[0:])
			if err != nil || target.CommandPath() != command {
				t.Errorf("the %s group of %s names %s, which is not a command", group, cmd.CommandPath(), command)
			}
		}
	})
}

// Each example of a command that writes passes the flag cub requires of an agent, or is a dry run,
// so that an agent that copies one is not refused.
func TestExamplesPassTheFlagsAgentsMust(t *testing.T) {
	continuation := regexp.MustCompile(`\\\n\s*`)
	var problems []string
	walkCommands(rootCmd, func(cmd *cobra.Command) {
		flag := cmd.Annotations[requiredForAgentsAnnotation]
		if flag == "" {
			return
		}
		for _, line := range strings.Split(continuation.ReplaceAllString(cmd.Long+"\n"+cmd.Example, " "), "\n") {
			line = strings.TrimSpace(line)
			if _, piped, ok := strings.Cut(line, "| "+cmd.CommandPath()+" "); ok {
				line = cmd.CommandPath() + " " + piped
			}
			if !strings.HasPrefix(line, cmd.CommandPath()+" ") {
				continue
			}
			args, set := exampleArgs(t, cmd, strings.TrimPrefix(line, cmd.CommandPath()+" "))
			if set[flag] || set["dry-run"] {
				continue
			}
			if isBulk := bulkCreateModes[cmd]; isBulk != nil && isBulk(args, func(f string) bool { return set[f] }) {
				continue
			}
			problems = append(problems, line)
		}
	})
	if len(problems) > 0 {
		t.Errorf("examples lack the --change-desc or --description cub requires of an agent:\n    %s",
			strings.Join(problems, "\n    "))
	}
}

// exampleArgs splits the words of an example after its command path, as a shell would, into its
// positional arguments and the set of flags it sets. Text from a redirection or a pipe on is not
// the command's.
func exampleArgs(t *testing.T, cmd *cobra.Command, line string) (args []string, set map[string]bool) {
	t.Helper()
	var words []string
	var word strings.Builder
	inWord := false
	var quote rune
	for _, r := range line {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		words = append(words, word.String())
	}
	lookup := func(name string, short bool) *pflag.Flag {
		for _, fs := range []*pflag.FlagSet{cmd.Flags(), cmd.InheritedFlags()} {
			if short {
				if f := fs.ShorthandLookup(name); f != nil {
					return f
				}
			} else if f := fs.Lookup(name); f != nil {
				return f
			}
		}
		return nil
	}
	set = map[string]bool{}
	for i := 0; i < len(words); i++ {
		w := words[i]
		switch {
		case w == "<" || w == "|" || w == ">" || w == "&&":
			return args, set
		case w == "--":
			return append(args, words[i+1:]...), set
		case strings.HasPrefix(w, "-") && len(w) > 1:
			name, _, hasValue := strings.Cut(strings.TrimLeft(w, "-"), "=")
			f := lookup(name, !strings.HasPrefix(w, "--"))
			if f == nil {
				t.Errorf("%s has no flag %s, which an example of it passes", cmd.CommandPath(), w)
				continue
			}
			set[f.Name] = true
			if !hasValue && f.NoOptDefVal == "" {
				i++
			}
		default:
			args = append(args, w)
		}
	}
	return args, set
}

// maxFlagFirstSentence is the longest first sentence of a flag's description that an agent is
// shown, in bytes. One longer rarely stands alone; end it sooner, and let the rest follow.
const maxFlagFirstSentence = 260

func TestFlagFirstSentencesStandAlone(t *testing.T) {
	walkCommands(rootCmd, func(cmd *cobra.Command) {
		cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
			if sentence := flagFirstSentence(f.Usage); len(sentence) > maxFlagFirstSentence {
				t.Errorf("the first sentence of --%s of %s is %d bytes, over %d: %s",
					f.Name, cmd.CommandPath(), len(sentence), maxFlagFirstSentence, sentence)
			}
		})
	})
}

func TestAgentDescriptionKeepsTheFirstParagraphAndExamples(t *testing.T) {
	long := "First paragraph,\nin two lines.\n\nSecond paragraph.\n\nExamples:\n```\n  # One\n  cub a\n\n  # Two\n  cub b\n\n  # Three\n  cub c\n\n  # Four\n  cub d\n\n  # Five\n  cub e\n```\n\nAfter."
	got, omitted := agentDescription(long)
	want := "First paragraph,\nin two lines.\n\nExamples:\n```\n  # One\n  cub a\n\n  # Two\n  cub b\n\n  # Three\n  cub c\n\n  # Four\n  cub d\n```"
	if got != want || !omitted {
		t.Errorf("agentDescription = %q, %v; want %q, true", got, omitted, want)
	}
	if got, omitted := agentDescription("Only this."); got != "Only this." || omitted {
		t.Errorf("agentDescription of one paragraph = %q, %v", got, omitted)
	}
	short := "Lead.\n\nExamples:\n```\n  # One\n  cub a\n```\n"
	if got, omitted := agentDescription(short); got != strings.TrimSpace(short) || omitted {
		t.Errorf("agentDescription of a paragraph and an example = %q, %v", got, omitted)
	}
}

func TestFlagFirstSentence(t *testing.T) {
	for in, want := range map[string]string{
		"replace the configuration with nothing; the next release removes it":              "replace the configuration with nothing",
		"set a field, as <path>=<value> (repeatable; cub help flags set)":                  "set a field, as <path>=<value> (repeatable; cub help flags set)",
		"guards, as KEY=VALUE[;VALUE...] (repeatable). Without it, none (cub help guards)": "guards, as KEY=VALUE[;VALUE...] (repeatable) (cub help guards)",
		"name prefixes, e.g. dev- for the clones. They are added":                          "name prefixes, e.g. dev- for the clones.",
		"the unit's slug, or 'a; b' quoted; more":                                          "the unit's slug, or 'a; b' quoted",
		"Write payload to FILE.":          "Write payload to FILE.",
		"a version such as 1.2. the rest": "a version such as 1.2. the rest",
		"change order to promote; or, with --restore, a start (cub help flags change-order)": "change order to promote (cub help flags change-order)",
	} {
		if got := flagFirstSentence(in); got != want {
			t.Errorf("flagFirstSentence(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExpandHelpFull(t *testing.T) {
	defer func() { helpFull = false }()
	got := expandHelpFull([]string{"unit", "update", "--help-full"})
	if strings.Join(got, " ") != "unit update --help" || !helpFull {
		t.Errorf("expandHelpFull = %v, helpFull %v", got, helpFull)
	}
	helpFull = false
	got = expandHelpFull([]string{"function", "do", "--", "--help-full"})
	if strings.Join(got, " ") != "function do -- --help-full" || helpFull {
		t.Errorf("expandHelpFull changed an argument after --: %v, helpFull %v", got, helpFull)
	}
}
