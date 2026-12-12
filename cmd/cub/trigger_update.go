// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/confighub/sdk/core/constants"
	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

var triggerUpdateCmd = &cobra.Command{
	Use:   "update [<slug or id> [<event> <config type> <function> [<arg1> ...]]]",
	Short: "Update a trigger or multiple triggers",
	Long: `Update a trigger or multiple triggers using bulk operations.

Single trigger update:

A whole update names the trigger's event, config type and function, as create does. With --patch, the slug alone
patches only the fields the flags set:
` + "```" + `
  cub trigger update --space my-space --patch my-trigger --label owner=platform --warn
` + "```" + `
A patch that names the function replaces its arguments with the ones given, so naming it with none clears them:
` + "```" + `
  cub trigger update --space my-space --patch my-trigger Mutation Kubernetes/YAML vet-placeholders
` + "```" + `

Function arguments can be provided as positional arguments or as named arguments using --argumentname=value syntax.
Once a named argument is used, all subsequent arguments must be named. Use "--" to separate command flags from function arguments when using named function arguments.

Example with named arguments:
` + "```" + `
  cub trigger update --space my-space my-trigger Mutation Kubernetes/YAML -- set-annotation --annotation-key=cloned --annotation-value=true
` + "```" + `

Enforcing a validating trigger's policy:

A validating trigger starts in audit, with --warn, so that what fails it gets ValidationWarnings, and
enforced with --unwarn once few or none are left. --priority and --enforced-by record how urgent the policy is
and when it is due to be enforced, in the Priority and EnforcedBy annotations. --unwarn records when the trigger
was enforced in its EnforcedAt annotation, and --warn removes it. A validating trigger created without --warn
is enforced from its creation, which 'cub trigger create' records the same way.
` + "```" + `
  cub trigger update --space confighub-system --patch workload-runs-nonroot --priority High --enforced-by 2026-12-31
  cub trigger update --space confighub-system --patch workload-runs-nonroot --unwarn
` + "```" + `

Bulk update with --patch:

Update multiple triggers at once based on search criteria. Requires --patch flag with no positional arguments.

Examples:
` + "```" + `
  # Disable all triggers for a specific function
  cub trigger update --space my-space --patch --where "FunctionName = 'vet-cel'" --disable

  # Enable all disabled triggers
  cub trigger update --space my-space --patch --where "Disabled = true" --enable

  # Point the triggers that run an external function at another Channel serving it
  cub trigger update --space my-space --patch --where "FunctionName = 'vet-team-policy'" --channel new-channel

  # Mark triggers as warn mode
  cub trigger update --space my-space --patch --where "Event = 'Mutation'" --warn

  # Make every trigger of two packs in a policy space blocking
  cub trigger update --space confighub-system --patch --pack basic --pack rbac --unwarn

  # Update specific triggers by slug
  cub trigger update --space my-space --patch --trigger my-trigger,another-trigger --disable
` + "```" + `
`,
	Args:        cobra.MinimumNArgs(0), // Allow 0 args for bulk mode
	RunE:        triggerUpdateCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

var (
	disableTrigger       bool
	enableTrigger        bool
	warnTrigger          bool
	unwarnTrigger        bool
	protectTrigger       bool
	unprotectTrigger     bool
	triggerPatch         bool
	triggerIdentifiers   []string
	invocationSlug       string
	triggerDescription   string
	triggerWhereUnit     string
	triggerUnitFilter    string
	triggerWhereResource string
)

func init() {
	addStandardUpdateFlags(triggerUpdateCmd)
	addFieldEditFlags(triggerUpdateCmd, "Trigger")
	enableUpdatePermissionFlag(triggerUpdateCmd)
	triggerUpdateCmd.Flags().BoolVar(&disableTrigger, "disable", false, "Disable trigger")
	triggerUpdateCmd.Flags().BoolVar(&enableTrigger, "enable", false, "Enable trigger (use with --patch for bulk)")
	triggerUpdateCmd.Flags().BoolVar(&warnTrigger, "warn", false, "Set trigger to produce ValidationWarnings instead of ValidationErrors")
	triggerUpdateCmd.Flags().BoolVar(&unwarnTrigger, "unwarn", false, "Set trigger to produce ValidationErrors (default, use with --patch for bulk)")
	addTriggerClearanceFlag(triggerUpdateCmd)
	addTriggerGuardFlag(triggerUpdateCmd)
	triggerUpdateCmd.Flags().BoolVar(&protectTrigger, "protect", false, "record the guard Trigger=<slug> on the paths this trigger's function writes, with the clearance for it")
	_ = triggerUpdateCmd.Flags().MarkDeprecated("protect", "use --guard Trigger=<slug> with --clearance Trigger=<slug>; --protect records that guard and clearance on the trigger")
	triggerUpdateCmd.Flags().BoolVar(&unprotectTrigger, "unprotect", false, "deprecated: remove the guard Trigger=<slug> that --protect records, and the clearance for it")
	_ = triggerUpdateCmd.Flags().MarkDeprecated("unprotect", "Protect is recorded as the trigger's guard Trigger=<slug> and the clearance for it, not stored; update --guard and --clearance to change them")
	triggerUpdateCmd.Flags().StringVar(&functionChannel, "channel", "", "channel whose client executes the trigger function")
	triggerUpdateCmd.Flags().BoolVar(&triggerPatch, "patch", false, "use patch API for individual or bulk operations")
	enableWhereFlag(triggerUpdateCmd)
	enableFilterFlag(triggerUpdateCmd)
	addTriggerPackFlag(triggerUpdateCmd)
	triggerUpdateCmd.Flags().StringSliceVar(&triggerIdentifiers, "trigger", []string{}, "target specific triggers by slug or UUID for bulk patch (can be repeated or comma-separated)")
	triggerUpdateCmd.Flags().StringVar(&invocationSlug, "invocation", "", "invocation to execute (alternative to specifying function and arguments)")
	triggerUpdateCmd.Flags().StringVar(&triggerDescription, "description", "", "description explaining the trigger's purpose and how to fix failures")
	triggerUpdateCmd.Flags().StringVar(&triggerWhereUnit, "where-unit-field", "", "filter expression to restrict which Units this trigger applies to (its WhereUnit). It takes what --where does on unit list, attributes of what a unit refers to included, as in \"Space.Labels.Environment = 'prod'\"")
	triggerUpdateCmd.Flags().StringVar(&triggerUnitFilter, "unit-filter", "", "filter entity (slug or UUID) to restrict which Units this trigger applies to")
	triggerUpdateCmd.Flags().StringVar(&triggerWhereResource, "where-resource", "", "metadata path expression to restrict which resources the trigger operates on")
	addTriggerEnforcementFlags(triggerUpdateCmd)
	addStoredOtherDataFlags(triggerUpdateCmd, "trigger", true)
	addOtherUnitSelectionFlags(triggerUpdateCmd)
	addBackingUnitFlags(triggerUpdateCmd, "Trigger", false, false)
	addFromBackingUnitsFlags(triggerUpdateCmd, "Trigger", false)
	triggerCmd.AddCommand(triggerUpdateCmd)
}

func checkTriggerConflictingArgs(args []string) bool {
	// Check for bulk patch mode: no positional args
	isBulkPatchMode := len(args) == 0

	if isBulkPatchMode {
		if !triggerPatch {
			failOnError(errors.New("--patch is required in bulk mode"))
		}

		// Check for mutual exclusivity between --trigger and --where flags
		if len(triggerIdentifiers) > 0 && where != "" {
			failOnError(fmt.Errorf("--trigger is mutually exclusive with --where and --pack"))
		}

	} else {
		if err := checkSingleTriggerUpdateArgs(args); err != nil {
			failOnError(err)
		}

		if filter != "" || where != "" || len(triggerIdentifiers) > 0 {
			failOnError(fmt.Errorf("--filter, --where, --pack, or --trigger can only be specified with --patch and no positional arguments"))
		}
	}

	if disableTrigger && enableTrigger {
		failOnError(fmt.Errorf("--disable and --enable flags are mutually exclusive"))
	}

	if protectTrigger && unprotectTrigger {
		failOnError(fmt.Errorf("--protect and --unprotect flags are mutually exclusive"))
	}
	if warnTrigger && unwarnTrigger {
		failOnError(fmt.Errorf("--warn and --unwarn flags are mutually exclusive"))
	}

	if triggerPatch && flagReplace {
		failOnError(fmt.Errorf("only one of --patch and --replace should be specified"))
	}

	if err := validateStdinFlags(); err != nil {
		failOnError(err)
	}

	// Validate label removal only works with patch
	if err := ValidateLabelRemoval(label, triggerPatch); err != nil {
		failOnError(err)
	}
	// Validate delete gate removal only works with patch
	if err := ValidateDeleteGateRemoval(deleteGate, triggerPatch); err != nil {
		failOnError(err)
	}

	return isBulkPatchMode
}

func runBulkTriggerUpdate() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build WHERE clause from trigger identifiers or use provided where clause
	var effectiveWhere string
	if len(triggerIdentifiers) > 0 {
		whereClause, err := buildWhereClauseFromTriggers(triggerIdentifiers)
		if err != nil {
			return err
		}
		effectiveWhere = whereClause
	} else {
		effectiveWhere = where
	}

	// Add space constraint to the where clause only if not org level
	effectiveWhere = addSpaceIDToWhereClause(effectiveWhere, selectedSpaceID)

	enhancer, err := triggerPatchEnhancer(false)
	if err != nil {
		return err
	}
	// The patch enforces every Trigger it matches, so which of them it newly enforces is read
	// before it, for EnforcedAt to record when.
	var newlyEnforced []goclientnew.UUID
	if unwarnTrigger && !dryRun {
		if newlyEnforced, err = warningTriggerIDs(effectiveWhere, filterID); err != nil {
			return err
		}
	}

	// Build patch data using consolidated function
	patchJSON, err := BuildPatchDataWithPermissions(enhancer, permissionFlag)
	if err != nil {
		return err
	}

	// Build bulk patch parameters
	include := "SpaceID"
	params := &goclientnew.BulkPatchTriggersParams{
		Where:   &effectiveWhere,
		Include: &include,
	}
	params.IncludeHidden = includeHiddenParam()
	params.WithBackingUnits = withBackingUnitsParam()
	params.FromBackingUnits = fromBackingUnitsParam()
	if filterID != "" {
		params.Filter = &filterID
	}

	params.DryRun = dryRunParam()
	// Call the bulk patch API
	bulkRes, err := cubClientNew.BulkPatchTriggersWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	if err := stampEnforcedAt(newlyEnforced, bulkRes.JSON200, bulkRes.JSON207); err != nil {
		return err
	}

	// Handle the response
	return handleBulkTriggerCreateOrUpdateResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "update", effectiveWhere)
}

