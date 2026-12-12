// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

// changeWorkflowStageLabel is the Space label a stage authored with --stage selects on. It is the
// label "cub variant create --stage" sets, so a workflow whose stage names are the variants'
// stages needs no selectors written out at all.
const changeWorkflowStageLabel = "Stage"

var changeworkflowCreateCmd = &cobra.Command{
	Use:         "create [<slug>]",
	Short:       "Create a new change workflow or bulk create change workflows",
	Long:        getChangeWorkflowCreateHelp(),
	Args:        cobra.MaximumNArgs(1), // Allow 0 args for bulk mode
	RunE:        changeworkflowCreateCmdRun,
	Annotations: map[string]string{"OrgLevel": "", componentScopeAnnotation: ""},
}

func getChangeWorkflowCreateHelp() string {
	baseHelp := `Create a new change workflow, or bulk create change workflows by cloning existing ones.

SINGLE CHANGEWORKFLOW CREATION:

A ChangeWorkflow says how a change is promoted: the ordered stages it moves through, which Spaces
each stage selects, and the gates that have to pass before it enters one. Give the stages with
--stage, or write the whole workflow in a file and pass it with --filename.

A stage selects its Spaces with a "WhereSpace" expression over Spaces, among the Spaces the change
order being promoted is headed for: the change order says where a rollout goes, and the workflow
says in what order. Nothing else is implied, so one workflow can govern the rollouts of many
components; a stage can name a component, but that ties the workflow to it. A stage named with --stage selects "Labels.` + changeWorkflowStageLabel + ` = '<name>'", which is what
"cub variant create --stage" labels a variant's Space with. A stage that selects its Spaces some
other way is written in a file.

The gates a stage can declare are:
  Validated  no Unit the change changed, in any Space of the stage before, has ValidationErrors
             on what a release of it would bundle there, and where it has not been released, a
             release of it would pass its Release triggers
  Released   every Space of the stage before has released the change; a Space with no release
             target has nothing to release, so it passes
  Healthy    every Space of the stage before reports it Synced, Succeeded and Healthy

--prerequisites is one set of gates, given to every stage after the first and to the final stage.
A stage's gates are its entry gates: they are checked over the stage before it, and the first
stage's over the change order's origins, where the change already is -- which is
why the flag leaves the first stage without them. The final stage's are what the last stage must
satisfy for the rollout to read as completed, which no promotion can gate because no hop is left.
A rollout whose stages gate differently from one another sets each stage's gates with
--stage-prerequisites, and which Spaces it selects with --stage-where-space.

When a change is promoted one Space at a time down a clone lineage, the stages can be worked out
instead: --stage-per-space makes a stage for each Space an UpgradeUnit change order created in
--space would propagate into, which is every Space downstream of it over UpgradeUnit links.
--component (or the Component of --variant <component>/<variant>) and --where-space-field narrow
those to the Spaces they select (ANDed), as they do on "cub changeorder create", so the same flags
given to both select the same Spaces. A change order
propagates hop by hop, so every selected Space has to be reachable from --space through other
selected Spaces; one that is not -- because a Space in between was left out, or it is not
downstream of --space -- is refused. --space itself gets no stage, since a change order
created in it already has the change. Each stage is named for its Space's slug and selects that
Space by ID. A Space goes after every Space it takes changes from; beyond that, bases go first
(the word "base" in the slug or Stage label, or no release target), then Spaces whose slug, Stage
or Environment label has the word "nonprod", "preprod", "test", "staging" or "preview", then the
rest, and last those with "prod", "production" or "public". Words are matched whole and in any
case, split at punctuation, digits and case changes, so "prod-use2" and "ProdUse2" say prod but
"products" and "latest" say nothing, and "non-prod" and "pre_prod" are read as nonprod and preprod.
A Space saying both, like "prod-test", goes with the test Spaces. Within each group, Spaces are
ordered by slug. --prerequisites gates the stages as it does with --stage, except that Healthy,
which a Space with no release target can never pass, is left off a stage after such a Space, and
off the final stage when the last Space is one.

--allow-on-component adds the workflow to the allowed ChangeWorkflows of the Component that
--component, or --variant <component>/<variant>, names, once the workflow is created. A Component
that allows none allows any, so the first one it allows is the only one a change order or
ChangeSet reaching its Spaces may name. Creating the workflow in one of its Spaces does not by
itself allow it there.

A workflow with no stages governs ChangeSets rather than ChangeOrders: its Final prerequisites
must hold in every Space the ChangeSet was opened in for the ChangeSet to close ("cub changeset
create --change-workflow"). Create one with --final-prerequisites and no --stage, declaring any
custom or attestation prerequisite it names with --custom-prerequisite or
--attestation-prerequisite. Validated, custom and attestation prerequisites can gate closing a
ChangeSet; Released and Healthy cannot, since a change is released only after its ChangeSet has
closed.

Single Examples:
` + "```" + `
  # From flags. Each --stage names one stage, given in the order a change is promoted through
  # them, and --prerequisites gates every one after the first alike.
  cub changeworkflow create --space workflows myapp-main-line \
    --stage dev --stage staging --stage prod \
    --prerequisites Released,Healthy

  # A stage for each of my-app's Spaces downstream of its base, in promotion order, and allow
  # the workflow on my-app
  cub changeworkflow create --variant my-app/base myapp-upgrades \
    --stage-per-space --prerequisites Released,Healthy --allow-on-component

  # The same, leaving out the Spaces of one region
  cub changeworkflow create --space myapp-base myapp-upgrades --component my-app \
    --stage-per-space --where-space-field "Labels.Region != 'euw1'"

  # From a file, or from stdin with --from-stdin
  cub changeworkflow create --space workflows myapp-main-line --filename workflow.yaml

  # Then create a change order governed by it
  cub changeorder create --space myapp-base bump-base-image \
    --change-workflow workflows/myapp-main-line

  # A workflow with no stages, which gates closing a ChangeSet on its Units validating
  # and on an approval
  cub changeworkflow create --space workflows changeset-review \
    --attestation-prerequisite one-approver --attestation-prerequisite-count one-approver=1 \
    --final-prerequisites "Validated;one-approver"
  cub changeset create --space myapp-base tls-rollout --change-workflow workflows/changeset-review
` + "```" + `

A workflow file holds the entity, so its fields are the ones "cub changeworkflow get -o json"
prints:
` + "```" + `
  Stages:
    - Name: dev
      WhereSpace: "Labels.Stage = 'dev'"
    - Name: prod
      WhereSpace: "Labels.Stage = 'prod'"
      Prerequisites: [Released, Healthy, code-freeze, two-approvers]
      ReleasePrerequisites: [release-manager]
  Final:
    Prerequisites: [Released, Healthy]
  CustomPrerequisites:
    - Name: code-freeze
      Expression: "cel:Space.Annotations['code-freeze'] != 'true'"
  AttestationPrerequisites:
    - Name: two-approvers
      Count: 2
      Description: two approvals of the change in staging, by people who did not write it
    - Name: release-manager
      FromUserIDs: [9b2c0f3e-5d7a-4a61-8f0e-2b6d1c4e7a90]
      MaxAge: 72h
` + "```" + `

An attestation prerequisite requires Attestations (see "cub attestation") of each Revision a gate
reads: Count distinct users recording a Pass, of Type Approval unless another is named. By
default an author of the change does not count (AllowAuthors), and an unrevoked Fail blocks
(IgnoreFail). A stage's Prerequisites read what a release of the change would bundle in the
stage before, for the Units it changed; its ReleasePrerequisites, which may name attestation
prerequisites, Validated and Distinct, read what a release of the change order in one of the stage's
spaces bundles. Validated is what publishing checks of what a release bundles: no ValidationErrors on
its Revisions, and its Release triggers passing. Distinct is no resource the release bundles being
released to its target more than once, by two of its units or by one of them and a unit of any space
released to the same target. "cub variant approve" records approvals.

BULK CHANGEWORKFLOW CREATION:

When no positional arguments are provided, bulk create mode is activated. This mode clones
existing change workflows and creates multiple new ones with optional modifications.

Cloning is how a workflow shape is shared across components: a workflow names no component, so a
clone governs whatever component's change orders name it.

Bulk Create Examples:
` + "```" + `
  # Give every team's workflow space a copy of the standard rollout
  cub changeworkflow create --changeworkflow myapp-main-line \
    --dest-space payments-workflows,search-workflows

  # Clone the workflows of one space into every space a where expression selects
  cub changeworkflow create --space workflows --where "Slug LIKE '%-main-line'" \
    --where-space "Labels.Kind = 'workflows'"

  # Clone with a name prefix, and label the clones
  cub changeworkflow create --changeworkflow myapp-main-line \
    --dest-space workflows --name-prefix canary- --label "Rollout=canary"
` + "```" + `
`

	return baseHelp
}

