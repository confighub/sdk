// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

// What the server reports it did, or would do, to a Space, a Unit, and a Link.
const (
	promoteSpaceActionPromote   = "Promote"
	promoteSpaceActionUnchanged = "Unchanged"
	promoteUnitActionUnchanged  = "Unchanged"
	promoteSpaceActionSkipped   = "Skipped"
	promoteSpaceActionBlocked   = "Blocked"
	promoteSpaceActionFailed    = "Failed"

	promoteUnitActionUpgrade = "Upgrade"
	promoteUnitActionMark    = "Mark"
	promoteUnitActionEmpty   = "Empty"
	promoteUnitActionRevive  = "Revive"
	promoteUnitActionClone   = "Clone"
	promoteUnitActionInvoke  = "Invoke"
	promoteUnitActionResolve = "Resolve"
	promoteUnitActionSkip    = "Skip"

	promoteLinkActionCreate    = "Create"
	promoteLinkActionUpdate    = "Update"
	promoteLinkActionUnchanged = "Unchanged"
	promoteLinkActionDiverged  = "Diverged"
	promoteLinkActionBlocked   = "Blocked"
	promoteLinkActionSkip      = "Skip"
	promoteLinkActionArchive   = "Archive"

	promoteReasonSlugTaken = "SlugTaken"
)

// promoteChangeOrderSlug is the slug of the change order being promoted, for messages.
var promoteChangeOrderSlug string

// promoteChangeOrderUpdateType is how the change order being promoted propagates, for messages.
var promoteChangeOrderUpdateType string

var variantPromoteArgs struct {
	changeDescription string
	changesetSlug     string
	changeorderSlug   string
	targetStage       string
	whereSpace        string
	filterSpace       string
	dryRun            bool
	includeConfigData bool
	context           bool
	squash            bool
	priorRevisions    string
	force             bool
	forceReason       string
	expectedPlan      string
	protect           bool
	tag               string
	revisions         []string
	to                string
	subgroup          string
	includeHidden     string
}

