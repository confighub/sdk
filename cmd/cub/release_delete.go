// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

var releaseDeleteCmd = &cobra.Command{
	Use:         "delete <release-id>",
	Short:       "Delete a release",
	Args:        cobra.ExactArgs(1),
	Annotations: map[string]string{"OrgLevel": ""},
	Long: getCommandHelp(`Delete a release, identified by its globally-unique release ID.

--archive keeps the release rather than deleting it: it, its bundle and its tag stay, hidden with
the reason Archived, until it is unarchived with cub release unarchive. Like deleting it, archiving
changes what is served to the cluster behind the release Target, and needs the same permissions. The
revisions it bundled keep their marks.

Deletion removes the release and its stored bundle. To take a release out of
service while retaining it, use `+"`cub release withdraw`"+` instead.

Deleting changes what is served to the cluster behind the release Target, so, as
publishing does, it requires TargetEditChildren on the release's Space, as well as
Edit on the release.

The release is located by its ID regardless of which Space it lives in, so --space
is not required (a Release lives in its bundled Units' Space, which need not be the
caller's default).

Examples:
`+"```"+`
  cub release delete 61f26b06-3c34-4363-8b9d-7d0a7c2b5f1c
`+"```"+`

A release is not deleted while it, or the tag it made, marks revisions. The error names them. Pass
--detach to remove those marks as part of the delete; the tag it made is deleted with it:
`+"```"+`
  cub release delete --detach 61f26b06-3c34-4363-8b9d-7d0a7c2b5f1c
`+"```"+`
`, ""),
	RunE: releaseDeleteCmdRun,
}

func init() {
	addStandardDeleteFlags(releaseDeleteCmd)
	addDetachFlag(releaseDeleteCmd)
	addArchiveFlag(releaseDeleteCmd)
	releaseCmd.AddCommand(releaseDeleteCmd)
}

func releaseDeleteCmdRun(cmd *cobra.Command, args []string) error {
	releaseID, err := uuid.Parse(args[0])
	if err != nil {
		return fmt.Errorf("invalid release id %q: %w", args[0], err)
	}

	// A Release's ID is org-unique, but the delete endpoint is space-scoped — and a
	// Release lives in its bundled Units' Space, which need not be the caller's
	// --space. Resolve the Release's actual Space org-wide so deletion targets the
	// right row instead of silently no-op'ing against the wrong Space.
	releaseSpaceID, err := apiGetReleaseSpaceID(releaseID)
	if err != nil {
		return err
	}

	deleteRes, err := cubClientNew.DeleteReleaseWithResponse(ctx,
		releaseSpaceID,
		releaseID,
		&goclientnew.DeleteReleaseParams{DryRun: dryRunParam(), Detach: detachParam(), Archive: archiveParam()},
	)
	if cubapi.IsAPIError(err, deleteRes) {
		return cubapi.InterpretErrorGeneric(err, deleteRes)
	}

	// A Release has no slug for an archive to change.
	if deleteArchive {
		if !quiet && !isAlternativeOutput() {
			tprint("Successfully archived release %s", releaseID)
		}
		renderPayload(deleteRes)
		return nil
	}
	displayDeleteResults("release", args[0], releaseID.String(), deleteRes)
	return nil
}
