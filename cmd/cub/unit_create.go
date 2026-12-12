// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/confighub/sdk/core/third_party/gaby"
	"github.com/confighub/sdk/core/workerapi"
	funcimpl "github.com/confighub/sdk/function-impl"
)

var unitCreateCmd = &cobra.Command{
	Use:         "create [<name> [config-file]]",
	Short:       "Create a unit or bulk create units",
	Long:        getUnitCreateHelp(),
	Args:        cobra.RangeArgs(0, 2), // Allow 0 args for bulk mode
	Annotations: map[string]string{"OrgLevel": ""},
	RunE:        unitCreateCmdRun,
}

func getUnitCreateHelp() string {
	baseHelp := `Create a new unit or bulk create multiple units by cloning existing ones.

A unit's slug is unique in its space, and consists of letters, digits, '-', '_' and '.',
starting and ending with a letter or digit.

SINGLE UNIT CREATION:

Like other ConfigHub entities, Units have metadata, which can be partly set on the command line
and otherwise read from stdin using the flag --from-stdin. 

Unlike other ConfigHub entities, Units also contain configuration data, which is read from another
source.

A Unit is delivered to its Space's release Target, which it takes when it is created: a Unit has
no Target of its own to name, so there is no --target flag. The Space's release Target is set with
"cub space update <space> --release-target <target-space>/<target>", and applies to every releasable
Unit in it. A Unit left out of releases is created with --unreleasable.

Unit configuration data can be provided in multiple ways:

  1. From a local or remote configuration file, or from stdin (by specifying "-")
  2. By cloning an existing upstream unit (using --upstream-unit)

BULK UNIT CREATION:

When no positional arguments are provided, bulk create mode is activated. This mode clones existing
units based on filters and creates multiple new units with optional modifications.

Single Unit Examples:
` + "```" + `
  # Create a unit from a local YAML file
  cub unit create --space my-space myunit config.yaml --change-desc "Add myunit"

  # Clone an existing unit
  cub unit create --space my-space -o json --from-stdin myclone --upstream-unit sample-deployment --change-desc "Clone sample-deployment"

  # Clone it as it stood before a change order, so a following upgrade replays the change into it
  cub unit create --space my-space myclone --upstream-unit sample-deployment \
      --upstream-revision Before:ChangeOrder:base-space/release-42 --change-desc "Clone sample-deployment as of release-42"

  # Clone a unit as a draft to change and review, with a link back to merge the change home
  cub unit create --space drafts mydraft --upstream-unit my-space/sample-deployment --syncback --change-desc "Draft a change to sample-deployment"

  # Create a unit from a file:// URL
  cub unit create --space my-space myunit file:///path/to/config.yaml --change-desc "Add myunit"

  # Create a unit from a remote HTTPS URL
  cub unit create --space my-space myunit https://example.com/config.yaml --change-desc "Add myunit"

  # Create a unit with config from stdin
  cub unit create --space my-space myunit - --change-desc "Add myunit"

  # Combine Unit JSON metadata from stdin with config data from file
  cub unit create --space my-space myunit config.yaml --from-stdin --change-desc "Add myunit"
` + "```" + `

Bulk Create Examples:
` + "```" + `
  # Clone all units matching a pattern with name prefixes
  cub unit create --where "Slug LIKE 'app-%'" --name-prefix dev-,staging- --dest-space dev-space --change-desc "Clone the apps into dev and staging"

  # Clone specific units to multiple spaces
  cub unit create --unit app1,app2 --dest-space dev-space,test-space --change-desc "Clone the apps into dev and test"

  # Clone units using a where expression for destination spaces
  cub unit create --where "Slug LIKE 'app-%'" --where-space "Labels.Environment IN ('dev', 'staging')" --change-desc "Clone the apps into dev and staging"

  # Clone units with labels
  cub unit create --where "Labels.Tier = 'backend'" --name-prefix canary- --label "Rollout=canary" --change-desc "Clone the backends as canaries"

  # Create a Kubernetes unit that releases of its space leave out
  cub unit create --space my-space notes notes.yaml --unreleasable --change-desc "Add notes"

  # Clone units with JSON patch modifications
  echo '{"DisplayName": "Updated Name"}' | cub unit create --where "Slug = 'myapp'" --name-prefix v2- --from-stdin \
    --change-desc "Clone myapp as v2"

  # Clone a space's units as drafts, each linked back to the unit it was cloned from
  cub unit create --where "SpaceID = '<space-uuid>'" --dest-space drafts --syncback --change-desc "Draft changes to the space"

  # Clone units and bring their links to units left behind, so the clones read from the same producers
  cub unit create --where "Labels.Tier = 'backend'" --dest-space prod-space \
      --include-outgoing-links-where "UpdateType = 'TransformPaths'" --change-desc "Clone the backends into prod"
` + "```" + `
`

	return baseHelp
}

