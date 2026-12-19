// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"fmt"

	"github.com/cockroachdb/errors"
	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

var linkCreateArgs struct {
	linkSlugs           []string
	reverse             bool
	fromDownstreamWhere string
	toDownstreamWhere   string
	destSpaces          []string
	whereSpace          string
	filterSpace         string
}

var linkCreateCmd = &cobra.Command{
	Use:   "create [<link slug> <from unit slug> <to unit slug> [<to space slug>]]",
	Short: "Create a new link or bulk create (copy) links",
	Long: `Create a new link between two units or bulk create links by copying existing links.

SINGLE LINK CREATION:

Create a single link between two units. Links define relationships between units and can be used to establish dependencies or connections between resources.

A link can be created:

  1. Between units in the same space
  2. Between units across different spaces (by naming the to unit as <space>/<unit>, or by specifying the to space)

BULK LINK CREATION (COPY):

When no positional arguments are provided with --where or --filter plus one of --reverse,
--from-downstream-where, or --dest-space, --where-space or --filter-space, bulk create mode is
activated. This mode
copies existing links and retargets their From and/or To units: through downstream UpgradeUnit
links, by reversing them, or to the units of the same slugs in other spaces.

--dest-space, --where-space and --filter-space copy each link to every space they select, from the unit there
with the slug of the link's from unit. A link between two units of its space connects the units
of those slugs there; a link to a unit in another space still leads to that unit. A copy fails
when its space has no unit of a slug it needs, and UpgradeUnit links are not copied, since a
variant's upstream is set by cloning or upgrading it. A copy of a link that was itself copied
from an upstream link records that upstream, as the link's other copies do.

A copy has its source link's slug, as a link copied by unit clone or variant promote does,
unless its space has a link of that slug already; then it is named for the units it connects.
A reversed copy is always named for its units, since the source's slug names the other direction.

A copy starts with no merge history and no delete gates of its own: the source link's
merged-revision pointers name revisions of the units it connects, which a retargeted copy
does not share. An UpgradeUnit copy is set to its new units' current revisions instead.
--make-current is rejected here because its values are per-link; pass
--upstream-last-merged-revision / --downstream-last-merged-revision if the copies need
specific pointers, or run cub link update --make-current on them afterward.

Single Link Examples:
` + "```" + `
  # Create a link between a deployment and its namespace in the same space
  cub link create --space my-space -o json to-ns my-deployment my-ns

  # Create a link for a complex application to its namespace
  cub link create --space my-space -o json headlamp-to-ns headlamp my-ns

  # Create a link between a cloned unit and a namespace
  cub link create --space my-space -o json clone-to-ns my-clone my-ns

  # Create a link to a namespace in another space, spelled either way. The link is created in
  # --space, where the from unit is
  cub link create --space my-space dep-to-ns my-deployment platform/my-ns
  cub link create --space my-space dep-to-ns my-deployment my-ns platform

  # Roll a workload when its ConfigMap changes: hash the ConfigMap's data, and write the hash
  # to an annotation of the pod template. A place in a unit is <resource-type>:<resource-name>:<path>
  cub link create --space my-space config-hash my-deployment my-configmap \
    --update-type TransformPaths --auto-update \
    --upstream-getter 'configHash=get-hash data' \
    --downstream-path 'apps/v1/Deployment:default/web:spec.template.metadata.annotations.confighub~1com/Hash={{.Params.configHash}}'

  # Copy a value from the upstream unit, as an integer computed with CEL
  cub link create --space my-space replicas my-canary my-deployment --update-type TransformPaths \
    --upstream-path 'replicas=apps/v1/Deployment:default/web:spec.replicas' \
    --downstream-path 'apps/v1/Deployment:default/web-canary:spec.replicas=int:cel:params.replicas / 10'

  # Set an image tag from a value in the upstream unit by running a function on the downstream
  # unit. An argument that uses an upstream value is prefixed template: or cel:; here the prefix
  # is followed by an image reference, which begins with its own ':'
  cub link create --space my-space app-image my-deployment registry/my-image --update-type TransformPaths \
    --upstream-path 'tag=registrybot.confighub.com/v1alpha3:my-image:streams.stable.tag' \
    --downstream-setter 'set-image-reference-by-uri ghcr.io/example/app template::{{.Params.tag}}'

  # State the binding of a NeedsProvides link: where the downstream unit needs a value, then
  # where the upstream unit provides it
  cub link create --space my-space subnet-to-rt subnet route-table --auto-update \
    --manual-binding 'example.com/v1/Subnet:/public-2:spec.routeTableRef.name=example.com/v1/RouteTable:/public-rt:metadata.name'
` + "```" + `

BULK LINK CREATION FROM REFERENCES:

With --from-refs, links are not copied but inferred, as upload infers them, from the
configuration of the Kubernetes/YAML units --where-unit, --filter-unit and --space select: from
the references a resource makes to another (a ConfigMap a Deployment mounts, the ServiceAccount
a RoleBinding names), the Namespace a resource is in, the CRD that defines a resource's type, and
the label selectors that select a workload's pods. Links are inferred among the units of one
space, and among those of spaces released to the same target. A resource that names no namespace,
or names the placeholder, is taken to be in its space's Namespace label; in a space without one,
it is taken to share a namespace only with the other resources of its space.

Each link is a NeedsProvides link with --auto-update, created in its from unit's space. The other
flags set its labels, annotations, delete gates and auto-update, but not its update type. No link
is created between two units that have a NeedsProvides link between them already, in either
direction, so running it again creates only the links that are missing.

Bulk Create From References Examples:
` + "```" + `
  # Link the units of a space to one another
  cub link create --space my-app --from-refs

  # Link the units of every space released to the target prod-east, labeled for later selection
  cub link create --from-refs --where-unit "Target.Slug = 'prod-east'" --label linked-by=refs
` + "```" + `

Bulk Create (Copy) Examples:
` + "```" + `
  # Copy outgoing links from prod-v1 units to their downstream copies in prod-v2
  cub link create --where "Space.Slug = 'prod-v1' AND ToSpaceID != SpaceID AND UpdateType != 'UpgradeUnit'" \
    --from-downstream-where "UpdateType = 'UpgradeUnit' AND Space.Slug = 'prod-v2'"

  # Also retarget the To units to their downstream copies
  cub link create --where "Space.Slug = 'prod-v1' AND ToSpaceID != SpaceID" \
    --from-downstream-where "UpdateType = 'UpgradeUnit' AND Space.Slug = 'prod-v2'" \
    --to-downstream-where "UpdateType = 'UpgradeUnit' AND Space.Slug = 'prod-v2'"

  # Reverse cross-space UpgradeUnit links (create the link in the To unit's space)
  cub link create --where "Space.Slug = 'prod-v2' AND UpdateType = 'UpgradeUnit'" --reverse

  # Copy prod-east's links, other than its UpgradeUnit links, to the units of the same slugs in prod-west
  cub link create --where "Space.Slug = 'prod-east' AND UpdateType != 'UpgradeUnit'" --dest-space prod-west
` + "```" + `
`,
	Args:        cobra.MaximumNArgs(4),
	RunE:        linkCreateCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

func init() {
	addStandardCreateFlags(linkCreateCmd)
	addFieldEditFlags(linkCreateCmd, "Link")
	enableCreatePermissionFlag(linkCreateCmd)
	enableWaitFlag(linkCreateCmd)
	addLinkUpdateTypeFlag(linkCreateCmd)
	addLinkFieldFlags(linkCreateCmd)

	// Bulk create specific flags
	enableWhereFlag(linkCreateCmd)
	enableFilterFlag(linkCreateCmd)
	linkCreateCmd.Flags().StringSliceVar(&linkCreateArgs.linkSlugs, "link", []string{}, "target specific links by slug or UUID for bulk create (can be repeated or comma-separated)")
	linkCreateCmd.Flags().BoolVar(&linkCreateArgs.reverse, "reverse", false, "swap FromUnit and ToUnit directions of copied links (for cross-space link reversal)")
	linkCreateCmd.Flags().StringVar(&linkCreateArgs.fromDownstreamWhere, "from-downstream-where", "", "where expression to find downstream UpgradeUnit links from each source link's FromUnit; creates one copy per match")
	linkCreateCmd.Flags().StringVar(&linkCreateArgs.toDownstreamWhere, "to-downstream-where", "", "where expression to find downstream UpgradeUnit link from each source link's ToUnit; exactly one match required; only with --from-downstream-where")
	linkCreateCmd.Flags().StringSliceVar(&linkCreateArgs.destSpaces, "dest-space", []string{}, "spaces to copy links to, between the units of the same slugs there (can be repeated or comma-separated)")
	linkCreateCmd.Flags().StringVar(&linkCreateArgs.whereSpace, "where-space", "", "where expression selecting spaces to copy links to, between the units of the same slugs there")
	linkCreateCmd.Flags().StringVar(&linkCreateArgs.filterSpace, "filter-space", "", "filter entity containing WHERE expression to select spaces to copy links to (slug or UUID)")
	groupBulkCreateFlags(linkCreateCmd, "link", "from-downstream-where", "to-downstream-where", "reverse")
	linkCreateCmd.Flags().BoolVar(&backingUnitArgs.fromRefs, "from-refs", false,
		"create the NeedsProvides links between the Kubernetes/YAML units --where-unit, --filter-unit and --space select that their resources' references, namespaces, CRDs and label selectors call for, as upload infers them")
	addBackingUnitFlags(linkCreateCmd, "Link", false, true)
	addFromBackingUnitsFlags(linkCreateCmd, "Link", true)

	linkCmd.AddCommand(linkCreateCmd)
	groupFlags(linkCreateCmd, "transform", "downstream-path", "downstream-setter", "upstream-getter", "upstream-path", "transform-invocation")
	groupFlags(linkCreateCmd, "merge", "merge-enable-subtraction", "no-merge-enable-subtraction", "squash", "no-squash", "where-mutation",
		"upstream-last-merged-revision", "downstream-last-merged-revision", "make-current")
}

func checkLinkCreateConflictingArgs(cmd *cobra.Command, args []string) (bool, error) {
	// Determine if bulk create mode: no positional args and has bulk-specific flags
	toSpaces := len(linkCreateArgs.destSpaces) > 0 || linkCreateArgs.whereSpace != "" || linkCreateArgs.filterSpace != ""
	hasBulkFlags := where != "" || filter != "" || len(linkCreateArgs.linkSlugs) > 0 || linkCreateArgs.reverse || linkCreateArgs.fromDownstreamWhere != "" || linkCreateArgs.toDownstreamWhere != "" ||
		toSpaces || backingUnitArgs.fromBackingUnits || backingUnitArgs.fromRefs
	isBulkCreateMode := len(args) == 0 && hasBulkFlags

	if len(args) > 0 && backingUnitArgs.fromRefs {
		return false, errors.New("--from-refs creates links between the units --where-unit, --filter-unit and --space select, and takes no positional arguments")
	}
	if isBulkCreateMode && backingUnitArgs.fromRefs {
		// The Links are inferred from Units, not copied from Links.
		if len(linkCreateArgs.linkSlugs) > 0 || where != "" || filter != "" || linkCreateArgs.reverse || linkCreateArgs.fromDownstreamWhere != "" ||
			linkCreateArgs.toDownstreamWhere != "" || toSpaces || backingUnitArgs.fromBackingUnits || backingUnitArgs.patchExisting {
			return false, errors.New("--from-refs creates links between the units --where-unit and --filter-unit select; it takes none of --link, --where, --filter, --reverse, --from-downstream-where, --to-downstream-where, --dest-space, --where-space, --filter-space, --from-backing-units and --patch-existing")
		}
		if linkMakeCurrent {
			return false, errors.New("--make-current is not supported with --from-refs; new links start with no merged revisions")
		}
	} else if isBulkCreateMode && backingUnitArgs.fromBackingUnits {
		// The Links are made from Units, not copied from Links.
		if len(linkCreateArgs.linkSlugs) > 0 || linkCreateArgs.reverse || linkCreateArgs.fromDownstreamWhere != "" || linkCreateArgs.toDownstreamWhere != "" || toSpaces {
			return false, errors.New("--from-backing-units creates links from units; it takes none of --link, --reverse, --from-downstream-where, --to-downstream-where, --dest-space, --where-space and --filter-space")
		}
	} else if isBulkCreateMode {
		// Validate bulk create requirements
		if len(linkCreateArgs.linkSlugs) > 0 && (where != "" || filter != "") {
			return false, errors.New("--link and --where/--filter flags are mutually exclusive")
		}

		if len(linkCreateArgs.destSpaces) > 0 && linkCreateArgs.whereSpace != "" {
			return false, errors.New("--dest-space and --where-space flags are mutually exclusive")
		}
		retargetings := 0
		for _, given := range []bool{linkCreateArgs.reverse, linkCreateArgs.fromDownstreamWhere != "", toSpaces} {
			if given {
				retargetings++
			}
		}
		if retargetings != 1 {
			return false, errors.New("bulk create mode requires exactly one of --reverse, --from-downstream-where, and --dest-space/--where-space/--filter-space")
		}
		if linkCreateArgs.toDownstreamWhere != "" && linkCreateArgs.fromDownstreamWhere == "" {
			return false, errors.New("--to-downstream-where goes with --from-downstream-where; --reverse swaps the from and to units, and --dest-space, --where-space and --filter-space retarget the to unit themselves")
		}

		// The pointers --make-current writes are per-link, computed from the Units each
		// copy connects, so the single merge patch bulk create sends cannot carry them.
		// Copies already start with no merged Revisions, which is what the flag asks for
		// on create everywhere else.
		if linkMakeCurrent {
			return false, errors.New("--make-current is not supported in bulk create mode; copied links start with no merged revisions")
		}
	} else if len(args) > 0 {
		// Single create mode validation
		if len(args) < 3 || len(args) > 4 {
			return false, errors.New("single link creation requires: <slug> <from unit> <to unit> [to space]")
		}

		if linkCreateArgs.reverse || linkCreateArgs.fromDownstreamWhere != "" || linkCreateArgs.toDownstreamWhere != "" || toSpaces {
			return false, errors.New("bulk create flags (--reverse, --from-downstream-where, --to-downstream-where, --dest-space, --where-space, --filter-space) can only be used without positional arguments")
		}
	} else {
		// No args and no bulk flags
		return false, errors.New("provide positional arguments for single create, --where/--filter with --reverse/--from-downstream-where/--dest-space/--where-space/--filter-space for bulk create, or --from-refs or --from-backing-units")
	}

	if err := validateLinkFieldFlags(cmd); err != nil {
		return isBulkCreateMode, err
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

func linkCreateCmdRun(cmd *cobra.Command, args []string) error {
	isBulkCreateMode, err := checkLinkCreateConflictingArgs(cmd, args)
	if err != nil {
		return err
	}

	if isBulkCreateMode {
		return runBulkLinkCreate(cmd)
	}

	return runSingleLinkCreate(cmd, args)
}

func runSingleLinkCreate(cmd *cobra.Command, args []string) error {
	newLink := &goclientnew.Link{}
	if flagPopulateModelFromStdin || flagFilename != "" {
		if err := populateModelFromFlags(newLink); err != nil {
			return err
		}
	}
	setDisplayNameAndHiddenReason(&newLink.DisplayName, &newLink.HiddenReason)
	err := setAnnotations(&newLink.Annotations)
	if err != nil {
		return err
	}
	err = setLabels(&newLink.Labels)
	if err != nil {
		return err
	}
	if err := setPermissions(&newLink.Permissions); err != nil {
		return err
	}
	err = setDeleteGates(&newLink.DeleteGates)
	if err != nil {
		return err
	}
	newLink.SpaceID = uuid.MustParse(selectedSpaceID)
	if args[0] == "-" {
		// Allow the slug to be autogenerated by the server
		newLink.Slug = ""
	} else {
		newLink.Slug = makeSlug(args[0])
		if newLink.DisplayName == "" {
			newLink.DisplayName = args[0]
		}
	}

	fromUnit, err := resolveUnit(args[1], selectedSpaceID, "*") // get all fields for now
	if err != nil {
		return err
	}
	fromUnitID := fromUnit.Unit.UnitID
	toUnit, err := resolveLinkToUnit(args[2:], selectedSpaceID)
	if err != nil {
		return err
	}
	toUnitID := toUnit.Unit.UnitID

	newLink.FromUnitID = fromUnitID
	newLink.ToUnitID = toUnitID
	newLink.ToSpaceID = toUnit.Unit.SpaceID
	if err := setLinkFieldsOnCreate(newLink, cmd); err != nil {
		return err
	}

	// If --make-current is set, initialize revision numbers to current unit revisions
	if linkMakeCurrent {
		newLink.UpstreamLastMergedRevisionNum, newLink.DownstreamLastMergedRevisionNum =
			makeCurrentPointers(fromUnit.Unit, toUnit.Unit)
	}

	// Create params with AllowExists if needed
	params := &goclientnew.CreateLinkParams{}
	params.WithBackingUnits = withBackingUnitsParam()
	if allowExists {
		allowExistsStr := "true"
		params.AllowExists = &allowExistsStr
	}

	params.DryRun = dryRunParam()
	if err := applyFieldEdits("Link", newLink); err != nil {
		return err
	}
	linkRes, err := cubClientNew.CreateLinkWithResponse(ctx, uuid.MustParse(selectedSpaceID), params, *newLink)
	if cubapi.IsAPIError(err, linkRes) {
		return cubapi.InterpretErrorGeneric(err, linkRes)
	}
	linkDetails := linkRes.JSON200
	displayCreateResults(linkDetails, "link", linkDetails.Slug, linkDetails.LinkID.String(), displayLinkDetails)
	if wait && !dryRun {
		awaitUnitsTriggers([]unitToAwait{{unitID: fromUnitID, spaceID: linkDetails.SpaceID, revisionNum: fromUnit.Unit.HeadRevisionNum}})
	}
	return nil
}

func runBulkLinkCreate(cmd *cobra.Command) error {
	if backingUnitArgs.fromRefs {
		return runLinkCreateFromRefs(cmd)
	}
	if backingUnitArgs.fromBackingUnits {
		return runLinkCreateFromBackingUnits(cmd)
	}
	effectiveWhere, err := buildLinkBulkEffectiveWhere(linkCreateArgs.linkSlugs, where, selectedSpaceID)
	if err != nil {
		return err
	}

	// Build patch data using consolidated function with link-specific field enhancer
	enhancer, err := linkFieldsEnhancer(cmd)
	if err != nil {
		return err
	}
	patchJSON, err := BuildPatchDataWithPermissions(enhancer, permissionFlag)
	if err != nil {
		return err
	}

	var filterID string
	if filter != "" {
		filterID, err = parseFilterFlag(filter)
		if err != nil {
			return errors.Wrapf(err, "error parsing filter")
		}
	}

	whereSpace := linkCreateArgs.whereSpace
	if len(linkCreateArgs.destSpaces) > 0 {
		if whereSpace, err = buildWhereClauseForSpaces(linkCreateArgs.destSpaces); err != nil {
			return err
		}
	}
	var filterSpaceID string
	if linkCreateArgs.filterSpace != "" {
		if filterSpaceID, err = parseFilterFlag(linkCreateArgs.filterSpace); err != nil {
			return errors.Wrap(err, "error parsing filter-space")
		}
	}

	bulkRes, err := callBulkCreateLinks(
		effectiveWhere,
		filterID,
		patchJSON,
		linkCreateArgs.reverse,
		linkCreateArgs.fromDownstreamWhere,
		linkCreateArgs.toDownstreamWhere,
		whereSpace,
		filterSpaceID,
		allowExists,
	)
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}

	// The server picks the from-units of the copies, so their heads before the write are not
	// known, and the wait reports nothing withheld on them after it.
	return handleBulkLinkUpdateResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "create",
		fmt.Sprintf("where: %s, reverse: %v, from_downstream_where: %s, where_space: %s, filter_space: %s",
			where, linkCreateArgs.reverse, linkCreateArgs.fromDownstreamWhere, whereSpace, filterSpaceID), nil)
}

// runLinkCreateFromBackingUnits creates a link from each ConfigHub/YAML unit --where-unit,
// --filter-unit and --space select that describes one, with the unit as its backing unit.
func runLinkCreateFromBackingUnits(cmd *cobra.Command) error {
	enhancer, err := linkFieldsEnhancer(cmd)
	if err != nil {
		return err
	}
	patchJSON, err := BuildPatchDataWithPermissions(enhancer, permissionFlag)
	if err != nil {
		return err
	}
	params := &goclientnew.BulkCreateLinksParams{FromBackingUnits: fromBackingUnitsParam()}
	params.IncludeHidden = includeHiddenParam()
	if params.WhereUnit, params.FilterUnit, err = fromBackingUnitsCreateParams(selectedSpaceID); err != nil {
		return err
	}
	params.PatchExisting = patchExistingParam()
	if allowExists {
		s := "true"
		params.AllowExists = &s
	}
	params.DryRun = dryRunParam()
	var heads map[uuid.UUID]int64
	if wait && !dryRun {
		heads = selectedUnitHeads(params.WhereUnit, params.FilterUnit)
	}
	bulkRes, err := cubClientNew.BulkCreateLinksWithBodyWithResponse(ctx, params, "application/merge-patch+json",
		bytes.NewReader(patchJSON))
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}
	return handleBulkLinkUpdateResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "create",
		fmt.Sprintf("from backing units: %s", backingUnitArgs.whereUnit), heads)
}