var variantPromoteCmd = &cobra.Command{
	Use:         "promote [<variant>]",
	Short:       "Promote a variant space to match its upstream space",
	Annotations: map[string]string{"OrgLevel": ""},
	Long: `Promote variant spaces to match changes in their upstream spaces.

A space takes from its upstream space: the space it was cloned from, which "cub variant create"
records, or the one set since with "cub space update --patch <space> --upstream-space <upstream>".
The server reconciles each variant with that upstream:

  1. Upgrade every unit whose upstream unit has advanced, merging the upstream changes. A unit
     whose upstream was emptied is emptied, and an empty unit whose upstream has content again is
     revived.
  2. Clone any units added to the upstream space since the variant was created or last promoted,
     linking each clone to its upstream unit. Hidden units are not cloned unless --include-hidden
     names their reasons, as with "cub variant create". When the variant space has a Namespace
     label, which "cub variant create --namespace" sets, set-namespace places the clones, and
     revived units, in that namespace.
  3. Copy the upstream space's links, other than UpgradeUnit links, that the variant does not have
     yet, from the variant's copy of each unit, retargeting a link to the downstream copy of the
     unit it points at when that unit is in the upstream space. That covers a link added upstream
     between units the variant already has, not only the links of the units just added. A link
     that already points into this variant is left alone rather than copied into it. A link the
     variant has with no record of being copied, connecting the same units the same way, is
     adopted as the copy rather than duplicated. A copied link whose upstream link has since been
     archived or deleted is archived, and the guards it set are taken off the unit it writes. To
     keep it, unarchive it with "cub link unarchive": it then becomes the variant's own link,
     which promoting again leaves in place.

     A copy keeps its upstream link's slug. When another link of the variant has it, the copy is
     named with the first number free, such as web-to-db-2, and the output says so.
  4. Update each copy with its upstream link's changes, renames included. Each copy has a backing
     unit downstream of its upstream link's, which the promotion upgrades, as it upgrades units,
     and the copy is updated from it. A copy keeps its own AutoUpdate, Permissions and DeleteGates,
     a name "cub unit create --name-prefix" gave it, and the values that differed from its
     upstream link when it got its backing unit: those paths are guarded on the backing unit,
     and the copy is reported as differing. An upstream rename to a slug another link of the
     variant has is left out, and reported. A copy whose backing unit, or whose upstream link's,
     holds a change its link has not taken is not updated, and is reported as failed while the
     others go on. Take the change with "cub link update --patch <link> --from-backing-units"
     on that link, or discard it with "cub unit restore <unit> LastReleasedRevisionNum" on its
     backing unit followed by the same update, which records that the link holds the unit's
     head again.

The output counts the units upgraded, added, emptied, and revived in each space, and reports
the links copied, updated and archived, and any that failed; --verbose also counts the units
marked, lists the units added and those left out, and reports the links adopted and those not
copied.

Promoting again changes nothing. Use --dry-run to preview what would be upgraded and added, and
add -o mutations to see the changes, including the content of the units that would be added. To
apply exactly what was previewed, pass the dry run's Plan (-o jq=.Plan) as --expected-plan:
nothing is written if the promotion would now do anything different.

The spaces to promote are the positional space, or those --where-space and --filter-space select,
or those a change order is headed for. Selectors combine: naming a stage and --where-space
promotes the spaces of that stage the expression selects. Spaces are promoted in upstream order,
so a variant is promoted after a selected variant it takes from.

A promotion too large to finish in one request to the server is sent in parts: the server stops
writing in time to respond, and the request is sent again until everything is written. Spaces
--where-space and --filter-space select are promoted one at a time, without --change-order or
--expected-plan, which describe the whole selection.

An upgrade re-runs the upstream's recorded function invocations against each unit where it
can -- so a change lands where the unit's own structure puts it -- and records one revision per
upstream revision that has an effect, carrying that revision's change description. --squash gives
up both: the range arrives as one rebased diff in one revision.

--change-order promotes a named change rather than everything the upstream has reached. The
change order fixed its range when it was created, so the upgrade stops where it ends, and a unit
it does not cover is passed over. A unit that has merged past where it starts takes what of the
change its link has not merged, or is marked when it has it all, which is what finishes a
promotion that stopped partway and was finished by hand. A unit short of where it starts has not
merged some upstream revisions that are not the change order's -- typically ones a link in the upstream
space, such as a TransformPaths link, wrote after the unit last merged. --prior-revisions says
what to do with them: Include merges them first, as revisions that do not carry the change
order; Skip leaves them out, as though the unit had already merged them; Error refuses, naming
the unit, the link, and each revision; Defer takes the change ahead of them and leaves them
pending, for a later promotion or "cub variant skip"; All merges them as Include does and also
marks every unit the change does not change at its head. It defaults to the change order's
PriorRevisions, which is Include unless the change order was created with another. The dry run lists, per unit, the
skips the change overrides, since it takes the skipped revisions of its range; the declined ones
it holds to, which no promotion takes; and with Defer, the pending revisions it goes ahead of that
wrote some of the same paths. A unit it covers but has no changes for is marked and not changed:
its start and end tags land on the same revision. That is what lets
"cub release publish --revision ChangeOrder:<slug>" pin every unit of the space. Four things
follow from what a change order is:

  - Units are cloned first, at the revision the change order starts from, and then upgraded
    through the change with everything else. A unit created upstream after the change order was
    fixed is outside it: those are not cloned, --verbose lists them, and promoting without
    --change-order adds them.
  - The promotion is undone in one step, however many revisions it made:
    "cub variant demote <space> --change-order <space>/<change-order>", once the change order
    has an AbortedReason saying the change is not coming.
  - Promoting is idempotent. A unit already carrying the change order's end tag has taken the
    change and is passed over, so running a promotion that landed partway again finishes it. An
    aborted change order is not promoted anywhere.
  - The change order is the record of the promotion: its tags mark what each space took, and
    it carries the change's description and approvals. A changeset adds nothing to that, so a
    promotion with --change-order needs no --changeset, unless the variant's units are already
    in a changeset that is to stay open: every write to a unit in an open changeset has to name
    it, so pass that one. Otherwise a changeset belongs where the change is first made, before
    the change order exists.

A change order with UpdateType Invoke propagates differently and reads the same. Its change is one
invocation, run in each space rather than merged from an upstream: nothing is cloned, and the
space need not be a variant of anything.

A change order created under a ChangeWorkflow is promoted through its stages, and the server
enforces each stage's entry gates -- evaluated over every space of the stage before it, and the
first stage's over the change order's origins -- for every client. Without a space or selector, --change-order advances the change into the next
stage it has not reached; --target-stage names the stage instead. Naming a stage says where the
change is headed, not that it may skip what precedes it. --force promotes past gates that do not
hold, requires --force-reason, and is recorded on the change order.

The writes take the options a unit update does, and every write of the promotion carries them:
the upgrades, the set-namespace on added and revived units, and a change order's invocation.
--guard records reasons on the paths each write changes; --guard Override=Upstream says they are
local overrides a later merge leaves alone. --clearance names the guarded
reasons the writes are cleared for, and a guarded path it does not cover is withheld and reported
as a conflict; --guard records reasons on the paths written, which a later operation must be
cleared for, this promotion's later writes included, so --clearance has to cover them;
--subgroup is recorded on each write's mutations. --tag marks the revision
each unit the promotion writes is left at, added units included, and leaves units it does not
change untagged. It cannot be used with --change-order, whose own tags mark what it promotes, and
a variant with a unit to write that the tag already marks is not promoted.

A stage is promoted one variant at a time and can land partway. A variant that fails is reported
and the ones after it are still promoted. Running the stage again repairs it.

Examples:
` + "```" + `
  # Promote a variant to match its upstream
  cub variant promote web-prod

  # Preview the changes, including the mutations
  cub variant promote web-prod --dry-run -o mutations

  # Promote every variant of a component
  COMPONENT_ID=$(cub component get web -o jq=.Component.ComponentID)
  cub variant promote --where-space "ComponentID = '$COMPONENT_ID' AND Labels.Variant != 'base'"

  # Promote, recording the whole range as one revision per unit
  cub variant promote web-prod --squash

  # Promote one named change, leaving later upstream changes behind
  cub variant promote web-prod --change-order release-42

  # Promote every unit as far as a tag, from wherever each one is
  cub variant promote web-prod --to Tag:web-base/release-42

  # Promote a change that is an invocation rather than an upstream merge
  cub variant promote web-prod --change-order platform/bump-api-image

  # Promote that change into every variant of a stage of its change workflow
  cub variant promote --change-order web-base/release-42 --target-stage staging

  # Preview what promoting the whole stage would do
  cub variant promote --change-order web-base/release-42 --target-stage staging --dry-run

  # Advance the change to the next stage it has not reached
  cub variant promote --change-order web-base/release-42

  # Promote past a stage's gates, recording why
  cub variant promote --change-order web-base/release-42 --target-stage prod --force --force-reason "incident 1234"

  # Promote within a changeset, with a change description
  cub variant promote web-prod --changeset release-2024-06 --change-desc "Promote to prod"

  # Promote, tagging what it writes and taking guarded paths owned by the platform team
  cub variant promote web-prod --tag web-base/release-2024-06 --clearance owner=platform
` + "```" + `
`,
	Args: cobra.MaximumNArgs(1),
	RunE: variantPromoteCmdRun,
}