var unitCreateArgs struct {
	upstreamUnitSlug    string
	upstreamSpaceSlug   string
	upstreamRevision    string
	importUnitSlug      string
	toolchainType       string
	unreleasable        bool
	unreleasableSet     bool // --unreleasable was given, as true or false
	changesetSlug       string
	changeDescription   string
	mergeExternalSource string
	syncback            bool
	// Bulk create specific flags
	destSpaces                []string
	whereSpace                string
	namePrefixes              []string
	filterSpace               string
	variantLabels             []string
	namePattern               string
	includeOutgoingLinksWhere string
}

func init() {
	addStandardCreateFlags(unitCreateCmd) // This already includes verbose, json, jq flags
	enableCreatePermissionFlag(unitCreateCmd)
	enableWaitFlag(unitCreateCmd)
	enableWhereFlag(unitCreateCmd)
	enableFilterFlag(unitCreateCmd)
	enableDestroyGateFlag(unitCreateCmd)

	// Single unit create flags
	unitCreateCmd.Flags().BoolVar(&unitCreateArgs.unreleasable, "unreleasable", false, "leave the unit out of its space's releases, so it is delivered to no target. Units of toolchains other than Kubernetes/YAML are unreleasable by default; with bulk create, --unreleasable=false makes the clones releasable")
	unitCreateCmd.Flags().StringVar(&unitCreateArgs.changesetSlug, "changeset", "", "changeset to associate the unit with")
	unitCreateCmd.Flags().StringVar(&unitCreateArgs.upstreamUnitSlug, "upstream-unit", "", "upstream unit to clone: a slug, <space>/<slug>, or UUID (single mode only)")
	unitCreateCmd.Flags().StringVar(&unitCreateArgs.upstreamSpaceSlug, "upstream-space", "", "space a bare --upstream-unit slug is looked up in; defaults to --space (single mode only)")
	unitCreateCmd.Flags().StringVar(&unitCreateArgs.upstreamRevision, "upstream-revision", "", "revision of the upstream unit to copy instead of its head (same format as --restore, resolved against the unit being cloned). Before:ChangeOrder:<slug> takes the state a change order starts from, so a following --upgrade --change-order replays the change into the clone")
	unitCreateCmd.Flags().StringVar(&unitCreateArgs.importUnitSlug, "import", "", "source unit slug (single mode only)")
	// default to ToolchainKubernetesYAML
	unitCreateCmd.Flags().StringVarP(&unitCreateArgs.toolchainType, "toolchain", "t", string(workerapi.ToolchainKubernetesYAML), "toolchain type (single mode only)")
	unitCreateCmd.Flags().StringVar(&unitCreateArgs.changeDescription, "change-desc", "", "change description")
	requireForAgents(unitCreateCmd, "change-desc")
	unitCreateCmd.Flags().StringVar(&unitCreateArgs.mergeExternalSource, "merge-external-source", "", "external source identifier (sets source type to MergeExternal)")
	unitCreateCmd.Flags().BoolVar(&unitCreateArgs.syncback, "syncback", false, "also link each clone back to the unit it was cloned from, with a MergeUnits link in the upstream unit's space, so changes made in the clone can be merged home with \"cub unit resolve\"; requires cloning (--upstream-unit in single mode)")

	// Bulk create specific flags
	unitCreateCmd.Flags().StringSliceVar(&unitCreateArgs.destSpaces, "dest-space", []string{}, "destination spaces for bulk create (can be repeated or comma-separated)")
	unitCreateCmd.Flags().StringVar(&unitCreateArgs.whereSpace, "where-space", "", "where expression to select destination spaces for bulk create")
	unitCreateCmd.Flags().StringSliceVar(&unitCreateArgs.namePrefixes, "name-prefix", []string{}, "name prefixes for bulk create (can be repeated or comma-separated)")
	unitCreateCmd.Flags().StringSliceVar(&unitIdentifiers, "unit", []string{}, "target specific units by slug or UUID for bulk create (can be repeated or comma-separated)")
	unitCreateCmd.Flags().StringVar(&unitCreateArgs.filterSpace, "filter-space", "", "filter entity containing WHERE expression to select destination spaces for bulk create (slug or UUID)")
	unitCreateCmd.Flags().StringSliceVar(&unitCreateArgs.variantLabels, "variant-labels", []string{}, "labels with multiple values for bulk creation in the format of key1=value1|value2,key2=value1|value2|value3")
	unitCreateCmd.Flags().StringVar(&unitCreateArgs.namePattern, "name-pattern", "", "a pattern string for name generation of clones, prefix 'template:' to use a Go template with .SourceEntitySlug to access the original Unit and .Labels to access variant labels, example: 'template:{{.SourceEntitySlug}}-{{.Labels.env}}'")
	groupBulkCreateFlags(unitCreateCmd, "unit")
	unitCreateCmd.Flags().StringVar(&unitCreateArgs.includeOutgoingLinksWhere, "include-outgoing-links-where", "", "where expression selecting which of each cloned unit's links to units outside the cloned set to copy onto its clones; the copy keeps the original upstream unit as its to-unit, so the clone tracks the same one. Links within the cloned set are always copied and retargeted at the clones")

	unitCmd.AddCommand(unitCreateCmd)
}