// runLinkCreateFromRefs creates the NeedsProvides links between the Kubernetes/YAML units
// --where-unit, --filter-unit and --space select that their configuration calls for.
func runLinkCreateFromRefs(cmd *cobra.Command) error {
	enhancer, err := linkFieldsEnhancer(cmd)
	if err != nil {
		return err
	}
	patchJSON, err := BuildPatchDataWithPermissions(enhancer, permissionFlag)
	if err != nil {
		return err
	}
	fromRefs := true
	params := &goclientnew.BulkCreateLinksParams{FromRefs: &fromRefs}
	if params.WhereUnit, params.FilterUnit, err = unitSelectionParams(selectedSpaceID, "--from-refs", "create links between"); err != nil {
		return err
	}
	params.WithBackingUnits = withBackingUnitsParam()
	params.DryRun = dryRunParam()
	var heads map[uuid.UUID]int64
	if wait && !dryRun {
		heads = selectedUnitHeads(params.WhereUnit, params.FilterUnit)
	}
	bulkRes, err := cubClientNew.BulkCreateLinksWithBodyWithResponse(ctx, params, "application/merge-patch+json",
		bytes.NewReader(patchJSON))
	if cubapi.IsAPIError(err, bulkRes) {
		return cubapi.InterpretErrorGeneric(err, bulkRes)
	}
	selection := backingUnitArgs.filterUnit
	if params.WhereUnit != nil {
		selection = *params.WhereUnit
	}
	return handleBulkLinkUpdateResponse(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "create",
		fmt.Sprintf("from refs: %s", selection), heads)
}