func init() {
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.changeDescription, "change-desc", "", "change description recorded on the upgraded and cloned units")
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.changesetSlug, "changeset", "", "changeset to associate the upgraded and cloned units with. With --change-order, whose tags record the promotion, it is needed only when the units are already in an open changeset, which every write to them has to name")
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.changeorderSlug, "change-order", "", "change order to promote instead of everything the upstream has reached: it supplies the range, and units it does not cover are passed over (cub help flags change-order)")
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.targetStage, "target-stage", "", "stage of the change order's ChangeWorkflow to promote into, promoting every variant the stage selects. It requires --change-order, the gates of the stage before are checked once for the whole stage, and a variant that fails is reported without stopping the ones after it. A space or --where-space narrows the stage. Without it, --change-order alone advances the change into the first stage it has not reached")
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.whereSpace, "where-space", "", "where expression selecting the spaces to promote, instead of naming one")
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.filterSpace, "filter-space", "", "filter over spaces selecting the spaces to promote")
	variantPromoteCmd.Flags().BoolVar(&variantPromoteArgs.dryRun, "dry-run", false, "preview the units that would be upgraded and added without changing anything")
	enableTriggersTimeoutFlags(variantPromoteCmd)
	variantPromoteCmd.Flags().BoolVar(&variantPromoteArgs.includeConfigData, "include-config-data", false, "return the configuration each unit write produces, or with --dry-run would produce, as ConfigData in structured output (-o json, -o yaml, -o jq=...)")
	variantPromoteCmd.Flags().BoolVar(&variantPromoteArgs.context, "diff-context", false, "with -o mutations, also show the unchanged paths around each change: every unchanged field and element of each map and list a change is in, up to the resource")
	variantPromoteCmd.Flags().BoolVar(&variantPromoteArgs.squash, "squash", false, "merge each unit's range as one rebased diff in one revision instead of walking it. By default a promotion re-runs the upstream's recorded function invocations against each unit where it can, and records one revision per upstream revision that has an effect there")
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.priorRevisions, "prior-revisions", "", "with --change-order, what to do for a unit that has not merged as far as the change order's start: Include, Skip, Error, All or Defer. Defaults to the change order's PriorRevisions (cub help flags prior-revisions)")
	variantPromoteCmd.Flags().BoolVar(&variantPromoteArgs.force, "force", false, "promote past ChangeWorkflow gates that do not hold; requires --force-reason, and is recorded on the change order")
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.forceReason, "force-reason", "", "why the gates are overridden; required with --force")
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.expectedPlan, "expected-plan", "", "the Plan a --dry-run of the same promotion returned; nothing is written if the promotion would now do anything different")
	variantPromoteCmd.Flags().BoolVar(&variantPromoteArgs.protect, "protect", false, "record each unit's Override guard on the paths each write of the promotion changes; only with a change order that is promoted by invocation or by Insert, Upsert, or TransformPaths links")
	_ = variantPromoteCmd.Flags().MarkDeprecated("protect", "use --guard Override=Upstream, or Override=External for a unit with no upstream unit, with --clearance for it; --protect records that guard on each unit")
	variantPromoteCmd.Flags().StringArrayVar(&changeClearance, "clearance", nil, clearanceFlagUsage+
		". Without it, a promotion of a change order that runs an invocation or resolves Insert, Upsert, or TransformPaths links is cleared for Override guards, whatever their value, as one that merges is not; a clearance given replaces that, and --clearance '' clears nothing"+clearanceHelpPointer)
	addGuardFlag(variantPromoteCmd)
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.tag, "tag", "", "tag (slug, space/slug, or UUID) to put on the revision each unit the promotion writes is left at; not with --change-order, whose own tags mark what it promotes")
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.to, "to", "", "how far up each upstream to promote instead of its head: a tag, changeset, change order or release, optionally with Before:, or HeadRevisionNum or LastReleasedRevisionNum, resolved on each unit's upstream. Each unit takes what it has not merged up to there from where it is, so units at different points reach the same one; new units are cloned at it, and a unit whose upstream it names nothing of is left unchanged, NotSelected. Not with --change-order or --revisions")
	variantPromoteCmd.Flags().StringArrayVar(&variantPromoteArgs.revisions, "revisions", nil, "upstream revisions to take instead of everything each upstream has reached, which is cherry-picking: a changeset, change order, tag or release, which names its revisions on each unit that has them, or a range <from>..<to> of them; repeatable. Revision numbers are refused, alone or at either end of a range, since each unit numbers its own. Units whose upstream they name nothing of are left unchanged, NotSelected, and the rest take what is named and nothing else, recording it as merged above their links' merge pointers. A revision a link declined is held, not taken. With --dry-run, each unit lists what it would take, which skips that overrides, which declined revisions it holds to, and which earlier pending revisions wrote some of the same paths. Not with --change-order")
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.includeHidden, "include-hidden", "", cloneIncludeHiddenUsage("units added to the upstream space")+". Archived units and ConfigHub/YAML units are never cloned, and a hidden unit the variant already has is promoted either way")
	variantPromoteCmd.Flags().Lookup("include-hidden").NoOptDefVal = "*"
	variantPromoteCmd.Flags().StringVar(&variantPromoteArgs.subgroup, "subgroup", "", "category recorded on the mutations of each write of the promotion: alphanumeric, at most 64 characters")
	addStandardDisplayFlags(variantPromoteCmd)
	variantCmd.AddCommand(variantPromoteCmd)
	groupFlags(variantPromoteCmd, "range", "to", "revisions", "squash")
	groupFlags(variantPromoteCmd, "force", "force", "force-reason")
	groupFlags(variantPromoteCmd, "preview", "expected-plan", "include-config-data", "diff-context")
}

