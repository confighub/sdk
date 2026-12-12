// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"embed"
	"fmt"
	"strings"

	"github.com/confighub/sdk/core/cubapi"
	"github.com/spf13/cobra"
)

const (
	CONFIGHUB_DIR = ".confighub"
)

// The help topics, and the start an agent reads first, are markdown files so that they read
// the same in a terminal and in the generated CLI reference.
//
//go:embed helptopics/*.md helptopics/flags/*.md
var helpTopicsFS embed.FS

// IsAgent says that an AI agent runs cub: CONFIGHUB_AGENT is set.
var IsAgent bool = cubapi.IsAgent()

type helpTopic struct {
	name    string
	summary string
}

// helpTopics are the topics of `cub help <topic>`, in the order --help-overview prints them.
// A topic is named for a task rather than an entity, and its name must not be a command's,
// since `cub help <command>` shows that command's help.
var helpTopics = []helpTopic{
	{"start", "Sign in, choose a context, and set up shell completion"},
	{"model", "What ConfigHub is: Components, variants, Spaces, Units, Links and the rest"},
	{"commands", "How commands are named, and how they name entities"},
	{"lookup", "Where to look up commands, fields, functions and documentation"},
	{"rules", "How to change configuration safely"},
	{"flags", "The selection and input flags most commands share"},
	{"output", "Output formats, reading JSON output, and deprecated output flags"},
	{"exit-codes", "What each exit status means, and what to do next"},
	{"onboard", "Create a Component, its base and variants, and Units"},
	{"change-config", "Read and change configuration with functions, or as a file"},
	{"drafts", "Draft a change without locking the Space, then land it"},
	{"promote", "Carry a change from a base to its variants, with or without a ChangeOrder"},
	{"publish", "Approve and publish Releases, and see what one ships"},
	{"undo", "Revert a change, back out a ChangeOrder, or restore a Unit"},
	{"guards", "Hold values against merges and changes, and resolve Conflicts"},
	{"validation", "Triggers and validation errors"},
	{"find", "Find Units and resources by their attributes or their configuration"},
	{"trace", "Find where a value came from, and who did what"},
	{"links", "Relate Units with Links"},
	{"backing-units", "Manage Triggers, Filters and other entities as YAML documents"},
	{"kubernetes", "Read the Kubernetes resources in Units, and work with clusters"},
	{"appconfig", "Keep application config files in Units of their own, deployed as ConfigMaps"},
	{"packages", "Install packages such as k8sbot into a Space"},
	{"plugins", "Install and manage cub plugins, and what a plugin receives"},
	{"hidden", "Hide, archive and select hidden entities"},
	{"permissions", "Grant permissions, and list what you may act on"},
}

const (
	agentHelpName  = "agent"
	topicsHelpName = "topics"
	flagsHelpName  = "flags"
)

// flagHelpText is what `cub help flags <flag>` prints: the whole description of a flag whose
// help on each command that takes it is one line pointing here.
func flagHelpText(name string) (string, bool) {
	content, err := helpTopicsFS.ReadFile("helptopics/flags/" + strings.TrimPrefix(name, "--") + ".md")
	if err != nil {
		return "", false
	}
	return string(content), true
}

// flagHelpNames are the flags `cub help flags <flag>` describes, in alphabetical order.
func flagHelpNames() []string {
	entries, err := helpTopicsFS.ReadDir("helptopics/flags")
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, strings.TrimSuffix(entry.Name(), ".md"))
	}
	return names
}

func helpTopicText(name string) (string, bool) {
	for _, topic := range helpTopics {
		if topic.name == name {
			content, err := helpTopicsFS.ReadFile("helptopics/" + name + ".md")
			if err != nil {
				return "", false
			}
			return string(content), true
		}
	}
	return "", false
}

// agentHelp is what `cub help agent` prints: what an agent needs before it runs a command, and
// where to read the rest. It names the topics without describing them, to stay short.
func agentHelp() string {
	content, err := helpTopicsFS.ReadFile("helptopics/agent.md")
	if err != nil {
		return ""
	}
	var lines []string
	line := "   "
	for i, topic := range helpTopics {
		word := " " + topic.name
		if i < len(helpTopics)-1 {
			word += ","
		}
		if len(line)+len(word) > 96 {
			lines = append(lines, line)
			line = "   "
		}
		line += word
	}
	lines = append(lines, line)
	return strings.Replace(string(content), "TOPICS", strings.Join(lines, "\n"), 1)
}

// helpTopicsList is what `cub help topics` prints.
func helpTopicsList() string {
	width := 0
	for _, topic := range helpTopics {
		width = max(width, len(topic.name))
	}
	var b strings.Builder
	b.WriteString("Help topics, shown with cub help <topic>:\n\n")
	fmt.Fprintf(&b, "  %-*s  %s\n", width, agentHelpName, "Start here if you are an AI agent")
	for _, topic := range helpTopics {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, topic.name, topic.summary)
	}
	b.WriteString("\ncub --help-overview prints every topic, in this order.\n")
	return b.String()
}

