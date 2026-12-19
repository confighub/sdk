// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"fmt"

	"github.com/cockroachdb/errors"
	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

var linkUpdateCmd = &cobra.Command{
	Use:   "update [<link slug or id> <from unit slug> <to unit slug> [<to space slug>]]",
	Short: "Update a link or multiple links",
	Long: `Update a link or multiple links using bulk operations.

Single link update:
` + "```" + `
  cub link update my-link from-unit to-unit [to-space]
` + "```" + `

Individual patch with --patch:

Update a single link using JSON merge patch. Requires --patch flag with link slug.

Examples:
` + "```" + `
  # Patch individual link with JSON
  echo '{"Labels": {"env": "prod"}}' | cub link update my-link --patch --from-stdin

  # Patch individual link with labels
  cub link update my-link --patch --label env=prod,team=backend
` + "```" + `

Bulk update with --patch:

Update multiple links at once based on search criteria. Requires --patch flag with no positional arguments.

Examples:
` + "```" + `
  # Update labels for multiple links using JSON patch
  echo '{"Labels": {"env": "prod"}}' | cub link update --patch --where "DisplayName LIKE 'app-%'" --from-stdin

  # Update labels for multiple links using --label flag
  cub link update --space my-space --patch --where "DisplayName LIKE 'app-%'" --label env=prod,team=backend

  # Update links across the organization: without --space, --where spans every space
  cub link update --patch --where "ToSpaceID = 'old-space-id'" --from-stdin

  # Update specific links by slug
  echo '{"Labels": {"updated": "true"}}' | cub link update --patch --link my-link,another-link --from-stdin
` + "```" + `

Resetting merged-revision pointers with --make-current:

--make-current sets a link's UpstreamLastMergedRevisionNum and
DownstreamLastMergedRevisionNum to the current head revisions of the units it
connects, declaring the link caught up without merging anything. Use it to repair
a link whose pointers name a revision that no longer exists, which otherwise fails
every write to that link. Because the values come from each link's own units, a
bulk --make-current patches the matched links one at a time.

On a MergeUnits or UpgradeUnit link, moving UpstreamLastMergedRevisionNum forward,
with --make-current or --upstream-last-merged-revision, merges nothing: the
upstream revisions it passes are recorded on the link as skipped, with the move as
the reason, and cub link get lists them.

Examples:
` + "```" + `
  # Repair one link
  cub link update upgrade-my-unit --space my-space --patch --make-current

  # Repair every UpgradeUnit link in a space
  cub link update --patch --space my-space --where "UpdateType = 'UpgradeUnit'" --make-current
` + "```" + `

Setting merged-revision pointers explicitly:

--upstream-last-merged-revision and --downstream-last-merged-revision set the two
pointers to values you choose, rather than to the units' heads. Use them to move a
pointer BACKWARD, which --make-current cannot do: an UpgradeUnit link whose
UpstreamLastMergedRevisionNum has run ahead of the data actually merged into the
downstream unit treats the skipped upstream changes as local overrides and silently
drops them from every later upgrade. Rewinding the pointer to the last upstream
revision that was really merged restores the merge base.

On an UpgradeUnit link the server rewrites a pointer of 0 to the corresponding
unit's head, so 0 cannot be used to mean "never merged" there. Both flags work with
and without --patch, and on cub link create. They are mutually exclusive with
--make-current and --reverse, which write the same two fields.

Examples:
` + "```" + `
  # Rewind the merge base to upstream revision 36
  cub link update upgrade-deployment --space my-space --patch --upstream-last-merged-revision 36

  # Set both pointers at once
  cub link update upgrade-deployment --space my-space --patch \
    --upstream-last-merged-revision 36 --downstream-last-merged-revision 63
` + "```" + `
`,
	Args:        cobra.MinimumNArgs(0), // Allow 0 args for bulk mode
	RunE:        linkUpdateCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

var (
	linkPatch       bool
	linkReverse     bool
	linkIdentifiers []string
)

func init() {
	addStandardUpdateFlags(linkUpdateCmd)
	addFieldEditFlags(linkUpdateCmd, "Link")
	enableUpdatePermissionFlag(linkUpdateCmd)
	enableWaitFlag(linkUpdateCmd)
	addLinkFieldFlags(linkUpdateCmd)
	linkUpdateCmd.Flags().BoolVar(&linkPatch, "patch", false, "use patch API for individual or bulk operations")
	linkUpdateCmd.Flags().BoolVar(&linkReverse, "reverse", false, "swap FromUnit and ToUnit directions (requires --patch); cross-space links are reversed by creating reversed copies and deleting the originals")
	enableWhereFlag(linkUpdateCmd)
	enableFilterFlag(linkUpdateCmd)
	linkUpdateCmd.Flags().StringSliceVar(&linkIdentifiers, "link", []string{}, "target specific links by slug or UUID for bulk patch (can be repeated or comma-separated)")
	addBackingUnitFlags(linkUpdateCmd, "Link", false, false)
	addFromBackingUnitsFlags(linkUpdateCmd, "Link", false)
	linkCmd.AddCommand(linkUpdateCmd)
	groupFlags(linkUpdateCmd, "transform", "downstream-path", "downstream-setter", "upstream-getter", "upstream-path", "transform-invocation")
	groupFlags(linkUpdateCmd, "merge", "merge-enable-subtraction", "no-merge-enable-subtraction", "squash", "no-squash", "where-mutation",
		"upstream-last-merged-revision", "downstream-last-merged-revision", "make-current")
}

// handleBulkLinkUpdateResponse waits for the Triggers of the from-Units of the Links a bulk command
// wrote, then displays the results. heads is the from-Units' head Revisions read before the write
// (unitHeads), from which the wait reports what their resolves withheld; nil when the command
// could not tell them beforehand.
func handleBulkLinkUpdateResponse(responses200 *[]goclientnew.LinkCreateOrUpdateResponse, responses207 *[]goclientnew.LinkCreateOrUpdateResponse, statusCode int, operationName, contextInfo string, heads map[uuid.UUID]int64) error {
	var responses *[]goclientnew.LinkCreateOrUpdateResponse
	if statusCode == 200 && responses200 != nil {
		responses = responses200
	} else if statusCode == 207 && responses207 != nil {
		responses = responses207
	} else {
		return fmt.Errorf("unexpected status code %d or no response data", statusCode)
	}

	if responses == nil {
		return fmt.Errorf("no response data received")
	}

	// Wait for triggers BEFORE calling the generic display function. A dry run wrote nothing.
	if wait && !dryRun {
		successfulLinks := []*goclientnew.Link{}
		for _, resp := range *responses {
			if resp.Error == nil && resp.Link != nil {
				successfulLinks = append(successfulLinks, resp.Link)
			}
		}

		// Wait for triggers on each affected unit
		var units []unitToAwait
		for _, link := range successfulLinks {
			units = append(units, unitToAwait{unitID: link.FromUnitID, spaceID: link.SpaceID, revisionNum: heads[link.FromUnitID]})
		}
		awaitUnitsTriggers(units)
	}

	// Call the generic display function
	return displayBulkGenericCreateOrUpdateResults(
		responses200, responses207, statusCode, "link", operationName, contextInfo,
		func(r *goclientnew.LinkCreateOrUpdateResponse) *goclientnew.ResponseError { return r.Error },
		func(r *goclientnew.LinkCreateOrUpdateResponse) string {
			if r.Link == nil {
				return ""
			}
			// A Link that could not be created has no ID, and the copies of one Link to several
			// Spaces share its slug, so its Space says which copy failed.
			if r.Error != nil && r.Link.LinkID == uuid.Nil && r.Link.SpaceSlug != "" {
				return fmt.Sprintf("%s in space %s", r.Link.Slug, r.Link.SpaceSlug)
			}
			return r.Link.Slug
		},
	)
}

func checkLinkConflictingArgs(cmd *cobra.Command, args []string) bool {
	// Check for bulk patch mode: no positional args
	isBulkPatchMode := len(args) == 0

	if isBulkPatchMode {
		if !linkPatch {
			failOnError(errors.New("--patch is required in bulk mode"))
		}

		// Check for mutual exclusivity between --invocation and --where flags
		if len(linkIdentifiers) > 0 && where != "" {
			failOnError(fmt.Errorf("--link and --where flags are mutually exclusive"))
		}

	} else {
		// Single update mode validation
		if linkPatch {
			// Individual patch mode: only slug required
			if len(args) != 1 {
				failOnError(errors.New("individual patch requires exactly one argument: <slug>"))
			}
		} else if len(args) < 3 || len(args) > 4 {
			failOnError(errors.New("single link update requires: <slug> <from unit> <to unit> [to space]"))
		}

		if filter != "" || where != "" || len(linkIdentifiers) > 0 {
			failOnError(errors.New("--filter, --where, and --link flags can only be used in bulk mode (without positional arguments)"))
		}
	}

	if linkReverse && !linkPatch {
		failOnError(errors.New("--reverse requires --patch"))
	}

	// --reverse swaps the From and To units, which swaps which unit each merged-revision
	// pointer refers to. --make-current computes those pointers from the current
	// direction, so the combination is ambiguous.
	if linkReverse && linkMakeCurrent {
		failOnError(errors.New("--reverse and --make-current are mutually exclusive"))
	}

	// Reversal also swaps the two pointers, so an explicit value would be ambiguous:
	// it could mean the pointer before or after the swap.
	if linkReverse && (cmd.Flags().Changed("upstream-last-merged-revision") || cmd.Flags().Changed("downstream-last-merged-revision")) {
		failOnError(errors.New("--reverse and --upstream-last-merged-revision/--downstream-last-merged-revision are mutually exclusive"))
	}

	if err := validateLinkFieldFlags(cmd); err != nil {
		failOnError(err)
	}

	// Validate label removal only works with patch
	if err := ValidateLabelRemoval(label, linkPatch); err != nil {
		failOnError(err)
	}
	// Validate delete gate removal only works with patch
	if err := ValidateDeleteGateRemoval(deleteGate, linkPatch); err != nil {
		failOnError(err)
	}

	return isBulkPatchMode
}

func runBulkLinkUpdate(cmd *cobra.Command) error {
	// Parse filter parameter
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	if !flagPopulateModelFromStdin && flagFilename == "" && len(label) == 0 && len(deleteGate) == 0 && len(permissionFlag) == 0 && !hasMetadataFlags() && !hasLinkFieldFlags(cmd) && !linkReverse &&
		!backingUnitArgs.withBackingUnits && !backingUnitArgs.fromBackingUnits {
		return fmt.Errorf("bulk patch requires one of: --from-stdin, --filename, --label, --annotation, --display-name, --hidden-reason, --set, --unset, --delete-gate, --permission, --reverse, --with-backing-units, --from-backing-units, or link field flags")
	}

	effectiveWhere, err := buildLinkBulkEffectiveWhere(linkIdentifiers, where, selectedSpaceID)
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

	if linkReverse {
		return runBulkLinkUpdateReverse(effectiveWhere, filterID, patchJSON)
	}

	if linkMakeCurrent {
		return runBulkLinkMakeCurrent(cmd, effectiveWhere, filterID)
	}

	// Build bulk patch parameters
	include := "SpaceID,FromUnitID,ToUnitID,ToSpaceID"
	params := &goclientnew.BulkPatchLinksParams{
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
	var heads map[uuid.UUID]int64
	if wait && !dryRun {
		links, err := apiListAllLinks(cubapi.NewWhere(effectiveWhere), "*", filterID)
		if err != nil {
			return err
		}
		heads = unitHeads(linkFromUnits(links))
	}
	// Call the bulk patch API
	res, err := cubClientNew.BulkPatchLinksWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
	if cubapi.IsAPIError(err, res) {
		return cubapi.InterpretErrorGeneric(err, res)
	}

	// Handle the response
	return handleBulkLinkUpdateResponse(res.JSON200, res.JSON207, res.StatusCode(), "update", effectiveWhere, heads)
}

// runBulkLinkMakeCurrent applies --make-current across every matched link.
// The pointers depend on the Units each link connects, so a single merge patch
// cannot express them; each link is patched individually and the results are
// reported together, the same way the bulk paths report theirs.
func runBulkLinkMakeCurrent(cmd *cobra.Command, effectiveWhere, filterID string) error {
	extLinks, err := apiListAllLinks(cubapi.NewWhere(effectiveWhere), "*", filterID)
	if err != nil {
		return err
	}

	var heads map[uuid.UUID]int64
	if wait && !dryRun {
		heads = unitHeads(linkFromUnits(extLinks))
	}
	responses := make([]goclientnew.LinkCreateOrUpdateResponse, 0, len(extLinks))
	anyFailed := false
	for _, el := range extLinks {
		if el.Link == nil {
			continue
		}
		link := el.Link

		// The list join supplies both Units. Fall back to fetching them if the
		// server did not expand one.
		var upstream, downstream int64
		if el.FromUnit != nil && el.ToUnit != nil {
			upstream, downstream = makeCurrentPointers(el.FromUnit, el.ToUnit)
		} else {
			var resolveErr error
			upstream, downstream, resolveErr = resolveMakeCurrentPointers(link)
			if resolveErr != nil {
				responses = append(responses, goclientnew.LinkCreateOrUpdateResponse{
					Link:  link,
					Error: &goclientnew.ResponseError{Message: resolveErr.Error()},
				})
				anyFailed = true
				continue
			}
		}

		enhancer, err := linkFieldsEnhancer(cmd)
		if err != nil {
			return err
		}
		patchData, err := BuildPatchDataWithPermissions(withMakeCurrentPointers(enhancer, upstream, downstream), permissionFlag)
		if err != nil {
			return err
		}

		res, err := cubClientNew.PatchLinkWithBodyWithResponse(
			ctx,
			link.SpaceID,
			link.LinkID,
			&goclientnew.PatchLinkParams{DryRun: dryRunParam()},
			"application/merge-patch+json",
			bytes.NewReader(patchData),
		)
		if cubapi.IsAPIError(err, res) {
			responses = append(responses, goclientnew.LinkCreateOrUpdateResponse{
				Link:  link,
				Error: &goclientnew.ResponseError{Message: cubapi.InterpretErrorGeneric(err, res).Error()},
			})
			anyFailed = true
			continue
		}
		responses = append(responses, goclientnew.LinkCreateOrUpdateResponse{Link: res.JSON200})
	}

	if len(responses) == 0 {
		if !quiet && !isAlternativeOutput() {
			tprint("No links matched")
		}
		return nil
	}

	if anyFailed {
		return handleBulkLinkUpdateResponse(nil, &responses, 207, "update", effectiveWhere, heads)
	}
	return handleBulkLinkUpdateResponse(&responses, nil, 200, "update", effectiveWhere, heads)
}

// runBulkLinkUpdateReverse handles bulk --reverse for both same-space and
// cross-space links. The server can only reverse same-space links in place
// via PATCH; cross-space links are reversed by creating reversed copies (in
// the new from-unit's space) and deleting the originals.
func runBulkLinkUpdateReverse(effectiveWhere, filterID string, patchJSON []byte) error {
	// Pre-fetch matched links so we can split same-space from cross-space and
	// drive the two paths separately. The single search call avoids surfacing
	// spurious "no links found" errors from the bulk-create endpoint when no
	// cross-space links match.
	extLinks, err := apiListAllLinks(cubapi.NewWhere(effectiveWhere), "*", filterID)
	if err != nil {
		return err
	}

	var sameSpaceIDs, crossSpaceIDs []uuid.UUID
	for _, el := range extLinks {
		if el.Link == nil {
			continue
		}
		if el.Link.SpaceID == el.Link.ToSpaceID {
			sameSpaceIDs = append(sameSpaceIDs, el.Link.LinkID)
		} else {
			crossSpaceIDs = append(crossSpaceIDs, el.Link.LinkID)
		}
	}

	if len(sameSpaceIDs) == 0 && len(crossSpaceIDs) == 0 {
		if !quiet && !isAlternativeOutput() {
			tprint("No links matched")
		}
		return nil
	}

	var firstErr error

	// Same-space subset: in-place reversal via bulk patch.
	if len(sameSpaceIDs) > 0 {
		if err := runSameSpaceLinkPatchReverse(sameSpaceIDs, patchJSON); err != nil {
			firstErr = err
		}
	}

	// Cross-space subset: copy with reverse, then delete originals whose
	// copies were created successfully.
	if len(crossSpaceIDs) > 0 {
		if err := runCrossSpaceLinkReverse(crossSpaceIDs, patchJSON); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	return firstErr
}

// runSameSpaceLinkPatchReverse reverses same-space links in place by issuing a
// BulkPatchLinks call with reverse=true scoped to the given link IDs.
func runSameSpaceLinkPatchReverse(linkIDs []uuid.UUID, patchJSON []byte) error {
	ssWhere := buildLinkIDsWhere(linkIDs)
	include := "SpaceID,FromUnitID,ToUnitID,ToSpaceID"
	rev := true
	params := &goclientnew.BulkPatchLinksParams{
		Where:   &ssWhere,
		Include: &include,
		Reverse: &rev,
	}
	params.IncludeHidden = includeHiddenParam()
	params.WithBackingUnits = withBackingUnitsParam()
	params.FromBackingUnits = fromBackingUnitsParam()
	params.DryRun = dryRunParam()
	res, err := cubClientNew.BulkPatchLinksWithBodyWithResponse(
		ctx,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchJSON),
	)
	if cubapi.IsAPIError(err, res) {
		return cubapi.InterpretErrorGeneric(err, res)
	}
	return handleBulkLinkUpdateResponse(res.JSON200, res.JSON207, res.StatusCode(), "update", ssWhere, nil)
}

// runCrossSpaceLinkReverse reverses cross-space links by creating reversed
// copies in the new from-unit's space, then deleting only those originals
// whose copies were created successfully.
func runCrossSpaceLinkReverse(linkIDs []uuid.UUID, patchJSON []byte) error {
	csWhere := buildLinkIDsWhere(linkIDs)

	createRes, err := callBulkCreateLinks(csWhere, "", patchJSON, true, "", "", "", "", false)
	if err != nil {
		return err
	}

	var firstErr error
	if err := handleBulkLinkUpdateResponse(createRes.JSON200, createRes.JSON207, createRes.StatusCode(), "create", csWhere, nil); err != nil {
		firstErr = err
	}

	// Only delete originals whose reversed copies were successfully created.
	sourceIDs := successfullyReversedSourceIDs(createRes)
	if len(sourceIDs) == 0 {
		return firstErr
	}

	delWhere := buildLinkIDsWhere(sourceIDs)

	// If wait was requested, await triggers on the reversed-copy from-units
	// (handled by handleBulkLinkUpdateResponse above) AND on the original
	// from-units that the delete will affect.
	var fromUnits []unitToAwait
	if wait && !dryRun {
		links, err := apiListAllLinks(cubapi.NewWhere(delWhere), "*", "")
		if err != nil {
			return err
		}
		fromUnits = linkFromUnits(links)
		fromUnits = atRevisions(fromUnits, unitHeads(fromUnits))
	}

	delRes, err := callBulkDeleteLinks(delWhere, "", "")
	if cubapi.IsAPIError(err, delRes) {
		return cubapi.InterpretErrorGeneric(err, delRes)
	}

	if len(fromUnits) > 0 && delRes.StatusCode() == 200 {
		awaitUnitsTriggers(fromUnits)
	}

	if err := handleBulkLinkDeleteResponse(delRes.JSON200, delRes.JSON207, delRes.StatusCode(), "delete", delWhere); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// successfullyReversedSourceIDs returns the LinkIDs of the source links whose
// reversed copies were created successfully (tracked via UpstreamLinkID on
// the new links).
func successfullyReversedSourceIDs(res *goclientnew.BulkCreateLinksResponse) []uuid.UUID {
	var responses *[]goclientnew.LinkCreateOrUpdateResponse
	switch res.StatusCode() {
	case 200:
		responses = res.JSON200
	case 207:
		responses = res.JSON207
	default:
		return nil
	}
	if responses == nil {
		return nil
	}
	var ids []uuid.UUID
	for _, r := range *responses {
		if r.Error != nil || r.Link == nil || r.Link.UpstreamLinkID == nil {
			continue
		}
		ids = append(ids, *r.Link.UpstreamLinkID)
	}
	return ids
}

func runIndividualLinkPatch(cmd *cobra.Command, linkSlug string) error {
	if !flagPopulateModelFromStdin && flagFilename == "" && len(label) == 0 && len(deleteGate) == 0 && len(permissionFlag) == 0 && !hasMetadataFlags() && !hasLinkFieldFlags(cmd) && !linkReverse {
		return fmt.Errorf("--patch requires one of: --from-stdin, --filename, --label, --annotation, --display-name, --hidden-reason, --set, --unset, --delete-gate, --permission, --reverse, or link field flags")
	}

	// Get the current link for space and link ID
	currentLinkEnvelope, err := resolveLink(linkSlug, selectedSpaceID, "*")
	if err != nil {
		return err
	}
	currentLink := currentLinkEnvelope.Link

	spaceID := currentLink.SpaceID
	linkID := currentLink.LinkID

	// Build patch data using consolidated function with link-specific field enhancer
	enhancer, err := linkFieldsEnhancer(cmd)
	if err != nil {
		return err
	}
	if linkMakeCurrent {
		upstream, downstream, err := resolveMakeCurrentPointers(currentLink)
		if err != nil {
			return err
		}
		enhancer = withMakeCurrentPointers(enhancer, upstream, downstream)
	}
	patchData, err := BuildPatchDataWithPermissions(enhancer, permissionFlag)
	if err != nil {
		return err
	}

	// Cross-space links can't be reversed in place; create a reversed copy in
	// the new from-unit's space and delete the original.
	if linkReverse && currentLink.SpaceID != currentLink.ToSpaceID {
		return runCrossSpaceLinkReverse([]uuid.UUID{linkID}, patchData)
	}

	// Call the individual patch API
	params := &goclientnew.PatchLinkParams{}
	if linkReverse {
		params.Reverse = &linkReverse
	}
	params.DryRun = dryRunParam()
	var heads map[uuid.UUID]int64
	if wait && !dryRun {
		heads = unitHeads([]unitToAwait{{unitID: currentLink.FromUnitID, spaceID: currentLink.SpaceID}})
	}
	res, err := cubClientNew.PatchLinkWithBodyWithResponse(
		ctx,
		spaceID,
		linkID,
		params,
		"application/merge-patch+json",
		bytes.NewReader(patchData),
	)
	if cubapi.IsAPIError(err, res) {
		return cubapi.InterpretErrorGeneric(err, res)
	}

	linkDetails := res.JSON200
	displayUpdateResults(linkDetails, "link", linkSlug, linkDetails.LinkID.String(), displayLinkDetails)
	if wait && !dryRun {
		awaitUnitsTriggers([]unitToAwait{{unitID: linkDetails.FromUnitID, spaceID: linkDetails.SpaceID,
			revisionNum: heads[linkDetails.FromUnitID]}})
	}
	return nil
}

func linkUpdateCmdRun(cmd *cobra.Command, args []string) error {
	isBulkPatchMode := checkLinkConflictingArgs(cmd, args)

	if isBulkPatchMode {
		return runBulkLinkUpdate(cmd)
	}

	// Single link update logic
	if len(args) < 1 {
		return fmt.Errorf("specify link slug/id for single update, or use --patch with --where/--link for bulk update")
	}
	if err := validateStdinFlags(); err != nil {
		return err
	}

	// Handle individual patch mode
	if linkPatch {
		return runIndividualLinkPatch(cmd, args[0])
	}

	// Traditional update mode requires unit arguments
	if len(args) < 3 {
		return fmt.Errorf("specify link slug/id and unit slugs for single update, or use --patch for individual patch")
	}

	currentLinkEnvelope, err := resolveLink(args[0], selectedSpaceID, "*") // get all fields for RMW
	if err != nil {
		return err
	}

	currentLink := currentLinkEnvelope.Link

	spaceID := currentLink.SpaceID
	currentLink.SpaceID = spaceID
	// Handle --from-stdin or --filename with optional --replace
	if flagPopulateModelFromStdin || flagFilename != "" {
		existingLink := currentLink
		if flagReplace {
			// Replace mode - create new entity, allow Version to be overwritten
			currentLink = new(goclientnew.Link)
			currentLink.Version = existingLink.Version
		}

		if err := populateModelFromFlags(currentLink); err != nil {
			return err
		}

		// Ensure essential fields can't be clobbered
		currentLink.OrganizationID = existingLink.OrganizationID
		currentLink.SpaceID = existingLink.SpaceID
		currentLink.LinkID = existingLink.LinkID
	}
	setDisplayNameAndHiddenReason(&currentLink.DisplayName, &currentLink.HiddenReason)
	err = setAnnotations(&currentLink.Annotations)
	if err != nil {
		return err
	}
	err = setLabels(&currentLink.Labels)
	if err != nil {
		return err
	}
	if err := setPermissions(&currentLink.Permissions); err != nil {
		return err
	}
	err = setDeleteGates(&currentLink.DeleteGates)
	if err != nil {
		return err
	}

	// If this was set from stdin, it will be overridden
	currentLink.SpaceID = spaceID

	fromUnit, err := resolveUnit(args[1], spaceID.String(), "*") // get all fields for now
	if err != nil {
		return err
	}
	fromUnitID := fromUnit.Unit.UnitID
	toUnit, err := resolveLinkToUnit(args[2:], selectedSpaceID)
	if err != nil {
		return err
	}
	toUnitID := toUnit.Unit.UnitID

	currentLink.FromUnitID = fromUnitID
	currentLink.ToUnitID = toUnitID
	currentLink.ToSpaceID = toUnit.Unit.SpaceID
	if err := setLinkFieldsOnUpdate(currentLink, cmd); err != nil {
		return err
	}

	if linkMakeCurrent {
		currentLink.UpstreamLastMergedRevisionNum, currentLink.DownstreamLastMergedRevisionNum =
			makeCurrentPointers(fromUnit.Unit, toUnit.Unit)
	}

	if err := applyFieldEdits("Link", currentLink); err != nil {
		return err
	}
	linkRes, err := cubClientNew.UpdateLinkWithResponse(ctx, spaceID, currentLink.LinkID, &goclientnew.UpdateLinkParams{DryRun: dryRunParam()}, *currentLink)
	if cubapi.IsAPIError(err, linkRes) {
		return cubapi.InterpretErrorGeneric(err, linkRes)
	}

	linkDetails := linkRes.JSON200
	displayUpdateResults(linkDetails, "link", args[0], linkDetails.LinkID.String(), displayLinkDetails)
	if wait && !dryRun {
		awaitUnitsTriggers([]unitToAwait{{unitID: fromUnitID, spaceID: spaceID, revisionNum: fromUnit.Unit.HeadRevisionNum}})
	}
	return nil
}
