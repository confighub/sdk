// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/confighub/sdk/core/cubapi"
	cubbyname "github.com/confighub/sdk/core/cubbyname"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

var spaceCreateArgs struct {
	namePrefixes  []string
	whereTrigger  string
	triggerFilter string
	attributes    *spaceAttributeFlagValues
	releaseTarget string
	component     string
	upstreamSpace string
	permissions   []string
	variantLabels []string
	namePattern   string
	spaceLabels   standardLabelFlagValues
}

var spaceCreateCmd = &cobra.Command{
	Use:   "create [space]",
	Short: "Create a space",
	Args:  cobra.RangeArgs(0, 1),
	Long: `Create a new space as a collaborative context for a project or team. A space that is a variant
of a Component names it with --component; a space whose Units are released names the Target its
Releases are for with --release-target, which its Units then take.

Single space creation examples:
` + "```" + `
  # Create a new space named "my-space" with verbose output, reading configuration from stdin
  # Verbose output prints the details of the created entity
  cub space create --verbose -o json --from-stdin my-space

  # Create a new space with minimal output
  cub space create my-space

  # Create a space in the "website" Component, with the well-known Space labels, as shown by "cub space list"
  cub space create website-canary --component website --variant canary --stage Canary \
    --environment Prod --region us-east1

  # Create a space whose Releases are for the Target prod-cluster in the infra space
  cub space create website-prod --component website --variant prod --release-target infra/prod-cluster

  # Create a space that takes its configuration from website-canary
  cub space create website-prod --component website --variant prod --upstream-space website-canary
` + "```" + `

Bulk creation clones spaces, and each clone takes from the space it was cloned from.

Bulk creation examples:
` + "```" + `
  # Bulk create spaces by cloning existing spaces with name prefixes
  cub space create --where "Slug IN ('prod', 'staging')" --name-prefix "backup-,test-"

  # Clone specific spaces by identifier with prefixes
  cub space create --space "space1,space2" --name-prefix "new-"
` + "```" + `
`,
	RunE: spaceCreateCmdRun,
}

func init() {
	addStandardCreateFlags(spaceCreateCmd)
	addFieldEditFlags(spaceCreateCmd, "Space")
	// Bulk create specific flags
	spaceCreateCmd.Flags().StringSliceVar(&spaceCreateArgs.namePrefixes, "name-prefix", []string{}, "name prefixes for bulk create (can be repeated or comma-separated)")
	spaceCreateCmd.Flags().StringSliceVar(&spaceIdentifiers, "space", []string{}, "target specific spaces by slug or UUID for bulk create (can be repeated or comma-separated)")
	spaceCreateCmd.Flags().StringVar(&spaceCreateArgs.whereTrigger, "where-trigger", "", "filter expression to identify Triggers that should be invoked on Units within this Space; with neither it nor a trigger filter, the Triggers in the Space are (use '-' to clear)")
	spaceCreateCmd.Flags().StringVar(&spaceCreateArgs.triggerFilter, "trigger-filter", "", "Filter slug or UUID to identify Triggers that should be invoked on Units within this Space (use '-' to clear)")
	spaceCreateArgs.attributes = addSpaceAttributeFlags(spaceCreateCmd)
	spaceCreateCmd.Flags().StringVar(&spaceCreateArgs.releaseTarget, "release-target", "", "Target to use as the default release Target for Units in this Space, addressed as <target-space>/<target-slug> (a bare <target-slug> resolves in --space; a Target ID is also accepted)")
	spaceCreateCmd.Flags().StringVar(&spaceCreateArgs.component, "component", "", "slug or ID of the Component the Space is a Variant of")
	spaceCreateCmd.Flags().StringVar(&spaceCreateArgs.upstreamSpace, "upstream-space", "", "slug or ID of the Space this Space takes its configuration from, which promotion takes from; requires Use on it. A clone takes from the Space it was cloned from, so bulk create does not accept it")
	spaceCreateCmd.Flags().StringSliceVar(&spaceCreateArgs.permissions, "permission", []string{}, permissionCreateHelp)
	spaceCreateCmd.Flags().StringSliceVar(&spaceCreateArgs.variantLabels, "variant-labels", []string{}, "labels for bulk create in the format of key1=value1|value2,key2=value1|value2|value3")
	spaceCreateArgs.spaceLabels = addStandardLabelFlags(spaceCreateCmd, "Space", standardSpaceLabels)
	spaceCreateCmd.Flags().StringVar(&spaceCreateArgs.namePattern, "name-pattern", "", "a pattern string for name generation of clones, prefix 'template:' to use a Go template with .SourceEntitySlug to access the original Space and .Labels to access variant labels, example: 'template:{{.SourceEntitySlug}}-{{.Labels.env}}'")
	groupBulkCreateFlags(spaceCreateCmd)
	enableWhereFlag(spaceCreateCmd)
	enableFilterFlag(spaceCreateCmd)
	addBackingUnitFlags(spaceCreateCmd, "Space", true, true)
	addFromBackingUnitsFlags(spaceCreateCmd, "Space", true)
	spaceCmd.AddCommand(spaceCreateCmd)
}