func variantPromoteCmdRun(cmd *cobra.Command, args []string) error {
	if variantPromoteArgs.context && !shouldDisplayMutations() {
		return errors.New("--diff-context applies to the structured diff: add -o mutations")
	}
	haveSelector := variantPromoteArgs.whereSpace != "" || variantPromoteArgs.filterSpace != ""
	if len(args) > 0 && haveSelector {
		return errors.New("name the space to promote or select spaces with --where-space and --filter-space, not both")
	}
	if len(args) == 0 && !haveSelector && variantPromoteArgs.changeorderSlug == "" {
		return errors.New("promote needs the space to promote into, --where-space or --filter-space to select spaces, or --change-order to advance a change order through the stages of its ChangeWorkflow")
	}
	if variantPromoteArgs.priorRevisions != "" && variantPromoteArgs.changeorderSlug == "" {
		return errors.New("--prior-revisions requires --change-order: it says where a unit starts taking the change order's range")
	}
	if variantPromoteArgs.force && variantPromoteArgs.forceReason == "" {
		return errors.New("--force requires --force-reason: an override of the gates is recorded with the reason for it")
	}
	if variantPromoteArgs.tag != "" && variantPromoteArgs.changeorderSlug != "" {
		return errors.New("--tag cannot be used with --change-order; the change order tags the revisions it promotes")
	}
	if len(variantPromoteArgs.revisions) > 0 && variantPromoteArgs.changeorderSlug != "" {
		return errors.New("--revisions cannot be used with --change-order; the change order's range is what it promotes")
	}
	if variantPromoteArgs.to != "" && variantPromoteArgs.changeorderSlug != "" {
		return errors.New("--to cannot be used with --change-order; the change order's range is what it promotes")
	}
	if variantPromoteArgs.to != "" && len(variantPromoteArgs.revisions) > 0 {
		return errors.New("--to says how far to promote and --revisions which revisions to take; use one or the other")
	}
	var endRevision string
	if variantPromoteArgs.to != "" {
		if isRevisionNumberSelector(variantPromoteArgs.to) {
			return fmt.Errorf(`--to %s names a revision by number, and each unit numbers its own; name a tag, changeset, change order or release, or use "cub unit upgrade --to" on one unit`,
				variantPromoteArgs.to)
		}
		var err error
		if endRevision, err = formatRangeEnd(variantPromoteArgs.to, defaultSpaceID(), 0); err != nil {
			return err
		}
	}
	var revisions []string
	if len(variantPromoteArgs.revisions) > 0 {
		// A revision number names a different change on each unit, at either end of a range.
		for _, selector := range variantPromoteArgs.revisions {
			from, to, _ := strings.Cut(selector, "..")
			if isRevisionNumberSelector(from) || isRevisionNumberSelector(to) {
				return fmt.Errorf(`%s names a revision by number, and each unit numbers its own; name a changeset, change order, tag or release, or use "cub unit upgrade --revisions" on one unit`,
					selector)
			}
		}
		var err error
		if revisions, err = formatRevisionSelectors(variantPromoteArgs.revisions, defaultSpaceID()); err != nil {
			return err
		}
	}

	req := goclientnew.PromoteRequest{
		ChangeDescription: variantPromoteArgs.changeDescription,
		TargetStage:       variantPromoteArgs.targetStage,
		Squash:            variantPromoteArgs.squash,
		Force:             variantPromoteArgs.force,
		ForceReason:       variantPromoteArgs.forceReason,
		WhereSpace:        variantPromoteArgs.whereSpace,
		ExpectedPlan:      variantPromoteArgs.expectedPlan,
		PriorRevisions:    goclientnew.PromoteRequestPriorRevisions(variantPromoteArgs.priorRevisions),
		Protect:           variantPromoteArgs.protect,
		Subgroup:          variantPromoteArgs.subgroup,
		IncludeHidden:     variantPromoteArgs.includeHidden,
		Revisions:         revisions,
		EndRevision:       endRevision,
	}
	if len(changeGuards) > 0 {
		guards, err := parseGuardStampSpecs(changeGuards)
		if err != nil {
			return err
		}
		req.Guards = &guards
	}

	// A bare change order slug resolves where the change was authored: the upstream of the space
	// being promoted. Without a space, or for a space that is nobody's clone, it resolves in the
	// selected space.
	changeOrderSpaceID := defaultSpaceID()
	if len(args) > 0 {
		space, err := resolveVariantOrSpace(args[0], "*")
		if err != nil {
			return err
		}
		req.WhereSpace = fmt.Sprintf("SpaceID = '%s'", space.Space.SpaceID)
		if upstream := space.Space.UpstreamSpaceID; upstream != nil {
			changeOrderSpaceID = upstream.String()
		}
		// The helpers that render mutations resolve units through the selected space.
		selectedSpaceID = space.Space.SpaceID.String()
		selectedSpaceSlug = space.Space.Slug
	}
	if variantPromoteArgs.changeorderSlug != "" {
		changeOrder, err := resolveChangeOrder(variantPromoteArgs.changeorderSlug, changeOrderSpaceID, "*")
		if err != nil {
			return errors.Wrap(err, "failed to get change order")
		}
		req.ChangeOrderID = &changeOrder.ChangeOrder.ChangeOrderID
		promoteChangeOrderSlug = changeOrder.ChangeOrder.Slug
		promoteChangeOrderUpdateType = string(changeOrder.ChangeOrder.UpdateType)
	}
	// A promotion merges unless it is of a change order that runs an invocation or resolves
	// links, the same line --protect is drawn on.
	merge := variantPromoteArgs.changeorderSlug == "" || cubapi.IsMergeUpdateType(promoteChangeOrderUpdateType)
	clearance, err := cubapi.OperationClearance(changeClearance, merge)
	if err != nil {
		return err
	}
	sentClearance = clearance
	if len(clearance) > 0 {
		req.Clearance = &clearance
	}
	if variantPromoteArgs.filterSpace != "" {
		filterID, err := resolveFilterID(variantPromoteArgs.filterSpace)
		if err != nil {
			return err
		}
		req.SpaceFilterID = &filterID
	}
	if variantPromoteArgs.changesetSlug != "" {
		changeSetID, err := resolveChangeSetID(variantPromoteArgs.changesetSlug)
		if err != nil {
			return errors.Wrap(err, "failed to get changeset")
		}
		req.ChangeSetID = &changeSetID
	}
	if variantPromoteArgs.tag != "" {
		tagID, err := resolveTagID(variantPromoteArgs.tag)
		if err != nil {
			return errors.Wrap(err, "failed to get tag")
		}
		req.TagID = &tagID
	}

	var with []func(*goclientnew.PromoteParams)
	if shouldDisplayMutations() {
		with = append(with, cubapi.WithPromoteDiff)
		if variantPromoteArgs.context {
			with = append(with, cubapi.WithPromoteDiffContext)
		}
	}
	if variantPromoteArgs.includeConfigData {
		with = append(with, cubapi.WithPromoteConfigData)
	}
	var result *goclientnew.PromoteResult
	switch {
	case variantPromoteArgs.dryRun:
		result, err = cubapi.Promote(ctx, cubClient, req, true, with...)
	case len(args) == 0 && req.ChangeOrderID == nil && req.ExpectedPlan == "":
		// Space by Space, so that no one request has to write all of a large promotion. A change
		// order's Stages and a previewed plan describe the whole selection, so those are sent as
		// one promotion, which the server still splits into requests that each finish in time.
		result, err = cubapi.PromoteSpaceBySpace(ctx, cubClient, req, with...)
	default:
		result, err = cubapi.PromoteToCompletion(ctx, cubClient, req, false, with...)
	}
	if err != nil {
		// A refusal carries which gates failed; a structured output shows all of them.
		var refused *cubapi.PromoteRefusedError
		if errors.As(err, &refused) {
			renderPayload(refused.Result)
		}
		if result == nil || len(result.Spaces) == 0 {
			return err
		}
		// What the requests before the failing one wrote is reported with the failure.
		if !renderPayload(result) {
			displayPromoteResult(result, false)
		}
		awaitPromotedUnits(result)
		return err
	}
	if !renderPayload(result) {
		displayPromoteResult(result, variantPromoteArgs.dryRun)
	}
	// Promote waits for the triggers of what it wrote, since publishing a release is what
	// usually comes next and one issued while evaluation is pending fails on that gate.
	if !variantPromoteArgs.dryRun {
		awaitPromotedUnits(result)
	}
	return promoteResultError(result, len(args) > 0)
}

