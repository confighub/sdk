// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import "github.com/spf13/cobra"

var functionVetCmd = &cobra.Command{
	Use:   "vet <function> [<arg1> ...]",
	Short: "Run validating functions on units",
	Long:  functionVetLong,
	Example: `  # Which units of a space still hold placeholders
  cub function vet --space my-space placeholders

  # Check a rule over every Deployment of a component's prod variant
  cub function vet --variant my-app/prod vet-cel 'r.kind != "Deployment" || r.spec.replicas > 1'`,
	Args:        cobra.MinimumNArgs(0),
	Annotations: map[string]string{"OrgLevel": ""},
	RunE: func(cmd *cobra.Command, args []string) error {
		return runFunctionInvocations(cmd, args, ModeValidating)
	},
}

const functionVetLong = `Run one or more validating functions on units.

Only functions whose signature has Validating=true are accepted; others are
rejected before invocation. Use 'cub function list' to see which functions
are validating.

A missing vet- prefix is supplied, so 'cub function vet placeholders' invokes
vet-placeholders.

For invoking non-mutating inspection functions (e.g. get-container-image), use
'cub function get'. For mutating functions (e.g. set-container-image), use
'cub function set'. 'cub function do' is the mixed escape hatch.

The same validating functions are what a Trigger runs to record a ValidationError on
a unit, which blocks publishing a Release of it; running one here is the ad hoc audit
of the same check. See 'cub trigger create'.`

func init() {
	registerFunctionVerbFlags(functionVetCmd)
	groupFlags(functionVetCmd, "writes", "change-desc", "changeset", "clearance", "guard", "inherited-guard")
	functionCmd.AddCommand(functionVetCmd)
}
