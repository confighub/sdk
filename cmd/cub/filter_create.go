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

var filterCreateCmd = &cobra.Command{
	Use:         "create [<slug> <from> [--where-field <where>] [--where-data <where-data>] [--resource-type <resource-type>] [--from-space <from-space>]]",
	Short:       "Create a new filter or bulk create filters",
	Long:        getFilterCreateHelp(),
	Args:        cobra.MinimumNArgs(0), // Allow 0 args for bulk mode
	RunE:        filterCreateCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

func getFilterCreateHelp() string {
	baseHelp := `Create a new filter or bulk create multiple filters by cloning existing ones.

SINGLE FILTER CREATION:

Create a new filter to define entity filter expressions.

From Types: the entity type the filter selects, such as

  - Unit: Filter units
  - Space: Filter spaces
  - Component: Filter components
  - Revision: Filter revisions
  - Trigger: Filter triggers
  - Target: Filter targets
  - ChangeSet, ChangeOrder: Filter change sets and change orders

Most other entity types are accepted too, named as in the API, such as Link, Tag, Invocation,
Mutation, ReviewComment, Resource, ServiceAccount and Release.

Examples:
` + "```" + `
  # Create a filter for Units with specific labels
  cub filter create --space my-space -o json unit-filter Unit --where-field "Labels.Environment = 'production'"

  # Create a filter for Units with specific resource type
  cub filter create --space my-space -o json deployment-filter Unit --resource-type "apps/v1/Deployment"

  # Create a filter for Units with data filters
  cub filter create --space my-space -o json replicas-filter Unit --where-data "spec.replicas > 2"

  # Create a filter for Spaces with specific criteria
  cub filter create --space my-space -o json dev-spaces Space --where-field "Labels.Environment = 'dev'"

  # Create a filter with from-space for filtering within a specific space
  cub filter create --space my-space -o json cross-space-filter Unit --from-space other-space --where-field "DisplayName LIKE 'app-%'"
` + "```" + `

BULK FILTER CREATION:

When no positional arguments are provided, bulk create mode is activated. This mode clones existing
filters based on filters and creates multiple new filters with optional modifications.

Bulk Create Examples:
` + "```" + `
  # Clone all filters matching a pattern with name prefixes
  cub filter create --where "From = 'Unit'" --name-prefix dev-,staging- --dest-space dev-space

  # Clone specific filters to multiple spaces
  cub filter create --filter-entity my-filter --dest-space dev-space,staging-space

  # Clone filters using a where expression for destination spaces
  cub filter create --where "From = 'Space'" --where-space "Labels.Environment IN ('dev', 'staging')"

  # Clone filters with modifications via JSON patch
  echo '{"From": "Unit"}' | cub filter create --where "From = 'Space'" --name-prefix unit- --from-stdin
` + "```" + `
`

	return baseHelp
}

var filterCreateArgs struct {
	destSpaces         []string
	whereSpace         string
	namePrefixes       []string
	filterSlugs        []string
	whereField         string
	includeHiddenField string
	whereData          string
	resourceType       string
	fromSpace          string
	filterSpace        string
	variantLabels      []string
	namePattern        string
}

func init() {
	addStandardCreateFlags(filterCreateCmd)
	addFieldEditFlags(filterCreateCmd, "Filter")
	enableCreatePermissionFlag(filterCreateCmd)
	enableWhereFlag(filterCreateCmd)
	enableFilterFlag(filterCreateCmd)

	// Single create specific flags
	filterCreateCmd.Flags().StringVar(&filterCreateArgs.whereField, "where-field", "", "where expression for the filter entity")
	filterCreateCmd.Flags().StringVar(&filterCreateArgs.includeHiddenField, "include-hidden-field", "", "HiddenReasons, comma-separated, or \"*\" for any: where the filter is applied to a list or a bulk operation, it also selects entities hidden for those reasons")
	filterCreateCmd.Flags().StringVar(&filterCreateArgs.whereData, "where-data", "", "where filter expression for configuration data (valid only for Units)")
	filterCreateCmd.Flags().StringVar(&filterCreateArgs.resourceType, "resource-type", "", "resource type to match (e.g., apps/v1/Deployment, valid only for Units)")
	filterCreateCmd.Flags().StringVar(&filterCreateArgs.fromSpace, "from-space", "", "space to filter within (slug or UUID, only relevant for spaced entity types)")

	// Bulk create specific flags
	filterCreateCmd.Flags().StringSliceVar(&filterCreateArgs.destSpaces, "dest-space", []string{}, "destination spaces for bulk create (can be repeated or comma-separated)")
	filterCreateCmd.Flags().StringVar(&filterCreateArgs.whereSpace, "where-space", "", "where expression to select destination spaces for bulk create")
	filterCreateCmd.Flags().StringSliceVar(&filterCreateArgs.namePrefixes, "name-prefix", []string{}, "name prefixes for bulk create (can be repeated or comma-separated)")
	filterCreateCmd.Flags().StringSliceVar(&filterCreateArgs.variantLabels, "variant-labels", []string{}, "labels for bulk create in the format of key1=value1|value2,key2=value1|value2|value3")
	filterCreateCmd.Flags().StringVar(&filterCreateArgs.namePattern, "name-pattern", "", "a pattern string for name generation of clones, prefix 'template:' to use a Go template with .SourceEntitySlug to access the original Filter and .Labels to access variant labels, example: 'template:{{.SourceEntitySlug}}-{{.Labels.env}}'")
	filterCreateCmd.Flags().StringSliceVar(&filterCreateArgs.filterSlugs, "filter-entity", []string{}, "target specific filters by slug or UUID for bulk create (can be repeated or comma-separated)")
	filterCreateCmd.Flags().StringVar(&filterCreateArgs.filterSpace, "filter-space", "", "filter entity containing WHERE expression to select destination spaces for bulk create (slug or UUID)")
	groupBulkCreateFlags(filterCreateCmd, "filter-entity")

	addBackingUnitFlags(filterCreateCmd, "Filter", false, true)
	addFromBackingUnitsFlags(filterCreateCmd, "Filter", true)
	filterCmd.AddCommand(filterCreateCmd)
}

func checkFilterCreateConflictingArgs(args []string) (bool, error) {
	// Determine if bulk create mode: no positional args
	isBulkCreateMode := len(args) == 0

	if isBulkCreateMode {
		// Validate bulk create requirements

		if len(filterCreateArgs.filterSlugs) > 0 && where != "" {
			return false, errors.New("--filter-entity and --where flags are mutually exclusive")
		}

		if len(filterCreateArgs.destSpaces) > 0 && filterCreateArgs.whereSpace != "" {
			return false, errors.New("--dest-space and --where-space flags are mutually exclusive")
		}

		if !backingUnitArgs.fromBackingUnits && len(filterCreateArgs.destSpaces) == 0 && filterCreateArgs.whereSpace == "" && len(filterCreateArgs.namePrefixes) == 0 && len(filterCreateArgs.variantLabels) == 0 {
			return false, errors.New("bulk create mode requires at least one of --dest-space, --where-space, --name-prefix, or --variant-labels")
		}

		if len(filterCreateArgs.namePrefixes) > 0 && len(filterCreateArgs.variantLabels) > 0 {
			return false, errors.New("--name-prefix and --variant-labels cannot be used together")
		}

		if filterCreateArgs.namePattern != "" && len(filterCreateArgs.namePrefixes) > 0 {
			return false, errors.New("--name-pattern and --name-prefix cannot be used together")
		}

		if filterCreateArgs.namePattern != "" && len(filterCreateArgs.variantLabels) == 0 {
			return false, errors.New("--variant-labels needs to be set if using --name-pattern")
		}
	} else {
		// Single create mode validation
		if len(args) != 2 {
			return false, errors.New("single filter creation requires: <slug> <from> [options...]")
		}

		if filter != "" || where != "" ||
			filterCreateArgs.namePattern != "" || len(filterCreateArgs.filterSlugs) > 0 ||
			len(filterCreateArgs.destSpaces) > 0 || filterCreateArgs.whereSpace != "" ||
			len(filterCreateArgs.namePrefixes) > 0 || len(filterCreateArgs.variantLabels) > 0 {
			return false, errors.New("bulk create flags (--filter, --where, --filter-entity, --dest-space, --where-space, --name-prefix, --variant-labels) can only be used without positional arguments")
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

func filterCreateCmdRun(cmd *cobra.Command, args []string) error {
	isBulkCreateMode, err := checkFilterCreateConflictingArgs(args)
	if err != nil {
		return err
	}

	if isBulkCreateMode {
		return runBulkFilterCreate()
	}

	return runSingleFilterCreate(args)
}

func runSingleFilterCreate(args []string) error {
	spaceID := uuid.MustParse(selectedSpaceID)
	newBody := goclientnew.Filter{}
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

	// Set From field
	newBody.From = args[1]

	// Set optional fields from flags
	if filterCreateArgs.whereField != "" {
		newBody.Where = filterCreateArgs.whereField
	}
	if filterCreateArgs.includeHiddenField != "" {
		newBody.IncludeHidden = filterCreateArgs.includeHiddenField
	}
	if filterCreateArgs.whereData != "" {
		newBody.WhereData = filterCreateArgs.whereData
	}
	if filterCreateArgs.resourceType != "" {
		newBody.ResourceType = filterCreateArgs.resourceType
	}
	if filterCreateArgs.fromSpace != "" {
		fromSpace, err := resolveSpace(filterCreateArgs.fromSpace, "SpaceID")
		if err != nil {
			return err
		}
		newBody.FromSpaceID = &fromSpace.Space.SpaceID
	}

	// Create params with AllowExists if needed
	params := &goclientnew.CreateFilterParams{}
	params.WithBackingUnits = withBackingUnitsParam()
	if allowExists {
		allowExistsStr := "true"
		params.AllowExists = &allowExistsStr
	}

	params.DryRun = dryRunParam()
	if err := applyFieldEdits("Filter", &newBody); err != nil {
		return err
	}
	filterRes, err := cubClientNew.CreateFilterWithResponse(ctx, spaceID, params, newBody)
	if cubapi.IsAPIError(err, filterRes) {
		return cubapi.InterpretErrorGeneric(err, filterRes)
	}

	filterDetails := filterRes.JSON200
	displayCreateResults(filterDetails, "filter", args[0], filterDetails.FilterID.String(), displayFilterDetails)
	return nil
}

func runBulkFilterCreate() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build WHERE clause from filter identifiers or use provided where clause
	var effectiveWhere string
	if len(filterCreateArgs.filterSlugs) > 0 {
		whereClause, err := buildWhereClauseFromFilters(filterCreateArgs.filterSlugs)
		if err != nil {
			return err
		}
		effectiveWhere = whereClause
	} else {
		effectiveWhere = where
	}

	// Add space constraint to the where clause only if not org level
	effectiveWhere = addSpaceIDToWhereClause(effectiveWhere, selectedSpaceID)

	var fromSpaceID uuid.UUID
	if filterCreateArgs.fromSpace != "" {
		fromSpace, err := resolveSpace(filterCreateArgs.fromSpace, "SpaceID")
		if err != nil {
			return err
		}
		fromSpaceID = fromSpace.Space.SpaceID
	}

	enhancer := func(patchMap map[string]interface{}) {
		if filterCreateArgs.whereField != "" {
			patchMap["Where"] = filterCreateArgs.whereField
		}
		if filterCreateArgs.includeHiddenField != "" {
			patchMap["IncludeHidden"] = filterCreateArgs.includeHiddenField
		}
		if filterCreateArgs.whereData != "" {
			patchMap["WhereData"] = filterCreateArgs.whereData
		}
		if filterCreateArgs.resourceType != "" {
			patchMap["ResourceType"] = filterCreateArgs.resourceType
		}
		if filterCreateArgs.fromSpace != "" {
			patchMap["FromSpaceID"] = fromSpaceID
		}
	}

	// Build patch data using consolidated function (no entity-specific fields for filter)
	patchJSON, err := BuildPatchDataWithPermissions(enhancer, permissionFlag)
	if err != nil {
		return err
	}

	// Build bulk create parameters
	include := "SpaceID"
	params := &goclientnew.BulkCreateFiltersParams{
		Where:   &effectiveWhere,
		Include: &include,
	}
	params.IncludeHidden = includeHiddenParam()
	params.WithBackingUnits = withBackingUnitsParam()
	if params.WhereUnit, params.FilterUnit, err = fromBackingUnitsCreateParams(selectedSpaceID); err != nil {
		return err
	}
	params.PatchExisting = patchExistingParam()
	if params.FromBackingUnits = fromBackingUnitsParam(); params.FromBackingUnits != nil {
		params.Where = nil
	}
	if filterID != "" {
		params.Filter = &filterID
	}

	// Set allow_exists parameter if flag is set
	if allowExists {
		allowExistsStr := "true"
		params.AllowExists = &allowExistsStr
	}

	// Add name prefixes if specified
	if len(filterCreateArgs.namePrefixes) > 0 {
		namePrefixesStr := strings.Join(filterCreateArgs.namePrefixes, ",")
		params.NamePrefixes = &namePrefixesStr
	}

	// Add variant labels if specified
	if len(filterCreateArgs.variantLabels) > 0 {
		variantLabelsStr := strings.Join(filterCreateArgs.variantLabels, ",")
		params.VariantLabels = &variantLabelsStr
	}

	// Add name pattern if specified
	if filterCreateArgs.namePattern != "" {
		params.NamePattern = &filterCreateArgs.namePattern
	}

	// Set where_space parameter - either from direct where-space flag or converted from dest-space
	var whereSpaceExpr string
	if filterCreateArgs.whereSpace != "" {
		whereSpaceExpr = filterCreateArgs.whereSpace
	} else if len(filterCreateArgs.destSpaces) > 0 {
		// Convert dest-space identifiers to a where expression
		whereSpaceExpr, err = buildWhereClauseForSpaces(filterCreateArgs.destSpaces)
		if err != nil {
			return errors.Wrapf(err, "error converting destination spaces to where expression")
		}
	}

	if whereSpaceExpr != "" {
		params.WhereSpace = &whereSpaceExpr
	}

	// Parse and set filter_space parameter if specified
	if filterCreateArgs.filterSpace != "" {
		filterSpaceID, err := parseFilterFlag(filterCreateArgs.filterSpace)
		if err != nil {
			return errors.Wrapf(err, "error parsing filter-space")
		}
		params.FilterSpace = &filterSpaceID
	}

	params.DryRun = dryRunParam()
	// Call the bulk create API
	bulkRes, err := cubClientNew.BulkCreateFiltersWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	// Handle the response
	return handleBulkFilterCreateOrUpdateResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "create", effectiveWhere)
}
