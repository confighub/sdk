// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import "github.com/spf13/cobra"

var functionSetCmd = &cobra.Command{
	Use:   "set <function> [<arg1> ...]",
	Short: "Run mutating functions on units",
	Long:  functionSetLong,
	Example: `  # Preview a new image for the app container in each unit of a space, path by path
  cub function set --space my-space --dry-run -o mutations set-container-image app nginx:1.25

  # Set it
  cub function set --space my-space --where "Slug = 'web'" set-container-image app nginx:1.25 \
    --change-desc "Upgrade nginx to 1.25"

  # Scale one Deployment, named rather than found by its unit, and show the configuration it leaves
  cub function set --variant my-app/prod --resource Deployment/backend --show data set-replicas 3 \
    --change-desc "Scale to 3 replicas for the launch"`,
	Args:        cobra.MinimumNArgs(0),
	Annotations: map[string]string{"OrgLevel": ""},
	RunE: func(cmd *cobra.Command, args []string) error {
		return runFunctionInvocations(cmd, args, ModeMutating)
	},
}

const functionSetLong = `Run one or more mutating functions on units.

Only functions whose signature has Mutating=true are accepted; non-mutating
functions are rejected. For inspection use 'cub function get'; for validation
use 'cub function vet'.

A missing set- prefix is supplied, so 'cub function set replicas 3' invokes
set-replicas.

Pass --change-desc to record why the change was made; it becomes the new
revision's description. Pass --guard Override=Upstream (Override=External for a
unit with no upstream unit) to record the paths this change writes as local
overrides, so a later merge does not overwrite them -- leave it off when
applying a value decided elsewhere, such as propagating a release.
`

func init() {
	registerFunctionVerbFlags(functionSetCmd)
	requireForAgents(functionSetCmd, "change-desc")
	groupFlags(functionSetCmd, "stored", "trigger", "invocation", "update-validation-results")
	functionCmd.AddCommand(functionSetCmd)
}