// awaitPromotedUnits waits for the triggers of every Unit the promotion wrote.
func awaitPromotedUnits(result *goclientnew.PromoteResult) {
	var units []unitToAwait
	for i := range result.Spaces {
		space := &result.Spaces[i]
		for _, unit := range space.Units {
			if unit.Error != nil || unit.UnitID == nil || unit.Reason == cubapi.PromoteReasonDeferred {
				continue
			}
			switch unit.Action {
			case promoteUnitActionUnchanged, promoteUnitActionSkip:
				continue
			}
			units = append(units, unitToAwait{unitID: *unit.UnitID, spaceID: space.SpaceID, revisionNum: unit.HeadRevisionNum})
		}
	}
	awaitUnitsTriggers(units)
}

// reasonMessage is what to show for a reason given as a code and in words: the words, or the code
// from a server that sent only that.
func reasonMessage(message, reason string) string {
	if message != "" {
		return message
	}
	return reason
}

// displayPromoteResult prints what the promotion did, or on a dry run would do: the stage it
// entered, and for each space the units it upgraded, added, and left out.
func displayPromoteResult(result *goclientnew.PromoteResult, dryRun bool) {
	showText := !isAlternativeOutput()
	for _, stage := range result.Stages {
		if stage.Chosen && showText {
			tprint("Advancing change order %s to stage %s", promoteChangeOrderSlug, stage.Name)
		}
		if stage.Forced && showText {
			tprint("Forced past the gates of stage %s:", stage.Name)
			for _, line := range cubapi.DescribeFailedGates(&stage) {
				tprint("  %s", line)
			}
		}
	}
	if result.Complete {
		if showText {
			tprint("Change order %s has reached every stage of its ChangeWorkflow; nothing to promote",
				promoteChangeOrderSlug)
			var waiting []string
			for _, gate := range result.Final {
				if !gate.Satisfied {
					waiting = append(waiting, gate.Message)
				}
			}
			if len(waiting) > 0 {
				tprint("It is not complete until its final prerequisites hold:")
				for _, message := range waiting {
					tprint("  - %s", message)
				}
			}
		}
		return
	}

	for i := range result.Spaces {
		space := &result.Spaces[i]
		switch space.Action {
		case promoteSpaceActionSkipped:
			if showText {
				tprint("Skipping %s, %s", space.SpaceSlug, reasonMessage(space.Message, space.Reason))
			}
			continue
		case promoteSpaceActionBlocked:
			if showText {
				tprint("Not promoting %s: %s", space.SpaceSlug, reasonMessage(space.Message, space.Reason))
			}
			continue
		case promoteSpaceActionFailed:
			continue
		}
		if showText {
			if space.Stage != "" {
				tprint("Promoting %s into stage %s...", space.SpaceSlug, space.Stage)
			} else if len(result.Spaces) > 1 {
				tprint("Promoting %s...", space.SpaceSlug)
			}
			displayPromoteSpaceSummary(space, result.ChangeOrderID != nil, dryRun)
		}
		for j := range space.Units {
			if unit := &space.Units[j]; unit.Error == nil {
				displayWriteConflicts(space.SpaceSlug, unit.Slug, unit.Conflicts, dryRun)
				displayMergeSelections(unit.Slug, unit.MergeSelections, dryRun)
			}
		}
		if shouldDisplayMutations() {
			displayPromoteSpaceMutations(space, result.ChangeOrderID != nil)
		}
	}
}