// warningTriggerIDs returns the Triggers a bulk update matches that warn.
func warningTriggerIDs(where, filterID string) ([]goclientnew.UUID, error) {
	triggers, err := cubapi.ListTriggers(ctx, cubClient, cubapi.NewWhere(where).And("Warn = true"), cubapi.ListOpts{
		Select:        "TriggerID",
		Filter:        filterID,
		IncludeHidden: includeHidden,
	})
	if err != nil {
		return nil, err
	}
	ids := make([]goclientnew.UUID, 0, len(triggers))
	for _, t := range triggers {
		if t.Trigger != nil {
			ids = append(ids, t.Trigger.TriggerID)
		}
	}
	return ids, nil
}

// stampEnforcedAt records now as EnforcedAt on those of candidates the bulk update succeeded on.
func stampEnforcedAt(candidates []goclientnew.UUID, responses200, responses207 *[]goclientnew.TriggerCreateOrUpdateResponse) error {
	if len(candidates) == 0 {
		return nil
	}
	updated := map[goclientnew.UUID]bool{}
	for _, responses := range []*[]goclientnew.TriggerCreateOrUpdateResponse{responses200, responses207} {
		if responses == nil {
			continue
		}
		for _, r := range *responses {
			if r.Error == nil && r.Trigger != nil {
				updated[r.Trigger.TriggerID] = true
			}
		}
	}
	var ids []goclientnew.UUID
	for _, id := range candidates {
		if updated[id] {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	where := cubapi.NewWhere("").In("TriggerID", ids)
	if err := where.Err(); err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"Annotations": map[string]string{constants.TriggerEnforcedAtAnnotation: cubapi.FormatEnforcementTime(time.Now())},
	})
	if err != nil {
		return err
	}
	whereStr := where.String()
	res, err := cubClientNew.BulkPatchTriggersWithBodyWithResponse(ctx,
		&goclientnew.BulkPatchTriggersParams{Where: &whereStr, IncludeHidden: includeHiddenParam(), WithBackingUnits: withBackingUnitsParam()},
		"application/merge-patch+json", bytes.NewReader(body))
	if cubapi.IsAPIError(err, res) {
		return fmt.Errorf("record %s on the enforced triggers: %w", constants.TriggerEnforcedAtAnnotation, cubapi.InterpretErrorGeneric(err, res))
	}
	return nil
}

