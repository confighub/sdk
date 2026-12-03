// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

// inboxMaxItems is the most items the server returns in one inbox.
const inboxMaxItems = 200

// inboxNotAllCheckedLine says that the server stopped before it read every subject that could wait
// for the caller, so a review may wait that the list does not show.
const inboxNotAllCheckedLine = "Not every review could be checked."

var inboxListCmd = &cobra.Command{
	Use:   "list",
	Short: "List the reviews that wait for you",
	Long: getCommandHelp(`List the reviews that wait for you, longest wait first.

A review waits for you when a ChangeOrder or a ChangeSet needs your approval or rejection:
a gate names you, or someone asked you to review it. The list is your own; it holds at most
200 items. Run it at the start of a task, then open an item with the command shown for it.

Each row has the reason, the subject as SPACE/slug, the detail (the stage, how many Spaces
wait, who asked) and the wait. With CONFIGHUB_AGENT set, each row is followed by the command
that opens its subject.

If the server could not check some subjects, the list may miss them: a line on stderr says
how many, and the exit code is 0. When the server says the list may be incomplete, because
more reviews wait than it holds or there were more subjects to check than one read takes,
the last line says so: "Showing the 200 longest waits." when the list holds 200 items, and
"Not every review could be checked." when it holds fewer.

Examples:
`+"```"+`
  # See what waits for you
  cub inbox list

  # Read the subjects as names
  cub inbox list -o jq='.Items[] | .SubjectSpaceSlug + "/" + .SubjectSlug'
`+"```"+`
`, ""),
	Args:        cobra.NoArgs,
	RunE:        inboxListCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

func init() {
	addStandardDisplayFlags(inboxListCmd)
	enableNoheaderFlag(inboxListCmd)
	inboxCmd.AddCommand(inboxListCmd)
}

func inboxListCmdRun(cmd *cobra.Command, args []string) error {
	if err := rejectRequestedColumns(cmd); err != nil {
		return err
	}
	resp, err := cubapi.ListInboxItems(ctx, cubClient.API)
	if err != nil {
		return err
	}
	if resp == nil {
		resp = &goclientnew.InboxResponse{}
	}
	if len(resp.NotEvaluated) > 0 {
		fmt.Fprint(os.Stderr, inboxNotEvaluatedLine(resp))
	}
	spec := effectiveOutput()
	if !quiet && !isAlternativeOutput() {
		renderInbox(os.Stdout, nil, resp, time.Now(), inboxUsernames(resp), IsAgent)
	}
	if spec.Kind == OutputName {
		for _, item := range resp.Items {
			tprintRaw(inboxSubject(item))
		}
	}
	renderPayload(resp)
	return nil
}

// inboxUsernames looks up each distinct requester once. A User the caller may not read, or a
// failed lookup, leaves no entry, and the detail then shows the User ID.
func inboxUsernames(resp *goclientnew.InboxResponse) map[goclientnew.UUID]string {
	var ids []goclientnew.UUID
	seen := map[goclientnew.UUID]bool{}
	for _, item := range resp.Items {
		if id := item.RequestedByUserID; id != nil && !seen[*id] {
			seen[*id] = true
			ids = append(ids, *id)
		}
	}
	names := map[goclientnew.UUID]string{}
	if len(ids) == 0 {
		return names
	}
	users, err := cubapi.ListUsers(ctx, cubClient, cubapi.Where{}.In("UserID", ids), cubapi.ListOpts{Select: "UserID,Username"})
	if err != nil {
		return names
	}
	for _, user := range users {
		if user.User != nil && user.User.Username != "" {
			names[user.User.UserID] = user.User.Username
		}
	}
	return names
}

func inboxNotEvaluatedLine(resp *goclientnew.InboxResponse) string {
	return fmt.Sprintf("Could not check %d items. Try again; if it stays, report it.\n", len(resp.NotEvaluated))
}

func inboxSubject(item goclientnew.InboxItem) string {
	return item.SubjectSpaceSlug + "/" + item.SubjectSlug
}

// inboxOpenCommand is the command that shows an item's subject.
func inboxOpenCommand(item goclientnew.InboxItem) string {
	entity := "changeorder"
	if item.SubjectType == "ChangeSet" {
		entity = "changeset"
	}
	return fmt.Sprintf("cub %s get --space %s %s", entity, item.SubjectSpaceSlug, item.SubjectSlug)
}

// inboxDetail is the DETAIL column: what the review is of, and who asked for it.
func inboxDetail(item goclientnew.InboxItem, usernames map[goclientnew.UUID]string) string {
	var parts []string
	if item.SubjectType == "ChangeSet" {
		if item.WaitsOn == "Final" {
			parts = append(parts, "ChangeSet final")
		} else {
			parts = append(parts, "ChangeSet")
		}
	} else {
		switch item.WaitsOn {
		case "ReleasePrerequisites":
			parts = append(parts, "release")
		case "Final":
			parts = append(parts, "final")
		}
		if item.Stage != "" {
			parts = append(parts, "stage "+item.Stage)
		}
		noun := "Spaces"
		if item.SpaceCount == 1 {
			noun = "Space"
		}
		parts = append(parts, fmt.Sprintf("%d %s", item.SpaceCount, noun))
	}
	if id := item.RequestedByUserID; id != nil {
		who := usernames[*id]
		if who == "" {
			who = id.String()
		}
		parts = append(parts, "asked by "+who)
	}
	return strings.Join(parts, ", ")
}

// inboxWait writes a wait as its largest whole unit: 2d, 14h, 35m. Under a minute is 0m.
func inboxWait(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d >= time.Minute:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return "0m"
}

// renderInbox writes the inbox for a person. now is a parameter so the waits are fixed in a
// test. Notes about the answer go to errOut; a nil errOut skips them, for a caller that
// wrote them already.
func renderInbox(out, errOut io.Writer, resp *goclientnew.InboxResponse, now time.Time, usernames map[goclientnew.UUID]string, agent bool) {
	if errOut != nil && len(resp.NotEvaluated) > 0 {
		fmt.Fprint(errOut, inboxNotEvaluatedLine(resp))
	}
	if resp.ServiceAccount {
		fmt.Fprintln(out, "This is the ServiceAccount's own inbox, not a person's.")
	}
	if len(resp.Items) == 0 {
		// A cut list that came back empty is not one where nothing waits.
		if resp.Cut {
			fmt.Fprintln(out, inboxNotAllCheckedLine)
		} else {
			fmt.Fprintln(out, "Nothing needs you.")
		}
		return
	}

	var buf strings.Builder
	table := tableViewTo(&buf)
	if !noheader {
		table.SetHeader([]string{"Reason", "Subject", "Detail", "Wait"})
	}
	for _, item := range resp.Items {
		table.Append([]string{item.Reason, inboxSubject(item), inboxDetail(item, usernames), inboxWait(now.Sub(item.WaitingSince))})
	}
	table.Render()

	fmt.Fprintln(out, "NEEDS YOU")
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	row := 0
	if !noheader {
		fmt.Fprintln(out, "  "+lines[0])
		lines = lines[1:]
	}
	for _, line := range lines {
		fmt.Fprintln(out, "  "+line)
		if agent && row < len(resp.Items) {
			fmt.Fprintln(out, "    "+inboxOpenCommand(resp.Items[row]))
		}
		row++
	}
	switch {
	case resp.Cut && len(resp.Items) >= inboxMaxItems:
		fmt.Fprintf(out, "Showing the %d longest waits.\n", inboxMaxItems)
	case resp.Cut:
		fmt.Fprintln(out, inboxNotAllCheckedLine)
	}
}
