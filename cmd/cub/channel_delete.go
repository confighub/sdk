// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"errors"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

var channelDeleteCmd = &cobra.Command{
	Use:   "delete [<name or id>]",
	Short: "Delete a channel or multiple channels",
	Args:  cobra.MaximumNArgs(1),
	Long: getCommandHelp(`Delete a Channel, with its command runs. With no name, delete every channel --where selects.

--archive keeps the channel rather than deleting it: it stays, hidden with the reason Archived and
named by a slug made from its ID, with its backing unit archived with it, until it is unarchived
with cub channel unarchive. No one can claim it or run a command on it while it is archived, and it
is refused while a command run on it is in flight. Delete an archived channel to delete it for good.

A Channel with a run still in flight is not deleted: cancel its Pending runs with
`+"`cub commandrun cancel`"+`, and wait for its Delivered runs to complete or time out.

Examples:
`+"```"+`
  # Delete a channel
  cub channel delete previews/preview-bot

  # Delete every channel nothing has claimed in a space
  cub channel delete --space previews --where "Condition = 'Unclaimed'"
`+"```"+`
`, ""),
	Annotations: map[string]string{"OrgLevel": ""},
	RunE:        channelDeleteCmdRun,
}

func init() {
	addStandardDeleteFlags(channelDeleteCmd)
	addArchiveFlag(channelDeleteCmd)
	enableOptionalSpace(channelDeleteCmd)
	enableWhereFlag(channelDeleteCmd)
	channelCmd.AddCommand(channelDeleteCmd)
}

func channelDeleteCmdRun(_ *cobra.Command, args []string) error {
	if len(args) == 0 {
		if where == "" {
			return errors.New("--where is required to delete multiple channels")
		}
		params := &goclientnew.BulkDeleteChannelsParams{DryRun: dryRunParam(), Where: &where}
		params.IncludeHidden = includeHiddenParam()
		params.Archive = archiveParam()
		bulkRes, err := cubClientNew.BulkDeleteChannelsWithResponse(ctx, params)
		if cubapi.IsAPIError(err, bulkRes) {
			return cubapi.InterpretErrorGeneric(err, bulkRes)
		}
		return displayBulkDeleteResults(bulkRes.JSON200, bulkRes.JSON207, bulkRes.StatusCode(), "channel", deleteOperationName(), where)
	}
	if where != "" {
		return errors.New("--where selects the channels to delete, so it takes no channel name")
	}
	channel, err := resolveChannel(args[0], selectedSpaceID, "ChannelID,SpaceID,Slug")
	if err != nil {
		return err
	}
	deleteRes, err := cubClientNew.DeleteChannelWithResponse(ctx, channel.Channel.SpaceID, channel.Channel.ChannelID,
		&goclientnew.DeleteChannelParams{DryRun: dryRunParam(), Archive: archiveParam()})
	if cubapi.IsAPIError(err, deleteRes) {
		return cubapi.InterpretErrorGeneric(err, deleteRes)
	}
	displayDeleteOrArchiveResults("channel", args[0], channel.Channel.ChannelID.String(), deleteRes)
	return nil
}
