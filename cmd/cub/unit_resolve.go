// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"strings"

	"github.com/spf13/cobra"
)

var unitResolveCmd = &cobra.Command{
	Use:   "resolve [<unit>] [<link>]",
	Short: "Take into a unit what the units its links point to provide",
	Long: `Resolve a unit's links: take into the unit what the units its links point to provide, as each
link's update type says. An UpgradeUnit or MergeUnits link merges the changes its target made
since the link last merged; a NeedsProvides, Insert, Upsert or TransformPaths link writes the
values or resources it takes from its target. A link with AutoUpdate resolves by itself when its
target changes; resolving it by hand does nothing when it is level with its target.

Without <link>, every link from the unit that can resolve is resolved. Otherwise <link> is a
link's slug, <space>/<slug> or UUID, or a where expression over the unit's links, such as
"UpdateType = 'MergeUnits'", which is the form to use with --where or --unit, since a link
belongs to one unit.

Select units with --where or --unit instead of naming one to resolve the links of each.

By default a resolve takes everything each link's target has. --to, --revisions and
--change-order narrow what a merging link takes, as on "cub unit upgrade".

Examples:
` + "```" + `
  # Resolve every link of a unit, showing what it would change first
  cub unit resolve --space my-space my-unit --dry-run -o mutations
  cub unit resolve --space my-space my-unit --change-desc "Take what the unit's links provide"

  # Resolve one link
  cub unit resolve --space my-space my-unit app-to-namespace --change-desc "Take the namespace"

  # Resolve the MergeUnits links of every unit in a space
  cub unit resolve --space my-space --where "Slug != ''" "UpdateType = 'MergeUnits'" \
      --change-desc "Take the shared changes"
` + "```" + `
`,
	Args:        cobra.MaximumNArgs(2),
	Annotations: map[string]string{"OrgLevel": ""},
	RunE:        unitResolveCmdRun,
}

func init() {
	addUnitVerbFlags(unitResolveCmd, "resolve")
	unitResolveCmd.Flags().StringArrayVar(&changeClearance, "clearance", nil, clearanceFlagUsage+
		". Without it, a resolve that reaches an UpgradeUnit or MergeUnits link is cleared for no guard, as a merge is, and one that reaches only other links for Override guards; a clearance given replaces that, and --clearance '' clears nothing"+clearanceHelpPointer)
	unitResolveCmd.Flags().StringVar(&mergeEnd, "to", "", "revision of each merging link's target to take changes up to, instead of its head: a tag, changeset, change order or release, optionally with Before:, or a revision number when one unit is resolved")
	unitResolveCmd.Flags().StringArrayVar(&mergeRevisions, "revisions", nil, "revisions of each merging link's target to take instead of everything pending, which is cherry-picking: a revision as --to takes one, a changeset for its revisions, or a range <from>..<to>; repeatable. The rest stay pending")
	unitResolveCmd.Flags().StringVar(&changeorderSlug, "change-order", "", "change order to promote: it supplies the range, and units its source does not cover are passed over")
	unitResolveCmd.Flags().StringVar(&priorRevisions, "prior-revisions", "", "with --change-order, what to do for a unit that has not merged as far as the change order's start: Include, Skip, Error, All or Defer. Defaults to the change order's PriorRevisions (cub help flags prior-revisions)")
	unitResolveCmd.Flags().BoolVar(&squashMerge, "squash", false, "merge each link's revisions as one rebased diff in one revision, instead of one revision for each")
	unitResolveCmd.Flags().StringVar(&tag, "tag", "", "tag (slug, space/slug, or UUID) to put on the revision the resolve leaves each unit at; not with --change-order, which tags the revisions it promotes")
	unitCmd.AddCommand(unitResolveCmd)
}

func unitResolveCmdRun(cmd *cobra.Command, args []string) error {
	var unitArgs []string
	link := ""
	if unitsSelected() {
		if len(args) > 1 {
			return errors.New("with --where, --unit or --filter selecting the units, give only the link to resolve, if any")
		}
		if len(args) == 1 {
			link = args[0]
		}
	} else {
		if len(args) == 0 {
			return errors.New("name the unit to resolve, or select units with --where, --unit or --filter")
		}
		unitArgs = args[:1]
		if len(args) == 2 {
			link = args[1]
		}
	}
	if err := checkSourceRangeFlags(len(unitArgs) == 0); err != nil {
		return err
	}
	resolve = resolveLinkSelector(link)
	isPatch = true
	sourceEndFlag = "--to"
	unitVerb = &unitVerbOutput{name: "resolve", object: objectText(resolveObjectText(link, resolve))}
	return runUnitUpdate(unitArgs)
}

// resolveLinkSelector is the --resolve value that selects the links the link argument names: every
// link that can resolve when it is empty or *, a where expression over them, or one link.
func resolveLinkSelector(link string) string {
	switch {
	case link == "" || link == "*":
		return "Link:*"
	case strings.HasPrefix(link, "Link:"):
		return link
	case looksLikeWhereExpression(link):
		return "Link:" + link
	default:
		return link
	}
}

// resolveObjectText names the links a resolve resolved, in a sentence about the unit.
func resolveObjectText(link, selector string) string {
	switch {
	case selector == "Link:*":
		return " over its links"
	case looksLikeWhereExpression(strings.TrimPrefix(selector, "Link:")):
		return " over its links where " + strings.TrimPrefix(selector, "Link:")
	default:
		return " over link " + strings.TrimPrefix(link, "Link:")
	}
}
