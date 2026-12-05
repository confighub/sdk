// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

var targetDeleteCmd = &cobra.Command{
	Use:   "delete [<slug or id>]",
	Short: "Delete a target or multiple targets",
	Long: getCommandHelp(`Delete a target or multiple targets using bulk operations.

--archive keeps the target rather than deleting it: it stays, hidden with the reason Archived and
named by a slug made from its ID, with its backing unit archived with it, until it is unarchived
with cub target unarchive. It is refused while a space releases to it, unless --detach clears that,
and while a channel subscribes to it. Delete an archived target to delete it for good.

Single target delete:
`+"```"+`
  cub target delete my-target
`+"```"+`

Bulk delete with --where:

Delete multiple targets at once based on search criteria.

Examples:
`+"```"+`
  # Delete the targets of decommissioned clusters
  cub target delete --space my-space --where "Labels.cluster-state = 'decommissioned'"

  # Delete targets across the organization: without --space, --where spans every space
  cub target delete --where "Labels.cleanup = 'true'"

  # Delete specific targets by slug
  cub target delete --space my-space --target my-target,another-target
`+"```"+`

A Target is not deleted while Units, Spaces or Releases reference it. The error names them.
Pass --detach to clear their references to it as part of the delete:
`+"```"+`
  cub target delete --detach my-target
`+"```"+`
`, ""),
	Args:        cobra.MaximumNArgs(1), // Allow 0 or 1 args (0 for bulk mode)
	RunE:        targetDeleteCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

var (
	targetDeleteIdentifiers []string
)

func init() {
	addStandardDeleteFlags(targetDeleteCmd)
	addArchiveFlag(targetDeleteCmd)
	addPruneFlag(targetDeleteCmd, "Target")
	enableWhereFlag(targetDeleteCmd)
	enableFilterFlag(targetDeleteCmd)
	targetDeleteCmd.Flags().StringSliceVar(&targetDeleteIdentifiers, "target", []string{}, "target specific targets by slug or UUID for bulk delete (can be repeated or comma-separated)")
	addDetachFlag(targetDeleteCmd)
	targetCmd.AddCommand(targetDeleteCmd)
}

func checkTargetDeleteConflictingArgs(args []string) bool {
	// Check for bulk delete mode: no positional args
	isBulkDeleteMode := len(args) == 0

	if isBulkDeleteMode {
		// Check for mutual exclusivity between --target and --where flags
		if len(targetDeleteIdentifiers) > 0 && where != "" {
			failOnError(fmt.Errorf("--target and --where flags are mutually exclusive"))
		}

	} else {
		// Single delete mode validation
		if len(args) != 1 {
			failOnError(fmt.Errorf("single target delete requires exactly one argument: <slug or id>"))
		}

		if filter != "" || where != "" || len(targetDeleteIdentifiers) > 0 {
			failOnError(fmt.Errorf("--filter, --where, or --target can only be specified with no positional arguments"))
		}
	}

	return isBulkDeleteMode
}

func buildWhereClauseFromTargets(targetIds []string) (string, error) {
	return buildWhereClauseFromIdentifiers(targetIds, "TargetID", "Slug")
}

func runBulkTargetDelete() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build WHERE clause from target identifiers or use provided where clause
	var effectiveWhere string
	if len(targetDeleteIdentifiers) > 0 {
		whereClause, err := buildWhereClauseFromTargets(targetDeleteIdentifiers)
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
	params := &goclientnew.BulkDeleteTargetsParams{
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
	params.Detach = detachParam()

	// Call the bulk delete API
	bulkRes, err := cubClientNew.BulkDeleteTargetsWithResponse(ctx, params)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	// Handle the response
	return handleBulkTargetDeleteResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), deleteOperationName(), effectiveWhere)
}

func targetDeleteCmdRun(cmd *cobra.Command, args []string) error {
	isBulkDeleteMode := checkTargetDeleteConflictingArgs(args)

	if isBulkDeleteMode {
		return runBulkTargetDelete()
	}

	// Single target delete logic
	targetDetails, err := resolveTarget(args[0], selectedSpaceID, "*") // get all fields for now
	if err != nil {
		return err
	}

	deleteRes, err := cubClientNew.DeleteTargetWithResponse(ctx, targetDetails.Target.SpaceID, targetDetails.Target.TargetID,
		&goclientnew.DeleteTargetParams{DryRun: dryRunParam(), Detach: detachParam(), Archive: archiveParam()})
	if cubapi.IsAPIError(err, deleteRes) {
		return cubapi.InterpretErrorGeneric(err, deleteRes)
	}
	displayDeleteOrArchiveResults("target", args[0], targetDetails.Target.TargetID.String(), deleteRes)
	return nil
}

func handleBulkTargetDeleteResponse(responses200 *[]goclientnew.DeleteResponse, responses207 *[]goclientnew.DeleteResponse, statusCode int, operationName, contextInfo string) error {
	return displayBulkDeleteResults(responses200, responses207, statusCode, "target", operationName, contextInfo)
}