// callBulkCreateLinks issues a BulkCreateLinks API call. Source links are
// selected via effectiveWhere/filterID; retargeting is controlled by reverse,
// the optional downstream-where expressions, or whereSpace and filterSpaceID. Used by both runBulkLinkCreate
// and the cross-space path of runBulkLinkUpdate.
func callBulkCreateLinks(
	effectiveWhere, filterID string,
	patchJSON []byte,
	reverse bool,
	fromDownstreamWhere, toDownstreamWhere, whereSpace, filterSpaceID string,
	allowExistsFlag bool,
) (*goclientnew.BulkCreateLinksResponse, error) {
	params := &goclientnew.BulkCreateLinksParams{}
	params.IncludeHidden = includeHiddenParam()
	if allowExistsFlag {
		s := "true"
		params.AllowExists = &s
	}
	if effectiveWhere != "" {
		params.Where = &effectiveWhere
	}
	if filterID != "" {
		params.Filter = &filterID
	}
	if reverse {
		rev := true
		params.Reverse = &rev
	}
	if fromDownstreamWhere != "" {
		params.FromDownstreamWhere = &fromDownstreamWhere
	}
	if toDownstreamWhere != "" {
		params.ToDownstreamWhere = &toDownstreamWhere
	}
	if whereSpace != "" {
		params.WhereSpace = &whereSpace
	}
	if filterSpaceID != "" {
		params.FilterSpace = &filterSpaceID
	}
	params.WithBackingUnits = withBackingUnitsParam()
	params.DryRun = dryRunParam()
	return cubClientNew.BulkCreateLinksWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
}