// changeworkflowCreateLists are the flags for the lists of the workflow being created.
var changeworkflowCreateLists *changeWorkflowListFlags

var changeworkflowCreateArgs struct {
	// Single create specific flags
	stages           []string
	prerequisites    []string
	stagePerSpace    bool
	whereSpaceField  string
	allowOnComponent bool
	// Bulk create specific flags
	changeworkflowSlugs []string
	destSpaces          []string
	whereSpace          string
	namePrefixes        []string
	variantLabels       []string
	namePattern         string
	filterSpace         string
}

func init() {
	addStandardCreateFlags(changeworkflowCreateCmd)
	addFieldEditFlags(changeworkflowCreateCmd, "ChangeWorkflow")
	enableCreatePermissionFlag(changeworkflowCreateCmd)
	enableWhereFlag(changeworkflowCreateCmd)
	enableFilterFlag(changeworkflowCreateCmd)

	// Single create specific flags
	changeworkflowCreateCmd.Flags().StringSliceVar(&changeworkflowCreateArgs.stages, "stage", nil, "name of one stage of the workflow (can be repeated or comma-separated), given in the order a change is promoted through them. A stage selects the Spaces labeled \"Labels."+changeWorkflowStageLabel+" = '<name>'\", which is what \"cub variant create --stage\" sets; --stage-where-space selects a stage's Spaces some other way")
	changeworkflowCreateCmd.Flags().BoolVar(&changeworkflowCreateArgs.stagePerSpace, "stage-per-space", false, "make a stage for each Space an UpgradeUnit change order created in --space would propagate into, ordered so that each comes after the Spaces it takes from, bases before test Spaces before production; --component and --where-space-field narrow which Spaces")
	changeworkflowCreateCmd.Flags().BoolVar(&changeworkflowCreateArgs.allowOnComponent, "allow-on-component", false, "add the workflow to the allowed ChangeWorkflows of the Component --component, or --variant <component>/<variant>, names. A Component that allows none allows any, so the first it allows becomes the only one")
	changeworkflowCreateCmd.Flags().StringVar(&changeworkflowCreateArgs.whereSpaceField, "where-space-field", "", "where expression over Spaces narrowing which get a stage with --stage-per-space, ANDed with --component, as on \"cub changeorder create\"")
	changeworkflowCreateCmd.Flags().StringSliceVar(&changeworkflowCreateArgs.prerequisites, "prerequisites", nil, "gates given to every stage after the first and to the final stage (can be repeated or comma-separated): "+strings.Join(knownPrerequisites, ", ")+". A stage's gates are checked over every Space of the stage before it, and the first stage's over the change order's origins, which is why the first stage is not given them. A custom prerequisite is declared with --custom-prerequisite and gated on by name")

	// Bulk create specific flags
	changeworkflowCreateCmd.Flags().StringSliceVar(&changeworkflowCreateArgs.changeworkflowSlugs, "changeworkflow", []string{}, "target specific change workflows by slug or UUID for bulk create (can be repeated or comma-separated)")
	changeworkflowCreateCmd.Flags().StringSliceVar(&changeworkflowCreateArgs.destSpaces, "dest-space", []string{}, "destination spaces for bulk create (can be repeated or comma-separated)")
	changeworkflowCreateCmd.Flags().StringVar(&changeworkflowCreateArgs.whereSpace, "where-space", "", "where expression to select destination spaces for bulk create")
	changeworkflowCreateCmd.Flags().StringSliceVar(&changeworkflowCreateArgs.namePrefixes, "name-prefix", []string{}, "name prefixes for bulk create (can be repeated or comma-separated)")
	changeworkflowCreateCmd.Flags().StringSliceVar(&changeworkflowCreateArgs.variantLabels, "variant-labels", []string{}, "labels for bulk create in the format of key1=value1|value2,key2=value1|value2|value3")
	changeworkflowCreateCmd.Flags().StringVar(&changeworkflowCreateArgs.namePattern, "name-pattern", "", "a pattern string for name generation of clones, prefix 'template:' to use a Go template with .SourceEntitySlug to access the original ChangeWorkflow and .Labels to access variant labels, example: 'template:{{.SourceEntitySlug}}-{{.Labels.env}}'")
	changeworkflowCreateCmd.Flags().StringVar(&changeworkflowCreateArgs.filterSpace, "filter-space", "", "filter entity containing WHERE expression to select destination spaces for bulk create (slug or UUID)")
	groupBulkCreateFlags(changeworkflowCreateCmd, "changeworkflow")

	addBackingUnitFlags(changeworkflowCreateCmd, "ChangeWorkflow", false, true)
	addFromBackingUnitsFlags(changeworkflowCreateCmd, "ChangeWorkflow", true)
	changeworkflowCreateLists = addChangeWorkflowListFlags(changeworkflowCreateCmd, &changeworkflowCreateArgs.stages)
	changeworkflowCmd.AddCommand(changeworkflowCreateCmd)
	groupFlags(changeworkflowCreateCmd, "attestation", "attestation-prerequisite", "attestation-prerequisite-allow-authors", "attestation-prerequisite-count",
		"attestation-prerequisite-description", "attestation-prerequisite-distinct-groups", "attestation-prerequisite-from-groups",
		"attestation-prerequisite-from-users", "attestation-prerequisite-ignore-fail", "attestation-prerequisite-max-age",
		"attestation-prerequisite-type")
	groupFlags(changeworkflowCreateCmd, "custom", "custom-prerequisite", "custom-prerequisite-description")
	groupFlags(changeworkflowCreateCmd, "stages", "stage-prerequisites", "stage-release-prerequisites", "stage-where-space")
}