func triggerUpdateCmdRun(cmd *cobra.Command, args []string) error {
	if err := applyTriggerPackFlag(); err != nil {
		return err
	}
	readTriggerEnforcementFlags(cmd)
	isBulkPatchMode := checkTriggerConflictingArgs(args)

	if isBulkPatchMode {
		return runBulkTriggerUpdate()
	}

	currentTrigger, err := resolveTrigger(args[0], selectedSpaceID, "*") // get all fields for RMW
	if err != nil {
		return err
	}

	spaceID := currentTrigger.Trigger.SpaceID

	if triggerPatch {
		flagFields, err := triggerPatchEnhancer(currentTrigger.Trigger.Warn)
		if err != nil {
			return err
		}
		triggerEnhancer := func(patchData map[string]interface{}) {
			flagFields(patchData)
			if len(args) == 1 {
				return
			}
			patchData["Event"] = args[1]
			patchData["ToolchainType"] = args[2]
			if invocationSlug == "" {
				patchData["FunctionName"] = args[3]
				// The function's arguments are the ones given, none when none are: kept, the
				// previous function's would be passed to one that may not take them.
				arguments := parseFunctionArguments(args[4:])
				if arguments == nil {
					arguments = []goclientnew.FunctionArgument{}
				}
				patchData["Arguments"] = arguments
			}
		}

		patchData, err := BuildPatchDataWithPermissions(triggerEnhancer, permissionFlag)
		if err != nil {
			return fmt.Errorf("failed to build patch data: %w", err)
		}

		triggerDetails, err := patchTrigger(spaceID, currentTrigger.Trigger.TriggerID, patchData)
		if err != nil {
			return err
		}

		displayUpdateResults(triggerDetails, "trigger", args[0], triggerDetails.TriggerID.String(), displayTriggerDetails)
		return nil
	}

	// Traditional update mode
	// Handle --from-stdin or --filename with optional --replace
	if flagPopulateModelFromStdin || flagFilename != "" {
		existingTrigger := currentTrigger.Trigger
		if flagReplace {
			// Replace mode - create new entity, allow Version to be overwritten
			newTrigger := new(goclientnew.Trigger)
			newTrigger.Version = existingTrigger.Version
			currentTrigger.Trigger = newTrigger
		}

		if err := populateModelFromFlags(currentTrigger.Trigger); err != nil {
			return err
		}

		// Ensure essential fields can't be clobbered
		currentTrigger.Trigger.OrganizationID = existingTrigger.OrganizationID
		currentTrigger.Trigger.SpaceID = existingTrigger.SpaceID
		currentTrigger.Trigger.TriggerID = existingTrigger.TriggerID
	}
	setDisplayNameAndHiddenReason(&currentTrigger.Trigger.DisplayName, &currentTrigger.Trigger.HiddenReason)
	if err := setDeleteGates(&currentTrigger.Trigger.DeleteGates); err != nil {
		return err
	}
	err = setAnnotations(&currentTrigger.Trigger.Annotations)
	if err != nil {
		return err
	}
	err = setLabels(&currentTrigger.Trigger.Labels)
	if err != nil {
		return err
	}
	if err := setPermissions(&currentTrigger.Trigger.Permissions); err != nil {
		return err
	}

	// If this was set from stdin, it will be overridden
	currentTrigger.Trigger.SpaceID = spaceID
	if disableTrigger {
		currentTrigger.Trigger.Disabled = true
	} else if enableTrigger {
		currentTrigger.Trigger.Disabled = false
	}
	enforcement, err := triggerEnforcementAnnotations(currentTrigger.Trigger.Warn)
	if err != nil {
		return err
	}
	applyEnforcementAnnotations(&currentTrigger.Trigger.Annotations, enforcement)
	if warnTrigger {
		currentTrigger.Trigger.Warn = true
	} else if unwarnTrigger {
		currentTrigger.Trigger.Warn = false
	}
	if protectTrigger {
		currentTrigger.Trigger.Protect = true
	}
	// The full-update path assigns these as well as the two patch paths, since all three
	// accept the flags and a field the command takes has to reach the entity on every route
	// that takes it.
	fullClearance, fullGuards, policyErr := parseTriggerPolicyFlags()
	if policyErr != nil {
		return policyErr
	}
	if fullClearance != nil {
		currentTrigger.Trigger.Clearance = &fullClearance
	}
	if fullGuards != nil {
		currentTrigger.Trigger.Guards = &fullGuards
	}
	if unprotectTrigger {
		currentTrigger.Trigger.Guards, currentTrigger.Trigger.Clearance = withoutProtectGuard(
			currentTrigger.Trigger.Guards, currentTrigger.Trigger.Clearance, "Trigger", currentTrigger.Trigger.Slug,
			fullGuards == nil, fullClearance == nil)
	}
	if functionChannel != "" {
		channelID, err := resolveChannelID(functionChannel)
		if err != nil {
			return err
		}
		currentTrigger.Trigger.ChannelID = &channelID
	}

	// TODO: update with overriden string type TriggerEvent
	// params.Trigger.Event = models.ModelsTriggerEvent(args[1])
	currentTrigger.Trigger.Event = args[1]
	currentTrigger.Trigger.ToolchainType = args[2]

	if invocationSlug != "" {
		// Use invocation instead of function and arguments
		invocationID, err := resolveInvocationID(invocationSlug)
		if err != nil {
			return err
		}
		currentTrigger.Trigger.InvocationID = &invocationID
		// Clear function-related fields when using invocation
		currentTrigger.Trigger.FunctionName = ""
		currentTrigger.Trigger.Arguments = nil
	} else {
		// Traditional function and arguments approach
		currentTrigger.Trigger.FunctionName = args[3]
		invokeArgs := args[4:]
		newArgs := parseFunctionArguments(invokeArgs)
		currentTrigger.Trigger.Arguments = newArgs
	}
	if triggerDescription != "" {
		currentTrigger.Trigger.Description = triggerDescription
	}
	if triggerWhereUnit != "" {
		currentTrigger.Trigger.WhereUnit = triggerWhereUnit
	}
	if triggerUnitFilter != "" {
		filterUUID, err := resolveFilterID(triggerUnitFilter)
		if err != nil {
			return err
		}
		filterID := goclientnew.UUID(filterUUID)
		currentTrigger.Trigger.UnitFilterID = &filterID
	}
	if triggerWhereResource != "" {
		currentTrigger.Trigger.WhereResource = triggerWhereResource
	}
	otherUnits, err := parseOtherUnitFlags(currentTrigger.Trigger.SpaceID.String(), true)
	if err != nil {
		return err
	}
	currentTrigger.Trigger.OtherUnitIDs = applyOtherUnits(currentTrigger.Trigger.OtherUnitIDs, otherUnits)
	selections, err := parseOtherUnitSelectionFlags()
	if err != nil {
		return err
	}
	currentTrigger.Trigger.OtherUnitSelections = applyOtherUnitSelections(currentTrigger.Trigger.OtherUnitSelections, selections)
	if err := applyFieldEdits("Trigger", currentTrigger.Trigger); err != nil {
		return err
	}
	triggerRes, err := cubClientNew.UpdateTriggerWithResponse(ctx, spaceID, currentTrigger.Trigger.TriggerID, &goclientnew.UpdateTriggerParams{DryRun: dryRunParam()}, *currentTrigger.Trigger)
	if cubapi.IsAPIError(err, triggerRes) {
		return cubapi.InterpretErrorGeneric(err, triggerRes)
	}

	triggerDetails := triggerRes.JSON200
	displayUpdateResults(triggerDetails, "trigger", args[0], triggerDetails.TriggerID.String(), displayTriggerDetails)
	return nil
}

