// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

var tagDeleteCmd = &cobra.Command{
	Use:   "delete [<slug or id>]",
	Short: "Delete a tag or multiple tags",
	Long: `Delete a tag or multiple tags using bulk operations.

--archive keeps the tag rather than deleting it: it stays, hidden with the reason Archived and named
by a slug made from its ID, until it is unarchived with cub tag unarchive. The marks it left on
revisions stay. It is refused, as a delete is, while a change set or change order names it; a tag a
change set, change order or release made is archived with its owner. Delete an archived tag to
delete it for good.

Single tag delete:
` + "```" + `
  cub tag delete my-tag
` + "```" + `

Bulk delete with --where:

Delete multiple tags at once based on search criteria.

Examples:
` + "```" + `
  # Delete all tags created before a specific date
  cub tag delete --space my-space --where "CreatedAt < '2024-01-01'"

  # Delete tags with specific labels
  cub tag delete --space my-space --where "Labels.archived = 'true'"

  # Delete tags across the organization: without --space, --where spans every space
  cub tag delete --where "Labels.cleanup = 'true'"

  # Delete specific tags by slug
  cub tag delete --space my-space --tag old-tag,deprecated-tag
` + "```" + `

A tag is not deleted while it marks revisions in other spaces, or while a change set, change order
or release names it: a tag one of those made is deleted with it. The error names them. Pass
--detach to remove the tag from those revisions as part of the delete:
` + "```" + `
  cub tag delete --detach my-tag
` + "```" + `
`,
	Args:        cobra.MaximumNArgs(1), // Allow 0 or 1 args (0 for bulk mode)
	RunE:        tagDeleteCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

var (
	tagDeleteIdentifiers []string
)

func init() {
	addStandardDeleteFlags(tagDeleteCmd)
	enableWhereFlag(tagDeleteCmd)
	enableFilterFlag(tagDeleteCmd)
	tagDeleteCmd.Flags().StringSliceVar(&tagDeleteIdentifiers, "tag", []string{}, "target specific tags by slug or UUID for bulk delete (can be repeated or comma-separated)")
	addDetachFlag(tagDeleteCmd)
	addArchiveFlag(tagDeleteCmd)
	tagCmd.AddCommand(tagDeleteCmd)
}

func checkTagDeleteConflictingArgs(args []string) bool {
	// Check for bulk delete mode: no positional args
	isBulkDeleteMode := len(args) == 0

	if isBulkDeleteMode {
		// Check for mutual exclusivity between --tag and --where flags
		if len(tagDeleteIdentifiers) > 0 && where != "" {
			failOnError(fmt.Errorf("--tag and --where flags are mutually exclusive"))
		}

	} else {
		// Single delete mode validation
		if len(args) != 1 {
			failOnError(fmt.Errorf("single tag delete requires exactly one argument: <slug or id>"))
		}

		if filter != "" || where != "" || len(tagDeleteIdentifiers) > 0 {
			failOnError(fmt.Errorf("--filter, --where, or --tag can only be specified with no positional arguments"))
		}
	}

	return isBulkDeleteMode
}

func runBulkTagDelete() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build WHERE clause from tag identifiers or use provided where clause
	var effectiveWhere string
	if len(tagDeleteIdentifiers) > 0 {
		whereClause, err := buildWhereClauseFromTags(tagDeleteIdentifiers)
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
	params := &goclientnew.BulkDeleteTagsParams{
		DryRun:  dryRunParam(),
		Where:   &effectiveWhere,
		Include: &include,
	}
	params.IncludeHidden = includeHiddenParam()
	if filterID != "" {
		params.Filter = &filterID
	}
	params.Detach = detachParam()
	params.Archive = archiveParam()

	// Call the bulk delete API
	bulkRes, err := cubClientNew.BulkDeleteTagsWithResponse(ctx, params)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	// Handle the response
	return handleBulkTagDeleteResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "delete", effectiveWhere)
}

func tagDeleteCmdRun(cmd *cobra.Command, args []string) error {
	isBulkDeleteMode := checkTagDeleteConflictingArgs(args)

	if isBulkDeleteMode {
		return runBulkTagDelete()
	}

	// Single tag delete logic
	tagDetails, err := resolveTag(args[0], selectedSpaceID, "*") // get all fields for now
	if err != nil {
		return err
	}
	deleteRes, err := cubClientNew.DeleteTagWithResponse(ctx, tagDetails.Tag.SpaceID, tagDetails.Tag.TagID,
		&goclientnew.DeleteTagParams{DryRun: dryRunParam(), Detach: detachParam(), Archive: archiveParam()})
	if cubapi.IsAPIError(err, deleteRes) {
		return cubapi.InterpretErrorGeneric(err, deleteRes)
	}

	displayDeleteOrArchiveResults("tag", args[0], tagDetails.Tag.TagID.String(), deleteRes)
	return nil
}

func handleBulkTagDeleteResponse(responses200 *[]goclientnew.DeleteResponse, responses207 *[]goclientnew.DeleteResponse, statusCode int, operationName, contextInfo string) error {
	return displayBulkDeleteResults(responses200, responses207, statusCode, "tag", operationName, contextInfo)
}
