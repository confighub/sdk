// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
)

var unitMergeCmd = &cobra.Command{
	Use:   "merge [<unit>] <source> --base <revision> [--end <revision>]",
	Short: "Merge into a unit the changes another unit made between two of its revisions",
	Long: `Merge into a unit the changes another unit, the source, made after its revision --base up to and
including its revision --end, which is its head by default. This is a three-way merge: the unit's
own changes are kept where the source did not change the same paths. Each source revision with an
effect here becomes a revision of the unit, unless --squash merges them as one.

A unit merges from its upstream unit with "cub unit upgrade", which knows where it last merged,
and from the units its links point to with "cub unit resolve". Merge is for a source it has no
link to, or a range of its own choosing.

--base and --end take a revision as "cub unit restore" does: a number, a delta from the source's
head (as --base=-2), Tag:<tag>, ChangeSet:<changeset>, ChangeOrder:<changeorder>, Release:<number>,
Revision:<uuid>, LastReleasedRevisionNum or HeadRevisionNum, any of them with Before:. The source
Self is the unit's own history; "cub unit revert" takes a change back that way.

Select units with --where or --unit instead of naming one to merge the same source into each.

A merge is cleared for no guard: a path any guard holds is left as it is and reported as a
conflict, which "cub unit conflicts" can apply. --where-mutation and --filter-mutation keep the
merge off the paths of the unit's own changes they select.

Examples:
` + "```" + `
  # Merge what another unit changed since a tag, showing what it would change first
  cub unit merge --space my-space my-unit shared/base --base Tag:v1.0 --dry-run -o mutations
  cub unit merge --space my-space my-unit shared/base --base Tag:v1.0 --change-desc "Take base changes since v1.0"

  # Merge a changeset of the source, as one revision
  cub unit merge --space my-space my-unit shared/base --base Before:ChangeSet:shared/tls \
      --end ChangeSet:shared/tls --squash --change-desc "Take the TLS changes"

  # Keep the merge off the paths the unit's own set-replicas changes wrote
  cub unit merge --space my-space my-unit shared/base --base 3 \
      --where-mutation "FunctionName = 'set-replicas'" --change-desc "Take base changes, keep replicas"
` + "```" + `
`,
	Args:        cobra.RangeArgs(1, 2),
	Annotations: map[string]string{"OrgLevel": ""},
	RunE:        unitMergeCmdRun,
}

func init() {
	addUnitVerbFlags(unitMergeCmd, "merge into")
	addMergeClearanceFlag(unitMergeCmd)
	unitMergeCmd.Flags().StringVar(&mergeBase, "base", "", "revision of the source the merge takes the changes after (required)")
	unitMergeCmd.Flags().StringVar(&mergeEnd, "end", "", "revision of the source the merge takes the changes up to and including; its head by default")
	unitMergeCmd.Flags().BoolVar(&squashMerge, "squash", false, "merge the source revisions as one rebased diff in one revision, instead of one revision for each")
	unitMergeCmd.Flags().StringVar(&whereMutation, "where-mutation", "", "where expression selecting the unit's own mutations whose paths the merge must not overwrite, on top of its guards")
	unitMergeCmd.Flags().StringVar(&filterMutation, "filter-mutation", "", "filter selecting the unit's own mutations whose paths the merge must not overwrite, on top of its guards")
	unitMergeCmd.Flags().StringVar(&tag, "tag", "", "tag (slug, space/slug, or UUID) to put on the revision the merge leaves each unit at")
	unitCmd.AddCommand(unitMergeCmd)
}

func unitMergeCmdRun(cmd *cobra.Command, args []string) error {
	unitArgs, operands, err := splitUnitVerbArgs("merge into", args, 1, "source unit")
	if err != nil {
		return err
	}
	if mergeBase == "" {
		return errors.New("--base is required: the merge takes the changes the source made after it")
	}
	if mergeEnd == "" {
		mergeEnd = "HeadRevisionNum"
	}
	mergeSource = operands[0]
	isPatch = true
	unitVerb = &unitVerbOutput{name: "merge", object: objectText(fmt.Sprintf(" with %s (%s..%s)", mergeSource, mergeBase, mergeEnd))}
	return runUnitUpdate(unitArgs)
}