// buildWhereClauseForSpaces converts space identifiers to a where clause
func buildWhereClauseForSpaces(identifiers []string) (string, error) {
	return buildWhereClauseFromIdentifiers(identifiers, "SpaceID", "Slug")
}

func checkUnitCreateConflictingArgs(args []string) (bool, error) {
	// Determine if bulk create mode: no positional args
	isBulkCreateMode := len(args) == 0

	if isBulkCreateMode {
		// Validate bulk create requirements
		if len(unitIdentifiers) > 0 && where != "" {
			return false, errors.New("--unit and --where flags are mutually exclusive")
		}

		if len(unitCreateArgs.destSpaces) > 0 && unitCreateArgs.whereSpace != "" {
			return false, errors.New("--dest-space and --where-space flags are mutually exclusive")
		}

		if len(unitCreateArgs.destSpaces) == 0 && unitCreateArgs.whereSpace == "" && len(unitCreateArgs.namePrefixes) == 0 && len(unitCreateArgs.variantLabels) == 0 {
			return false, errors.New("bulk create mode requires at least one of --dest-space, --where-space, --name-prefix, or --variant-labels")
		}

		// Validate single-mode-only flags are not used in bulk mode
		if unitCreateArgs.upstreamUnitSlug != "" || unitCreateArgs.upstreamSpaceSlug != "" ||
			unitCreateArgs.importUnitSlug != "" || unitCreateArgs.toolchainType != string(workerapi.ToolchainKubernetesYAML) ||
			unitCreateArgs.mergeExternalSource != "" {
			return false, errors.New("--upstream-unit, --upstream-space, --import, --toolchain, and --merge-external-source flags cannot be used in bulk create mode")
		}

		if len(unitCreateArgs.namePrefixes) > 0 && len(unitCreateArgs.variantLabels) > 0 {
			return false, errors.New("--name-prefix and --variant-labels cannot be used together")
		}

		if unitCreateArgs.namePattern != "" && len(unitCreateArgs.namePrefixes) > 0 {
			return false, errors.New("--name-pattern and --name-prefix cannot be used together")
		}

		if unitCreateArgs.namePattern != "" && len(unitCreateArgs.variantLabels) == 0 {
			return false, errors.New("--name-pattern requires --variant-labels to be set")
		}
	} else {
		// Single create mode validation
		if len(args) < 1 || len(args) > 2 {
			return false, errors.New("unit name is required for single unit creation")
		}

		if filter != "" || where != "" ||
			unitCreateArgs.namePattern != "" || len(unitIdentifiers) > 0 ||
			len(unitCreateArgs.destSpaces) > 0 || unitCreateArgs.whereSpace != "" ||
			len(unitCreateArgs.namePrefixes) > 0 || len(unitCreateArgs.variantLabels) > 0 ||
			unitCreateArgs.includeOutgoingLinksWhere != "" {
			return false, errors.New(
				"bulk create flags (--where, --unit, --dest-space, --where-space, --name-prefix, --variant-labels, --name-pattern, --include-outgoing-links-where) can only be used without positional arguments",
			)
		}

		// Validate conflicting options
		if unitCreateArgs.mergeExternalSource != "" && unitCreateArgs.upstreamUnitSlug != "" {
			return false, errors.New("--merge-external-source and --upstream-unit are mutually exclusive")
		}

		if unitCreateArgs.syncback && unitCreateArgs.upstreamUnitSlug == "" {
			return false, errors.New("--syncback requires --upstream-unit; it links the new unit back to the one it was cloned from")
		}

		// if 2nd arg is "-" (stdin for config), can't also read metadata from stdin
		if len(args) > 1 && args[1] == "-" && flagPopulateModelFromStdin {
			return false, errors.New("can't read both entity attributes and config data from stdin")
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
	// Validate no destroy gate removal
	if err := ValidateDestroyGateRemoval(destroyGate, false); err != nil {
		return isBulkCreateMode, err
	}

	return isBulkCreateMode, nil
}

func unitCreateCmdRun(cmd *cobra.Command, args []string) error {
	unitCreateArgs.unreleasableSet = cmd.Flags().Changed("unreleasable")
	isBulkCreateMode, err := checkUnitCreateConflictingArgs(args)
	if err != nil {
		return err
	}

	if isBulkCreateMode {
		return runBulkUnitCreate()
	}

	return runSingleUnitCreate(args)
}

func runSingleUnitCreate(args []string) error {
	spaceID := uuid.MustParse(selectedSpaceID)
	newUnit := &goclientnew.Unit{}
	newParams := &goclientnew.CreateUnitParams{}

	// Get upstream unit, if specified, so that we can use it as the starting point, similar
	// to bulk create.
	var upstreamSpaceID, upstreamUnitID uuid.UUID
	if unitCreateArgs.upstreamSpaceSlug != "" {
		upstreamSpace, err := resolveSpace(unitCreateArgs.upstreamSpaceSlug, "*") // get all fields for now
		if err != nil {
			return err
		}
		upstreamSpaceID = upstreamSpace.Space.SpaceID
	}
	if unitCreateArgs.upstreamUnitSlug != "" {
		// A bare slug is looked up in --upstream-space, or in the new unit's space without it.
		lookupSpaceID := spaceID
		if unitCreateArgs.upstreamSpaceSlug != "" {
			lookupSpaceID = upstreamSpaceID
		}
		upstreamUnit, err := resolveUnit(unitCreateArgs.upstreamUnitSlug, lookupSpaceID.String(), "*") // get all fields for now
		if err != nil {
			return err
		}
		// The reference may have named its own space, or been a UUID, so the upstream space
		// is the one the unit was found in rather than the one the lookup started from.
		upstreamSpaceID = upstreamUnit.Unit.SpaceID
		upstreamUnitID = upstreamUnit.Unit.UnitID
		newUnit = upstreamUnit.Unit
		newUnit.UnitID = uuid.Nil          // the server will set this
		newUnit.LastChangeDescription = "" // set from the flag or stdin
	}

	// Set allow_exists parameter if flag is set
	if allowExists {
		allowExistsStr := "true"
		newParams.AllowExists = &allowExistsStr
	}

	// Handle --from-stdin or --filename
	if flagPopulateModelFromStdin || flagFilename != "" {
		// This can overwrite upstream attributes (deliberately)
		if err := populateModelFromFlags(newUnit); err != nil {
			return err
		}
	}

	// Handle config data from 2nd positional argument
	configData := ""
	// Whether the caller supplied a configuration, not what it was: an empty one is a
	// configuration, and creating a Unit that holds nothing is a real thing to ask for.
	configDataSupplied := false
	if len(args) > 1 {
		if unitCreateArgs.upstreamUnitSlug != "" {
			return errors.New("shouldn't specify both an upstream to clone and config data")
		}
		content, err := fetchContent(args[1])
		if err != nil {
			return fmt.Errorf("failed to read config: %w", err)
		}
		configData = string(content)
		configDataSupplied = true

		// Set the external config data source if it isn't already set
		if unitCreateArgs.mergeExternalSource == "" {
			if args[1] == "-" {
				unitCreateArgs.mergeExternalSource = "stdin"
			} else {
				unitCreateArgs.mergeExternalSource = args[1]
			}
		}
	}

	setDisplayNameAndHiddenReason(&newUnit.DisplayName, &newUnit.HiddenReason)
	err := setAnnotations(&newUnit.Annotations)
	if err != nil {
		return err
	}
	err = setLabels(&newUnit.Labels)
	if err != nil {
		return err
	}
	if err := setPermissions(&newUnit.Permissions); err != nil {
		return err
	}
	err = setDeleteGates(&newUnit.DeleteGates)
	if err != nil {
		return err
	}
	err = setDestroyGatesField(&newUnit.DestroyGates)
	if err != nil {
		return err
	}
	if unitCreateArgs.changesetSlug != "" {
		if unitCreateArgs.changesetSlug == "-" {
			newUnit.ChangeSetID = &uuid.Nil
		} else {
			changesetUUID, err := resolveChangeSetID(unitCreateArgs.changesetSlug)
			if err != nil {
				return err
			}
			newUnit.ChangeSetID = &changesetUUID
		}
	}
	if unitCreateArgs.changeDescription != "" {
		newUnit.LastChangeDescription = unitCreateArgs.changeDescription
	}

	// If these were set from stdin, they will be overridden
	newUnit.SpaceID = spaceID
	newUnit.Slug = makeSlug(args[0])
	newUnit.ToolchainType = unitCreateArgs.toolchainType
	if unitCreateArgs.unreleasableSet {
		newUnit.Unreleasable = unitCreateArgs.unreleasable
	}

	if unitCreateArgs.upstreamUnitSlug != "" {
		newParams.UpstreamSpaceId = &upstreamSpaceID
		newParams.UpstreamUnitId = &upstreamUnitID
	}
	if unitCreateArgs.upstreamRevision != "" {
		// The revision named is one of the *upstream* unit's, so it is looked up in the upstream
		// unit's space, and a delta relative to head is resolved against its head rather than this
		// unit's -- which does not exist yet.
		revisionSpaceID := spaceID
		if upstreamSpaceID != uuid.Nil {
			revisionSpaceID = upstreamSpaceID
		}
		upstreamRevision, err := parseUpstreamRevision(revisionSpaceID.String(), unitCreateArgs.upstreamRevision, newUnit.HeadRevisionNum)
		if err != nil {
			return err
		}
		newParams.UpstreamRevision = &upstreamRevision
	}
	if unitCreateArgs.syncback {
		newParams.Syncback = &unitCreateArgs.syncback
	}
	if unitCreateArgs.mergeExternalSource != "" {
		newParams.MergeExternalSource = &unitCreateArgs.mergeExternalSource
	}

	if configDataSupplied {
		if err := checkConfigData(newUnit.ToolchainType, configData); err != nil {
			return fmt.Errorf("%s is not valid %s, so the unit was not created: %w", args[1], newUnit.ToolchainType, err)
		}
	}

	if shouldDisplayMutations() {
		// The Diff runs from nothing to what the Unit was created with. The configuration
		// write below takes the same include, so with a file the Diff shown is that write's.
		newParams.Include = includeWriteDiff()
	}

	newParams.DryRun = dryRunParam()
	unitRes, err := cubClientNew.CreateUnitWithResponse(ctx, spaceID, newParams, *newUnit)
	if cubapi.IsAPIError(err, unitRes) {
		return cubapi.InterpretErrorGeneric(err, unitRes)
	}

	unitDetails, err := unitFromWrite(unitRes.JSON200)
	if err != nil {
		return err
	}
	writeDiff := unitRes.JSON200.Diff
	writeConflicts := unitRes.JSON200.Conflicts

	// Configuration is not part of a Unit, so creating one with configuration is a create
	// followed by a write to its data endpoint. The Unit is left in place if the write
	// fails: it exists, somebody may already be looking at it, and deleting it would be a
	// worse outcome than an empty Unit the caller can write to again.
	//
	// A dry run creates nothing, so there is no Unit for the configuration to be written to, and
	// only the create is tried.
	if configDataSupplied && dryRun {
		fmt.Fprintf(os.Stderr, "Dry run: the configuration was not tried, since writing it needs the unit to exist\n")
	} else if configDataSupplied {
		dataParams, paramErr := unitDataParamsFromCreate(newParams,
			newUnit.LastChangeDescription, changeSetIDForDataWrite(newUnit))
		if paramErr != nil {
			return paramErr
		}
		dataWrite, err := putUnitData(spaceID, unitDetails.UnitID, configData, dataParams)
		if err != nil {
			return fmt.Errorf("unit %s was created, but its config data could not be written: %w",
				unitDetails.Slug, err)
		}
		if dataWrite != nil {
			writeDiff = dataWrite.Diff
			writeConflicts = dataWrite.Conflicts
			if dataWrite.Unit != nil {
				unitDetails = dataWrite.Unit
			}
		}
	}

	// The Revision the create made, read before the Unit is read again, by when a resolve may
	// have written it.
	writtenRevisionNum := unitDetails.HeadRevisionNum
	if configDataSupplied && !dryRun {
		// Re-read so what is displayed reflects the configuration that was just written.
		if refreshed, refreshErr := resolveUnit(unitDetails.UnitID.String(), spaceID.String(), "*"); refreshErr == nil {
			unitDetails = refreshed.Unit
		}
	}

	if wait && !dryRun {
		unitDetails = awaitWrittenUnit(unitDetails, writtenRevisionNum)
	}
	displayCreateResults(unitDetails, "unit", args[0], unitDetails.UnitID.String(), displayUnitDetails)
	if !dryRun {
		displayUnitDelivery(unitDetails.UnitID, spaceID, selectedSpaceSlug)
	}
	space := selectedSpaceSlug
	if space == "" || space == "*" {
		space = unitDetails.SpaceID.String()
	}
	displayWriteConflicts(space, args[0], writeConflicts, dryRun)

	// What the Unit was created with. A dry run with a file did not try the configuration, so
	// it has nothing to show beyond the note above.
	if shouldDisplayMutations() && !(configDataSupplied && dryRun) {
		tprintRaw("")
		displayUnitChanges(unitDetails.Slug, "create", writeDiff)
	}
	return nil
}

// createBulkCreatePatch creates a JSON patch for bulk create operations
func createBulkCreatePatch() ([]byte, error) {
	// Create enhancer for unit-specific fields
	var enhancer PatchEnhancer = func(patchMap map[string]interface{}) {
		// Handle destroy gates for units
		err := setDestroyGatesInPatch(patchMap)
		if err != nil {
			failOnError(err)
		}
		if unitCreateArgs.unreleasableSet {
			patchMap["Unreleasable"] = unitCreateArgs.unreleasable
		}

		// Add change description if specified
		if unitCreateArgs.changeDescription != "" {
			patchMap["LastChangeDescription"] = unitCreateArgs.changeDescription
		}

		// Add changeset if specified
		if unitCreateArgs.changesetSlug != "" {
			changesetUUID, err := resolveChangeSetID(unitCreateArgs.changesetSlug)
			if err != nil {
				failOnError(fmt.Errorf("failed to get changeset: %w", err))
				return
			}
			patchMap["ChangeSetID"] = changesetUUID
		}
	}

	// Build patch data using consolidated function
	return BuildPatchDataWithPermissions(enhancer, permissionFlag)
}

func runBulkUnitCreate() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build WHERE clause from unit identifiers if provided
	var effectiveWhere string
	if len(unitIdentifiers) > 0 {
		whereClause, err := buildWhereClauseFromUnits(unitIdentifiers)
		if err != nil {
			return err
		}
		effectiveWhere = whereClause
	} else {
		effectiveWhere = where
	}

	// Append space constraint to the where clause
	effectiveWhere = addSpaceIDToWhereClause(effectiveWhere, selectedSpaceID)

	// Create JSON patch for customizing cloned units
	patchJSON, err := createBulkCreatePatch()
	if err != nil {
		return err
	}

	// Build bulk create parameters
	params := &goclientnew.BulkCreateUnitsParams{
		Where: &effectiveWhere,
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

	// Set include parameter to expand UpstreamUnitID
	include := "TargetID,UpstreamUnitID,SpaceID"
	if shouldDisplayMutations() {
		include += "," + *includeWriteDiff()
	}
	params.Include = &include

	// Set name prefixes parameter if specified
	if len(unitCreateArgs.namePrefixes) > 0 {
		namePrefixesStr := strings.Join(unitCreateArgs.namePrefixes, ",")
		params.NamePrefixes = &namePrefixesStr
	}

	// Set variant labels parameter if specified
	if len(unitCreateArgs.variantLabels) > 0 {
		variantLabels := strings.Join(unitCreateArgs.variantLabels, ",")
		params.VariantLabels = &variantLabels
	}

	// Set name pattern if specified
	if unitCreateArgs.namePattern != "" {
		params.NamePattern = &unitCreateArgs.namePattern
	}

	if unitCreateArgs.upstreamRevision != "" {
		// Each clone resolves it against its own source unit, so there is no single head to
		// measure a delta from.
		upstreamRevision, err := parseUpstreamRevision(defaultSpaceID(), unitCreateArgs.upstreamRevision, 0)
		if err != nil {
			return err
		}
		params.UpstreamRevision = &upstreamRevision
	}

	if unitCreateArgs.syncback {
		params.Syncback = &unitCreateArgs.syncback
	}

	// Set where_space parameter - either from direct where-space flag or converted from dest-space
	var whereSpaceExpr string
	if unitCreateArgs.whereSpace != "" {
		whereSpaceExpr = unitCreateArgs.whereSpace
	} else if len(unitCreateArgs.destSpaces) > 0 {
		// Convert dest-space identifiers to a where expression
		whereSpaceExpr, err = buildWhereClauseForSpaces(unitCreateArgs.destSpaces)
		if err != nil {
			return fmt.Errorf("error converting destination spaces to where expression: %w", err)
		}
	}

	if whereSpaceExpr != "" {
		params.WhereSpace = &whereSpaceExpr
	}

	if unitCreateArgs.includeOutgoingLinksWhere != "" {
		params.IncludeOutgoingLinksWhere = &unitCreateArgs.includeOutgoingLinksWhere
	}

	// Parse and set filter_space parameter if specified
	if unitCreateArgs.filterSpace != "" {
		filterSpaceID, err := parseFilterFlag(unitCreateArgs.filterSpace)
		if err != nil {
			return fmt.Errorf("error parsing filter-space: %w", err)
		}
		params.FilterSpace = &filterSpaceID
	}

	// Call the bulk create API
	responses, statusCode, err := bulkCreateUnits(params, patchJSON)
	if err != nil {
		return err
	}

	bulkErr := handleBulkCreateOrUpdateResponse(responses, statusCode, "create", "")
	displayUnitWritesWithheld(*responses)
	if shouldDisplayMutations() {
		displayDiffsForUnitWrites(responses, "create")
	}
	return bulkErr
}

// bulkCreateUnits calls the bulk-create-units API with the given parameters and
// merge-patch body, returning the responses and the HTTP status code (200 or 207).
// Shared by `unit create` bulk mode and `variant create`.
func bulkCreateUnits(params *goclientnew.BulkCreateUnitsParams, patchJSON []byte) (*[]goclientnew.UnitCreateOrUpdateResponse, int, error) {
	params.DryRun = dryRunParam()
	bulkRes, err := cubClientNew.BulkCreateUnitsWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
	if cubapi.IsAPIError(err, bulkRes) {
		return nil, 0, cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	if bulkRes.JSON200 != nil {
		return bulkRes.JSON200, 200, nil
	} else if bulkRes.JSON207 != nil {
		return bulkRes.JSON207, 207, nil
	}
	return nil, 0, fmt.Errorf("unexpected response from bulk create API")
}

// checkConfigData reads configuration as the server does when it is written to a Unit, so that
// data the server would refuse is refused before the Unit is created, rather than after, when the
// Unit is left in place without it. A toolchain with no converter here is not checked.
func checkConfigData(toolchain, data string) error {
	toolchainType := workerapi.ToolchainType(toolchain)
	converter, ok := funcimpl.NewStandardExecutor([]workerapi.ToolchainType{toolchainType}, false).GetConverter(toolchainType)
	if !ok || data == "" {
		return nil
	}
	yamlData, err := converter.NativeToYAML([]byte(data))
	if err != nil {
		return err
	}
	_, err = gaby.ParseAll(yamlData)
	return err
}

// displayUnitDelivery says where the Space's releases deliver a Unit just created. A Unit takes its
// Space's release Target rather than one of its own, which nothing else in the output says, so a
// caller used to naming a Unit's Target sets out to do it with a flag or command there is none of.
// Creating a Unit releases nothing, so the message leads with that, as edits' messages do: a
// reader who sees only a Target named would take the Unit to be on it. A Unit created inside a
// ChangeSet has no configuration from before it, so a release leaves the Unit out until the
// ChangeSet is closed. The Target and the ChangeSet may be in another Space, so each is named with
// its Space.
func displayUnitDelivery(unitID, spaceID uuid.UUID, spaceSlug string) {
	if quiet || isAlternativeOutput() {
		return
	}
	unit, err := cubapi.ResolveUnit(ctx, cubClient, cubapi.ParseRef(unitID.String()),
		cubapi.ResolveOpts{Space: spaceID, Select: "UnitID,SpaceID,TargetID,ChangeSetID,Unreleasable", Include: "TargetID,ChangeSetID"})
	if err != nil || unit.Unit == nil || unit.Unit.Unreleasable {
		return
	}
	if unit.Target == nil {
		tprint("Not released: its Space has no release Target to release it to")
		return
	}
	target := prefixedSlug(unit.Target.SpaceSlug, unit.Target.Slug)
	if unit.ChangeSet != nil {
		tprint("Not released: releases leave it out until ChangeSet %s is closed; then 'cub release publish %s' releases it to Target %s, its Space's release Target",
			prefixedSlug(unit.ChangeSet.SpaceSlug, unit.ChangeSet.Slug), spaceSlug, target)
		return
	}
	tprint("Not released: 'cub release publish %s' releases it to Target %s, its Space's release Target",
		spaceSlug, target)
}