// displayPromoteSpaceSummary prints one space's units by what was done to them: the failures and
// the units upgraded, added, emptied, and revived, and the links copied and archived, and with
// --verbose the units marked, the slugs added and left out, and the links adopted and not copied.
func displayPromoteSpaceSummary(space *goclientnew.PromoteSpaceResult, withChangeOrder, dryRun bool) {
	counts := map[string]int{}
	var clones, outside []string
	// noChange counts, by action, the units that already had the change and were marked without a
	// new revision, so they are not reported as upgraded or resolved.
	noChange := map[string]int{}
	createdInSpace := 0
	// deferred counts the units a promotion that stopped before its server's deadline did not
	// reach, and leaves out of the counts of what it did.
	deferred := 0
	for _, unit := range space.Units {
		// A unit whose write failed was not upgraded, added, or marked, so it is reported and
		// left out of the counts.
		if unit.Error != nil {
			tprint("Failed to promote unit %s", unit.Slug)
			displayResponseError(unit.Error)
			continue
		}
		if unit.Reason == cubapi.PromoteReasonDeferred {
			deferred++
			continue
		}
		counts[unit.Action]++
		switch {
		case unit.Action == promoteUnitActionMark && unit.Reason == "CreatedInSpace":
			createdInSpace++
		case (unit.Action == promoteUnitActionUpgrade || unit.Action == promoteUnitActionResolve) && unit.Reason == "NoChange":
			noChange[unit.Action]++
		case unit.Action == promoteUnitActionClone:
			clones = append(clones, unit.Slug)
		case unit.Action == promoteUnitActionSkip && unit.Reason == "CreatedAfterChangeOrder":
			outside = append(outside, unit.Slug)
		}
	}
	verb := "Upgraded"
	addVerb := "Adding"
	if dryRun {
		verb = "Would upgrade"
		addVerb = "Would add"
	}
	upgraded := counts[promoteUnitActionUpgrade] - noChange[promoteUnitActionUpgrade] +
		counts[promoteUnitActionEmpty] + counts[promoteUnitActionRevive]
	// An invocation runs in place, and a change order over other links takes from wherever
	// they point: neither has an upstream to be behind or to add units from.
	followsLinks := counts[promoteUnitActionResolve] > 0 ||
		(withChangeOrder && promoteChangeOrderUpdateType != "" && promoteChangeOrderUpdateType != "UpgradeUnit" &&
			promoteChangeOrderUpdateType != "Invoke")
	invoked := space.UpstreamSpaceID == nil || followsLinks
	if followsLinks {
		resolveVerb := "Resolved"
		if dryRun {
			resolveVerb = "Would resolve"
		}
		tprint("%s the %s links of %d unit(s) with the change order", resolveVerb, promoteChangeOrderUpdateType,
			counts[promoteUnitActionResolve]-noChange[promoteUnitActionResolve])
	} else if !invoked {
		tprint("%s %d unit(s) behind their upstream", verb, upgraded)
	}
	if n := counts[promoteUnitActionEmpty]; n > 0 {
		tprint("  %d of them emptied, as their upstream units were", n)
	}
	if n := counts[promoteUnitActionRevive]; n > 0 {
		tprint("  %d of them revived, as their upstream units have content again", n)
	}
	if n := counts[promoteUnitActionInvoke]; n > 0 {
		tprint("Ran change order %s on %d unit(s)", promoteChangeOrderSlug, n)
	}
	if deferred > 0 {
		tprint("Did not reach %d unit(s) before the server's deadline", deferred)
	}
	switch {
	case invoked:
	case withChangeOrder:
		tprint("%s %d unit(s) from upstream at the change order's start", addVerb, len(clones))
	default:
		tprint("%s %d unit(s) from upstream", addVerb, len(clones))
	}
	if verbose {
		for _, slug := range clones {
			tprint("  + %s", slug)
		}
		if n := noChange[promoteUnitActionUpgrade] + noChange[promoteUnitActionResolve]; n > 0 {
			tprint("%d unit(s) already had the change, and were marked without a new revision", n)
		}
		if n := counts[promoteUnitActionMark] - createdInSpace; n > 0 {
			tprint("Marked %d unit(s) the change order covers and carries no changes for", n)
		}
		if createdInSpace > 0 {
			tprint("Marked %d unit(s) created in this space as part of the change order", createdInSpace)
		}
		if len(outside) > 0 {
			tprint("Leaving %d upstream unit(s) outside the change order uncloned; promote without --change-order to add them:", len(outside))
			for _, slug := range outside {
				tprint("  - %s", slug)
			}
		}
	}
	displayPromoteSpaceLinks(space, dryRun)
}

