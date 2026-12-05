// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

var invocationDeleteCmd = &cobra.Command{
	Use:   "delete [<slug or id>]",
	Short: "Delete an invocation or multiple invocations",
	Long: getCommandHelp(`Delete an invocation or multiple invocations using bulk operations.

--archive keeps the invocation rather than deleting it: it stays, hidden with the reason Archived
and named by a slug made from its ID, with its backing unit archived with it, until it is unarchived
with cub invocation unarchive. It is refused while a live trigger, link or change order runs it.
Delete an archived invocation to delete it for good.

Single invocation delete:
`+"```"+`
  cub invocation delete my-invocation
`+"```"+`

Bulk delete with --where:

Delete multiple invocations at once based on search criteria.

Examples:
`+"```"+`
  # Delete all invocations for a specific function
  cub invocation delete --space my-space --where "FunctionInvocations.*.FunctionName = 'vet-celexpr'"

  # Delete invocations for specific toolchain
  cub invocation delete --space my-space --where "ToolchainType = 'Kubernetes/YAML'"

  # Delete invocations across the organization: without --space, --where spans every space
  cub invocation delete --where "Labels.cleanup = 'true'"

  # Delete specific invocations by slug
  cub invocation delete --space my-space --invocation my-invocation,another-invocation
`+"```"+`
`, ""),
	Args:        cobra.MaximumNArgs(1), // Allow 0 or 1 args (0 for bulk mode)
	RunE:        invocationDeleteCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

var (
	invocationDeleteIdentifiers []string
)

func init() {
	addStandardDeleteFlags(invocationDeleteCmd)
	addArchiveFlag(invocationDeleteCmd)
	addPruneFlag(invocationDeleteCmd, "Invocation")
	enableWhereFlag(invocationDeleteCmd)
	enableFilterFlag(invocationDeleteCmd)
	invocationDeleteCmd.Flags().StringSliceVar(&invocationDeleteIdentifiers, "invocation", []string{}, "target specific invocations by slug or UUID for bulk delete (can be repeated or comma-separated)")
	invocationCmd.AddCommand(invocationDeleteCmd)
}

func checkInvocationDeleteConflictingArgs(args []string) bool {
	// Check for bulk delete mode: no positional args
	isBulkDeleteMode := len(args) == 0

	if isBulkDeleteMode {
		// Check for mutual exclusivity between --invocation and --where flags
		if len(invocationDeleteIdentifiers) > 0 && where != "" {
			failOnError(fmt.Errorf("--invocation and --where flags are mutually exclusive"))
		}

	} else {
		// Single delete mode validation
		if len(args) != 1 {
			failOnError(fmt.Errorf("single invocation delete requires exactly one argument: <slug or id>"))
		}

		if filter != "" || where != "" || len(invocationDeleteIdentifiers) > 0 {
			failOnError(fmt.Errorf("--filter, --where, or --invocation can only be specified with no positional arguments"))
		}
	}

	return isBulkDeleteMode
}

func runBulkInvocationDelete() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build WHERE clause from invocation identifiers or use provided where clause
	var effectiveWhere string
	if len(invocationDeleteIdentifiers) > 0 {
		whereClause, err := buildWhereClauseFromInvocations(invocationDeleteIdentifiers)
		if err != nil {
			return err
		}
		effectiveWhere = whereClause
	} else {
		effectiveWhere = where
	}

	// Add space constraint to the where clause only if not org level
	effectiveWhere = addSpaceIDToWhereClause(effectiveWhere, selectedSpaceID)

	// Build bulk delete parameters
	include := "SpaceID"
	params := &goclientnew.BulkDeleteInvocationsParams{
		DryRun:  dryRunParam(),
		Where:   &effectiveWhere,
		Include: &include,
	}
	params.IncludeHidden = includeHiddenParam()
	params.FromBackingUnits = fromBackingUnitsParam()
	params.Archive = archiveParam()
	if filterID != "" {
		params.Filter = &filterID
	}

	// Call the bulk delete API
	bulkRes, err := cubClientNew.BulkDeleteInvocationsWithResponse(ctx, params)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	// Handle the response
	return handleBulkInvocationDeleteResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), deleteOperationName(), effectiveWhere)
}

func invocationDeleteCmdRun(cmd *cobra.Command, args []string) error {
	isBulkDeleteMode := checkInvocationDeleteConflictingArgs(args)

	if isBulkDeleteMode {
		return runBulkInvocationDelete()
	}

	// Single invocation delete logic
	invocationDetails, err := resolveInvocation(args[0], selectedSpaceID, "*") // get all fields for now
	if err != nil {
		return err
	}
	deleteRes, err := cubClientNew.DeleteInvocationWithResponse(ctx, invocationDetails.Invocation.SpaceID, invocationDetails.Invocation.InvocationID,
		&goclientnew.DeleteInvocationParams{DryRun: dryRunParam(), Archive: archiveParam()})
	if cubapi.IsAPIError(err, deleteRes) {
		return cubapi.InterpretErrorGeneric(err, deleteRes)
	}

	displayDeleteOrArchiveResults("invocation", args[0], invocationDetails.Invocation.InvocationID.String(), deleteRes)
	return nil
}

func handleBulkInvocationDeleteResponse(responses200 *[]goclientnew.DeleteResponse, responses207 *[]goclientnew.DeleteResponse, statusCode int, operationName, contextInfo string) error {
	return displayBulkDeleteResults(responses200, responses207, statusCode, "invocation", operationName, contextInfo)
}
