// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import "github.com/spf13/cobra"

var functionGetCmd = &cobra.Command{
	Use:   "get <function> [<arg1> ...]",
	Short: "Run non-mutating functions on units",
	Long:  functionGetLong,
	Example: `  # The replicas of each Deployment in a space, one value per line
  cub function get --space my-space --where-resource "ConfigHub.ResourceType = 'apps/v1/Deployment'" \
    --show values get-yq '.spec.replicas'

  # The image of the app container in one unit
  cub function get --space my-space --unit my-deployment get-container-image app

  # The data of the ConfigMaps in every space of a component's prod variant
  cub function get --variant my-app/prod --where-resource "ConfigHub.ResourceType = 'v1/ConfigMap'" get-yq '.data'

  # One resource, named rather than found by its unit
  cub function get --variant my-app/base --resource Deployment/backend get-yq '.spec.template.spec'`,
	Args:        cobra.MinimumNArgs(0),
	Annotations: map[string]string{"OrgLevel": ""},
	RunE: func(cmd *cobra.Command, args []string) error {
		return runFunctionInvocations(cmd, args, ModeNonMutating)
	},
}

const functionGetLong = `Run one or more non-mutating functions on units.

Only functions whose signature has Mutating=false are accepted (includes both
plain read-only and validating functions). Mutating functions are rejected;
use 'cub function set' for those.

Non-mutating means a function does not change the units' configuration data, not that
it has no effect at all: --update-validation-results with --trigger records
ValidationErrors and ValidationWarnings on the units.

A missing get- prefix is supplied, so 'cub function get replicas' invokes
get-replicas.

Default output is the Outputs section of each function response. Select other
sections with --show: output (default), values, data. --show values strips the
per-unit envelope and emits the raw scalars from an AttributeValueList, which is
usually what you want when reading one attribute across many units.`

func init() {
	registerFunctionVerbFlags(functionGetCmd)
	groupFlags(functionGetCmd, "writes", "change-desc", "changeset", "clearance", "guard", "inherited-guard")
	groupFlags(functionGetCmd, "stored", "trigger", "invocation", "update-validation-results")
	functionCmd.AddCommand(functionGetCmd)
}