// checkSingleTriggerUpdateArgs checks the positional arguments of an update of one trigger. A whole
// update names the event, config type and function (or, with --invocation, the event and config
// type), since it replaces them; a patch may name the trigger alone and leave them as they are.
func checkSingleTriggerUpdateArgs(args []string) error {
	if triggerPatch && len(args) == 1 {
		return nil
	}
	if invocationSlug != "" {
		if len(args) != 3 {
			return errors.New("single trigger update with --invocation requires: <slug> <event> <config type>, or with --patch <slug> alone")
		}
		return nil
	}
	if len(args) < 4 {
		return errors.New("single trigger update requires: <slug> <event> <config type> <function> [arguments...], or with --patch <slug> alone")
	}
	return nil
}

// triggerPatchEnhancer returns the enhancer that adds the fields the trigger flags set to a patch,
// for a patch of one trigger and a bulk patch alike. It resolves and parses the flags first, so
// that a flag naming nothing, or a malformed one, is refused rather than left out of the patch.
//
// wasWarn says whether the Trigger patched warned before, so that enforcing it records when; a
// bulk patch, which does not know, passes false and stamps the Triggers it enforced itself.
func triggerPatchEnhancer(wasWarn bool) (PatchEnhancer, error) {
	var channelID *uuid.UUID
	if functionChannel != "" {
		id, err := resolveChannelID(functionChannel)
		if err != nil {
			return nil, err
		}
		channelID = &id
	}
	var invocationID *uuid.UUID
	if invocationSlug != "" {
		id, err := resolveInvocationID(invocationSlug)
		if err != nil {
			return nil, err
		}
		invocationID = &id
	}
	var unitFilterID *uuid.UUID
	if triggerUnitFilter != "" {
		id, err := resolveFilterID(triggerUnitFilter)
		if err != nil {
			return nil, err
		}
		unitFilterID = &id
	}
	parsedClearance, parsedGuards, err := parseTriggerPolicyFlags()
	if err != nil {
		return nil, err
	}
	otherUnits, err := parseOtherUnitFlags(selectedSpaceID, true)
	if err != nil {
		return nil, err
	}
	selections, err := parseOtherUnitSelectionFlags()
	if err != nil {
		return nil, err
	}
	enforcement, err := triggerEnforcementAnnotations(wasWarn)
	if err != nil {
		return nil, err
	}

	return func(patchMap map[string]interface{}) {
		patchEnforcementAnnotations(patchMap, enforcement)
		if disableTrigger {
			patchMap["Disabled"] = true
		} else if enableTrigger {
			patchMap["Disabled"] = false
		}
		if warnTrigger {
			patchMap["Warn"] = true
		} else if unwarnTrigger {
			patchMap["Warn"] = false
		}
		if parsedClearance != nil {
			patchMap["Clearance"] = parsedClearance
		}
		if parsedGuards != nil {
			patchMap["Guards"] = parsedGuards
		}
		if protectTrigger {
			patchMap["Protect"] = true
		} else if unprotectTrigger && parsedGuards == nil {
			// Protect is the guard Trigger=<slug>, which a merge patch takes off by naming the
			// key with null. A merge patch cannot remove a key only where it has a given value,
			// and each Trigger's own slug is not known here, so this removes a Trigger guard
			// whatever its value, where a full update keeps one naming something else; and the
			// clearance for the guard stays, admitting a guard the Trigger no longer sets.
			patchMap["Guards"] = map[string]any{"Trigger": nil}
		}
		if channelID != nil {
			patchMap["ChannelID"] = channelID.String()
		}
		if invocationID != nil {
			patchMap["InvocationID"] = invocationID.String()
			// The invocation names where its functions run.
			patchMap["ChannelID"] = nil
			// An invocation takes the place of the function and its arguments.
			patchMap["FunctionName"] = ""
			patchMap["Arguments"] = nil
		}
		if triggerDescription != "" {
			patchMap["Description"] = triggerDescription
		}
		if triggerWhereUnit != "" {
			patchMap["WhereUnit"] = triggerWhereUnit
		}
		if unitFilterID != nil {
			patchMap["UnitFilterID"] = unitFilterID.String()
		}
		if triggerWhereResource != "" {
			patchMap["WhereResource"] = triggerWhereResource
		}
		addOtherDataToPatch(patchMap, otherUnits)
		addOtherUnitSelectionsToPatch(patchMap, selections)
	}, nil
}

