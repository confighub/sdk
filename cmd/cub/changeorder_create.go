// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"fmt"
	"sort"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

var changeorderCreateCmd = &cobra.Command{
	Use:         "create [<slug> [--description <description>]]",
	Short:       "Create a new changeorder or bulk create changeorders",
	Long:        getChangeOrderCreateHelp(),
	Args:        cobra.MinimumNArgs(0), // Allow 0 args for bulk mode
	RunE:        changeorderCreateCmdRun,
	Annotations: map[string]string{"OrgLevel": "", componentScopeAnnotation: ""},
}

func getChangeOrderCreateHelp() string {
	baseHelp := `Create a new changeorder or bulk create multiple changeorders by cloning existing ones.

SINGLE CHANGEORDER CREATION:

Create a change order: the change it names, where it is headed, and how it propagates. Creating it
creates the start and end tags that bound the change.

The change comes from the change order's origins. Given the spaces it is headed for, those are the
spaces their links of its update type point into, and the change order may reside anywhere; the
list may name the origins too. Given none, the origin is --space, and the change order is headed
wherever that space's links reach. The origins are fixed once it is created. How it propagates -- its update type,
invocation, and change workflow -- is fixed once it is created; where it is headed can be changed
with "cub changeorder update".

Examples:
` + "```" + `
  # Create a change order
  cub changeorder create --space my-space bump-base-image --description "Bump the base image to 1.42"

  # Create one that says where it is headed: the spaces it propagates into
  cub changeorder create --space my-space bump-base-image --description "Bump the base image" \
    --in-scope-space staging,prod-use2,prod-usw2

  # Take changes from several spaces at once: here each variant merges from a shared platform
  # space and a team space, and both are origins, wherever the change order resides
  cub changeorder create --space rollouts platform-and-team --update-type MergeUnits \
    --in-scope-space app-dev,app-prod --description "Roll out the shared platform and team changes"

  # The list is a list, so work it out however you like and pass the answer
  COMPONENT_ID=$(cub component get my-app -o jq=.Component.ComponentID)
  SPACES=$(cub space list --quiet --no-headers -o name --where "ComponentID = '$COMPONENT_ID'" | paste -sd, -)
  cub changeorder create --space my-space bump-base-image --in-scope-space "$SPACES" --description "Bump the base image to 1.42"

  # Or let the server work the list out from a where expression, a Filter over Spaces, or both
  # (ANDed). The server records the spaces they select, and works them out again when either
  # changes or on "cub changeorder update --refresh-spaces"
  cub changeorder create --space my-space bump-base-image \
    --where-space-field "ComponentID = '$COMPONENT_ID' AND Labels.Region = 'use2'" --description "Bump the base image to 1.42 in use2"
  cub changeorder create --space my-space bump-base-image \
    --space-filter platform/prod-spaces --where-space-field "Labels.Region = 'use2'" --description "Bump the base image to 1.42 in use2"

  # Leave out spaces the change is not meant to reach by their labels. Drafts, previews and new
  # variants are clones that may have the change already, and where a change order starts depends
  # on the spaces it is headed for: each unit starts at the latest revision any of them has taken
  cub changeorder create --space my-space bump-base-image --component my-app \
    --where-space-field "Labels.Stage IN ('test', 'prod')" --description "Bump the base image to 1.42"

  # Or say it by component: --component adds "ComponentID = '<id>'" to --where-space-field
  cub changeorder create --space my-space bump-base-image --component my-app --description "Bump the base image to 1.42"
  cub changeorder create --space my-space bump-base-image --component my-app \
    --where-space-field "Labels.Region = 'use2'" --description "Bump the base image to 1.42 in use2"

  # --component also names the Component of --variant, so this one resides in my-app's base
  # and is headed for my-app's spaces; --variant my-app/base says the same
  cub changeorder create --variant base --component my-app bump-base-image --description "Bump the base image to 1.42"

  # Create one governed by a change workflow. The workflow says in what order the spaces the
  # change is headed for are promoted: each stage is the spaces its selector matches among them.
  # Where the change is headed is still the change order's to say, as above, but each space it
  # is headed for has to be in one of the stages: creating it is refused otherwise. Its origins
  # are exempt when the change is already there.
  cub changeorder create --space my-space bump-base-image --component my-app \
    --change-workflow workflows/main-line --description "Bump the base image to 1.42"

  # End it at an existing boundary rather than at each unit's head. The tag is read to find
  # each unit's end revision; the change order marks with tags of its own.
  cub changeorder create --space my-space bump-base-image --end-tag my-space/release-42-end --description "Bump the base image to 1.42"

  # Reissue a change order that stopped partway, together with the fix made since: the spaces
  # it reached take only the fix, and the rest take both. Then abort the first one.
  cub changeorder create --space my-space bump-base-image-2 --start Before:ChangeOrder:bump-base-image --description "Bump the base image to 1.43"
  cub changeorder update --space my-space bump-base-image \
    --aborted-reason "reissued with its fix as bump-base-image-2"

  # Create one that propagates by running an invocation rather than by following links. The
  # change has not been made anywhere yet: "cub variant promote <space> --change-order" runs
  # the invocation in each space in scope, and the change order's tags record where it has.
  cub changeorder create --space my-space bump-api-image \
    --update-type Invoke --invocation platform/set-api-image \
    --in-scope-space staging,prod-use2,prod-usw2 --description "Bump the api image to 1.27.3"

  # The same, over a parameterized invocation and only the units it should reach. The
  # invocation is reusable -- it declares the tag as a parameter -- and the change order
  # supplies the tag for this rollout, the same one in every space.
  cub changeorder create --space my-space bump-api-image \
    --update-type Invoke --invocation platform/set-api-image --param tag=:1.27.3 \
    --where-unit "Labels.tier = 'frontend'" \
    --in-scope-space staging,prod-use2,prod-usw2 --description "Bump the frontend api image to 1.27.3"

  # Create a changeorder from JSON
  cub changeorder create --space my-space -o json my-changeorder --from-stdin --description "Bump the base image to 1.42" < changeorder.json
` + "```" + `

BULK CHANGEORDER CREATION:

When no positional arguments are provided, bulk create mode is activated. This mode clones existing
changeorders based on filters and creates multiple new changeorders with optional modifications.

Bulk Create Examples:
` + "```" + `
  # Clone all changeorders matching a pattern into another space, with a name prefix
  cub changeorder create --where "Description LIKE '%release%'" --name-prefix copy- --dest-space other-space

  # Clone specific changeorders to multiple spaces
  cub changeorder create --changeorder my-changeorder --dest-space dev-space,staging-space

  # Clone changeorders using a where expression for destination spaces
  cub changeorder create --where "Description LIKE 'Release%'" --where-space "Labels.Environment IN ('dev', 'staging')"

  # Clone changeorders with modifications via JSON patch
  echo '{"Description": "Rollout of the 2024 baseline"}' | cub changeorder create --where "CreatedAt < '2024-01-01'" --name-prefix copy- --from-stdin
` + "```" + `
`

	return baseHelp
}