func checkSpaceCreateConflictingArgs(args []string) (bool, error) {
	// Determine if bulk create mode: no positional args
	isBulkCreateMode := len(args) == 0

	if isBulkCreateMode {
		// Validate bulk create requirements
		if len(spaceIdentifiers) > 0 && where != "" {
			return false, errors.New("--space and --where flags are mutually exclusive")
		}

		if backingUnitArgs.fromBackingUnits && len(spaceIdentifiers) > 0 {
			return false, errors.New("--space names spaces to clone; --from-backing-units selects the Units to create spaces from with --where-unit and --filter-unit")
		}

		if !backingUnitArgs.fromBackingUnits && len(spaceCreateArgs.namePrefixes) == 0 && len(spaceCreateArgs.variantLabels) == 0 {
			return false, errors.New("bulk create mode requires --name-prefix or --variant-labels")
		}

		if len(spaceCreateArgs.namePrefixes) > 0 && len(spaceCreateArgs.variantLabels) > 0 {
			return false, errors.New("--name-prefix and --variant-labels cannot be used together")
		}

		if spaceCreateArgs.namePattern != "" && len(spaceCreateArgs.namePrefixes) > 0 {
			return false, errors.New("--name-pattern and --name-prefix cannot be used together")
		}

		if spaceCreateArgs.namePattern != "" && len(spaceCreateArgs.variantLabels) == 0 {
			return false, errors.New("--variant-labels needs to be set when using --name-pattern")
		}

		if spaceCreateArgs.upstreamSpace != "" {
			return false, errors.New("--upstream-space is for a single space: a clone takes from the space it was cloned from")
		}
	} else {
		// Single create mode validation
		if len(args) != 1 {
			return false, errors.New("space name is required for single space creation")
		}

		if filter != "" || where != "" ||
			spaceCreateArgs.namePattern != "" || len(spaceIdentifiers) > 0 ||
			len(spaceCreateArgs.namePrefixes) > 0 || len(spaceCreateArgs.variantLabels) > 0 {
			return false, errors.New("bulk create flags (--filter, --where, --space, --name-prefix, --variant-labels, --name-pattern) can only be used without positional arguments")
		}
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

func spaceCreateCmdRun(cmd *cobra.Command, args []string) error {
	if err := spaceCreateArgs.spaceLabels.qualifyVariant(&spaceCreateArgs.component); err != nil {
		return err
	}
	spaceCreateArgs.spaceLabels.apply()
	isBulkCreateMode, err := checkSpaceCreateConflictingArgs(args)
	if err != nil {
		return err
	}

	if isBulkCreateMode {
		return runBulkSpaceCreate()
	}
	return runSingleSpaceCreate(args)
}

func runSingleSpaceCreate(args []string) error {
	newBody := &goclientnew.Space{}
	if flagPopulateModelFromStdin || flagFilename != "" {
		if err := populateModelFromFlags(newBody); err != nil {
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
	err = setDeleteGates(&newBody.DeleteGates)
	if err != nil {
		return err
	}

	// Parse and set permissions
	err = applyPermissions(spaceCreateArgs.permissions, &newBody.Permissions)
	if err != nil {
		return err
	}

	// Even if slug was set in stdin, we override it with the one from args
	if args[0] == "-" {
		// Allow the slug to be autogenerated by the server
		newBody.Slug = randomUnusedSlug()
	} else {
		newBody.Slug = makeSlug(args[0])
	}

	// Set WhereTrigger if provided
	if spaceCreateArgs.whereTrigger == "-" {
		newBody.WhereTrigger = ""
	} else if spaceCreateArgs.whereTrigger != "" {
		newBody.WhereTrigger = spaceCreateArgs.whereTrigger
	}

	// Set TriggerFilterID if provided
	if spaceCreateArgs.triggerFilter == "-" {
		newBody.TriggerFilterID = nil
	} else if spaceCreateArgs.triggerFilter != "" {
		triggerFilterID, err := parseFilterFlag(spaceCreateArgs.triggerFilter)
		if err != nil {
			return err
		}
		triggerFilterUUID := uuid.MustParse(triggerFilterID)
		newBody.TriggerFilterID = &triggerFilterUUID
	}

	// Set WhereAttribute and AttributeFilterID if provided
	if err := spaceCreateArgs.attributes.apply(newBody); err != nil {
		return err
	}

	// Set ReleaseTargetID if provided. The Target may live in any Space, so it is
	// addressed as <target-space>/<target-slug> (a bare <target-slug> resolves in
	// --space, and a Target UUID is also accepted).
	if spaceCreateArgs.releaseTarget != "" {
		releaseTargetID, err := resolveTargetID(spaceCreateArgs.releaseTarget)
		if err != nil {
			return err
		}
		newBody.ReleaseTargetID = &releaseTargetID
	}

	// Set ComponentID if provided
	if spaceCreateArgs.component != "" {
		componentID, err := resolveComponentID(spaceCreateArgs.component)
		if err != nil {
			return err
		}
		newBody.ComponentID = &componentID
	}

	if spaceCreateArgs.upstreamSpace != "" {
		upstreamSpaceID, err := resolveSpaceID(spaceCreateArgs.upstreamSpace)
		if err != nil {
			return err
		}
		newBody.UpstreamSpaceID = &upstreamSpaceID
	}

	// Create params with AllowExists if needed
	params := &goclientnew.CreateSpaceParams{}
	params.WithBackingUnits = withBackingUnitsParam()
	params.BackingUnitSpace = backingUnitSpaceParam()
	if allowExists {
		allowExistsStr := "true"
		params.AllowExists = &allowExistsStr
	}

	params.DryRun = dryRunParam()
	if err := applyFieldEdits("Space", newBody); err != nil {
		return err
	}
	spaceRes, err := cubClientNew.CreateSpaceWithResponse(ctx, params, *newBody)
	if cubapi.IsAPIError(err, spaceRes) {
		return cubapi.InterpretErrorGeneric(err, spaceRes)
	}

	spaceDetails := spaceRes.JSON200

	displayCreateResults(spaceDetails, "space", newBody.Slug, spaceDetails.SpaceID.String(), displaySpaceDetails)
	return nil
}

// createBulkCreatePatch creates a JSON patch for bulk create operations
func createBulkSpaceCreatePatch() ([]byte, error) {
	// Parse TriggerFilterID if provided
	var triggerFilterUUID *uuid.UUID
	if spaceCreateArgs.triggerFilter == "-" {
		// Explicitly clear
		triggerFilterUUID = nil
	} else if spaceCreateArgs.triggerFilter != "" {
		triggerFilterID, err := parseFilterFlag(spaceCreateArgs.triggerFilter)
		if err != nil {
			return nil, err
		}
		parsed := uuid.MustParse(triggerFilterID)
		triggerFilterUUID = &parsed
	}

	attributeEnhancer, err := spaceCreateArgs.attributes.patchEnhancer()
	if err != nil {
		return nil, err
	}

	// Resolve ReleaseTargetID if provided, addressed as <target-space>/<target-slug>.
	var releaseTargetUUID *uuid.UUID
	if spaceCreateArgs.releaseTarget != "" {
		releaseTargetID, err := resolveTargetID(spaceCreateArgs.releaseTarget)
		if err != nil {
			return nil, err
		}
		releaseTargetUUID = &releaseTargetID
	}

	// Resolve ComponentID if provided
	var componentUUID *uuid.UUID
	if spaceCreateArgs.component != "" {
		componentID, err := resolveComponentID(spaceCreateArgs.component)
		if err != nil {
			return nil, err
		}
		componentUUID = &componentID
	}

	// Build patch data with space enhancer
	spaceEnhancer := func(patchMap map[string]interface{}) {
		// Add WhereTrigger if provided
		if spaceCreateArgs.whereTrigger == "-" {
			patchMap["WhereTrigger"] = ""
		} else if spaceCreateArgs.whereTrigger != "" {
			patchMap["WhereTrigger"] = spaceCreateArgs.whereTrigger
		}
		// Add TriggerFilterID if provided
		if spaceCreateArgs.triggerFilter == "-" {
			patchMap["TriggerFilterID"] = nil
		} else if triggerFilterUUID != nil {
			patchMap["TriggerFilterID"] = triggerFilterUUID.String()
		}
		// Add WhereAttribute and AttributeFilterID if provided
		attributeEnhancer(patchMap)
		// Add ReleaseTargetID if provided
		if releaseTargetUUID != nil {
			patchMap["ReleaseTargetID"] = releaseTargetUUID.String()
		}
		// Add ComponentID if provided
		if componentUUID != nil {
			patchMap["ComponentID"] = componentUUID.String()
		}
	}

	return BuildPatchDataWithPermissions(spaceEnhancer, spaceCreateArgs.permissions)
}

func runBulkSpaceCreate() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build the where clause
	var effectiveWhere string
	if len(spaceIdentifiers) > 0 {
		// Convert space identifiers to where clause
		whereClause, err := buildWhereClauseFromIdentifiers(spaceIdentifiers, "SpaceID", "Slug")
		if err != nil {
			return fmt.Errorf("error building where clause from space identifiers: %w", err)
		}
		effectiveWhere = whereClause
	} else {
		effectiveWhere = where
	}

	// Create JSON patch for customizing cloned spaces
	patchJSON, err := createBulkSpaceCreatePatch()
	if err != nil {
		return err
	}

	// Build bulk create parameters
	params := &goclientnew.BulkCreateSpacesParams{
		Where: &effectiveWhere,
	}
	params.IncludeHidden = includeHiddenParam()
	params.WithBackingUnits = withBackingUnitsParam()
	if params.WhereUnit, params.FilterUnit, err = fromBackingUnitsCreateParams(""); err != nil {
		return err
	}
	params.PatchExisting = patchExistingParam()
	if params.FromBackingUnits = fromBackingUnitsParam(); params.FromBackingUnits != nil {
		params.Where = nil
	}
	params.BackingUnitSpace = backingUnitSpaceParam()
	if filterID != "" {
		params.Filter = &filterID
	}

	// Set allow_exists parameter if flag is set
	if allowExists {
		allowExistsStr := "true"
		params.AllowExists = &allowExistsStr
	}

	// Set include parameter for filtering if needed
	include := "OrganizationID"
	params.Include = &include

	// Set name prefixes parameter if specified
	if len(spaceCreateArgs.namePrefixes) > 0 {
		namePrefixesStr := strings.Join(spaceCreateArgs.namePrefixes, ",")
		params.NamePrefixes = &namePrefixesStr
	}

	// Set variant labels if specified
	if len(spaceCreateArgs.variantLabels) > 0 {
		variantLabelsStr := strings.Join(spaceCreateArgs.variantLabels, ",")
		params.VariantLabels = &variantLabelsStr
	}

	// Set name patter if specified
	if spaceCreateArgs.namePattern != "" {
		params.NamePattern = &spaceCreateArgs.namePattern
	}

	// Call the bulk create API
	responses, statusCode, err := bulkCreateSpaces(params, patchJSON)
	if err != nil {
		return err
	}

	return handleBulkSpaceCreateOrUpdateResponse(responses, statusCode, "create", "")
}

// bulkCreateSpaces calls the bulk-create-spaces API with the given parameters and
// merge-patch body, returning the responses and the HTTP status code (200 or 207).
// Shared by `space create` bulk mode and `variant create`.
func bulkCreateSpaces(params *goclientnew.BulkCreateSpacesParams, patchJSON []byte) ([]goclientnew.SpaceCreateOrUpdateResponse, int, error) {
	params.DryRun = dryRunParam()
	bulkRes, err := cubClientNew.BulkCreateSpacesWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
	if cubapi.IsAPIError(err, bulkRes) {
		return nil, 0, cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	if bulkRes.JSON200 != nil {
		return *bulkRes.JSON200, 200, nil
	} else if bulkRes.JSON207 != nil {
		return *bulkRes.JSON207, 207, nil
	}
	return nil, 0, fmt.Errorf("unexpected response from bulk create API")
}

func handleBulkSpaceCreateOrUpdateResponse(responses []goclientnew.SpaceCreateOrUpdateResponse, statusCode int, operation, changeDescription string) error {
	if len(responses) == 0 {
		fmt.Printf("No spaces found to %s\n", operation)
		return nil
	}

	// Convert slice to pointer for generic function
	var responses200 *[]goclientnew.SpaceCreateOrUpdateResponse
	var responses207 *[]goclientnew.SpaceCreateOrUpdateResponse
	if statusCode == 200 {
		responses200 = &responses
	} else if statusCode == 207 {
		responses207 = &responses
	}

	return displayBulkGenericCreateOrUpdateResults(
		responses200, responses207, statusCode, "space", operation, changeDescription,
		func(r *goclientnew.SpaceCreateOrUpdateResponse) *goclientnew.ResponseError { return r.Error },
		func(r *goclientnew.SpaceCreateOrUpdateResponse) string {
			if r.Space != nil {
				return fmt.Sprintf("%s (ID: %s)", r.Space.Slug, r.Space.SpaceID)
			}
			return ""
		},
	)
}

// randomUnusedSlug generates a random slug that doesn't conflict with existing spaces
func randomUnusedSlug() string {
	// Get all existing spaces
	spaces, err := apiListSpaces("", "Slug")
	if err != nil {
		// If we can't list spaces, just return a random name
		return cubbyname.Random()
	}

	// Extract space slugs
	existingSlugs := make([]string, len(spaces))
	for i, space := range spaces {
		existingSlugs[i] = space.Slug
	}

	// Generate random names until we find one that doesn't exist
	for range 1000 {
		candidateName := cubbyname.Random()

		// Check if this name already exists
		exists := false
		for _, slug := range existingSlugs {
			if slug == candidateName {
				exists = true
				break
			}
		}

		if !exists {
			return candidateName
		}
	}

	// If we can't find a unique name after 1000 attempts, return a random one
	// The server will handle the conflict if it occurs
	return cubbyname.Random()
}

// UnmarshalBinary interface implementation
func UnmarshalBinary(m *goclientnew.Space, b []byte) error {
	var res goclientnew.Space
	if err := json.Unmarshal(b, &res); err != nil {
		return err
	}
	*m = res
	return nil
}
