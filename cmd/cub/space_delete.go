// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"

	"github.com/cockroachdb/errors"
	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

var spaceDeleteCmd = &cobra.Command{
	Use:   "delete [<slug or id>]",
	Short: "Delete a space or multiple spaces",
	Long: `Delete a space or multiple spaces using bulk operations.

Single space delete:
` + "```" + `
  cub space delete my-space
` + "```" + `

Bulk delete with --where:

Delete multiple spaces at once based on search criteria.

Examples:
` + "```" + `
  # Delete all spaces with specific label
  cub space delete --where "Labels.Environment = 'staging'"

  # Delete spaces created before a date
  cub space delete --where "CreatedAt < '2024-01-01'"

  # Delete specific spaces by slug
  cub space delete --space my-space,another-space
` + "```" + `

A Space is not deleted while entities in other Spaces reference what it contains, such as a
Space whose release Target is in it. The error names them. Delete those Spaces in the same
request, remove the references first, or pass --detach to remove them as part of the delete:
` + "```" + `
  cub space delete --recursive --detach cluster-space
` + "```" + `

--archive keeps the space rather than deleting it, and with --recursive, everything in it: each is
hidden with the reason Archived, its history kept. The space is given a slug made from its ID, so
its own slug is free; what it holds keeps its slugs. Its units are no longer released, resolved or
selected, its triggers no longer run, and its unfinished change orders are aborted. List archived
spaces with --include-hidden=Archived, and bring one back, with what was archived with it, with
cub space unarchive --recursive. Delete an archived space recursively to remove it for good:
` + "```" + `
  cub space delete --recursive --archive my-space
  cub space list --include-hidden=Archived --where "Labels.ArchivedSlug = 'my-space'"
  cub space unarchive --recursive id<space-uuid>
` + "```" + `
`,
	Args: cobra.MaximumNArgs(1), // Allow 0 or 1 args (0 for bulk mode)
	RunE: spaceDeleteCmdRun,
}

var (
	spaceDeleteIdentifiers []string
	recursive              bool
	recursiveForce         bool
)

func init() {
	addStandardDeleteFlags(spaceDeleteCmd)
	addPruneFlag(spaceDeleteCmd, "Space")
	enableWhereFlag(spaceDeleteCmd)
	enableFilterFlag(spaceDeleteCmd)
	spaceDeleteCmd.Flags().StringSliceVar(&spaceDeleteIdentifiers, "space", []string{}, "target specific spaces by slug or UUID for bulk delete (can be repeated or comma-separated)")
	spaceDeleteCmd.Flags().BoolVar(&recursive, "recursive", false, "Recursively delete all entities within the deleted space(s) if none have delete gates.")
	spaceDeleteCmd.Flags().BoolVar(&recursiveForce, "recursive-force", false, "Recursively delete all entities within the deleted space(s) regardless whether any have delete gates.")
	addDetachFlag(spaceDeleteCmd)
	addArchiveFlag(spaceDeleteCmd)
	spaceCmd.AddCommand(spaceDeleteCmd)
}

func checkSpaceDeleteConflictingArgs(args []string) bool {
	// Check for bulk delete mode: no positional args
	isBulkDeleteMode := len(args) == 0

	if isBulkDeleteMode {
		// Check for mutual exclusivity between --space and --where flags
		if len(spaceDeleteIdentifiers) > 0 && where != "" {
			failOnError(fmt.Errorf("--space and --where flags are mutually exclusive"))
		}

	} else {
		// Single delete mode validation
		if len(args) != 1 {
			failOnError(fmt.Errorf("single space delete requires exactly one argument: <slug or id>"))
		}

		if filter != "" || where != "" || len(spaceDeleteIdentifiers) > 0 {
			failOnError(errors.New("--filter, --where, or --space can only be specified with no positional arguments"))
		}
	}

	return isBulkDeleteMode
}

func runBulkSpaceDelete() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build WHERE clause from space identifiers or use provided where clause
	var effectiveWhere string
	if len(spaceDeleteIdentifiers) > 0 {
		whereClause, err := buildWhereClauseFromSpaces(spaceDeleteIdentifiers)
		if err != nil {
			return err
		}
		effectiveWhere = whereClause
	} else {
		effectiveWhere = where
	}

	// Note: Space delete is already OrgLevel, so no space constraint needed
	// Build bulk delete parameters
	include := "OrganizationID"
	params := &goclientnew.BulkDeleteSpacesParams{
		DryRun:  dryRunParam(),
		Where:   &effectiveWhere,
		Include: &include,
	}
	params.IncludeHidden = includeHiddenParam()
	params.FromBackingUnits = fromBackingUnitsParam()
	if filterID != "" {
		params.Filter = &filterID
	}
	if recursive {
		recursiveParam := "true"
		params.Recursive = &recursiveParam
	}
	if recursiveForce {
		recursiveForceParam := "true"
		params.RecursiveForce = &recursiveForceParam
	}
	params.Detach = detachParam()
	params.Archive = archiveParam()

	// Call the bulk delete API
	bulkRes, err := cubClientNew.BulkDeleteSpacesWithResponse(ctx, params)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	// Handle the response
	operation := deleteOperationName()
	if deleteArchive {
		operation = "archive"
	}
	return handleBulkSpaceDeleteResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), operation, effectiveWhere)
}

func spaceDeleteCmdRun(cmd *cobra.Command, args []string) error {
	isBulkDeleteMode := checkSpaceDeleteConflictingArgs(args)

	if isBulkDeleteMode {
		return runBulkSpaceDelete()
	}

	// Single space delete logic
	spaceDetails, err := resolveSpace(args[0], "*") // get all fields for now
	if err != nil {
		return err
	}
	spaceID := spaceDetails.Space.SpaceID
	params := &goclientnew.DeleteSpaceParams{DryRun: dryRunParam()}
	if recursive {
		recursiveParam := "true"
		params.Recursive = &recursiveParam
	}
	if recursiveForce {
		recursiveForceParam := "true"
		params.RecursiveForce = &recursiveForceParam
	}
	params.Detach = detachParam()
	params.Archive = archiveParam()
	deleteRes, err := cubClientNew.DeleteSpaceWithResponse(ctx, spaceID, params)
	if cubapi.IsAPIError(err, deleteRes) {
		return cubapi.InterpretErrorGeneric(err, deleteRes)
	}
	if deleteArchive {
		displayArchiveResults("space", args[0], spaceID.String(), deleteRes)
		return nil
	}
	displayDeleteResults("space", args[0], spaceID.String(), deleteRes)
	return nil
}

func handleBulkSpaceDeleteResponse(responses200 *[]goclientnew.DeleteResponse, responses207 *[]goclientnew.DeleteResponse, statusCode int, operationName, contextInfo string) error {
	return displayBulkDeleteResults(responses200, responses207, statusCode, "space", operationName, contextInfo)
}
