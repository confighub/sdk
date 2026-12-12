// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// What an agent reads first, and each topic, is kept short so that reading one costs little;
// the rest is a command away. A topic that outgrows its budget is split.
const (
	agentHelpBudget = 2048
	helpTopicBudget = 4096
)

func TestHelpTopicsStayWithinBudget(t *testing.T) {
	if n := len(agentHelp()); n > agentHelpBudget {
		t.Errorf("cub help agent is %d bytes, over its budget of %d", n, agentHelpBudget)
	}
	for _, topic := range helpTopics {
		text, _ := helpTopicText(topic.name)
		if n := len(text); n > helpTopicBudget {
			t.Errorf("cub help %s is %d bytes, over the budget of %d for a topic; split it", topic.name, n, helpTopicBudget)
		}
	}
	for _, name := range flagHelpNames() {
		text, _ := flagHelpText(name)
		if n := len(text); n > helpTopicBudget {
			t.Errorf("cub help flags %s is %d bytes, over the budget of %d", name, n, helpTopicBudget)
		}
	}
}

func TestHelpTopicsHaveFilesAndFilesHaveTopics(t *testing.T) {
	entries, err := helpTopicsFS.ReadDir("helptopics")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]bool{}
	for _, entry := range entries {
		if !entry.IsDir() {
			files[strings.TrimSuffix(entry.Name(), ".md")] = true
		}
	}
	for _, topic := range helpTopics {
		if !files[topic.name] {
			t.Errorf("help topic %s has no helptopics/%s.md", topic.name, topic.name)
		}
		delete(files, topic.name)
	}
	delete(files, agentHelpName)
	for name := range files {
		t.Errorf("helptopics/%s.md is not a help topic; add it to helpTopics", name)
	}
	if strings.Contains(agentHelp(), "TOPICS") {
		t.Error("cub help agent did not fill in its list of topics")
	}
}

// `cub help <command>` shows a command's help, so a topic named like a command would hide it.
func TestHelpTopicNamesAreNotCommandNames(t *testing.T) {
	names := map[string]bool{agentHelpName: true, topicsHelpName: true}
	for _, topic := range helpTopics {
		if names[topic.name] {
			t.Errorf("help topic %s is listed twice", topic.name)
		}
		names[topic.name] = true
	}
	for _, cmd := range rootCmd.Commands() {
		for _, name := range append([]string{cmd.Name()}, cmd.Aliases...) {
			if names[name] && name != "help" {
				t.Errorf("help topic %s is also the name of the command cub %s", name, cmd.Name())
			}
		}
	}
}

var (
	helpReferenceRegexp     = regexp.MustCompile("cub help ([a-z][a-z-]*)")
	flagHelpReferenceRegexp = regexp.MustCompile("cub help flags ([a-z][a-z-]*)")
)

// Every `cub help <name>` that help text points to has to name a topic or a command, and every
// `cub help flags <flag>` a flag that it describes, which a flag that names it has to be.
func TestHelpReferencesNameTopicsOrCommands(t *testing.T) {
	valid := map[string]bool{agentHelpName: true, topicsHelpName: true}
	for _, topic := range helpTopics {
		valid[topic.name] = true
	}
	for _, cmd := range rootCmd.Commands() {
		valid[cmd.Name()] = true
	}
	flagPages := map[string]bool{}
	for _, name := range flagHelpNames() {
		flagPages[name] = true
	}
	var problems []string
	check := func(where, text string) {
		for _, match := range helpReferenceRegexp.FindAllStringSubmatch(text, -1) {
			if !valid[match[1]] {
				problems = append(problems, where+": cub help "+match[1])
			}
		}
		for _, match := range flagHelpReferenceRegexp.FindAllStringSubmatch(text, -1) {
			if !flagPages[match[1]] {
				problems = append(problems, where+": cub help flags "+match[1])
			}
		}
	}
	for _, name := range flagHelpNames() {
		text, _ := flagHelpText(name)
		check("cub help flags "+name, text)
	}
	pointsAt := map[string]bool{}
	check("cub help agent", agentHelp())
	for _, topic := range helpTopics {
		text, _ := helpTopicText(topic.name)
		check("cub help "+topic.name, text)
	}
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		check(c.CommandPath(), c.Long+"\n"+c.Example)
		visit := func(f *pflag.Flag) {
			check(c.CommandPath()+" --"+f.Name, f.Usage)
			for _, match := range flagHelpReferenceRegexp.FindAllStringSubmatch(f.Usage, -1) {
				pointsAt[match[1]] = true
			}
		}
		c.Flags().VisitAll(visit)
		c.PersistentFlags().VisitAll(visit)
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(rootCmd)
	for _, name := range flagHelpNames() {
		if !pointsAt[name] {
			problems = append(problems, "cub help flags "+name+": no flag's description points to it")
		}
	}
	if len(problems) > 0 {
		t.Errorf("help names topics that do not exist:\n    %s", strings.Join(problems, "\n    "))
	}
}

func TestHelpCommandRefusesWhatIsNeitherTopicNorCommand(t *testing.T) {
	help := newHelpCommand()
	rootCmd.AddCommand(help)
	defer rootCmd.RemoveCommand(help)
	err := help.RunE(help, []string{"no-such-topic"})
	if err == nil || !strings.Contains(err.Error(), "cub help topics") {
		t.Errorf("cub help no-such-topic: got %v, want an error naming cub help topics", err)
	}
}

func TestHelpWordsLeaveOutCubFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
		help bool
	}{
		{[]string{"--context", "local", "agent"}, "agent", false},
		{[]string{"--debug", "topics"}, "topics", false},
		{[]string{"--context=local", "unit", "list"}, "unit list", false},
		{[]string{"flags", "--where"}, "flags --where", false},
		{[]string{"--debug", "flags", "where"}, "flags where", false},
		{[]string{"--help"}, "", true},
	} {
		words, help := helpWords(rootCmd, tc.args)
		if got := strings.Join(words, " "); got != tc.want || help != tc.help {
			t.Errorf("helpWords(%q) = %q, %v; want %q, %v", tc.args, got, help, tc.want, tc.help)
		}
	}
}