// displayPromoteSpaceLinks reports the links copied, updated and archived, which change the
// variant as upgrading units does, the copies that keep values of their own and the ones that
// can't have their upstream's name, and with --verbose the links adopted and those not copied. A
// link that failed or is blocked is reported without --verbose too: promoteResultError returns it.
func displayPromoteSpaceLinks(space *goclientnew.PromoteSpaceResult, dryRun bool) {
	links, adopted := 0, 0
	var skippedLinks, archived, updated, diverged, slugsTaken []string
	for _, link := range space.Links {
		switch {
		case link.Reason == cubapi.PromoteReasonDeferred:
		case link.Action == promoteLinkActionCreate:
			links++
		case link.Action == promoteLinkActionUpdate:
			line := fmt.Sprintf("%s: %s", link.Slug, strings.Join(link.Paths, ", "))
			if len(link.Withheld) > 0 {
				line += fmt.Sprintf(" (held by guards: %s)", strings.Join(link.Withheld, ", "))
			}
			updated = append(updated, line)
		case link.Action == promoteLinkActionDiverged:
			diverged = append(diverged, fmt.Sprintf("%s: %s", link.Slug, strings.Join(link.Paths, ", ")))
		case link.Action == promoteLinkActionUnchanged && link.Reason == "Adopted":
			adopted++
		case link.Action == promoteLinkActionSkip:
			skippedLinks = append(skippedLinks, fmt.Sprintf("%s: %s", link.Slug, reasonMessage(link.Message, link.Reason)))
		case link.Action == promoteLinkActionArchive:
			archived = append(archived, fmt.Sprintf("%s: %s", link.Slug, reasonMessage(link.Message, link.Reason)))
		}
		if link.Reason == promoteReasonSlugTaken {
			slugsTaken = append(slugsTaken, fmt.Sprintf("%s: %s", link.Slug, link.Message))
		}
		if link.Error != nil && verbose {
			tprint("Failed to %s link %s", promoteLinkVerb(link.Action), link.Slug)
			displayResponseError(link.Error)
		}
	}
	if links > 0 {
		if dryRun {
			tprint("Would copy %d link(s) from upstream", links)
		} else {
			tprint("Copied %d link(s) from upstream", links)
		}
	}
	if len(updated) > 0 {
		if dryRun {
			tprint("Would update %d link(s) with their upstream links' changes:", len(updated))
		} else {
			tprint("Updated %d link(s) with their upstream links' changes:", len(updated))
		}
		for _, line := range updated {
			tprint("  - %s", line)
		}
	}
	if len(diverged) > 0 {
		if dryRun {
			tprint("%d link(s) differ from their upstream links and would keep their values:", len(diverged))
		} else {
			tprint("%d link(s) differ from their upstream links and keep their values, now guarded:", len(diverged))
		}
		for _, line := range diverged {
			tprint("  - %s", line)
		}
	}
	if len(slugsTaken) > 0 {
		tprint("%d link(s) can't have their upstream links' names:", len(slugsTaken))
		for _, line := range slugsTaken {
			tprint("  - %s", line)
		}
	}
	if len(archived) > 0 {
		if dryRun {
			tprint("Would archive %d link(s) copied from links archived or deleted upstream:", len(archived))
		} else {
			tprint("Archived %d link(s) copied from links archived or deleted upstream:", len(archived))
		}
		for _, line := range archived {
			tprint("  - %s", line)
		}
	}
	if !verbose {
		return
	}
	if adopted > 0 {
		if dryRun {
			tprint("Would record %d existing link(s) as the copies of the upstream links they match", adopted)
		} else {
			tprint("Recorded %d existing link(s) as the copies of the upstream links they match", adopted)
		}
	}
	if len(skippedLinks) > 0 {
		tprint("Not copying %d link(s):", len(skippedLinks))
		for _, line := range skippedLinks {
			tprint("  - %s", line)
		}
	}
}

