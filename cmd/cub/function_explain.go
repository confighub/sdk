// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

var functionExplainCmd = &cobra.Command{
	Use:         "explain <function>",
	Short:       "Explain a function",
	Long:        getFunctionExplainHelp(),
	Args:        cobra.ExactArgs(1),
	Annotations: map[string]string{"OrgLevel": ""},
	RunE:        functionExplainCmdRun,
}

func getFunctionExplainHelp() string {
	baseHelp := `Explain a function you have access to in this space: its parameters, required and optional,
with their types, constraints and examples; whether it is Mutating, Validating, Hermetic,
Idempotent and Replayable; the resource types it operates on; and a line showing how to
invoke it.

Examples:
` + "```" + `
  # The parameters of set-container-image
  cub function explain set-container-image

  # A function of another toolchain
  cub function explain --toolchain AppConfig/Properties set-yq
` + "```"

	return baseHelp
}

var functionExplainCmdArgs struct {
	host          functionHost
	toolchainType string
}

func init() {
	functionExplainCmd.Flags().StringVar(&functionExplainCmdArgs.host.channel, "channel", "", "Channel whose served function to explain")
	functionExplainCmd.Flags().StringVar(&functionExplainCmdArgs.toolchainType, "toolchain", "Kubernetes/YAML", "Toolchain type to explain a function for")
	addStandardDisplayFlags(functionExplainCmd)
	functionCmd.AddCommand(functionExplainCmd)
}

func functionExplainCmdRun(cmd *cobra.Command, args []string) error {
	toolchainType := functionExplainCmdArgs.toolchainType
	functionName := args[0]

	// Filter the server-side list down to exactly the requested (toolchain, function).
	// The result is not cached locally since it's a filtered listing.
	whereClause := fmt.Sprintf("ToolchainType = '%s' AND FunctionName = '%s'", toolchainType, functionName)
	_, funcs, err := listFunctions(functionExplainCmdArgs.host, whereClause)
	failOnError(err)

	toolchainFuncs, found := funcs[toolchainType]
	if !found {
		failOnError(fmt.Errorf("Toolchain %s not found", toolchainType))
	}
	functionDetails, found := toolchainFuncs[functionName]
	if !found {
		failOnError(fmt.Errorf("Function %s not found", functionName))
	}

	if !quiet && !isAlternativeOutput() {
		displayFunctionDetails(toolchainType, functionName, &functionDetails)
	}
	renderPayload(functionDetails)

	return nil
}

func displayFunctionDetails(toolchainType, functionName string, functionDetails *goclientnew.FunctionSignature) {
	view := tableView()
	view.Append([]string{"Toolchain Type", toolchainType})
	view.Append([]string{"Function Name", functionName})
	view.Append([]string{"Description", functionDetails.Description})
	view.Append([]string{"Required Parameters", fmt.Sprintf("%d", functionDetails.RequiredParameters)})
	view.Append([]string{"Varargs", fmt.Sprintf("%v", functionDetails.VarArgs)})
	view.Append([]string{"Mutating", fmt.Sprintf("%v", functionDetails.Mutating)})
	view.Append([]string{"Validating", fmt.Sprintf("%v", functionDetails.Validating)})
	view.Append([]string{"Hermetic", fmt.Sprintf("%v", functionDetails.Hermetic)})
	view.Append([]string{"Idempotent", fmt.Sprintf("%v", functionDetails.Idempotent)})
	view.Append([]string{"Replayable", fmt.Sprintf("%v", functionDetails.Replayable)})
	if functionDetails.FunctionType != "" {
		view.Append([]string{"Function Type", functionDetails.FunctionType})
	}
	if functionDetails.AttributeName != "" {
		view.Append([]string{"Attribute Name", functionDetails.AttributeName})
	}
	if len(functionDetails.AffectedResourceTypes) != 0 {
		affectedTypes := ""
		for i, affectedType := range functionDetails.AffectedResourceTypes {
			if i > 0 {
				affectedTypes += ", "
			}
			affectedTypes += affectedType
		}
		view.Append([]string{"Affected Resource Types", affectedTypes})
	}

	// Generate usage string. Name the verb that matches the function's kind, since
	// that is the command the reader should actually run: it rejects a wrong-kind
	// function before invoking anything, and it is what scopes an agent's or role's
	// permissions to an operation class. `do` accepts any kind and stays the escape
	// hatch for a request that must mix them.
	verb := "get"
	switch {
	case functionDetails.Mutating:
		verb = "set"
	case functionDetails.Validating:
		verb = "vet"
	}
	usageStr := fmt.Sprintf("Usage: cub function %s -- %s", verb, functionName)
	for _, param := range functionDetails.Parameters {
		if param.Required {
			usageStr += fmt.Sprintf(" <%s>", param.ParameterName)
		} else {
			usageStr += fmt.Sprintf(" [--%s=%s]", param.ParameterName, param.DataType)
		}
	}
	if functionDetails.VarArgs {
		usageStr += " ..."
	}
	tprintRaw(usageStr)
	tprintRaw("")

	view.Render()
	view = tableView()
	view.SetHeader([]string{"Parameter", "Name", "Data-Type", "Required", "Description", "Example", "Default", "Constraint"})
	rstring := map[bool]string{true: "required", false: "optional"}
	for i, param := range functionDetails.Parameters {
		constraint := ""
		if param.Regexp != "" {
			constraint = param.Regexp
		}
		// TODO: Min and Max aren't pointers, so it's not possible to differentiate set to zero from unset
		view.Append([]string{fmt.Sprintf("%d", i), param.ParameterName, param.DataType, rstring[param.Required], param.Description, param.Example, param.DefaultValue, constraint})
	}
	view.Render()
}