func handleBulkTriggerCreateOrUpdateResponse(responses200 *[]goclientnew.TriggerCreateOrUpdateResponse, responses207 *[]goclientnew.TriggerCreateOrUpdateResponse, statusCode int, operationName, contextInfo string) error {
	return displayBulkGenericCreateOrUpdateResults(
		responses200, responses207, statusCode, "trigger", operationName, contextInfo,
		func(r *goclientnew.TriggerCreateOrUpdateResponse) *goclientnew.ResponseError { return r.Error },
		func(r *goclientnew.TriggerCreateOrUpdateResponse) string {
			if r.Trigger != nil {
				return fmt.Sprintf("%s (ID: %s)", r.Trigger.Slug, r.Trigger.TriggerID)
			}
			return ""
		},
	)
}

func patchTrigger(spaceID uuid.UUID, triggerID uuid.UUID, patchData []byte) (*goclientnew.Trigger, error) {
	triggerRes, err := cubClientNew.PatchTriggerWithBodyWithResponse(
		ctx,
		spaceID,
		triggerID,
		&goclientnew.PatchTriggerParams{DryRun: dryRunParam()},
		"application/merge-patch+json",
		bytes.NewReader(patchData),
	)
	if cubapi.IsAPIError(err, triggerRes) {
		return nil, cubapi.InterpretErrorGeneric(err, triggerRes)
	}

	return triggerRes.JSON200, nil
}

