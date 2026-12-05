// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/confighub/sdk/cubutil/blame"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

var releaseChangesCmd = &cobra.Command{
	Use:         "changes <variant> [release-num | release-id]",
	Short:       "List what a release ships",
	Args:        cobra.RangeArgs(1, 2),
	Annotations: map[string]string{"OrgLevel": ""},
	Long: getCommandHelp(`List what a Release ships: each unit whose bundled revision differs from the
previous Release of the same Target, with the revisions in between and the descriptions recorded
when each change was made, the change sets they belong to, and the change order the Release was
published for. A Release has no description of its own; this is it.

<variant> is the Space the Release bundles, named as <component>/<variant>, or by the Space's slug
or ID. The Release is its newest published one unless named by number or ID. It is compared with
the latest earlier published Release of the same Target, or with --since, an earlier Release, to
collect what a Target receives across several Releases, as one that skips Releases does.

The output leads with the change order and change sets and their descriptions, then lists each
unit as Added, Changed, Emptied (its resources are deleted from the Target) or Removed, with its
revisions. A revision that merged from upstream -- an upgrade or a promotion -- lists the upstream
revisions it brought in, up to --upstream-depth units up. Revisions written by Triggers and Link
resolves are folded into a count, consecutive revisions with the same description into one line,
and a revision without a description says so. Units and upstream revisions you cannot view are
counted, not listed.

`+"`cub release publish --dry-run --include-changes`"+` prints the same for the Release a publish would make.

Examples:
`+"```"+`
  # What the newest release of a variant ships
  cub release changes web/prod

  # What release 42 ships, compared with release 39
  cub release changes web/prod 42 --since 39

  # The report as JSON
  cub release changes web/prod -o json
`+"```"+`
`, `Show this, or the output of `+"`cub release publish <variant> --dry-run --include-changes`"+`, to the user before asking to publish: it is what the Release would ship and why, in the words recorded with each change. A revision listed with no description is a change nobody described.`),
	RunE: releaseChangesCmdRun,
}

var releaseChangesArgs struct {
	since         string
	noUpstream    bool
	upstreamDepth int
}

func init() {
	addStandardDisplayFlags(releaseChangesCmd)
	releaseChangesCmd.Flags().StringVar(&releaseChangesArgs.since, "since", "",
		"compare with this earlier release, by number or ID, rather than the previous release of the same target")
	releaseChangesCmd.Flags().BoolVar(&releaseChangesArgs.noUpstream, "no-upstream", false,
		"name each merge's upstream unit and revisions without listing them")
	releaseChangesCmd.Flags().IntVar(&releaseChangesArgs.upstreamDepth, "upstream-depth", blame.MaxUpstreamDepth,
		"how many upstream units to follow a merge into")
	releaseCmd.AddCommand(releaseChangesCmd)
}

func releaseChangesCmdRun(cmd *cobra.Command, args []string) error {
	space, err := resolveVariantOrSpace(args[0], "SpaceID,Slug")
	if err != nil {
		return err
	}
	spaceID := space.Space.SpaceID.String()
	var releaseID uuid.UUID
	if len(args) == 2 {
		if releaseID, err = resolveReleaseIDIn(spaceID, args[1]); err != nil {
			return fmt.Errorf("invalid release %q: %w", args[1], err)
		}
	} else if releaseID, err = latestPublishedReleaseID(spaceID); err != nil {
		return err
	}
	params := &goclientnew.GetReleaseChangesParams{}
	if releaseChangesArgs.since != "" {
		since, err := resolveReleaseIDIn(spaceID, releaseChangesArgs.since)
		if err != nil {
			return fmt.Errorf("invalid --since %q: %w", releaseChangesArgs.since, err)
		}
		params.Since = &since
	}
	params.Upstream, params.UpstreamDepth = releaseChangesUpstreamParams(cmd)

	res, err := cubClientNew.GetReleaseChangesWithResponse(ctx, space.Space.SpaceID, releaseID, params)
	if cubapi.IsAPIError(err, res) {
		return cubapi.InterpretErrorGeneric(err, res)
	}
	if !quiet && !isAlternativeOutput() {
		displayReleaseChanges(res.JSON200, space.Space.Slug)
		return nil
	}
	renderPayload(res.JSON200)
	return nil
}

// releaseChangesUpstreamParams are --no-upstream and --upstream-depth as the API takes them, sent
// only when given.
func releaseChangesUpstreamParams(cmd *cobra.Command) (*bool, *int) {
	var upstream *bool
	var depth *int
	if releaseChangesArgs.noUpstream {
		no := false
		upstream = &no
	}
	if flag := cmd.Flags().Lookup("upstream-depth"); flag != nil && flag.Changed {
		depth = &releaseChangesArgs.upstreamDepth
	}
	return upstream, depth
}

