// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"os"
	"strings"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// requiredForAgentsAnnotation names, on a command, the flag an agent has to set
// for the command to write: the description the write records. A person may leave
// it off; an agent states why it makes each change, so that whoever reads the
// history later learns it.
const requiredForAgentsAnnotation = "RequiredForAgents"

// requiredForAgentsSuffix ends the usage line of a flag that agents have to set.
const requiredForAgentsSuffix = " (required when CONFIGHUB_AGENT is set)"

// requireForAgents marks flag, already registered on cmd, as one an agent has to
// set unless the command is a dry run. globalPreRun checks it before the command
// makes any request.
func requireForAgents(cmd *cobra.Command, flag string) {
	f := cmd.Flags().Lookup(flag)
	if f == nil {
		panic(fmt.Sprintf("requireForAgents: %s has no --%s flag", cmd.CommandPath(), flag))
	}
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[requiredForAgentsAnnotation] = flag
	if IsAgent {
		f.Usage += requiredForAgentsSuffix
	}
}

// bulkCreateMode says whether a create's arguments, and the flags changed reports set, ask it to
// clone entities rather than create one.
type bulkCreateMode func(args []string, changed func(flag string) bool) bool

// bulkCreateModes holds the bulkCreateMode of each command requireForAgentsOfOne marked.
var bulkCreateModes = map[*cobra.Command]bulkCreateMode{}

// requireForAgentsOfOne is requireForAgents for a create whose bulk mode clones entities, which
// keep the descriptions of the entities they were cloned from: an agent has to set the flag only to
// create one entity.
func requireForAgentsOfOne(cmd *cobra.Command, flag string, isBulk bulkCreateMode) {
	requireForAgents(cmd, flag)
	bulkCreateModes[cmd] = isBulk
	if IsAgent {
		f := cmd.Flags().Lookup(flag)
		f.Usage = strings.TrimSuffix(f.Usage, requiredForAgentsSuffix) + " (required when CONFIGHUB_AGENT is set, unless cloning)"
	}
}

// requireForAgentsWhenMutating marks --change-desc on a command that writes only
// when a function it runs is mutating. The command checks it itself, with
// checkChangeDescForMutatingFunctions, once it knows the functions.
func requireForAgentsWhenMutating(cmd *cobra.Command) {
	f := cmd.Flags().Lookup("change-desc")
	if f == nil {
		panic(fmt.Sprintf("requireForAgentsWhenMutating: %s has no --change-desc flag", cmd.CommandPath()))
	}
	if IsAgent {
		f.Usage += " (required when CONFIGHUB_AGENT is set and a function it runs is mutating)"
	}
}

// checkRequiredForAgents fails a command an agent runs, with args, without the
// flag requireForAgents marked on it. A dry run records nothing, so it requires
// nothing.
func checkRequiredForAgents(cmd *cobra.Command, args []string) error {
	if !IsAgent {
		return nil
	}
	flag, ok := cmd.Annotations[requiredForAgentsAnnotation]
	if !ok || isDryRun(cmd) || flagHasValue(cmd, flag) {
		return nil
	}
	if isBulk := bulkCreateModes[cmd]; isBulk != nil && isBulk(args, cmd.Flags().Changed) {
		return nil
	}
	return requiredForAgentsError(flag)
}

// checkChangeDescForMutatingFunctions fails an invocation an agent makes without
// --change-desc when it could write: it is not a dry run, and a function it runs
// is mutating, or is one whose signature cub cannot find.
func checkChangeDescForMutatingFunctions(cmd *cobra.Command, body *goclientnew.FunctionInvocationsRequest) error {
	if !IsAgent || isDryRun(cmd) || flagHasValue(cmd, "change-desc") {
		return nil
	}
	names := invokedFunctionNames(body)
	sigs := functionSignaturesFor(names)
	for _, name := range names {
		if sig, ok := sigs[name]; !ok || sig.Mutating {
			return requiredForAgentsError("change-desc")
		}
	}
	return nil
}

// isDryRun says whether the command has --dry-run and it is set.
func isDryRun(cmd *cobra.Command) bool {
	f := cmd.Flags().Lookup("dry-run")
	return f != nil && f.Value.String() == "true"
}

// flagHasValue says whether the flag was given a value that is not blank.
func flagHasValue(cmd *cobra.Command, flag string) bool {
	f := cmd.Flags().Lookup(flag)
	return f != nil && f.Changed && strings.TrimSpace(f.Value.String()) != ""
}

func requiredForAgentsError(flag string) error {
	what := "why this change is made"
	if flag == "description" {
		what = "what this is for"
	}
	return fmt.Errorf("--%s is required when CONFIGHUB_AGENT is set: say in your own words %s", flag, what)
}

// noPromptReason says why cub does not ask a question on stdin, or "" when it
// may: a terminal answers it, and no agent runs cub. Some agent harnesses give
// the commands they run a pseudo-terminal, so a terminal alone does not mean
// that a person will answer.
func noPromptReason() string {
	if IsAgent {
		return "cub does not ask when CONFIGHUB_AGENT is set"
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "there is no terminal to ask on"
	}
	return ""
}

// canPrompt says whether cub may ask a question on stdin.
func canPrompt() bool {
	return noPromptReason() == ""
}

// noEditorForAgents fails a command that opens an editor, which an agent cannot
// use, and names the commands that do the same without one.
func noEditorForAgents(command, instead string) error {
	if !IsAgent {
		return nil
	}
	return fmt.Errorf("%s opens an editor, which cub does not do when CONFIGHUB_AGENT is set; instead, %s", command, instead)
}