// parseTriggerPolicyFlags parses --clearance and --guard once, up front, so that a malformed
// flag is refused before anything is written. The patch enhancers cannot report an error -- they
// take only the map they fill -- and dropping a field a malformed flag produced would report
// success on an update that did not make the change asked for.
//
// A nil result means the flag was not given, which is distinct from an empty one: an empty
// clearance clears nothing and is how a clearance is removed.
func parseTriggerPolicyFlags() (goclientnew.Clearance, goclientnew.GuardStamp, error) {
	return parseStandingPolicyFlags(triggerClearance, triggerGuards)
}

// parseStandingPolicyFlags parses the --clearance and --guard of an entity that stores them,
// a Trigger or an Invocation, as parseTriggerPolicyFlags describes.
func parseStandingPolicyFlags(clearanceSpecs, guardSpecs []string) (goclientnew.Clearance, goclientnew.GuardStamp, error) {
	var clearance goclientnew.Clearance
	var guards goclientnew.GuardStamp
	if len(clearanceSpecs) > 0 {
		parsed, err := parseClearanceSpecs(clearanceSpecs)
		if err != nil {
			return nil, nil, err
		}
		clearance = parsed
	}
	if len(guardSpecs) > 0 {
		parsed, err := parseGuardStampSpecs(guardSpecs)
		if err != nil {
			return nil, nil, err
		}
		if parsed == nil {
			parsed = goclientnew.GuardStamp{}
		}
		guards = parsed
	}
	return clearance, guards, nil
}
