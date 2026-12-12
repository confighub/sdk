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

var triggerCreateCmd = &cobra.Command{
	Use:         "create [<slug> <event> <config type> <function> [<arg1> ...]]",
	Short:       "Create a new trigger or bulk create triggers",
	Long:        getTriggerCreateHelp(),
	Args:        cobra.MinimumNArgs(0), // Allow 0 args for bulk mode
	RunE:        triggerCreateCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

func getTriggerCreateHelp() string {
	baseHelp := `Create a new trigger or bulk create multiple triggers by cloning existing ones.

SINGLE TRIGGER CREATION:

Create a new trigger: a function that runs automatically on units when an event happens.

A trigger runs on the units of every space that selects it, and on the units whose Target
selects it. A space with neither WhereTrigger nor TriggerFilterID selects the triggers in it;
one with either selects the triggers those match (cub space update --where-trigger or
--trigger-filter), and a Target selects triggers the same way (cub target update). Within a selecting space, narrow
which units a trigger runs on with --unit-filter or --where-unit-field. Instead of a single
function, a trigger can run a stored invocation (--invocation).

A trigger's function runs on the space's builtin executor, or on the client of a channel that
serves it (--channel). A trigger on a channel fails closed: while no client holds the channel's
lease, or the client does not answer, the unit keeps its awaiting/triggers gate and is retried
with back-off until the trigger has run.

A validating trigger whose function fails records a ValidationError on the unit, which blocks
publishing a Release of it, promoting past a stage that requires Validated, and closing a
ChangeSet whose workflow requires it, until the configuration or the trigger is fixed. With --warn, a
failure records a ValidationWarning instead, which blocks nothing. A validating trigger created without
--warn is enforced from its creation, which is recorded in its EnforcedAt annotation.

Events:

  - Mutation: Triggered when a resource is being modified
  - PostClone: Triggered after a resource is cloned
  - Release: Triggered when a space publishes a Release. Its validating functions run once, over
    the documents of every unit the Release bundles that the trigger selects, so a check can see
    several resources at once. A failure refuses the Release unless the trigger is --warn, and what
    it found is recorded on the Release ("cub release get"), not on the units. It runs on the
    Releases of the spaces and targets that select it, and takes no other-unit data.

Toolchain Types:

  - Kubernetes/YAML: For Kubernetes YAML configurations
  - ConfigHub/YAML: For ConfigHub YAML configurations
  - AppConfig/Properties: For application Java Properties configurations
  - AppConfig/YAML: For application YAML configurations
  - AppConfig/TOML: For application TOML configurations
  - AppConfig/INI: For application INI configurations
  - AppConfig/Env: For application Env configurations
  - AppConfig/JSON: For application JSON configurations
  - AppConfig/Text: For application plain-text configurations

Example Functions:

  - vet-cel: Validate resources using CEL expressions
  - vet-placeholders: Ensure no placeholders exist
  - vet-schemas: Validate resources against their OpenAPI schemas
  - vet-no-merge-conflicts: Fail while a merge has changes still withheld on the unit
  - set-default-names: Set default names for cloned resources
  - set-annotation: Set annotations on resources

Function arguments can be provided as positional arguments or as named arguments using --argumentname=value syntax.
Once a named argument is used, all subsequent arguments must be named. Use "--" to separate command flags from function arguments when using named function arguments.

BULK TRIGGER CREATION:

When no positional arguments are provided, bulk create mode is activated. This mode clones existing
triggers based on filters and creates multiple new triggers with optional modifications.

Single Trigger Examples:
` + "```" + `
  # Create a trigger to validate replicas > 1 for Deployments
  cub trigger create --space my-space -o json replicated Mutation Kubernetes/YAML vet-cel 'r.kind != "Deployment" || r.spec.replicas > 1' --description "Deployments run more than one replica"

  # Create a trigger to enforce low resource usage (replicas < 10)
  cub trigger create --space my-space -o json lowcost Mutation Kubernetes/YAML vet-cel 'r.kind != "Deployment" || r.spec.replicas < 10' --description "Deployments run fewer than 10 replicas"

  # Create a trigger to ensure no placeholders exist in resources
  cub trigger create --space my-space -o json complete Mutation Kubernetes/YAML vet-placeholders --description "Configuration has no placeholders left"

  # Create a trigger to label every resource with its owning team
  cub trigger create --space my-space -o json label-team Mutation Kubernetes/YAML set-label team payments --description "Label every resource with its owning team"

  # Refuse a Release in which a multi-replica Deployment has no PodDisruptionBudget
  cub trigger create --space my-space pdb-covered Release Kubernetes/YAML vet-starlark "$(cat pdb.star)" --description "Each Deployment has a PodDisruptionBudget"

  # Create a trigger to set default names for cloned resources
  cub trigger create --space my-space -o json rename PostClone Kubernetes/YAML set-default-names --description "Name the resources of each clone"

  # Create a trigger to add a "cloned=true" annotation after cloning
  cub trigger create --space my-space -o json stamp PostClone Kubernetes/YAML set-annotation cloned true --description "Mark each clone as cloned"

  # Using named arguments for clarity (note the "--" separator)
  cub trigger create --space my-space -o json stamp PostClone Kubernetes/YAML --description "Mark each clone as cloned" -- set-annotation --annotation-key=cloned --annotation-value=true
` + "```" + `

Bulk Create Examples:
` + "```" + `
  # Clone all triggers matching a pattern with name prefixes
  cub trigger create --where "Slug LIKE 'app-%'" --name-prefix dev-,staging- --dest-space dev-space

  # Clone specific triggers to multiple spaces
  cub trigger create --trigger my-trigger --dest-space dev-space,staging-space

  # Clone triggers using a where expression for destination spaces
  cub trigger create --where "Slug LIKE 'app-%'" --where-space "Labels.Environment IN ('dev', 'staging')"

  # Clone triggers with modifications via JSON patch
  echo '{"Disabled": false}' | cub trigger create --where "Event = 'Mutation'" --name-prefix active- --from-stdin

  # Clone triggers matching specific criteria
  cub trigger create --where "ToolchainType = 'Kubernetes/YAML' AND FunctionName = 'vet-cel'" --name-prefix v2-
` + "```" + `
`

	return baseHelp
}

var triggerCreateArgs struct {
	destSpaces     []string
	whereSpace     string
	namePrefixes   []string
	variantLabels  []string
	namePattern    string
	triggerSlugs   []string
	filterSpace    string
	invocationSlug string
}

func init() {
	addStandardCreateFlags(triggerCreateCmd)
	addFieldEditFlags(triggerCreateCmd, "Trigger")
	enableCreatePermissionFlag(triggerCreateCmd)
	triggerCreateCmd.Flags().BoolVar(&disableTrigger, "disable", false, "Disable trigger")
	triggerCreateCmd.Flags().BoolVar(&warnTrigger, "warn", false, "Set trigger to produce ValidationWarnings instead of ValidationErrors")
	addTriggerClearanceFlag(triggerCreateCmd)
	addTriggerGuardFlag(triggerCreateCmd)
	triggerCreateCmd.Flags().BoolVar(&protectTrigger, "protect", false, "record the guard Trigger=<slug> on the paths this trigger's function writes, with the clearance for it")
	_ = triggerCreateCmd.Flags().MarkDeprecated("protect", "use --guard Trigger=<slug> with --clearance Trigger=<slug>; --protect records that guard and clearance on the trigger")
	triggerCreateCmd.Flags().StringVar(&functionChannel, "channel", "", "channel whose client executes the trigger function; a trigger that runs an invocation runs it where the invocation says")
	enableWhereFlag(triggerCreateCmd)
	enableFilterFlag(triggerCreateCmd)

	// Bulk create specific flags
	triggerCreateCmd.Flags().StringSliceVar(&triggerCreateArgs.destSpaces, "dest-space", []string{}, "destination spaces for bulk create (can be repeated or comma-separated)")
	triggerCreateCmd.Flags().StringVar(&triggerCreateArgs.whereSpace, "where-space", "", "where expression to select destination spaces for bulk create")
	triggerCreateCmd.Flags().StringSliceVar(&triggerCreateArgs.namePrefixes, "name-prefix", []string{}, "name prefixes for bulk create (can be repeated or comma-separated)")
	triggerCreateCmd.Flags().StringSliceVar(&triggerCreateArgs.variantLabels, "variant-labels", []string{}, "labels for bulk create in the format of key1=value1|value2,key2=value1|value2|value3")
	triggerCreateCmd.Flags().StringVar(&triggerCreateArgs.namePattern, "name-pattern", "", "a pattern string for name generation of clones, prefix 'template:' to use a Go template with .SourceEntitySlug to access the original Trigger and .Labels to access variant labels, example: 'template:{{.SourceEntitySlug}}-{{.Labels.env}}'")
	triggerCreateCmd.Flags().StringSliceVar(&triggerCreateArgs.triggerSlugs, "trigger", []string{}, "target specific triggers by slug or UUID for bulk create (can be repeated or comma-separated)")
	triggerCreateCmd.Flags().StringVar(&triggerCreateArgs.filterSpace, "filter-space", "", "filter entity containing WHERE expression to select destination spaces for bulk create (slug or UUID)")
	groupBulkCreateFlags(triggerCreateCmd, "trigger")
	triggerCreateCmd.Flags().StringVar(&triggerCreateArgs.invocationSlug, "invocation", "", "invocation to execute (alternative to specifying function and arguments)")
	triggerCreateCmd.Flags().StringVar(&triggerDescription, "description", "", "description explaining the trigger's purpose and how to fix failures")
	requireForAgentsOfOne(triggerCreateCmd, "description", noPositionalArgs)
	triggerCreateCmd.Flags().StringVar(&triggerWhereUnit, "where-unit-field", "", "filter expression to restrict which Units this trigger applies to (its WhereUnit). It takes what --where does on unit list, attributes of what a unit refers to included, as in \"Space.Labels.Environment = 'prod'\"")
	triggerCreateCmd.Flags().StringVar(&triggerUnitFilter, "unit-filter", "", "filter entity (slug or UUID) to restrict which Units this trigger applies to")
	triggerCreateCmd.Flags().StringVar(&triggerWhereResource, "where-resource", "", "metadata path expression to restrict which resources the trigger operates on")
	addTriggerEnforcementFlags(triggerCreateCmd)
	addStoredOtherDataFlags(triggerCreateCmd, "trigger", false)
	addOtherUnitSelectionFlags(triggerCreateCmd)

	addBackingUnitFlags(triggerCreateCmd, "Trigger", false, true)
	addFromBackingUnitsFlags(triggerCreateCmd, "Trigger", true)
	triggerCmd.AddCommand(triggerCreateCmd)
}

func checkTriggerCreateConflictingArgs(args []string) (bool, error) {
	// Determine if bulk create mode: no positional args
	isBulkCreateMode := len(args) == 0

	if isBulkCreateMode {
		// Validate bulk create requirements
		if len(triggerCreateArgs.triggerSlugs) > 0 && where != "" {
			return false, errors.New("--trigger and --where flags are mutually exclusive")
		}

		if len(triggerCreateArgs.destSpaces) > 0 && triggerCreateArgs.whereSpace != "" {
			return false, errors.New("--dest-space and --where-space flags are mutually exclusive")
		}

		if !backingUnitArgs.fromBackingUnits && len(triggerCreateArgs.destSpaces) == 0 && triggerCreateArgs.whereSpace == "" && len(triggerCreateArgs.namePrefixes) == 0 && len(triggerCreateArgs.variantLabels) == 0 {
			return false, errors.New("bulk create mode requires at least one of --dest-space, --where-space, --name-prefix, or --variant-labels")
		}

		if len(triggerCreateArgs.namePrefixes) > 0 && len(triggerCreateArgs.variantLabels) > 0 {
			return false, errors.New("--name-prefix and --variant-labels cannot be used together")
		}

		if triggerCreateArgs.namePattern != "" && len(triggerCreateArgs.namePrefixes) > 0 {
			return false, errors.New("--name-pattern and --name-prefix cannot be used together")
		}

		if triggerCreateArgs.namePattern != "" && len(triggerCreateArgs.variantLabels) == 0 {
			return false, errors.New("--variant-labels needs to be set if using --name-pattern")
		}
	} else {
		// Single create mode validation
		if triggerCreateArgs.invocationSlug != "" {
			// When using invocation, we need 3 args: slug, event, config type
			if len(args) != 3 {
				return false, errors.New("single trigger creation with --invocation requires: <slug> <event> <config type>")
			}
		} else {
			// Traditional mode requires function and arguments
			if len(args) < 4 {
				return false, errors.New("single trigger creation requires: <slug> <event> <config type> <function> [arguments...]")
			}
		}

		if filter != "" || where != "" || len(triggerCreateArgs.triggerSlugs) > 0 || len(triggerCreateArgs.destSpaces) > 0 || triggerCreateArgs.whereSpace != "" ||
			len(triggerCreateArgs.namePrefixes) > 0 || len(triggerCreateArgs.variantLabels) > 0 || triggerCreateArgs.namePattern != "" {
			return false, errors.New("bulk create flags (--filter, --where, --trigger, --dest-space, --where-space, --name-prefix, --variant-labels, --name-pattern) can only be used without positional arguments")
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

func triggerCreateCmdRun(cmd *cobra.Command, args []string) error {
	readTriggerEnforcementFlags(cmd)
	isBulkCreateMode, err := checkTriggerCreateConflictingArgs(args)
	if err != nil {
		return err
	}

	if isBulkCreateMode {
		return runBulkTriggerCreate()
	}

	return runSingleTriggerCreate(args)
}

func runSingleTriggerCreate(args []string) error {
	spaceID := uuid.MustParse(selectedSpaceID)
	newBody := goclientnew.Trigger{}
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
	enforcement, err := triggerEnforcementAnnotations(false)
	if err != nil {
		return err
	}
	applyEnforcementAnnotations(&newBody.Annotations, enforcement)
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
	if disableTrigger {
		newBody.Disabled = true
	}
	if warnTrigger {
		newBody.Warn = true
	}
	if protectTrigger {
		newBody.Protect = true
	}
	if len(triggerClearance) > 0 {
		clearance, err := parseClearanceSpecs(triggerClearance)
		if err != nil {
			return err
		}
		newBody.Clearance = &clearance
	}
	if len(triggerGuards) > 0 {
		guards, err := parseGuardStampSpecs(triggerGuards)
		if err != nil {
			return err
		}
		newBody.Guards = &guards
	}
	if functionChannel != "" {
		channelID, err := resolveChannelID(functionChannel)
		if err != nil {
			return err
		}
		newBody.ChannelID = &channelID
	}

	if triggerDescription != "" {
		newBody.Description = triggerDescription
	}
	if triggerWhereUnit != "" {
		newBody.WhereUnit = triggerWhereUnit
	}
	if triggerUnitFilter != "" {
		filterUUID, err := resolveFilterID(triggerUnitFilter)
		if err != nil {
			return err
		}
		filterID := goclientnew.UUID(filterUUID)
		newBody.UnitFilterID = &filterID
	}
	if triggerWhereResource != "" {
		newBody.WhereResource = triggerWhereResource
	}
	otherUnits, err := parseOtherUnitFlags(selectedSpaceID, false)
	if err != nil {
		return err
	}
	// The flags add to what --from-stdin or --filename gave.
	newBody.OtherUnitIDs = applyOtherUnits(newBody.OtherUnitIDs, otherUnits)
	selections, err := parseOtherUnitSelectionFlags()
	if err != nil {
		return err
	}
	newBody.OtherUnitSelections = applyOtherUnitSelections(newBody.OtherUnitSelections, selections)

	// TODO: update with overriden string type TriggerEvent
	// params.Trigger.Event = models.ModelsTriggerEvent(args[1])
	newBody.Event = args[1]
	newBody.ToolchainType = args[2]

	if triggerCreateArgs.invocationSlug != "" {
		// Use invocation instead of function and arguments
		invocationID, err := resolveInvocationID(triggerCreateArgs.invocationSlug)
		if err != nil {
			return err
		}
		newBody.InvocationID = &invocationID
		// Clear function-related fields when using invocation
		newBody.FunctionName = ""
		newBody.Arguments = nil
	} else {
		// Traditional function and arguments approach
		newBody.FunctionName = args[3]
		invokeArgs := args[4:]
		newArgs := parseFunctionArguments(invokeArgs)
		newBody.Arguments = newArgs
	}
	// Create params with AllowExists if needed
	params := &goclientnew.CreateTriggerParams{}
	params.WithBackingUnits = withBackingUnitsParam()
	if allowExists {
		allowExistsStr := "true"
		params.AllowExists = &allowExistsStr
	}

	params.DryRun = dryRunParam()
	if err := applyFieldEdits("Trigger", &newBody); err != nil {
		return err
	}
	if err := stampEnforcedAtOnCreate(spaceID, params, &newBody); err != nil {
		return err
	}
	triggerRes, err := cubClientNew.CreateTriggerWithResponse(ctx, spaceID, params, newBody)
	if cubapi.IsAPIError(err, triggerRes) {
		return cubapi.InterpretErrorGeneric(err, triggerRes)
	}

	triggerDetails := triggerRes.JSON200
	displayCreateResults(triggerDetails, "trigger", args[0], triggerDetails.TriggerID.String(), displayTriggerDetails)
	return nil
}

func runBulkTriggerCreate() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build WHERE clause from trigger identifiers or use provided where clause
	var effectiveWhere string
	if len(triggerCreateArgs.triggerSlugs) > 0 {
		whereClause, err := buildWhereClauseFromTriggers(triggerCreateArgs.triggerSlugs)
		if err != nil {
			return err
		}
		effectiveWhere = whereClause
	} else {
		effectiveWhere = where
	}

	// Add space constraint to the where clause only if not org level
	effectiveWhere = addSpaceIDToWhereClause(effectiveWhere, selectedSpaceID)

	enforcement, err := triggerEnforcementAnnotations(false)
	if err != nil {
		return err
	}
	var enhancer PatchEnhancer
	if len(enforcement) > 0 {
		enhancer = func(patchMap map[string]interface{}) { patchEnforcementAnnotations(patchMap, enforcement) }
	}
	patchJSON, err := BuildPatchDataWithPermissions(enhancer, permissionFlag)
	if err != nil {
		return err
	}

	// Build bulk create parameters
	include := "SpaceID"
	params := &goclientnew.BulkCreateTriggersParams{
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
	if len(triggerCreateArgs.namePrefixes) > 0 {
		namePrefixesStr := strings.Join(triggerCreateArgs.namePrefixes, ",")
		params.NamePrefixes = &namePrefixesStr
	}

	if len(triggerCreateArgs.variantLabels) > 0 {
		variantLabelsStr := strings.Join(triggerCreateArgs.variantLabels, ",")
		params.VariantLabels = &variantLabelsStr
	}

	if triggerCreateArgs.namePattern != "" {
		params.NamePattern = &triggerCreateArgs.namePattern
	}

	// Set where_space parameter - either from direct where-space flag or converted from dest-space
	var whereSpaceExpr string
	if triggerCreateArgs.whereSpace != "" {
		whereSpaceExpr = triggerCreateArgs.whereSpace
	} else if len(triggerCreateArgs.destSpaces) > 0 {
		// Convert dest-space identifiers to a where expression
		whereSpaceExpr, err = buildWhereClauseForSpaces(triggerCreateArgs.destSpaces)
		if err != nil {
			return errors.Wrapf(err, "error converting destination spaces to where expression")
		}
	}

	if whereSpaceExpr != "" {
		params.WhereSpace = &whereSpaceExpr
	}

	// Parse and set filter_space parameter if specified
	if triggerCreateArgs.filterSpace != "" {
		filterSpaceID, err := parseFilterFlag(triggerCreateArgs.filterSpace)
		if err != nil {
			return errors.Wrapf(err, "error parsing filter-space")
		}
		params.FilterSpace = &filterSpaceID
	}

	params.DryRun = dryRunParam()
	// Call the bulk create API
	bulkRes, err := cubClientNew.BulkCreateTriggersWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	// Handle the response
	return handleBulkTriggerCreateOrUpdateResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "create", effectiveWhere)
}
