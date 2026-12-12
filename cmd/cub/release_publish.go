// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"strings"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

var releasePublishCmd = &cobra.Command{
	Use:         "publish <variant>",
	Short:       "Publish a release",
	Args:        cobra.ExactArgs(1),
	Annotations: map[string]string{"OrgLevel": ""},
	Long: `Publish a Release for the Space's release Target, bundling the Units in <variant> that are not Unreleasable.

<variant> is the Space whose Units are bundled (and becomes the Release's
Space), named as <component>/<variant>, or by the Space's slug or ID. The
consuming Target is the Space's ReleaseTargetID, set with --release-target on ` + "`cub space create`" + ` or ` + "`cub space update`" + `.

By default each bundled Unit is captured at its head Revision, except a Unit
whose head is partway through a ChangeSet: one still open, or one that closed
while the Unit was still in it. Such a Unit is captured at the Revision before
the ChangeSet, so no Release publishes part of a change, and the rest of the
Space can be released while one is in progress. The output names each Unit held
back. A Unit created inside such a ChangeSet has nothing from before it, and is
left out of the Release, and listed as skipped, when it has never been released.

Pass --revision to instead pin each Unit to the highest-numbered Revision
carrying a Tag. A Unit
the Tag marks no Revision of is left out of the Release, and listed as skipped,
when it has never been released; once a Unit has been released, the Tag has to
mark one of its Revisions, since leaving it out would delete it from the Target.

Each Unit's Revision is selected by Tag, so what --revision names has to come
down to one Tag. A Tag does; so do the boundaries of a ChangeSet and a
ChangeOrder, which is how a whole change is released rather than a Revision
number that means something different in every Unit:

  --revision <slug> | Tag:<slug>          the Revision that Tag marks
  --revision ChangeSet:<slug>             where a Closed ChangeSet ended
  --revision Before:ChangeSet:<slug>      the state it started from
  --revision ChangeOrder:<slug>           the change order's release tag
  --revision Before:ChangeOrder:<slug>    the state before it

Each of them is refused for a Unit released since at a later Revision, since a
Release never rolls a Unit back (below).

A ChangeOrder's release tag marks every releasable Unit of each Space the change
is in, at the state the change left it in, and follows what resolving Links
within the Space writes after the promotion. Publishing by ChangeOrder publishes
for that ChangeOrder: its release prerequisites are checked against what is
bundled, and its stage is advanced. Move the release tag to adopt a later
Revision of a Unit before releasing with "cub unit tag --move". Where a Unit has
been released past the Revision the release tag marks, as when another change
order promoted into the Space after this one was released first, publishing
moves the release tag up to the released Revision, so that the Release carries
the other change rather than rolling it back.

A Release never rolls a Unit back: publishing is refused when the Revision it
would bundle for a Unit is older than the Unit's LastReleasedRevisionNum. To
roll back, restore the earlier configuration as a new Revision, with
"cub unit update --patch --restore Before:ChangeOrder:<slug>", and publish that.

A Release of a ChangeOrder can carry revisions from before the change: a unit's
revisions after its last released one, up to where the change starts, which an
earlier change promoted on from this Space without releasing it here.
--prior-revisions Error refuses such a Release, naming them and the change
orders they belong to; Include releases them, and is the default unless the change
order's ReleasePriorRevisions says Error.

--dry-run publishes in a transaction that is rolled back, reporting the Release
that would be published or why it would be refused.

--include-changes also lists what the Release ships, or with --dry-run would ship,
as ` + "`cub release changes`" + ` does for a published one: the units it changes and
the revisions in between, with their descriptions.

Publishing changes what the release Target's cluster runs, so it requires
TargetEditChildren permission on <variant>'s Space, and no permission on the
release Target: Use on it was required to make it the Space's release Target.
Without --revision, publishing also creates a Tag recording what the Release
bundles, which requires CreateChildren on the Space. Publishing a ChangeOrder
also requires Use on the ChangeOrder.

A publish is refused when a bundled Unit has outstanding ValidationErrors on the
Revision it would bundle, or when a Revision --revision names is part of a ChangeSet
that has not closed or is not where the ChangeSet ended. It is also refused when the Component
requires a ChangeWorkflow and the Release is not of a ChangeOrder that has one. --dry-run
reports why.

Release triggers -- triggers with the Release event, selected by the Space or by its
release Target -- check what the Release bundles as a whole: each runs its validating
functions once over the documents of the bundled Units it selects. One that fails
refuses the Release, naming what it found, unless it is a --warn trigger, whose
findings are recorded on the Release ("cub release get"). A Release trigger runs on its
channel's client when it names a channel, such as a policy engine's function bot. If no
client holds the channel, or none answers in time, the Release is refused rather than
published unchecked, and publishing again once the client is back succeeds; a --warn
trigger that could not run instead records that as a warning on the Release.

A revision number, a Revision ID and the named revisions each pick out a
Revision of one Unit, so they are not accepted. A slug is looked up in
<variant>'s Space, unless qualified as space/slug: a ChangeOrder usually resides
in the Component's base Space, so it is named as ChangeOrder:<base-space>/<slug>.

--label, --annotation and --delete-gate set the Release's metadata at publish
time; ` + "`cub release update`" + ` can change it afterwards. The bundled content
itself is fixed once published, and so is --bundle-base-name: the release's OCI
manifest records the name, so it can only be set here.

Publishing a Space that is unchanged since its latest published Release succeeds
without creating a Release, and reports "No change".

Publishing puts the Released delete gate on each Unit the Release bundles with
configuration, and takes it off each Unit it bundles empty. The gate refuses the
Unit's delete and its archive, so a Unit whose resources are released is emptied
and released again first, and the Revisions earlier Releases bundled are kept for
` + "`cub variant diff <variant> Release:<number>`" + ` to compare with.

A GitOps controller that prunes deletes what a Unit deployed once a Release no longer
carries its configuration: the Unit has been emptied, deleted or made Unreleasable. So a
deployment is taken down by emptying every Unit ("cub unit update --empty"), or making
each Unreleasable, and publishing; the Release may bundle no Units at all. A Release
that leaves an Unreleasable Unit out takes its Released gate off too.

A Unit's DestroyGates refuse a Release that would remove what the latest Release
deployed of it: one that bundles it empty, or leaves it out because it is Unreleasable
or has moved to another Space. The dry run is refused the same way. Deleting and
archiving the Unit are refused by its DeleteGates instead, the Released gate among
them. "cub variant diff <variant>
Release:<number>" shows what the Space holds now against what a Release bundled.

Examples:
` + "```" + `
  cub release publish my-space

  # See what would be released, and which Units an open ChangeSet holds back
  cub release publish --dry-run my-space

  # Bundle each Unit at the Revision tagged "v1.2.0"
  cub release publish --revision v1.2.0 my-space

  # Bundle each Unit at the Revision a closed ChangeSet ended on
  cub release publish --revision ChangeSet:rollout-42 my-space

  # Release a change order, after checking what would be released
  cub release publish --revision ChangeOrder:bump-base-image --dry-run my-space
  cub release publish --revision ChangeOrder:bump-base-image my-space

  # Roll a released change order back: restore what preceded it, and release that
  cub unit update --patch --space my-space --restore Before:ChangeOrder:bump-base-image
  cub release publish my-space

  # Take a deployment down: empty every Unit, compare with Release 7, and publish
  cub unit update --space my-space --patch --where "Slug != ''" --empty --change-desc "Empty every unit in my-space"
  cub variant diff my-space Release:7
  cub release publish my-space

  # Publish with metadata, and a gate that blocks deleting the Release
  cub release publish --label env=prod --annotation ticket=OPS-1234 my-space
  cub release publish --delete-gate retention/30-days my-space
` + "```" + `
`,
	RunE: releasePublishCmdRun,
}