var changeorderCreateArgs struct {
	destSpaces       []string
	whereSpace       string
	namePrefixes     []string
	changeorderSlugs []string
	description      string
	inScopeSpaces    []string
	whereSpaceField  string
	spaceFilter      string
	endTag           string
	start            string
	updateType       string
	priorRevisions   string
	releasePrior     string
	filterSpace      string
	variantLabels    []string
	namePattern      string
	changeWorkflow   string
	invocation       string
	params           []string
	whereUnit        string
	unitFilter       string
}

func init() {
	addStandardCreateFlags(changeorderCreateCmd)
	enableCreatePermissionFlag(changeorderCreateCmd)
	enableWhereFlag(changeorderCreateCmd)
	enableFilterFlag(changeorderCreateCmd)

	// Single create specific flags
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.changeWorkflow, "change-workflow", "", "identifier (slug, space/slug, or UUID) of the ChangeWorkflow to promote the ChangeOrder under")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.description, "description", "", "human-readable description of the change")
	requireForAgentsOfOne(changeorderCreateCmd, "description", noPositionalArgs)
	enableRequestReviewFlag(changeorderCreateCmd)
	changeorderCreateCmd.Flags().StringSliceVar(&changeorderCreateArgs.inScopeSpaces, "in-scope-space", []string{}, "spaces (slug or UUID) this change order propagates into, stored on it as InScopeSpaceIDs (can be repeated or comma-separated). The change order's origins, the spaces it takes the change from, are the spaces their links point into, and may be named here too; without any, the origin is --space and wherever its links reach is where it is headed")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.whereSpaceField, "where-space-field", "", "where expression over Spaces selecting where this change order is headed, stored on it as WhereSpace and ANDed with --space-filter; the server records the spaces they select as its in-scope spaces")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.spaceFilter, "space-filter", "", "filter over Spaces (slug, space/slug, or UUID) selecting where this change order is headed, ANDed with --where-space-field")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.updateType, "update-type", "", "how the change order propagates: UpgradeUnit (the clone lineage, the default) or MergeUnits, which follow links and take the change from revisions the units of its origins already have; Insert, Upsert, or TransformPaths, which resolve the links of that type from the spaces in scope to units of its origins at the revision each is at when the change order is created (the links must not be AutoUpdate, and the spaces in scope must be named); or Invoke, where the change is one invocation run in each space in scope and is made after the change order is created")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.priorRevisions, "prior-revisions", "", "how the change order marks the units its change does not change, and the default --prior-revisions of its promotions: Include (the default), Skip, Error, Defer or All. Fixed once the change order is created (cub help flags prior-revisions)")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.releasePrior, "release-prior-revisions", "", "what a release of the change order does with a unit's revisions from before the change -- after its last released revision, up to where the change starts: Include (the default) releases them; Error refuses, naming them and the change orders they belong to. cub release publish --prior-revisions overrides it")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.invocation, "invocation", "", "invocation (slug, space/slug, or UUID) to run in each space in scope; required with --update-type Invoke and refused otherwise. Naming it on the change order is what holds every space to the same update -- the invoke API takes what it runs from here. Immutable once set")
	changeorderCreateCmd.Flags().StringArrayVar(&changeorderCreateArgs.params, "param", []string{}, "value for one of the invocation's declared parameters, as name=value (can be repeated). One set for the whole change order, since a value that differed by space would make each variant a different change")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.whereUnit, "where-unit", "", "where expression selecting which units of each space in scope the change order covers; without one it covers every unit. It takes what --where does on unit list, attributes of what a unit refers to included, as in \"Space.Labels.Environment = 'prod'\". Only for --update-type Invoke. Unlike the spaces, this is asked again on every read, so a unit added to a space afterwards counts as not having had the invocation run on it")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.unitFilter, "unit-filter", "", "filter entity (slug, space/slug, or UUID, with From=Unit) narrowing the same selection as --where-unit, conjoined with it. Only for --update-type Invoke")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.start, "start", "", "where the change order starts on each unit, as a revision -- a tag, changeset, change order or release, optionally with Before: -- resolved on each unit it names a revision of. Before:ChangeOrder:<slug> reissues a change order that stopped partway together with its fix: the spaces it reached take only what is new, and the rest take both. Without it, each unit starts at the latest revision the spaces it is headed for have taken, and a space behind that takes the revisions between as --prior-revisions says when promoted")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.endTag, "end-tag", "", "tag (slug, space/slug, or UUID) marking the last revision of each unit to promote; without one, each unit's head revision is the end. The change order always creates its own start and end tags -- this one is read to find the boundary, recorded as AdoptedEndTagID, and never written to, since the change order also marks the units it carries no changes for")

	// Bulk create specific flags
	changeorderCreateCmd.Flags().StringSliceVar(&changeorderCreateArgs.destSpaces, "dest-space", []string{}, "destination spaces for bulk create (can be repeated or comma-separated)")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.whereSpace, "where-space", "", "where expression to select destination spaces for bulk create")
	changeorderCreateCmd.Flags().StringSliceVar(&changeorderCreateArgs.namePrefixes, "name-prefix", []string{}, "name prefixes for bulk create (can be repeated or comma-separated)")
	changeorderCreateCmd.Flags().StringSliceVar(&changeorderCreateArgs.variantLabels, "variant-labels", []string{}, "labels for bulk create in the format of key1=value1|value2,key2=value1|value2|value3")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.namePattern, "name-pattern", "", "a pattern string for name generation of clones, prefix 'template:' to use a Go template with .SourceEntitySlug to access the original ChangeOrder and .Labels to access variant labels, example: 'template:{{.SourceEntitySlug}}-{{.Labels.env}}'")
	changeorderCreateCmd.Flags().StringSliceVar(&changeorderCreateArgs.changeorderSlugs, "changeorder", []string{}, "target specific changeorders by slug or UUID for bulk create (can be repeated or comma-separated)")
	changeorderCreateCmd.Flags().StringVar(&changeorderCreateArgs.filterSpace, "filter-space", "", "filter entity containing WHERE expression to select destination spaces for bulk create (slug or UUID)")
	groupBulkCreateFlags(changeorderCreateCmd, "changeorder")

	changeorderCmd.AddCommand(changeorderCreateCmd)
	groupFlags(changeorderCreateCmd, "invocation", "invocation", "param")
	groupFlags(changeorderCreateCmd, "selection", "space-filter", "where-space-field", "unit-filter", "where-unit")
}

