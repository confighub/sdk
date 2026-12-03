// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"github.com/spf13/cobra"
)

var inboxCmd = &cobra.Command{
	Use:   "inbox",
	Short: "Inbox commands",
	Long: getCommandHelp(`The inbox subcommands show what waits for you.

`+"`cub inbox list`"+` shows the reviews that wait for you, longest wait first.`, ""),
}

func init() {
	rootCmd.AddCommand(inboxCmd)
}