var (
	releasePublishRevision       string
	releasePublishBundleBaseName string
	releasePublishDryRun         bool
	releasePublishIncludeChanges bool
	releasePublishPrior          string
)

func init() {
	addStandardDisplayFlags(releasePublishCmd)
	enableLabelFlag(releasePublishCmd)
	enableAnnotationFlag(releasePublishCmd)
	enableDeleteGateFlag(releasePublishCmd)
	enableCreatePermissionFlag(releasePublishCmd)
	releasePublishCmd.Flags().StringVar(&releasePublishRevision, "revision", "", "Which tagged Revision to bundle for each Unit, as a Tag (slug, Tag:slug, space/slug or Tag ID) or as a ChangeSet:slug or ChangeOrder:slug boundary, optionally prefixed with Before:. ChangeOrder:<slug> is how a Release is published for a ChangeOrder: it records the ChangeOrder on the Release and advances the ChangeOrder's Stage. A slug is looked up in <variant>'s Space; name one in another Space, such as a ChangeOrder in the base Space, as space/slug, or give its ID. A Unit without a matching tagged Revision is skipped if it has never been released, and refused otherwise.")
	releasePublishCmd.Flags().StringVar(&releasePublishPrior, "prior-revisions", "", "with --revision ChangeOrder:<slug>, what to do with a unit's revisions from before the change -- after its last released revision, up to where the change starts: Include releases them; Error refuses, naming them and the change orders they belong to. Defaults to the change order's ReleasePriorRevisions")
	releasePublishCmd.Flags().BoolVar(&releasePublishDryRun, "dry-run", false, "publish in a transaction that is rolled back: report the release that would be published, or why it would be refused, including a change order's release prerequisites, and publish nothing")
	releasePublishCmd.Flags().BoolVar(&releasePublishIncludeChanges, "include-changes", false, "also report what the release ships, or with --dry-run would ship, as cub release changes lists it; returned as Changes in structured output (-o json, -o yaml, -o jq=...)")
	releasePublishCmd.Flags().StringVar(&releasePublishBundleBaseName, "bundle-base-name", "", "base filename for the release's stored bundle, without the .tar.gz suffix; defaults to the bundled Unit's slug for a single-Unit release and to the Space's slug otherwise")
	releaseCmd.AddCommand(releasePublishCmd)
}