// promoteLinkVerb is what the promotion was doing to a link, for an error about it.
func promoteLinkVerb(action string) string {
	switch action {
	case promoteLinkActionArchive:
		return "archive"
	case promoteLinkActionUpdate, promoteLinkActionBlocked:
		return "update"
	case promoteLinkActionCreate:
		return "copy"
	}
	return "promote"
}

// displayPromoteSpaceMutations prints what each unit's write changed, or would change.
func displayPromoteSpaceMutations(space *goclientnew.PromoteSpaceResult, withChangeOrder bool) {
	first := true
	for i := range space.Units {
		unit := &space.Units[i]
		if unit.Error != nil || unit.Diff == nil {
			continue
		}
		if !first {
			tprintRaw("")
		}
		first = false
		displayUnitChanges(unit.Slug, "promote", unit.Diff)
	}
	if first {
		if withChangeOrder {
			tprintRaw("No units with an upstream")
		} else {
			tprintRaw("No units behind their upstream")
		}
	}
}

// promoteResultError fails the command when anything the promotion tried did not land, naming
// what failed. Naming one space is the narrow case: a space that was skipped or blocked there is
// an error, since nothing that was asked for happened.
func promoteResultError(result *goclientnew.PromoteResult, namedSpace bool) error {
	var errs []error
	promoted := 0
	considered := 0
	// How many Units the promotion wrote, which makes a failure elsewhere a partial one. A Space
	// that failed or was blocked before it was applied lists the Units it planned to write.
	wrote := 0
	for i := range result.Spaces {
		space := &result.Spaces[i]
		failed := false
		switch space.Action {
		case promoteSpaceActionSkipped, promoteSpaceActionBlocked:
			if namedSpace {
				return errors.Newf("not promoting %s: %s", space.SpaceSlug, reasonMessage(space.Message, space.Reason))
			}
			if space.Action == promoteSpaceActionSkipped {
				continue
			}
			failed = true
			errs = append(errs, errors.Newf("not promoting %s: %s", space.SpaceSlug, reasonMessage(space.Message, space.Reason)))
		case promoteSpaceActionFailed:
			failed = true
			if space.Error != nil {
				errs = append(errs, errors.Newf("failed to promote Variant '%s': %s", space.SpaceSlug, space.Error.Message))
			}
		}
		considered++
		if space.Error != nil && space.Action != promoteSpaceActionFailed {
			failed = true
			errs = append(errs, errors.Newf("failed to promote Variant '%s': %s", space.SpaceSlug, space.Error.Message))
		}
		for _, unit := range space.Units {
			if unit.Error != nil {
				failed = true
				errs = append(errs, errors.Newf("failed to promote unit %s/%s: %s", space.SpaceSlug, unit.Slug, unit.Error.Message))
			} else if space.Action == promoteSpaceActionPromote && unit.UnitID != nil &&
				unit.Action != promoteUnitActionUnchanged && unit.Action != promoteUnitActionSkip &&
				unit.Reason != cubapi.PromoteReasonDeferred {
				wrote++
			}
		}
		for _, link := range space.Links {
			if link.Error != nil {
				failed = true
				errs = append(errs, errors.Newf("failed to %s link %s in %s: %s",
					promoteLinkVerb(link.Action), link.Slug, space.SpaceSlug, link.Error.Message))
			}
		}
		if !failed && space.Reason != cubapi.PromoteReasonDeferred {
			promoted++
		}
	}
	if result.Incomplete {
		// Only after repeated requests stopped making progress: each write that remains failed.
		errs = append(errs, errors.New("the promotion is incomplete: run it again to promote what it did not reach"))
	}
	if len(errs) == 0 {
		return nil
	}
	someWritten := wrote > 0 && !result.DryRun
	if namedSpace {
		return partialIf(someWritten, errors.Join(errs...))
	}
	stage := ""
	for _, s := range result.Stages {
		stage = s.Name
	}
	if stage != "" {
		return partialIf(someWritten, errors.Wrapf(errors.Join(errs...), "promoted %d of %d Variant(s) of stage '%s'", promoted, considered, stage))
	}
	return partialIf(someWritten, errors.Wrapf(errors.Join(errs...), "promoted %d of %d space(s)", promoted, considered))
}

// isRevisionNumberSelector is whether a revision specification is a RevisionNum, with or without
// Before:.
func isRevisionNumberSelector(spec string) bool {
	_, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(spec), "Before:"), 10, 64)
	return err == nil
}