// latestPublishedReleaseID is the ID of the Space's newest published Release.
func latestPublishedReleaseID(spaceID string) (uuid.UUID, error) {
	releases, err := apiListReleases(spaceID, "Published = true", "ReleaseID,ReleaseNum", "", "")
	if err != nil {
		return uuid.Nil, err
	}
	var latest *goclientnew.Release
	for _, er := range releases {
		if er.Release != nil && (latest == nil || er.Release.ReleaseNum > latest.ReleaseNum) {
			latest = er.Release
		}
	}
	if latest == nil {
		return uuid.Nil, fmt.Errorf("no published release in space %s", releaseSpaceName(spaceID))
	}
	return latest.ReleaseID, nil
}

// displayReleaseChanges prints what a Release ships: its ChangeOrder and ChangeSets first, then
// each Unit's Revisions.
func displayReleaseChanges(report *goclientnew.ReleaseChanges, spaceSlug string) {
	if report == nil || report.Release == nil {
		return
	}
	names := report.Names
	release := report.Release
	target := ""
	if release.TargetID != nil {
		target = fmt.Sprintf(" to target %s", nameOr(names, release.TargetID.String()))
	}
	if report.PreviousRelease != nil {
		tprint("Release %d of %s%s, since release %d:", release.ReleaseNum, spaceSlug, target, report.PreviousRelease.ReleaseNum)
	} else {
		tprint("Release %d of %s%s, the first of the target:", release.ReleaseNum, spaceSlug, target)
	}

	changeSets := map[string]string{}
	for _, co := range report.ChangeOrders {
		tprint("ChangeOrder %s: %s", prefixedSlug(names[co.SpaceID.String()], co.Slug), describedOr(co.Description))
	}
	for _, cs := range report.ChangeSets {
		slug := prefixedSlug(names[cs.SpaceID.String()], cs.Slug)
		changeSets[cs.ChangeSetID.String()] = slug
		tprint("ChangeSet %s: %s", slug, describedOr(cs.Description))
	}

	if len(report.Units) == 0 && report.HiddenUnits == 0 && report.UnnamedDeletedUnits == 0 {
		tprintRaw("No unit changed.")
		return
	}
	for _, unit := range report.Units {
		line := string(unit.Change) + " " + prefixedSlug(spaceSlug, unit.UnitSlug)
		if span := releaseUnitSpan(unit); span != "" && unit.Change == "Added" {
			line += " " + span
		} else if span != "" {
			line += ", " + span
		}
		if unit.UnitID == uuid.Nil {
			line += ", since deleted"
		}
		if len(unit.Revisions) > 0 {
			line += ":"
		}
		tprintRaw(line)
		displayReleaseRevisions(unit.Revisions, names, changeSets, "  ")
	}
	if report.HiddenUnits > 0 {
		tprint("%d more unit(s) you cannot view changed.", report.HiddenUnits)
	}
	if report.UnnamedDeletedUnits > 0 {
		tprint("%d more unit(s) since deleted changed, which the releases' bundles do not name apart.", report.UnnamedDeletedUnits)
	}
}

// releaseUnitSpan says which Revisions a Unit's change spans, as far as the report knows them: a
// Unit since deleted may not say.
func releaseUnitSpan(unit goclientnew.ReleaseUnitChange) string {
	from, to := unit.FromRevisionNum, unit.ToRevisionNum
	switch {
	case unit.Change == "Added" && to > 0:
		return fmt.Sprintf("at revision %d", to)
	case unit.Change == "Removed" && from > 0:
		return fmt.Sprintf("last released at revision %d", from)
	case from > 0 && to > 0:
		return fmt.Sprintf("revisions %d to %d", from, to)
	}
	return ""
}

