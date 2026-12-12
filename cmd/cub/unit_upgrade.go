// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"strings"

	"github.com/spf13/cobra"
)

var unitUpgradeCmd = &cobra.Command{
	Use:   "upgrade [<unit>]",
	Short: "Merge the changes made to a unit's upstream unit since it last merged",
	Long: `Merge into a unit the changes made to its upstream unit since it last merged them. Each upstream
revision with an effect here becomes a revision of the unit, unless --squash merges them as one.
The unit's own changes are kept where the upstream did not change the same paths.

Select units with --where or --unit instead of naming one to upgrade each of them. "cub variant
promote" upgrades every unit of a space, and adds the ones the upstream space has that it does
not; "cub variant unmerged" lists what a space has yet to merge.

By default an upgrade takes everything the upstream unit has. Instead:

  --to <revision>            stops at a revision of the upstream unit, so a change still being
                             made there is left behind: a tag, changeset, change order or release,
                             or a number when one unit is upgraded
  --revisions <revisions>    takes only the revisions named, which is cherry-picking
  --change-order <slug>      takes the change order's range and records that it did

An upgrade is cleared for no guard: a path any guard holds is left as it is and reported as a
conflict, which "cub unit conflicts" can apply. The --clearance the conflict names takes it.

Examples:
` + "```" + `
  # Upgrade a unit, showing what it would change first
  cub unit upgrade --space my-space my-unit --dry-run -o mutations
  cub unit upgrade --space my-space my-unit --change-desc "Take the base's TLS settings"

  # Upgrade only as far as a changeset or a tag of the upstream unit
  cub unit upgrade --space my-space my-unit --to ChangeSet:base-space/release-42 --change-desc "Take release-42"
  cub unit upgrade --space my-space my-unit --to Tag:v1.0 --change-desc "Take v1.0"

  # Take one upstream changeset and leave the rest pending
  cub unit upgrade --space my-space my-unit --revisions ChangeSet:base-space/hotfix --change-desc "Take the hotfix"

  # Upgrade every unit of a space that has an upstream unit, as one revision each
  cub unit upgrade --space my-space --where "UpstreamRevisionNum > 0" --squash --change-desc "Take the base's changes"

  # Promote a change order to the units of a space
  cub unit upgrade --space my-space --where "UpstreamRevisionNum > 0" \
      --change-order base-space/release-42 --change-desc "Take release-42"
` + "```" + `
`,
	Args:        cobra.MaximumNArgs(1),
	Annotations: map[string]string{"OrgLevel": ""},
	RunE:        unitUpgradeCmdRun,
}

func init() {
	addUnitVerbFlags(unitUpgradeCmd, "upgrade")
	addMergeClearanceFlag(unitUpgradeCmd)
	unitUpgradeCmd.Flags().StringVar(&mergeEnd, "to", "", "revision of the upstream unit to upgrade as far as, instead of its head: a tag, changeset, change order or release, optionally with Before:, or a revision number when one unit is upgraded")
	unitUpgradeCmd.Flags().StringArrayVar(&mergeRevisions, "revisions", nil, "upstream revisions to take instead of everything pending, which is cherry-picking: a revision as --to takes one, a changeset for its revisions, or a range <from>..<to>; repeatable. The rest stay pending")
	unitUpgradeCmd.Flags().StringVar(&changeorderSlug, "change-order", "", "change order to promote: it supplies the range, and units its source does not cover are passed over")
	unitUpgradeCmd.Flags().StringVar(&priorRevisions, "prior-revisions", "", "with --change-order, what to do for a unit that has not merged as far as the change order's start: Include, Skip, Error, All or Defer. Defaults to the change order's PriorRevisions (cub help flags prior-revisions)")
	unitUpgradeCmd.Flags().BoolVar(&squashMerge, "squash", false, "merge the upstream revisions as one rebased diff in one revision, instead of one revision for each")
	unitUpgradeCmd.Flags().StringVar(&tag, "tag", "", "tag (slug, space/slug, or UUID) to put on the revision the upgrade leaves each unit at; not with --change-order, which tags the revisions it promotes")
	unitCmd.AddCommand(unitUpgradeCmd)
}

func unitUpgradeCmdRun(cmd *cobra.Command, args []string) error {
	unitArgs, _, err := splitUnitVerbArgs("upgrade", args, 0, "")
	if err != nil {
		return err
	}
	if err := checkSourceRangeFlags(len(unitArgs) == 0); err != nil {
		return err
	}
	isUpgrade = true
	isPatch = true
	object := " from its upstream unit"
	switch {
	case changeorderSlug != "":
		object = " with change order " + changeorderSlug
	case mergeEnd != "":
		object += " as far as " + mergeEnd
	case len(mergeRevisions) > 0:
		object += ", taking " + strings.Join(mergeRevisions, ", ")
	}
	unitVerb = &unitVerbOutput{name: "upgrade", object: objectText(object)}
	sourceEndFlag = "--to"
	return runUnitUpdate(unitArgs)
}