func checkChangeOrderCreateConflictingArgs(args []string) (bool, error) {
	// Determine if bulk create mode: no positional args
	isBulkCreateMode := len(args) == 0

	if isBulkCreateMode {
		// Validate bulk create requirements
		if len(changeorderCreateArgs.changeorderSlugs) > 0 && where != "" {
			return false, errors.New("--changeorder and --where flags are mutually exclusive")
		}

		if len(changeorderCreateArgs.destSpaces) > 0 && changeorderCreateArgs.whereSpace != "" {
			return false, errors.New("--dest-space and --where-space flags are mutually exclusive")
		}

		if len(changeorderCreateArgs.destSpaces) == 0 && changeorderCreateArgs.whereSpace == "" && len(changeorderCreateArgs.namePrefixes) == 0 && len(changeorderCreateArgs.variantLabels) == 0 {
			return false, errors.New("bulk create mode requires at least one of --dest-space, --where-space, --name-prefix, or --variant-labels")
		}

		if len(changeorderCreateArgs.namePrefixes) > 0 && len(changeorderCreateArgs.variantLabels) > 0 {
			return false, errors.New("--name-prefix and --variant-labels cannot be used together")
		}

		if changeorderCreateArgs.namePattern != "" && len(changeorderCreateArgs.namePrefixes) > 0 {
			return false, errors.New("--name-pattern and --name-prefix cannot be used together")
		}

		if changeorderCreateArgs.namePattern != "" && len(changeorderCreateArgs.variantLabels) == 0 {
			return false, errors.New("--name-pattern requires --variant-labels to be set")
		}

		if changeorderCreateArgs.changeWorkflow != "" {
			return false, errors.New("--change-workflow can only be used with single changeorder creation")
		}

		if componentFlag != "" && variantFlag == "" {
			return false, errors.New("--component can only be used with single changeorder creation")
		}
		if len(requestReviewFlags) > 0 {
			return false, errors.New("--request-review can only be used with single changeorder creation")
		}
	} else {
		// Single create mode validation
		if len(args) != 1 {
			return false, errors.New("single changeorder creation requires: <slug>")
		}

		if filter != "" || where != "" || changeorderCreateArgs.namePattern != "" ||
			len(changeorderCreateArgs.changeorderSlugs) > 0 || len(changeorderCreateArgs.destSpaces) > 0 ||
			changeorderCreateArgs.whereSpace != "" || len(changeorderCreateArgs.namePrefixes) > 0 ||
			len(changeorderCreateArgs.variantLabels) > 0 {
			return false, errors.New(
				"bulk create flags (--filter, --where, --changeorder, --dest-space, --where-space, --name-prefix, --variant-labels, --name-pattern) can only be used without positional arguments",
			)
		}

		// The server sets the list from a selection, and refuses one supplied alongside it.
		if changeOrderCreateHasSpaceSelection() && len(changeorderCreateArgs.inScopeSpaces) > 0 {
			return false, errors.New("--in-scope-space cannot be combined with --where-space-field, --space-filter, or --component")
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

// changeOrderCreateHasSpaceSelection reports whether the change order is created with a selection
// over Spaces, which the server evaluates into its in-scope spaces.
func changeOrderCreateHasSpaceSelection() bool {
	return changeorderCreateArgs.whereSpaceField != "" || changeorderCreateArgs.spaceFilter != "" ||
		scopedComponent() != ""
}

// resolveChangeWorkflowForChangeOrder resolves --change-workflow to the ChangeWorkflow governing
// the ChangeOrder. The workflow does not say where the change starts: that is its origins.
func resolveChangeWorkflowForChangeOrder(identifier string) (*goclientnew.ChangeWorkflow, error) {
	changeWorkflow, err := resolveChangeWorkflow(identifier, defaultSpaceID(), "*")
	if err != nil {
		return nil, errors.Wrap(err, "failed to parse change-workflow")
	}
	return changeWorkflow.ChangeWorkflow, nil
}

func changeorderCreateCmdRun(cmd *cobra.Command, args []string) error {
	isBulkCreateMode, err := checkChangeOrderCreateConflictingArgs(args)
	if err != nil {
		return err
	}

	if isBulkCreateMode {
		return runBulkChangeOrderCreate()
	}

	return runSingleChangeOrderCreate(args)
}

func runSingleChangeOrderCreate(args []string) error {
	spaceID := uuid.MustParse(selectedSpaceID)
	newBody := goclientnew.ChangeOrder{}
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

	// Set description if provided
	if changeorderCreateArgs.description != "" {
		newBody.Description = changeorderCreateArgs.description
	}
	if len(requestReviewFlags) > 0 {
		requests, err := applyReviewRequestFlags(newBody.ReviewRequests)
		if err != nil {
			return err
		}
		newBody.ReviewRequests = requests
	}
	if changeorderCreateArgs.updateType != "" {
		newBody.UpdateType = changeorderCreateArgs.updateType
	}
	if changeorderCreateArgs.priorRevisions != "" {
		newBody.PriorRevisions = goclientnew.ChangeOrderPriorRevisions(changeorderCreateArgs.priorRevisions)
	}
	if changeorderCreateArgs.start != "" {
		if isRevisionNumberSelector(changeorderCreateArgs.start) {
			return fmt.Errorf("--start %s names a revision by number, and each unit numbers its own; name a tag, changeset, change order or release",
				changeorderCreateArgs.start)
		}
		start, err := formatRangeEnd(changeorderCreateArgs.start, spaceID.String(), 0)
		if err != nil {
			return err
		}
		newBody.StartRevision = start
	}
	if changeorderCreateArgs.releasePrior != "" {
		newBody.ReleasePriorRevisions = goclientnew.ChangeOrderReleasePriorRevisions(changeorderCreateArgs.releasePrior)
	}
	// What an Invoke change order runs, and over which units. The server refuses these on the
	// two update types that follow links, and refuses an Invoke change order without an
	// invocation, so nothing is checked twice here.
	if changeorderCreateArgs.invocation != "" {
		invocationID, err := resolveInvocationID(changeorderCreateArgs.invocation)
		if err != nil {
			return errors.Wrap(err, "failed to parse invocation")
		}
		newBody.InvocationID = &invocationID
	}
	if len(changeorderCreateArgs.params) > 0 {
		params, err := parseInvocationParamFlags(changeorderCreateArgs.params)
		if err != nil {
			return err
		}
		newBody.Parameters = params
	}
	if changeorderCreateArgs.whereUnit != "" {
		newBody.WhereUnit = changeorderCreateArgs.whereUnit
	}
	if changeorderCreateArgs.unitFilter != "" {
		unitFilterID, err := resolveFilterID(changeorderCreateArgs.unitFilter)
		if err != nil {
			return errors.Wrap(err, "failed to parse unit-filter")
		}
		newBody.UnitFilterID = &unitFilterID
	}
	if changeorderCreateArgs.endTag != "" {
		endTagID, err := resolveTagID(changeorderCreateArgs.endTag)
		if err != nil {
			return errors.Wrap(err, "failed to parse end-tag")
		}
		newBody.EndTagID = endTagID
	}
	// Where the change is headed, settled here rather than derived from the
	// ChangeWorkflow: the Spaces named literally, or a selection the server evaluates.
	// --component is a term of that selection, never implied by anything else. A
	// ChangeOrder with none of them says nothing about where it is going, and wherever
	// its Links reach is what it covers.
	if changeorderCreateArgs.whereSpaceField != "" {
		newBody.WhereSpace = changeorderCreateArgs.whereSpaceField
	}
	if component := scopedComponent(); component != "" {
		componentID, err := resolveComponentID(component)
		if err != nil {
			return errors.Wrap(err, "failed to parse component")
		}
		componentWhere := fmt.Sprintf("ComponentID = '%s'", componentID)
		if newBody.WhereSpace == "" {
			newBody.WhereSpace = componentWhere
		} else {
			newBody.WhereSpace += " AND " + componentWhere
		}
	}
	if changeorderCreateArgs.spaceFilter != "" {
		spaceFilterID, err := resolveFilterID(changeorderCreateArgs.spaceFilter)
		if err != nil {
			return errors.Wrap(err, "failed to parse space-filter")
		}
		newBody.SpaceFilterID = &spaceFilterID
	}
	if len(changeorderCreateArgs.inScopeSpaces) > 0 {
		inScopeSpaceIDs, err := resolveChangeOrderInScopeSpaces(changeorderCreateArgs.inScopeSpaces)
		if err != nil {
			return err
		}
		newBody.InScopeSpaceIDs = inScopeSpaceIDs
	}
	if changeorderCreateArgs.changeWorkflow != "" {
		changeWorkflow, err := resolveChangeWorkflowForChangeOrder(changeorderCreateArgs.changeWorkflow)
		if err != nil {
			return err
		}
		// Only the id: the server reads that workflow and takes the copy the change order
		// is judged against, so editing the ChangeWorkflow afterwards cannot change the
		// rules this rollout started under, and a client cannot put a workflow there that
		// no ChangeWorkflow ever said.
		newBody.ChangeWorkflowID = &changeWorkflow.ChangeWorkflowID
	}

	// Create params with AllowExists if needed
	params := &goclientnew.CreateChangeOrderParams{}
	if allowExists {
		allowExistsStr := "true"
		params.AllowExists = &allowExistsStr
	}

	params.DryRun = dryRunParam()
	changeorderRes, err := cubClientNew.CreateChangeOrderWithResponse(ctx, spaceID, params, newBody)
	if cubapi.IsAPIError(err, changeorderRes) {
		return cubapi.InterpretErrorGeneric(err, changeorderRes)
	}

	changeorderDetails := changeorderRes.JSON200
	displayCreateResults(changeorderDetails, "changeorder", args[0], changeorderDetails.ChangeOrderID.String(), displayChangeOrderDetails)
	if !quiet && !isAlternativeOutput() && len(changeorderDetails.DestinationStarts) > 0 {
		for _, line := range changeOrderDestinationStartLines(changeorderDetails.DestinationStarts, changeorderSpaceSlug, changeorderUnitSlug) {
			tprint("%s", line)
		}
	}
	return nil
}

// changeOrderDestinationStartLines words how much of the change each space a change order takes it to
// already has, and what can be done about the spaces not agreeing.
func changeOrderDestinationStartLines(starts []goclientnew.ChangeOrderDestinationStart, spaceSlug, unitSlug func(uuid.UUID) string) []string {
	spaces := make([]string, 0, len(starts))
	var missing, before bool
	remedy := "start before them (--start)"
	for _, start := range starts {
		line := "  " + spaceSlug(start.SpaceID) + ": "
		switch start.Has {
		case "All":
			spaces = append(spaces, line+"has all of it")
			remedy = "leave out the spaces that have all of it (--in-scope-space, or --component with --where-space-field over their labels), or start before them (--start)"
			continue
		case "Some":
			line += "has some of it"
		case "None":
			line += "has none of it"
		default:
			line += start.Has
		}
		lacking := make([]string, 0, len(start.Units))
		for _, unit := range start.Units {
			if unit.Missing {
				missing = true
				lacking = append(lacking, unitSlug(unit.UnitID)+" is missing")
				continue
			}
			lacks := fmt.Sprintf("%s lacks %d %s", unitSlug(unit.UnitID), unit.Pending, plural("revision", int(unit.Pending)))
			if unit.PendingBeforeStart > 0 {
				before = true
				lacks += fmt.Sprintf(", %d before the start", unit.PendingBeforeStart)
			}
			lacking = append(lacking, lacks)
		}
		sort.Strings(lacking)
		spaces = append(spaces, line+" ("+strings.Join(lacking, "; ")+")")
	}
	sort.Strings(spaces)
	lines := append([]string{"The spaces in scope do not all have the same part of the change:"}, spaces...)
	if before {
		lines = append(lines, "Revisions before the start are promoted as --prior-revisions says, and not as the change order's.")
	}
	if missing {
		lines = append(lines, "A missing unit is added only if the change order carries some of it, or with --prior-revisions All.")
	}
	return append(lines, "To make all of it the change order's, "+remedy+".")
}

// resolveChangeOrderInScopeSpaces turns the spaces named on the command line into the ids stored
// on the change order. Each is a slug or a UUID, the way every other space flag takes one.
func resolveChangeOrderInScopeSpaces(identifiers []string) ([]uuid.UUID, error) {
	spaceIDs := make([]uuid.UUID, 0, len(identifiers))
	for _, identifier := range identifiers {
		space, err := resolveSpace(identifier, "SpaceID,Slug")
		if err != nil {
			return nil, errors.Wrapf(err, "failed to resolve in-scope space %s", identifier)
		}
		spaceIDs = append(spaceIDs, space.Space.SpaceID)
	}
	return spaceIDs, nil
}

func runBulkChangeOrderCreate() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}
	if changeorderCreateArgs.start != "" {
		return errors.New("--start can only be used creating one change order, since it names revisions of that change order's space")
	}

	// Build WHERE clause from changeorder identifiers or use provided where clause
	var effectiveWhere string
	if len(changeorderCreateArgs.changeorderSlugs) > 0 {
		whereClause, err := buildWhereClauseFromChangeOrders(changeorderCreateArgs.changeorderSlugs)
		if err != nil {
			return err
		}
		effectiveWhere = whereClause
	} else {
		effectiveWhere = where
	}

	// Add space constraint to the where clause only if not org level
	effectiveWhere = addSpaceIDToWhereClause(effectiveWhere, selectedSpaceID)

	// Resolved before the enhancer runs, since it cannot report an error of its own.
	var spaceFilterIDString string
	if changeorderCreateArgs.spaceFilter != "" {
		spaceFilterID, err := resolveFilterID(changeorderCreateArgs.spaceFilter)
		if err != nil {
			return errors.Wrap(err, "failed to parse space-filter")
		}
		spaceFilterIDString = spaceFilterID.String()
	}
	var inScopeSpaceIDStrings []string
	if len(changeorderCreateArgs.inScopeSpaces) > 0 {
		inScopeSpaceIDs, err := resolveChangeOrderInScopeSpaces(changeorderCreateArgs.inScopeSpaces)
		if err != nil {
			return err
		}
		for _, spaceID := range inScopeSpaceIDs {
			inScopeSpaceIDStrings = append(inScopeSpaceIDStrings, spaceID.String())
		}
	}

	// Create enhancer function for changeorder-specific fields
	enhancer := func(patchMap map[string]interface{}) {
		// Add changeorder-specific fields
		if changeorderCreateArgs.description != "" {
			patchMap["Description"] = changeorderCreateArgs.description
		}
		if len(changeorderCreateArgs.inScopeSpaces) > 0 {
			patchMap["InScopeSpaceIDs"] = inScopeSpaceIDStrings
		}
		if changeorderCreateArgs.whereSpaceField != "" {
			patchMap["WhereSpace"] = changeorderCreateArgs.whereSpaceField
		}
		if spaceFilterIDString != "" {
			patchMap["SpaceFilterID"] = spaceFilterIDString
		}
	}

	// Build patch data using consolidated function
	patchJSON, err := BuildPatchDataWithPermissions(enhancer, permissionFlag)
	if err != nil {
		return err
	}

	// Build bulk create parameters
	include := "SpaceID"
	params := &goclientnew.BulkCreateChangeOrdersParams{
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
	if len(changeorderCreateArgs.namePrefixes) > 0 {
		namePrefixesStr := strings.Join(changeorderCreateArgs.namePrefixes, ",")
		params.NamePrefixes = &namePrefixesStr
	}

	// Add variant labels if specified
	if len(changeorderCreateArgs.variantLabels) > 0 {
		variantLabelsStr := strings.Join(changeorderCreateArgs.variantLabels, ",")
		params.VariantLabels = &variantLabelsStr
	}

	// Add name pattern if specified
	if changeorderCreateArgs.namePattern != "" {
		params.NamePattern = &changeorderCreateArgs.namePattern
	}

	// Set where_space parameter - either from direct where-space flag or converted from dest-space
	var whereSpaceExpr string
	if changeorderCreateArgs.whereSpace != "" {
		whereSpaceExpr = changeorderCreateArgs.whereSpace
	} else if len(changeorderCreateArgs.destSpaces) > 0 {
		// Convert dest-space identifiers to a where expression
		whereSpaceExpr, err = buildWhereClauseForSpaces(changeorderCreateArgs.destSpaces)
		if err != nil {
			return errors.Wrapf(err, "error converting destination spaces to where expression")
		}
	}

	if whereSpaceExpr != "" {
		params.WhereSpace = &whereSpaceExpr
	}

	// Parse and set filter_space parameter if specified
	if changeorderCreateArgs.filterSpace != "" {
		filterSpaceID, err := parseFilterFlag(changeorderCreateArgs.filterSpace)
		if err != nil {
			return errors.Wrapf(err, "error parsing filter-space")
		}
		params.FilterSpace = &filterSpaceID
	}

	params.DryRun = dryRunParam()
	// Call the bulk create API
	bulkRes, err := cubClientNew.BulkCreateChangeOrdersWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	// Handle the response
	return handleBulkChangeOrderCreateOrUpdateResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "create", effectiveWhere)
}