func checkChangeWorkflowCreateConflictingArgs(args []string) (bool, error) {
	// Determine if bulk create mode: no positional args
	isBulkCreateMode := len(args) == 0

	if isBulkCreateMode {
		// Validate bulk create requirements
		if len(changeworkflowCreateArgs.changeworkflowSlugs) > 0 && where != "" {
			return false, errors.New("--changeworkflow and --where flags are mutually exclusive")
		}

		if len(changeworkflowCreateArgs.destSpaces) > 0 && changeworkflowCreateArgs.whereSpace != "" {
			return false, errors.New("--dest-space and --where-space flags are mutually exclusive")
		}

		if !backingUnitArgs.fromBackingUnits && len(changeworkflowCreateArgs.destSpaces) == 0 && changeworkflowCreateArgs.whereSpace == "" && len(changeworkflowCreateArgs.namePrefixes) == 0 && len(changeworkflowCreateArgs.variantLabels) == 0 {
			return false, errors.New("bulk create mode requires at least one of --dest-space, --where-space, --name-prefix, or --variant-labels")
		}

		if len(changeworkflowCreateArgs.namePrefixes) > 0 && len(changeworkflowCreateArgs.variantLabels) > 0 {
			return false, errors.New("--name-prefix and --variant-labels cannot be used together")
		}

		if changeworkflowCreateArgs.namePattern != "" && len(changeworkflowCreateArgs.namePrefixes) > 0 {
			return false, errors.New("--name-pattern and --name-prefix cannot be used together")
		}

		if changeworkflowCreateArgs.namePattern != "" && len(changeworkflowCreateArgs.variantLabels) == 0 {
			return false, errors.New("--name-pattern requires --variant-labels to be set")
		}

		// A bulk create clones workflows that already exist, so there is nothing here for a
		// workflow of its own to be part of.
		if len(changeworkflowCreateArgs.stages) > 0 || len(changeworkflowCreateArgs.prerequisites) > 0 ||
			changeworkflowCreateArgs.stagePerSpace || changeworkflowCreateArgs.whereSpaceField != "" ||
			changeworkflowCreateArgs.allowOnComponent {
			return false, errors.New("--stage, --stage-per-space, --where-space-field, --allow-on-component and --prerequisites can only be used with single ChangeWorkflow creation")
		}
		if componentFlag != "" && variantFlag == "" {
			return false, errors.New("--component can only be used with single ChangeWorkflow creation")
		}
	} else {
		// Single create mode validation
		if filter != "" || where != "" || changeworkflowCreateArgs.namePattern != "" ||
			len(changeworkflowCreateArgs.changeworkflowSlugs) > 0 || len(changeworkflowCreateArgs.destSpaces) > 0 ||
			changeworkflowCreateArgs.whereSpace != "" || len(changeworkflowCreateArgs.namePrefixes) > 0 ||
			len(changeworkflowCreateArgs.variantLabels) > 0 {
			return false, errors.New(
				"bulk create flags (--filter, --where, --changeworkflow, --dest-space, --where-space, --name-prefix, --variant-labels, --name-pattern) can only be used without positional arguments",
			)
		}

		if err := checkChangeWorkflowDefinition(flagPopulateModelFromStdin || flagFilename != "",
			changeworkflowCreateArgs.stages, changeworkflowCreateArgs.stagePerSpace,
			changeworkflowCreateArgs.prerequisites, changeworkflowCreateLists.given()); err != nil {
			return false, err
		}
		if changeworkflowCreateArgs.whereSpaceField != "" && !changeworkflowCreateArgs.stagePerSpace {
			return false, errors.New("--where-space-field selects the Spaces --stage-per-space makes stages of, so it needs --stage-per-space")
		}
		if err := checkChangeWorkflowComponent(scopedComponent(), componentFlag != "" && variantFlag == "",
			changeworkflowCreateArgs.stagePerSpace, changeworkflowCreateArgs.allowOnComponent); err != nil {
			return false, err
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

// checkChangeWorkflowComponent checks that a Component given to a single create is used, and that
// one is given where it is needed. component is the one the command is scoped to; standalone is
// whether --component was given without --variant, where it qualifies nothing, so selecting the
// Spaces --stage-per-space makes stages of and naming the Component --allow-on-component writes
// are all it can do.
func checkChangeWorkflowComponent(component string, standalone, stagePerSpace, allowOnComponent bool) error {
	if allowOnComponent && component == "" {
		return errors.New("--allow-on-component needs the Component to allow the workflow on: pass --component, or --variant <component>/<variant>")
	}
	if standalone && !stagePerSpace && !allowOnComponent {
		return errors.New("--component selects the Spaces --stage-per-space makes stages of, or names the Component --allow-on-component allows the workflow on, so it needs one of them")
	}
	return nil
}

// checkChangeWorkflowDefinition checks that a single create says what the workflow is, one way.
// --stage or --stage-per-space, with --prerequisites, build the stages, and a file is the whole
// workflow; they answer the same question, so giving two leaves no way to tell which was meant. The other list flags edit
// whichever of the two built the workflow, and on their own describe a workflow with no stages,
// which governs ChangeSets: its Final prerequisites, and the declarations they name. Giving
// nothing at all would create a workflow that gates nothing.
func checkChangeWorkflowDefinition(fromFile bool, stages []string, stagePerSpace bool, prerequisites []string, listsGiven bool) error {
	fromStageFlags := len(stages) > 0 || stagePerSpace || len(prerequisites) > 0
	if fromFile && fromStageFlags {
		return errors.New("--filename/--from-stdin and --stage/--stage-per-space/--prerequisites are mutually exclusive: the file is the workflow")
	}
	if stagePerSpace && len(stages) > 0 {
		return errors.New("--stage and --stage-per-space are mutually exclusive: --stage-per-space works the stages out from the Spaces")
	}
	if !fromFile && !fromStageFlags && !listsGiven {
		return errors.New("a ChangeWorkflow needs stages, or, to govern ChangeSets, Final prerequisites: name them with --stage or --final-prerequisites, or give the whole workflow with --filename (or --from-stdin)")
	}
	// --prerequisites gates the hops between stages, so there have to be some; the gates of a
	// workflow with none are its Final prerequisites.
	if len(prerequisites) > 0 && len(stages) == 0 && !stagePerSpace {
		return errors.New("--prerequisites needs at least one --stage; a workflow with no stages, which governs ChangeSets, is gated with --final-prerequisites")
	}
	return nil
}

func changeworkflowCreateCmdRun(cmd *cobra.Command, args []string) error {
	isBulkCreateMode, err := checkChangeWorkflowCreateConflictingArgs(args)
	if err != nil {
		return err
	}

	// A single create builds the stages --stage names itself; the rest are edits of what it built.
	if err := changeworkflowCreateLists.queue(false, nil); err != nil {
		return err
	}

	if isBulkCreateMode {
		return runBulkChangeWorkflowCreate()
	}

	return runSingleChangeWorkflowCreate(args)
}

// changeWorkflowStagesFromFlags builds the stages --stage and --prerequisites describe, along with
// the final stage's gates, which are the same set. Create and update both name their stages this
// way, so what a stage name means is decided here rather than by each command.
func changeWorkflowStagesFromFlags(stageNames, prerequisites []string) ([]goclientnew.ChangeWorkflowStage, *goclientnew.ChangeWorkflowFinalStage, error) {
	stages := make([]goclientnew.ChangeWorkflowStage, 0, len(stageNames))
	for i, name := range stageNames {
		stage, err := changeWorkflowStage(name)
		if err != nil {
			return nil, nil, err
		}
		// The first stage's gates are evaluated over the change order's origins, which a set
		// meant for the hops between stages does not describe -- Healthy fails a space with no
		// release target, as the base usually is. Cloned so the stages do not go on sharing one
		// slice with each other and with the final stage, which a later edit to any of them would
		// write through.
		if i > 0 {
			stage.Prerequisites = slices.Clone(prerequisites)
		}
		stages = append(stages, *stage)
	}
	final := &goclientnew.ChangeWorkflowFinalStage{
		Prerequisites: slices.Clone(prerequisites),
	}
	return stages, final, nil
}

// changeWorkflowStage builds the stage --stage names, which selects the Spaces labeled with that
// name. A stage selecting its Spaces any other way is written in a file.
func changeWorkflowStage(name string) (*goclientnew.ChangeWorkflowStage, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("invalid --stage: a stage name is required")
	}
	// The name goes into an expression, so one carrying a quote would produce a selector that does
	// not parse. Such a stage has to name its Spaces itself, in a file.
	if strings.Contains(name, "'") {
		return nil, errors.Newf("stage '%s' has a quote in its name, so it needs a WhereSpace of its own, which only a file can give it", name)
	}
	return &goclientnew.ChangeWorkflowStage{
		Name:       name,
		WhereSpace: fmt.Sprintf("Labels.%s = '%s'", changeWorkflowStageLabel, name),
	}, nil
}

func runSingleChangeWorkflowCreate(args []string) error {
	spaceID := uuid.MustParse(selectedSpaceID)

	newBody := &goclientnew.ChangeWorkflow{}
	if flagPopulateModelFromStdin || flagFilename != "" {
		if err := populateModelFromFlags(newBody); err != nil {
			return err
		}
	}
	setDisplayNameAndHiddenReason(&newBody.DisplayName, &newBody.HiddenReason)
	if err := setAnnotations(&newBody.Annotations); err != nil {
		return err
	}
	if err := setLabels(&newBody.Labels); err != nil {
		return err
	}
	if err := setPermissions(&newBody.Permissions); err != nil {
		return err
	}
	if err := setDeleteGates(&newBody.DeleteGates); err != nil {
		return err
	}

	// Resolved before anything is created, so a Component that cannot be found does not leave a
	// workflow behind that it was meant to be allowed on.
	var component *goclientnew.Component
	if ref := scopedComponent(); ref != "" {
		resolved, err := resolveComponent(ref, "*")
		if err != nil {
			return errors.Wrap(err, "failed to parse component")
		}
		component = resolved.Component
	}

	stageNames := changeworkflowCreateArgs.stages
	if changeworkflowCreateArgs.stagePerSpace {
		var componentID *uuid.UUID
		if component != nil {
			componentID = &component.ComponentID
		}
		stages, final, err := changeWorkflowStagesPerSpace(spaceID, selectedSpaceSlug,
			changeworkflowCreateArgs.whereSpaceField, componentID, changeworkflowCreateArgs.prerequisites)
		if err != nil {
			return err
		}
		newBody.Stages = stages
		newBody.Final = final
		stageNames = nil
	}
	if len(stageNames) > 0 {
		stages, final, err := changeWorkflowStagesFromFlags(stageNames, changeworkflowCreateArgs.prerequisites)
		if err != nil {
			return err
		}
		newBody.Stages = stages
		newBody.Final = final
	}

	// Set after the file so that what the command was told wins over what it was handed.
	newBody.SpaceID = spaceID
	newBody.Slug = makeSlug(args[0])
	if newBody.DisplayName == "" {
		newBody.DisplayName = args[0]
	}

	params := &goclientnew.CreateChangeWorkflowParams{}
	params.WithBackingUnits = withBackingUnitsParam()
	if allowExists {
		allowExistsStr := "true"
		params.AllowExists = &allowExistsStr
	}

	params.DryRun = dryRunParam()
	if err := applyFieldEdits("ChangeWorkflow", newBody); err != nil {
		return err
	}
	changeWorkflowRes, err := cubClientNew.CreateChangeWorkflowWithResponse(ctx, spaceID, params, *newBody)
	if cubapi.IsAPIError(err, changeWorkflowRes) {
		return cubapi.InterpretErrorGeneric(err, changeWorkflowRes)
	}

	changeWorkflowDetails := changeWorkflowRes.JSON200
	displayCreateResults(changeWorkflowDetails, "changeworkflow", args[0],
		changeWorkflowDetails.ChangeWorkflowID.String(), displayChangeWorkflowDetails)
	if changeworkflowCreateArgs.stagePerSpace && !quiet && !isAlternativeOutput() {
		names := make([]string, len(changeWorkflowDetails.Stages))
		for i, stage := range changeWorkflowDetails.Stages {
			names[i] = stage.Name
		}
		tprint("Stages, in promotion order: %s", strings.Join(names, ", "))
	}
	if changeworkflowCreateArgs.allowOnComponent {
		if dryRun {
			if !quiet && !isAlternativeOutput() {
				tprint("Dry run: would allow changeworkflow %s on component %s", changeWorkflowDetails.Slug, component.Slug)
			}
			return nil
		}
		return allowChangeWorkflowOnComponent(component, changeWorkflowDetails)
	}
	return nil
}

// allowChangeWorkflowOnComponent adds the workflow to the Component's allowed ChangeWorkflows. The
// whole Component is written back with the Version it was read at, so a concurrent change to the
// set is refused rather than overwritten.
func allowChangeWorkflowOnComponent(component *goclientnew.Component, workflow *goclientnew.ChangeWorkflow) error {
	if slices.Contains(component.AllowedChangeWorkflowIDs, workflow.ChangeWorkflowID) {
		return nil
	}
	component.AllowedChangeWorkflowIDs = applyAllowedChangeWorkflows(component.AllowedChangeWorkflowIDs,
		[]uuid.UUID{workflow.ChangeWorkflowID}, nil)
	res, err := cubClientNew.UpdateComponentWithResponse(ctx, component.ComponentID, &goclientnew.UpdateComponentParams{}, *component)
	if cubapi.IsAPIError(err, res) {
		return errors.Wrapf(cubapi.InterpretErrorGeneric(err, res),
			"created ChangeWorkflow %s, but could not allow it on component %s; allow it with \"cub component update %s --allowed-change-workflow %s/%s\"",
			workflow.Slug, component.Slug, component.Slug, selectedSpaceSlug, workflow.Slug)
	}
	if !quiet && !isAlternativeOutput() {
		tprint("Allowed changeworkflow %s on component %s", workflow.Slug, component.Slug)
	}
	return nil
}

func runBulkChangeWorkflowCreate() error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	// Build WHERE clause from changeworkflow identifiers or use provided where clause
	var effectiveWhere string
	if len(changeworkflowCreateArgs.changeworkflowSlugs) > 0 {
		whereClause, err := buildWhereClauseFromChangeWorkflows(changeworkflowCreateArgs.changeworkflowSlugs)
		if err != nil {
			return err
		}
		effectiveWhere = whereClause
	} else {
		effectiveWhere = where
	}

	// Add space constraint to the where clause only if not org level
	effectiveWhere = addSpaceIDToWhereClause(effectiveWhere, selectedSpaceID)

	// Build patch data using consolidated function
	patchJSON, err := BuildPatchDataWithPermissions(nil, permissionFlag)
	if err != nil {
		return err
	}

	// Build bulk create parameters
	include := "SpaceID"
	params := &goclientnew.BulkCreateChangeWorkflowsParams{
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
	if len(changeworkflowCreateArgs.namePrefixes) > 0 {
		namePrefixesStr := strings.Join(changeworkflowCreateArgs.namePrefixes, ",")
		params.NamePrefixes = &namePrefixesStr
	}

	// Add variant labels if specified
	if len(changeworkflowCreateArgs.variantLabels) > 0 {
		variantLabelsStr := strings.Join(changeworkflowCreateArgs.variantLabels, ",")
		params.VariantLabels = &variantLabelsStr
	}

	// Add name pattern if specified
	if changeworkflowCreateArgs.namePattern != "" {
		params.NamePattern = &changeworkflowCreateArgs.namePattern
	}

	// Set where_space parameter - either from direct where-space flag or converted from dest-space
	var whereSpaceExpr string
	if changeworkflowCreateArgs.whereSpace != "" {
		whereSpaceExpr = changeworkflowCreateArgs.whereSpace
	} else if len(changeworkflowCreateArgs.destSpaces) > 0 {
		// Convert dest-space identifiers to a where expression
		whereSpaceExpr, err = buildWhereClauseForSpaces(changeworkflowCreateArgs.destSpaces)
		if err != nil {
			return errors.Wrapf(err, "error converting destination spaces to where expression")
		}
	}

	if whereSpaceExpr != "" {
		params.WhereSpace = &whereSpaceExpr
	}

	// Parse and set filter_space parameter if specified
	if changeworkflowCreateArgs.filterSpace != "" {
		filterSpaceID, err := parseFilterFlag(changeworkflowCreateArgs.filterSpace)
		if err != nil {
			return errors.Wrapf(err, "error parsing filter-space")
		}
		params.FilterSpace = &filterSpaceID
	}

	params.DryRun = dryRunParam()
	// Call the bulk create API
	bulkRes, err := cubClientNew.BulkCreateChangeWorkflowsWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	return handleBulkChangeWorkflowCreateOrUpdateResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "create", effectiveWhere)
}