// cliOverview is every topic, in order, and then every flag `cub help flags` describes: what
// --help-overview prints for a person, and the CLI overview in the generated reference, which
// has no other copy of those flags' whole descriptions.
func cliOverview() string {
	var b strings.Builder
	b.WriteString("# cub CLI Overview\n")
	for _, topic := range helpTopics {
		text, _ := helpTopicText(topic.name)
		b.WriteString("\n")
		b.WriteString(text)
	}
	for _, name := range flagHelpNames() {
		text, _ := flagHelpText(name)
		b.WriteString("\n")
		b.WriteString(text)
	}
	return b.String()
}

// getFormattedOverview returns what --help-overview prints: every topic, after the start for
// an agent when an agent runs it.
func getFormattedOverview() string {
	if IsAgent {
		return agentHelp() + "\n" + cliOverview()
	}
	return cliOverview()
}

func getSimpleHelp() string {
	return `Command line tool for using ConfigHub

AI agents should set CONFIGHUB_AGENT to their name, or to 1, for every cub command, and run cub help agent first.
cub help topics lists the help topics.`
}

func newHelpCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "help [topic | flags <flag> | command]",
		Short: "Help about any command, or a help topic",
		Long: `Help about any command, or a help topic.

  cub help agent          what an AI agent needs to know first
  cub help topics         the help topics, such as promote, undo and exit-codes
  cub help <topic>        one topic
  cub help flags <flag>   the whole description of a flag whose help points there
  cub help <command>      a command's help, as cub <command> --help shows it`,
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			var completions []string
			if len(args) == 1 && args[0] == flagsHelpName {
				for _, name := range flagHelpNames() {
					if strings.HasPrefix(name, toComplete) {
						completions = append(completions, name)
					}
				}
				return completions, cobra.ShellCompDirectiveNoFileComp
			}
			if len(args) == 0 {
				for _, name := range append([]string{agentHelpName, topicsHelpName}, helpTopicNames()...) {
					if strings.HasPrefix(name, toComplete) {
						completions = append(completions, name)
					}
				}
			}
			parent, _, err := cmd.Root().Find(args)
			if err != nil {
				parent = cmd.Root()
			}
			for _, sub := range parent.Commands() {
				if sub.IsAvailableCommand() && sub.Name() != "help" && strings.HasPrefix(sub.Name(), toComplete) {
					completions = append(completions, sub.Name())
				}
			}
			return completions, cobra.ShellCompDirectiveNoFileComp
		},
		// Flags are not parsed, so that `cub help flags --where` names the flag rather than
		// passing one to help.
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			args, askedForHelp := helpWords(cmd.Root(), args)
			if askedForHelp {
				return cmd.Help()
			}
			if len(args) == 2 && args[0] == flagsHelpName {
				if text, ok := flagHelpText(args[1]); ok {
					fmt.Print(text)
					return nil
				}
				if f := sharedOrGlobalFlag(cmd.Root(), args[1]); f != nil {
					fmt.Print(flagUsageText(f))
					return nil
				}
				return fmt.Errorf("--%s is not shared by commands, so the --help of a command that takes it describes it; cub help flags describes shared and global flags, and has pages for %s",
					strings.TrimLeft(args[1], "-"), strings.Join(flagHelpNames(), ", "))
			}
			if len(args) == 1 {
				switch args[0] {
				case agentHelpName:
					fmt.Print(agentHelp())
					return nil
				case topicsHelpName:
					fmt.Print(helpTopicsList())
					return nil
				}
				if text, ok := helpTopicText(args[0]); ok {
					fmt.Print(text)
					return nil
				}
			}
			target, _, err := cmd.Root().Find(args)
			if target == nil || err != nil || (len(args) > 0 && target == cmd.Root()) {
				return fmt.Errorf("%q is neither a help topic nor a command; cub help topics lists the topics, and cub --help the commands", strings.Join(args, " "))
			}
			target.InitDefaultHelpFlag()
			target.InitDefaultVersionFlag()
			return target.Help()
		},
	}
}

// helpWords are the words of `cub help` that name a topic, a flag or a command. Flags are not
// parsed for help, so cub's own, such as --context, are left out here, with their values; the
// flag `cub help flags` names is kept. askedForHelp says that -h or --help asked for help's own.
func helpWords(root *cobra.Command, args []string) (words []string, askedForHelp bool) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case len(words) == 1 && words[0] == flagsHelpName:
			words = append(words, arg)
		case arg == "-h" || arg == "--help":
			askedForHelp = true
		case !strings.HasPrefix(arg, "-") || arg == "-":
			words = append(words, arg)
		default:
			name, _, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
			f := root.PersistentFlags().Lookup(name)
			if f == nil && len(name) == 1 {
				f = root.PersistentFlags().ShorthandLookup(name)
			}
			if f != nil && !hasValue && f.NoOptDefVal == "" {
				i++
			}
		}
	}
	return words, askedForHelp
}

func helpTopicNames() []string {
	names := make([]string, len(helpTopics))
	for i, topic := range helpTopics {
		names[i] = topic.name
	}
	return names
}

func init() {
	rootCmd.SetHelpCommand(newHelpCommand())
}