func releasePublishCmdRun(cmd *cobra.Command, args []string) error {
	// args[0] is a variant, as <component>/<variant> or by its space slug or ID; resolve it to the
	// Space whose Units are bundled. The consuming Target is the Space's
	// ReleaseTargetID, resolved server-side.
	space, err := resolveVariantOrSpace(args[0], "SpaceID,Slug")
	if err != nil {
		return err
	}

	body := goclientnew.PublishReleaseJSONRequestBody{
		// Publishing is the only point at which the bundle can be named: the name
		// goes into the release's OCI manifest and is read-only afterwards.
		BundleBaseName: releasePublishBundleBaseName,
	}

	if err := setLabels(&body.Labels); err != nil {
		return err
	}
	if err := setAnnotations(&body.Annotations); err != nil {
		return err
	}
	if err := setDeleteGates(&body.DeleteGates); err != nil {
		return err
	}
	if err := setPermissions(&body.Permissions); err != nil {
		return err
	}

	// A Release records a TagID, so the CLI resolves --revision the whole way to a Tag rather
	// than handing the server a specification to resolve per Unit as the other revision flags
	// do. Revision numbers and Revision IDs have no Tag to become, and are refused.
	if releasePublishRevision != "" {
		formatted, _, err := parseSelectedRevisionParameterIn(space.Space.SpaceID.String(), releasePublishRevision, resolveToTag, 0)
		if err != nil {
			return fmt.Errorf("invalid --revision value: %w", err)
		}
		tagID, err := uuid.Parse(strings.TrimPrefix(formatted, "Tag:"))
		if err != nil {
			return err
		}
		body.TagID = &tagID

		// A Release of a ChangeOrder is published for that ChangeOrder, which the server records
		// on the Release and advances in the same transaction, and at its release tag, which the
		// server supplies: only the ChangeOrder is sent. The state before it is not the change,
		// so Before:ChangeOrder: names none and is sent as the Tag it resolves to.
		if identifier, ok := strings.CutPrefix(releasePublishRevision, "ChangeOrder:"); ok {
			// Looked up in the Space the boundary Tag above was, so that the two lookups cannot
			// find different ChangeOrders.
			changeOrder, err := resolveChangeOrder(identifier, space.Space.SpaceID.String(), "ChangeOrderID")
			if err != nil {
				return fmt.Errorf("failed to get change order: %w", err)
			}
			body.ChangeOrderID = &changeOrder.ChangeOrder.ChangeOrderID
			body.TagID = nil
		}
	}

	body.DryRun = releasePublishDryRun
	body.PriorRevisions = goclientnew.ReleasePublishRequestPriorRevisions(releasePublishPrior)

	var params *goclientnew.PublishReleaseParams
	if releasePublishIncludeChanges {
		include := releaseIncludeChanges
		params = &goclientnew.PublishReleaseParams{Include: &include}
	}
	res, err := cubClientNew.PublishReleaseWithResponse(ctx, space.Space.SpaceID, params, body)
	if cubapi.IsAPIError(err, res) {
		// A refusal carries the release gates evaluated; a structured output shows them.
		if err == nil && res.JSON422 != nil && isAlternativeOutput() {
			renderPayload(res.JSON422)
		}
		return cubapi.InterpretErrorGeneric(err, res)
	}
	if releasePublishDryRun && res.JSON200.Message == "" {
		if !quiet && !isAlternativeOutput() {
			tprint("Dry run: nothing was published. The release would be:")
			displayReleaseDetails(res.JSON200.Release)
			displayReleaseHeldBack(res.JSON200.HeldBack)
			if res.JSON200.Changes != nil {
				tprintRaw("")
				displayReleaseChanges(res.JSON200.Changes, space.Space.Slug)
			}
			return nil
		}
		renderPayload(res.JSON200)
		return nil
	}

	// A Space unchanged since its latest Release publishes nothing: the response
	// carries that latest Release and a Message saying so.
	release := res.JSON200.Release
	if res.JSON200.Message != "" {
		if !quiet && !isAlternativeOutput() {
			tprint("No change: %s", res.JSON200.Message)
			displayReleaseHeldBack(res.JSON200.HeldBack)
		}
		renderPayload(res.JSON200)
		return nil
	}
	displayCreateResults(release, "release", release.ReleaseID.String(), release.ReleaseID.String(), displayReleaseDetails)
	if !quiet && !isAlternativeOutput() {
		displayReleaseHeldBack(res.JSON200.HeldBack)
		if res.JSON200.Changes != nil {
			tprintRaw("")
			displayReleaseChanges(res.JSON200.Changes, space.Space.Slug)
		}
	}

	// A variant deployed to a `cub cluster up --controller sveltos` or `flux`
	// cluster has its Unit in the apps Space released now, if it was added when
	// the variant had no Release.
	return publishVariantClusterUnit(cmd.OutOrStdout(), space.Space.SpaceID)
}

// releaseIncludeChanges asks a publish for what the Release ships.
const releaseIncludeChanges = "Changes"

// displayReleaseHeldBack names the Units a publish bundled short of their head, because the head is
// partway through a ChangeSet, and the Revision it bundled instead.
func displayReleaseHeldBack(heldBack []goclientnew.ReleaseHeldBackUnit) {
	for _, unit := range heldBack {
		tprint("Held back unit %s at revision %d: its head, revision %d, is partway through changeset %s",
			unit.UnitSlug, unit.RevisionNum, unit.HeadRevisionNum, unit.ChangeSetSlug)
	}
}
