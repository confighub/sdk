// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"

	"github.com/spf13/cobra"
)

// addToolchainToWhereClause AND's a ToolchainType equality constraint into an existing
// where clause. Mirrors addSpaceIDToWhereClause. Empty toolchain returns the clause
// unchanged so --toolchain can be left unset.
func addToolchainToWhereClause(whereClause, toolchain string) string {
	if toolchain == "" {
		return whereClause
	}
	constraint := fmt.Sprintf("ToolchainType = '%s'", toolchain)
	if whereClause == "" {
		return constraint
	}
	return fmt.Sprintf("%s AND %s", whereClause, constraint)
}

var functionCmd = &cobra.Command{
	Use:               "function",
	Short:             "Function commands",
	Long:              getFunctionCommandGroupHelp(),
	PersistentPreRunE: spacePreRunE,
}

func getFunctionCommandGroupHelp() string {
	baseHelp := `The function subcommands are used to discover and execute functions.

Functions are explained at https://docs.confighub.com/background/entities/function/.
A guide for how to use functions is at https://docs.confighub.com/guide/functions/.

Invoke a function with the verb matching its kind. Each verb rejects functions of
the wrong kind before invoking anything, so a mistake is an error rather than an
unintended write, and an agent or role can be granted "function get" alone:

  get   non-mutating functions (Mutating=false), including validating ones:
        get-container-image, get-replicas, get-placeholders, get-resources, get-yq
  set   mutating functions (Mutating=true):
        set-container-image, set-replicas, set-yq, search-replace, ensure-namespaces
  vet   validating functions (Validating=true):
        vet-schemas, vet-placeholders, vet-cel
  do    any kind. The escape hatch for a single command that must mix kinds.

The verb supplies a missing prefix, so "function set replicas 3" invokes
set-replicas and "function vet placeholders" invokes vet-placeholders.

Arguments are positional, in signature order. To pass them by name
("--parameter-name=value") put "--" before the function name, so that cub does
not read them as its own flags.

Functions are toolchain-specific (Kubernetes/YAML, AppConfig/Properties, etc.)
and operate on the units selected by --space or --variant, --unit, --where, and
--where-data. --where-resource narrows which resources within those units are
operated on, and leaves out the units that contain none. --resource names
exactly one resource the way kubectl does, as <kind>/<name>, finding the unit
that holds it:

  cub function set --variant web/base --resource Deployment/backend set-replicas 3

The units a function returns no output for, and does not change, are named together
on one line at the end. --verbose reports on each of them.

The verbs check a function's kind in the signatures 'cub function list' caches, so an unknown
function name is reported as one rather than failing at the server.

A change made on purpose, which a later merge from upstream must not overwrite, is made with
--guard Override=Upstream (Override=External for a unit with no upstream unit), which records
the paths it writes as local overrides. Leave the guard off when applying a value decided
elsewhere, such as one being promoted.

Some function names are deprecated aliases, which 'cub function list' marks in their
descriptions: yq (use get-yq), yq-i (set-yq), set-image and get-image (set-container-image and
get-container-image), cel-validate (vet-celexpr) and no-placeholders (vet-placeholders).`

	return baseHelp
}

var executorSpace string

func init() {
	addSpaceFlags(functionCmd)
	functionCmd.PersistentFlags().StringVar(&executorSpace, "executor-space", "", "Space ID or slug whose executor to use for builtin functions (org-level only)")
	rootCmd.AddCommand(functionCmd)
}