// displayReleaseRevisions prints Revisions oldest first, folding automated ones into a count and
// consecutive ones with the same description into one line.
func displayReleaseRevisions(revisions []goclientnew.ReleaseRevision, names, changeSets map[string]string, indent string) {
	automated := map[string]int{}
	var automatedCount int
	for i := 0; i < len(revisions); i++ {
		revision := revisions[i]
		if revision.Automated && len(revision.Upstream) == 0 {
			automated[revision.Source]++
			automatedCount++
			continue
		}
		// Consecutive revisions with the same description by the same author, none of which
		// merged, are one change made in steps.
		last := i
		for last+1 < len(revisions) && len(revision.Upstream) == 0 && sameReleaseChange(revision, revisions[last+1]) {
			last++
		}
		nums := fmt.Sprintf("r%d", revision.RevisionNum)
		if last > i {
			nums = fmt.Sprintf("r%d-%d", revision.RevisionNum, revisions[last].RevisionNum)
		}
		line := fmt.Sprintf("%s%-8s %s  %s", indent, nums, releaseRevisionAuthor(revision, names), releaseRevisionDescription(revision))
		if revision.ChangeSetID != nil {
			line += fmt.Sprintf("  [changeset %s]", nameOr(changeSets, revision.ChangeSetID.String()))
		}
		tprintRaw(line)
		for _, upstream := range revision.Upstream {
			displayReleaseUpstream(revision, upstream, names, changeSets, indent+"    ")
		}
		i = last
	}
	if automatedCount > 0 {
		sources := make([]string, 0, len(automated))
		for source := range automated {
			sources = append(sources, source)
		}
		slices.Sort(sources)
		tprint("%s%d automated revision(s): %s", indent, automatedCount, strings.Join(sources, ", "))
	}
}

// displayReleaseUpstream prints what one merge brought in. A promotion replays each upstream
// Revision as one of its own whose description quotes the upstream one, so an upstream Revision
// that says only that is folded into the line naming where it came from.
func displayReleaseUpstream(merging goclientnew.ReleaseRevision, upstream goclientnew.ReleaseUpstreamChange,
	names, changeSets map[string]string, indent string) {
	unit := nameOr(names, upstream.UnitID.String())
	switch {
	case len(upstream.Revisions) == 1 && len(upstream.Revisions[0].Upstream) == 0 &&
		upstream.Revisions[0].Description != "" && strings.Contains(merging.Description, upstream.Revisions[0].Description):
		tprint("%sfrom %s revision %d by %s", indent, unit, upstream.ToRevisionNum,
			releaseRevisionAuthor(upstream.Revisions[0], names))
	case upstream.FromRevisionNum == 0:
		tprint("%scloned from %s at revision %d", indent, unit, upstream.ToRevisionNum)
	case upstream.HiddenRevisions > 0:
		tprint("%sfrom %s, revisions %d to %d: %d revision(s) you cannot view", indent, unit,
			upstream.FromRevisionNum, upstream.ToRevisionNum, upstream.HiddenRevisions)
	case len(upstream.Revisions) == 0:
		tprint("%sfrom %s, revisions %d to %d", indent, unit, upstream.FromRevisionNum, upstream.ToRevisionNum)
	default:
		tprint("%sfrom %s, revisions %d to %d:", indent, unit, upstream.FromRevisionNum, upstream.ToRevisionNum)
		displayReleaseRevisions(upstream.Revisions, names, changeSets, indent+"  ")
	}
}

// sameReleaseChange reports whether next continues revision's change: the same description, by
// the same user and agent, in the same ChangeSet, not merging.
func sameReleaseChange(revision, next goclientnew.ReleaseRevision) bool {
	return !next.Automated && len(next.Upstream) == 0 && next.Description == revision.Description &&
		next.UserID == revision.UserID && cubapi.AgentMark(next.UserAgent) == cubapi.AgentMark(revision.UserAgent) &&
		equalOptionalUUID(next.ChangeSetID, revision.ChangeSetID)
}

func equalOptionalUUID(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// releaseRevisionAuthor names who made a Revision, and the agent that made it for them.
func releaseRevisionAuthor(revision goclientnew.ReleaseRevision, names map[string]string) string {
	author := "automation"
	if revision.UserID != uuid.Nil {
		author = nameOr(names, revision.UserID.String())
	}
	if mark := cubapi.AgentMark(revision.UserAgent); mark != "" {
		author += " " + mark
	}
	return author
}

// releaseRevisionDescription is a Revision's description, or, for one made without a description,
// says so, followed by what the server recorded in its place when that says more than the Source.
func releaseRevisionDescription(revision goclientnew.ReleaseRevision) string {
	description := strings.TrimSpace(revision.Description)
	if !revision.Undescribed {
		return describedOr(description)
	}
	if description == "" || description == revision.Source {
		return "(no description)"
	}
	return "(no description) " + description
}

func describedOr(description string) string {
	if strings.TrimSpace(description) == "" {
		return "(no description)"
	}
	return description
}

func nameOr(names map[string]string, id string) string {
	if name, ok := names[id]; ok && name != "" {
		return name
	}
	return id
}
