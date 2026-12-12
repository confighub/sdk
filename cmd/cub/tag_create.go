// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

var tagCreateCmd = &cobra.Command{
	Use:         "create [<slug>]",
	Short:       "Create a new tag or bulk create tags",
	Long:        getTagCreateHelp(),
	Args:        cobra.MinimumNArgs(0), // Allow 0 args for bulk mode
	RunE:        tagCreateCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

func getTagCreateHelp() string {
	baseHelp := `Create a new tag or bulk create multiple tags by cloning existing ones.

SINGLE TAG CREATION:

Create a new tag to identify a set of revisions across units.

Examples:
` + "```" + `
  # Create a tag for a release
  cub tag create --space my-space release-v1.0

  # Create a tag with labels
  cub tag create --space my-space production-deploy --label version=1.0 --label environment=prod

  # Create a tag from JSON
  cub tag create --space my-space -o json my-tag --from-stdin < tag.json
` + "```" + `

BULK TAG CREATION:

When no positional arguments are provided, bulk create mode is activated. This mode clones existing
tags based on filters and creates multiple new tags with optional modifications.

Bulk Create Examples:
` + "```" + `
  # Clone all tags matching a pattern with name prefixes
  cub tag create --where "Slug LIKE 'release-%'" --name-prefix archive- --dest-space archive-space

  # Clone specific tags to multiple spaces
  cub tag create --tag release-v1.0 --dest-space dev-space,staging-space

  # Clone tags using a where expression for destination spaces
  cub tag create --where "Labels.version = '1.0'" --where-space "Labels.Environment IN ('dev', 'staging')"

  # Clone tags with modifications via JSON patch
  echo '{"Labels": {"archived": "true"}}' | cub tag create --where "CreatedAt < '2024-01-01'" --name-prefix old- --from-stdin
` + "```" + `
`

	return baseHelp
}

var tagCreateArgs struct {
	destSpaces    []string
	whereSpace    string
	namePrefixes  []string
	tagSlugs      []string
	filterSpace   string
	variantLabels []string
	namePattern   string
}

func init() {
	addStandardCreateFlags(tagCreateCmd)
	enableCreatePermissionFlag(tagCreateCmd)
	enableWhereFlag(tagCreateCmd)
	enableFilterFlag(tagCreateCmd)

	// Bulk create specific flags
	tagCreateCmd.Flags().StringSliceVar(&tagCreateArgs.destSpaces, "dest-space", []string{}, "destination spaces for bulk create (can be repeated or comma-separated)")
	tagCreateCmd.Flags().StringVar(&tagCreateArgs.whereSpace, "where-space", "", "where expression to select destination spaces for bulk create")
	tagCreateCmd.Flags().StringSliceVar(&tagCreateArgs.namePrefixes, "name-prefix", []string{}, "name prefixes for bulk create (can be repeated or comma-separated)")
	tagCreateCmd.Flags().StringSliceVar(&tagCreateArgs.variantLabels, "variant-labels", []string{}, "labels for bulk create in the format of key1=value1|value2,key2=value1|value2|value3")
	tagCreateCmd.Flags().StringVar(&tagCreateArgs.namePattern, "name-pattern", "", "a pattern string for name generation of clones, prefix 'template:' to use a Go template with .SourceEntitySlug to access the original Tag and .Labels to access variant labels, example: 'template:{{.SourceEntitySlug}}-{{.Labels.env}}'")
	tagCreateCmd.Flags().StringSliceVar(&tagCreateArgs.tagSlugs, "tag", []string{}, "target specific tags by slug or UUID for bulk create (can be repeated or comma-separated)")
	tagCreateCmd.Flags().StringVar(&tagCreateArgs.filterSpace, "filter-space", "", "filter entity containing WHERE expression to select destination spaces for bulk create (slug or UUID)")
	groupBulkCreateFlags(tagCreateCmd, "tag")

	tagCmd.AddCommand(tagCreateCmd)
}

func checkTagCreateConflictingArgs(args []string) (bool, error) {
	// Determine if bulk create mode: no positional args
	isBulkCreateMode := len(args) == 0

	if isBulkCreateMode {
		// Validate bulk create requirements
		if len(tagCreateArgs.tagSlugs) > 0 && where != "" {
			return false, errors.New("--tag and --where flags are mutually exclusive")
		}

		if len(tagCreateArgs.destSpaces) > 0 && tagCreateArgs.whereSpace != "" {
			return false, errors.New("--dest-space and --where-space flags are mutually exclusive")
		}

		if len(tagCreateArgs.destSpaces) == 0 && tagCreateArgs.whereSpace == "" && len(tagCreateArgs.namePrefixes) == 0 && len(tagCreateArgs.variantLabels) == 0 {
			return false, errors.New("bulk create mode requires at least one of --dest-space, --where-space, --name-prefix, or --variant-labels")
		}

		if len(tagCreateArgs.namePrefixes) > 0 && len(tagCreateArgs.variantLabels) > 0 {
			return false, errors.New("--name-prefix and --variant-labels cannot be used together")
		}

		if tagCreateArgs.namePattern != "" && len(tagCreateArgs.namePrefixes) > 0 {
			return false, errors.New(
				"--name-pattern and --name-prefix cannot be used together",
			)
		}

		if tagCreateArgs.namePattern != "" && len(tagCreateArgs.variantLabels) == 0 {
			return false, errors.New(
				"--name-pattern requires --variant-labels to be set",
			)
		}
	} else {
		// Single create mode validation
		if len(args) != 1 {
			return false, errors.New("single tag creation requires: <slug>")
		}

		if filter != "" || where != "" ||
			tagCreateArgs.namePattern != "" || len(tagCreateArgs.tagSlugs) > 0 ||
			len(tagCreateArgs.destSpaces) > 0 || tagCreateArgs.whereSpace != "" ||
			len(tagCreateArgs.namePrefixes) > 0 || len(tagCreateArgs.variantLabels) > 0 {
			return false, errors.New(
				"bulk create flags (--filter, --where, --tag, --dest-space, --where-space, --name-prefix, --variant-labels, --name-pattern) can only be used without positional arguments",
			)
		}
	}

	if err := validateSpaceFlag(isBulkCreateMode); err != nil {
		return isBulkCreateMode, err
	}

	if err := validateStdinFlags(); err != nil {
		return isBulkCreateMode, err
	}

	// Validate no label removal
	if err := ValidateLabelRemoval(label, false); err != nil {
		return isBulkCreateMode, err
	}
	// Validate no delete gate removal
	if err := ValidateDeleteGateRemoval(deleteGate, false); err != nil {
		return isBulkCreateMode, err
	}

	return isBulkCreateMode, nil
}

func tagCreateCmdRun(cmd *cobra.Command, args []string) error {
	isBulkCreateMode, err := checkTagCreateConflictingArgs(args)
	if err != nil {
		return err
	}

	if isBulkCreateMode {
		return runBulkTagCreate()
	}

	return runSingleTagCreate(args)
}

func runSingleTagCreate(args []string) error {
	spaceID := uuid.MustParse(selectedSpaceID)
	newBody := goclientnew.Tag{}
	if flagPopulateModelFromStdin || flagFilename != "" {
		if err := populateModelFromFlags(&newBody); err != nil {
			return err
		}
	}
	setDisplayNameAndHiddenReason(&newBody.DisplayName, &newBody.HiddenReason)
	err := setAnnotations(&newBody.Annotations)
	if err != nil {
		return err
	}
	err = setLabels(&newBody.Labels)
	if err != nil {
		return err
	}
	if err := setPermissions(&newBody.Permissions); err != nil {
		return err
	}
	err = setDeleteGates(&newBody.DeleteGates)
	if err != nil {
		return err
	}
	newBody.SpaceID = spaceID
	newBody.Slug = makeSlug(args[0])
	if newBody.DisplayName == "" {
		newBody.DisplayName = args[0]
	}

	// Create params with AllowExists if needed
	params := &goclientnew.CreateTagParams{}
	if allowExists {
		allowExistsStr := "true"
		params.AllowExists = &allowExistsStr
	}

	params.DryRun = dryRunParam()
	tagRes, err := cubClientNew.CreateTagWithResponse(ctx, spaceID, params, newBody)
	if cubapi.IsAPIError(err, tagRes) {
		return cubapi.InterpretErrorGeneric(err, tagRes)
	}

	tagDetails := tagRes.JSON200
	displayCreateResults(tagDetails, "tag", args[0], tagDetails.TagID.String(), displayTagDetails)
	return nil
}

func runBulkTagCreate() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build WHERE clause from tag identifiers or use provided where clause
	var effectiveWhere string
	if len(tagCreateArgs.tagSlugs) > 0 {
		whereClause, err := buildWhereClauseFromTags(tagCreateArgs.tagSlugs)
		if err != nil {
			return err
		}
		effectiveWhere = whereClause
	} else {
		effectiveWhere = where
	}

	// Add space constraint to the where clause only if not org level
	effectiveWhere = addSpaceIDToWhereClause(effectiveWhere, selectedSpaceID)

	// Build patch data using consolidated function (no entity-specific fields for tag)
	patchJSON, err := BuildPatchDataWithPermissions(nil, permissionFlag)
	if err != nil {
		return err
	}

	// Build bulk create parameters
	include := "SpaceID"
	params := &goclientnew.BulkCreateTagsParams{
		Where:   &effectiveWhere,
		Include: &include,
	}
	params.IncludeHidden = includeHiddenParam()
	if filterID != "" {
		params.Filter = &filterID
	}

	// Set allow_exists parameter if flag is set
	if allowExists {
		allowExistsStr := "true"
		params.AllowExists = &allowExistsStr
	}

	// Add name prefixes if specified
	if len(tagCreateArgs.namePrefixes) > 0 {
		namePrefixesStr := strings.Join(tagCreateArgs.namePrefixes, ",")
		params.NamePrefixes = &namePrefixesStr
	}

	// Add variant labels if specified
	if len(tagCreateArgs.variantLabels) > 0 {
		variantLabelsStr := strings.Join(tagCreateArgs.variantLabels, ",")
		params.VariantLabels = &variantLabelsStr
	}

	// Add name pattern if specified
	if tagCreateArgs.namePattern != "" {
		params.NamePattern = &tagCreateArgs.namePattern
	}

	// Set where_space parameter - either from direct where-space flag or converted from dest-space
	var whereSpaceExpr string
	if tagCreateArgs.whereSpace != "" {
		whereSpaceExpr = tagCreateArgs.whereSpace
	} else if len(tagCreateArgs.destSpaces) > 0 {
		// Convert dest-space identifiers to a where expression
		whereSpaceExpr, err = buildWhereClauseForSpaces(tagCreateArgs.destSpaces)
		if err != nil {
			return errors.Wrapf(err, "error converting destination spaces to where expression")
		}
	}

	if whereSpaceExpr != "" {
		params.WhereSpace = &whereSpaceExpr
	}

	// Parse and set filter_space parameter if specified
	if tagCreateArgs.filterSpace != "" {
		filterSpaceID, err := parseFilterFlag(tagCreateArgs.filterSpace)
		if err != nil {
			return errors.Wrapf(err, "error parsing filter-space")
		}
		params.FilterSpace = &filterSpaceID
	}

	params.DryRun = dryRunParam()
	// Call the bulk create API
	bulkRes, err := cubClientNew.BulkCreateTagsWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	// Handle the response
	return handleBulkTagCreateOrUpdateResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "create", effectiveWhere)
}
