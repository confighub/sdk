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

var viewCreateCmd = &cobra.Command{
	Use:         "create [<slug> [<filter>] [--of <entity-type>] [--column <column>...] [--group-by <column>] [--order-by <column>] [--order-by-direction <ASC|DESC>]]",
	Short:       "Create a new view or bulk create views",
	Long:        getViewCreateHelp(),
	Args:        cobra.MinimumNArgs(0), // Allow 0 args for bulk mode
	RunE:        viewCreateCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

func getViewCreateHelp() string {
	baseHelp := `Create a new view or bulk create multiple views by cloning existing ones.

SINGLE VIEW CREATION:

Create a new view to define an entity view specification.

Examples:
` + "```" + `
  # Create a view with a filter and specific columns
  cub view create --space my-space unit-view unit-filter --column Unit.Slug --column Unit.DisplayName --column Space.Slug

  # Create a view with grouping and ordering
  cub view create --space my-space summary-view deployment-filter --column Unit.Labels.Environment --column Unit.ValidationErrors --group-by Unit.Labels.Environment --order-by Unit.CreatedAt --order-by-direction DESC

  # Create a view with custom columns and sorting
  cub view create --space my-space detailed-view my-filter --column Unit.Slug --column Unit.HeadRevisionNum --column UpstreamUnit.HeadRevisionNum --order-by Unit.UpdatedAt

  # Create a view from JSON
  cub view create --space my-space -o json my-view --from-stdin < view.json
` + "```" + `

BULK VIEW CREATION:

When no positional arguments are provided, bulk create mode is activated. This mode clones existing
views based on filters and creates multiple new views with optional modifications.

Bulk Create Examples:
` + "```" + `
  # Clone all views matching a pattern with name prefixes
  cub view create --where "FilterID IS NOT NULL" --name-prefix backup- --dest-space backup-space

  # Clone specific views to multiple spaces
  cub view create --view my-view --dest-space dev-space,staging-space

  # Clone views using a where expression for destination spaces
  cub view create --where "GroupBy != ''" --where-space "Labels.Environment IN ('dev', 'staging')"

  # Clone views with modifications via JSON patch
  echo '{"OrderByDirection": "DESC"}' | cub view create --where "OrderBy != ''" --name-prefix sorted- --from-stdin
` + "```" + `

Column Names:

Columns should be specified in the format used by list commands, such as:

  - Unit.Slug, Unit.DisplayName, Unit.LastReleasedRevisionNum
  - Space.Slug, Space.DisplayName
  - Labels.Environment, Labels.Version
  - UpstreamUnit.HeadRevisionNum, UpstreamUnit.Slug
  - Target.Slug, Target.DisplayName`

	return baseHelp
}

// viewCreateColumns are the flags that set fields of the columns of the view being created.
var viewCreateColumns *listFlags

// viewColumnFlags describes the flags for a View's columns. columns holds the values of the
// command's own --column.
func viewColumnFlags(columns *[]string) listFlagsSpec {
	return listFlagsSpec{entityType: "View", list: "Columns", key: "Name", element: "column", elements: columns, noun: "column"}
}

var viewCreateArgs struct {
	destSpaces       []string
	whereSpace       string
	namePrefixes     []string
	viewSlugs        []string
	columns          []string
	groupBy          string
	orderBy          string
	orderByDirection string
	filterSpace      string
	variantLabels    []string
	namePattern      string
	of               string // Entity type for views without a filter (e.g., "Unit")
}

func init() {
	addStandardCreateFlags(viewCreateCmd)
	addFieldEditFlags(viewCreateCmd, "View")
	enableCreatePermissionFlag(viewCreateCmd)
	enableWhereFlag(viewCreateCmd)
	enableFilterFlag(viewCreateCmd)

	// Single create specific flags
	viewCreateCmd.Flags().StringVar(&viewCreateArgs.of, "of", "", "entity type to view (e.g., Unit, Space). At least one of <filter> arg or --of must be specified.")
	viewCreateCmd.Flags().StringSliceVar(&viewCreateArgs.columns, "column", []string{}, "column names to display in the view (can be repeated or comma-separated)")
	viewCreateCmd.Flags().StringVar(&viewCreateArgs.groupBy, "group-by", "", "column name to group by")
	viewCreateCmd.Flags().StringVar(&viewCreateArgs.orderBy, "order-by", "", "column name to sort by")
	viewCreateCmd.Flags().StringVar(&viewCreateArgs.orderByDirection, "order-by-direction", "", "sort direction (ASC or DESC, only valid with --order-by)")

	// Bulk create specific flags
	viewCreateCmd.Flags().StringSliceVar(&viewCreateArgs.destSpaces, "dest-space", []string{}, "destination spaces for bulk create (can be repeated or comma-separated)")
	viewCreateCmd.Flags().StringVar(&viewCreateArgs.whereSpace, "where-space", "", "where expression to select destination spaces for bulk create")
	viewCreateCmd.Flags().StringSliceVar(&viewCreateArgs.namePrefixes, "name-prefix", []string{}, "name prefixes for bulk create (can be repeated or comma-separated)")
	viewCreateCmd.Flags().StringSliceVar(&viewCreateArgs.variantLabels, "variant-labels", []string{}, "labels for bulk create in the format of key1=value1|value2,key2=value1|value2|value3")
	viewCreateCmd.Flags().StringVar(&viewCreateArgs.namePattern, "name-pattern", "", "a pattern string for name generation of clones, prefix 'template:' to use a Go template with .SourceEntitySlug to access the original View and .Labels to access variant labels, example: 'template:{{.SourceEntitySlug}}-{{.Labels.env}}'")
	viewCreateCmd.Flags().StringSliceVar(&viewCreateArgs.viewSlugs, "view", []string{}, "target specific views by slug or UUID for bulk create (can be repeated or comma-separated)")
	viewCreateCmd.Flags().StringVar(&viewCreateArgs.filterSpace, "filter-space", "", "filter entity containing WHERE expression to select destination spaces for bulk create (slug or UUID)")
	groupBulkCreateFlags(viewCreateCmd, "view")

	addBackingUnitFlags(viewCreateCmd, "View", false, true)
	addFromBackingUnitsFlags(viewCreateCmd, "View", true)
	viewCreateColumns = addListFlags(viewCreateCmd, viewColumnFlags(&viewCreateArgs.columns))
	viewCmd.AddCommand(viewCreateCmd)
}

func checkViewCreateConflictingArgs(args []string) (bool, error) {
	// Determine if bulk create mode: no positional args
	isBulkCreateMode := len(args) == 0

	if isBulkCreateMode {
		// Validate bulk create requirements
		if len(viewCreateArgs.viewSlugs) > 0 && where != "" {
			return false, errors.New("--view and --where flags are mutually exclusive")
		}

		if len(viewCreateArgs.destSpaces) > 0 && viewCreateArgs.whereSpace != "" {
			return false, errors.New("--dest-space and --where-space flags are mutually exclusive")
		}

		if !backingUnitArgs.fromBackingUnits && len(viewCreateArgs.destSpaces) == 0 && viewCreateArgs.whereSpace == "" && len(viewCreateArgs.namePrefixes) == 0 && len(viewCreateArgs.variantLabels) == 0 {
			return false, errors.New("bulk create mode requires at least one of --dest-space, --where-space, --name-prefix, or --variant-labels")
		}

		if len(viewCreateArgs.namePrefixes) > 0 && len(viewCreateArgs.variantLabels) > 0 {
			return false, errors.New("--name-prefix and --variant-labels cannot be use together")
		}

		if viewCreateArgs.namePattern != "" && len(viewCreateArgs.namePrefixes) > 0 {
			return false, errors.New("--name-pattern and --name-prefix cannot be used together")
		}

		if viewCreateArgs.namePattern != "" && len(viewCreateArgs.variantLabels) == 0 {
			return false, errors.New("--name-pattern requires --variant-labels to be set")
		}
	} else {
		// Single create mode validation: <slug> [<filter>]
		if len(args) < 1 || len(args) > 2 {
			return false, errors.New("single view creation requires: <slug> [<filter>]")
		}

		// At least one of filter arg or --of must be specified
		hasFilter := len(args) == 2
		hasOf := viewCreateArgs.of != ""
		if !hasFilter && !hasOf {
			return false, errors.New("at least one of <filter> argument or --of flag must be specified")
		}

		if filter != "" || where != "" ||
			viewCreateArgs.namePattern != "" || len(viewCreateArgs.viewSlugs) > 0 ||
			len(viewCreateArgs.destSpaces) > 0 || viewCreateArgs.whereSpace != "" ||
			len(viewCreateArgs.namePrefixes) > 0 || len(viewCreateArgs.variantLabels) > 0 {
			return false, errors.New(
				"bulk create flags (--filter, --where, --view, --dest-space, --where-space, --name-prefix, --variant-labels, --name-pattern) can only be used without positional arguments",
			)
		}

		// Validate order-by-direction is only used with order-by
		if viewCreateArgs.orderByDirection != "" && viewCreateArgs.orderBy == "" {
			return false, errors.New("--order-by-direction can only be specified with --order-by")
		}

		// Validate order-by-direction values
		if viewCreateArgs.orderByDirection != "" && viewCreateArgs.orderByDirection != "ASC" && viewCreateArgs.orderByDirection != "DESC" {
			return false, errors.New("--order-by-direction must be ASC or DESC")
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

func viewCreateCmdRun(cmd *cobra.Command, args []string) error {
	isBulkCreateMode, err := checkViewCreateConflictingArgs(args)
	if err != nil {
		return err
	}

	// A single create builds the columns --column names itself; these are edits of what it built.
	if err := viewCreateColumns.queueFields(); err != nil {
		return err
	}

	if isBulkCreateMode {
		return runBulkViewCreate()
	}

	return runSingleViewCreate(args)
}

func runSingleViewCreate(args []string) error {
	spaceID := uuid.MustParse(selectedSpaceID)
	newBody := goclientnew.View{}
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

	// Set filter reference (optional if --of is specified)
	if len(args) >= 2 {
		filterSlug := args[1]
		filterIDString, err := parseFilterFlag(filterSlug)
		if err != nil {
			return err
		}
		filterID, err := uuid.Parse(filterIDString)
		if err != nil {
			return err
		}
		newBody.FilterID = (*goclientnew.UUID)(&filterID)
	}

	// Set Of if provided
	if viewCreateArgs.of != "" {
		newBody.Of = viewCreateArgs.of
	}

	// Set columns if provided
	if len(viewCreateArgs.columns) > 0 {
		columns := make([]goclientnew.Column, 0, len(viewCreateArgs.columns))
		for _, columnName := range viewCreateArgs.columns {
			columns = append(columns, goclientnew.Column{
				Name: columnName,
			})
		}
		newBody.Columns = columns
	}

	// Set grouping and ordering if provided
	if viewCreateArgs.groupBy != "" {
		newBody.GroupBy = viewCreateArgs.groupBy
	}

	if viewCreateArgs.orderBy != "" {
		newBody.OrderBy = viewCreateArgs.orderBy
	}

	if viewCreateArgs.orderByDirection != "" {
		newBody.OrderByDirection = viewCreateArgs.orderByDirection
	}

	// Create params with AllowExists if needed
	params := &goclientnew.CreateViewParams{}
	params.WithBackingUnits = withBackingUnitsParam()
	if allowExists {
		allowExistsStr := "true"
		params.AllowExists = &allowExistsStr
	}

	params.DryRun = dryRunParam()
	if err := applyFieldEdits("View", &newBody); err != nil {
		return err
	}
	viewRes, err := cubClientNew.CreateViewWithResponse(ctx, spaceID, params, newBody)
	if cubapi.IsAPIError(err, viewRes) {
		return cubapi.InterpretErrorGeneric(err, viewRes)
	}

	viewDetails := viewRes.JSON200
	displayCreateResults(viewDetails, "view", args[0], viewDetails.ViewID.String(), displayViewDetails)
	return nil
}

func runBulkViewCreate() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build WHERE clause from view identifiers or use provided where clause
	var effectiveWhere string
	if len(viewCreateArgs.viewSlugs) > 0 {
		whereClause, err := buildWhereClauseFromViews(viewCreateArgs.viewSlugs)
		if err != nil {
			return err
		}
		effectiveWhere = whereClause
	} else {
		effectiveWhere = where
	}

	// Add space constraint to the where clause only if not org level
	effectiveWhere = addSpaceIDToWhereClause(effectiveWhere, selectedSpaceID)

	// Build patch data using consolidated function (no entity-specific fields for view)
	patchJSON, err := BuildPatchDataWithPermissions(nil, permissionFlag)
	if err != nil {
		return err
	}

	// TODO: Support patching view fields. Share code with runBulkViewUpdate

	// Build bulk create parameters
	include := "SpaceID"
	params := &goclientnew.BulkCreateViewsParams{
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
	if len(viewCreateArgs.namePrefixes) > 0 {
		namePrefixesStr := strings.Join(viewCreateArgs.namePrefixes, ",")
		params.NamePrefixes = &namePrefixesStr
	}

	// Add variant labels if specified
	if len(viewCreateArgs.variantLabels) > 0 {
		variantLabelsStr := strings.Join(viewCreateArgs.variantLabels, ",")
		params.VariantLabels = &variantLabelsStr
	}

	// Add name pattern if specified
	if viewCreateArgs.namePattern != "" {
		params.NamePattern = &viewCreateArgs.namePattern
	}

	// Set where_space parameter - either from direct where-space flag or converted from dest-space
	var whereSpaceExpr string
	if viewCreateArgs.whereSpace != "" {
		whereSpaceExpr = viewCreateArgs.whereSpace
	} else if len(viewCreateArgs.destSpaces) > 0 {
		// Convert dest-space identifiers to a where expression
		whereSpaceExpr, err = buildWhereClauseForSpaces(viewCreateArgs.destSpaces)
		if err != nil {
			return errors.Wrapf(err, "error converting destination spaces to where expression")
		}
	}

	if whereSpaceExpr != "" {
		params.WhereSpace = &whereSpaceExpr
	}

	// Parse and set filter_space parameter if specified
	if viewCreateArgs.filterSpace != "" {
		filterSpaceID, err := parseFilterFlag(viewCreateArgs.filterSpace)
		if err != nil {
			return errors.Wrapf(err, "error parsing filter-space")
		}
		params.FilterSpace = &filterSpaceID
	}

	params.DryRun = dryRunParam()
	// Call the bulk create API
	bulkRes, err := cubClientNew.BulkCreateViewsWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	// Handle the response
	return handleBulkViewCreateOrUpdateResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "create", effectiveWhere)
}
