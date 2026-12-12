// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"github.com/spf13/cobra"
)

var unitRestoreCmd = &cobra.Command{
	Use:   "restore [<unit>] <revision>",
	Short: "Set a unit's configuration back to that of an earlier revision",
	Long: `Set a unit's configuration back to that of an earlier revision, as a new revision. Everything
done since that revision is dropped; to take back one change and keep what came after it, use
"cub unit revert" instead.

The revision is one of:

  5                          revision 5
  -2                         two revisions before head (after --, as "-- -2", so it is not read as a flag)
  Tag:<tag>, or <tag>        the revision the tag marks
  ChangeSet:<changeset>      the revision that ends the changeset
  ChangeOrder:<changeorder>  the revision the change order left the unit at
  Release:<number>           the revision that release of the unit's space published
  Revision:<uuid>            the revision with that ID
  LastReleasedRevisionNum    the revision last published in a release
  Before:<any of these>      the revision before it

A Tag, ChangeSet or ChangeOrder slug may be qualified by its space, as Tag:<space>/<tag>. For a
backing unit, LastReleasedRevisionNum is the revision its entity holds.

A promotion or an upload writes one revision for each upstream change it takes, so to undo one,
restore Before:ChangeOrder:<slug> or Before:ChangeSet:<slug> rather than counting back.

Select units with --where or --unit instead of naming one to restore each of them. The revision
then has to be one each unit has, so it cannot be a revision number; Revision:<uuid> restores only
the unit the revision belongs to, and fails on the others. A unit the named Tag, ChangeSet,
ChangeOrder or Release does not mark is reported and left as it is.

A restore is cleared for Override guards; a path held by any other guard is left as it is and
reported as a conflict. Undoing a change order is "cub variant demote".

Examples:
` + "```" + `
  # Restore a unit to revision 5, showing what it would change first
  cub unit restore --space my-space my-unit 5 --dry-run -o mutations
  cub unit restore --space my-space my-unit 5 --change-desc "Back to the working configuration"

  # Restore a unit to two revisions before head
  cub unit restore --space my-space my-unit --change-desc "Back two revisions" -- -2

  # Restore a unit to what its space last released
  cub unit restore --space my-space my-unit LastReleasedRevisionNum --change-desc "Back to what is released"

  # Take every unit in a space back to before a changeset
  cub unit restore --space my-space --where "Slug != ''" Before:ChangeSet:my-space/tls-rollout \
      --change-desc "Take back the TLS rollout"
` + "```" + `
`,
	Args:        cobra.RangeArgs(1, 2),
	Annotations: map[string]string{"OrgLevel": ""},
	RunE:        unitRestoreCmdRun,
}

func init() {
	addUnitVerbFlags(unitRestoreCmd, "restore")
	addClearanceFlag(unitRestoreCmd)
	unitCmd.AddCommand(unitRestoreCmd)
}

func unitRestoreCmdRun(cmd *cobra.Command, args []string) error {
	unitArgs, operands, err := splitUnitVerbArgs("restore", args, 1, "revision to restore")
	if err != nil {
		return err
	}
	restore = operands[0]
	isPatch = true
	unitVerb = &unitVerbOutput{name: "restore", object: func(priorHead int64) string {
		return " to " + revisionText(restore, priorHead)
	}}
	return runUnitUpdate(unitArgs)
}
