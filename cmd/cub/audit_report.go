// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

var auditReportCmd = &cobra.Command{
	Use:   "report <name>",
	Short: "Run an audit report",
	Long: getCommandHelp(`Run an audit report over the audit events that occurred at or after --since and
before --until, both RFC 3339 times. A report is one or more filters over the audit events; the
events they match are listed oldest first, each once, with Users and Groups named where they can be
read.

Reports:
`+auditReportList()+`
-o csv writes the report as CSV, for a spreadsheet or another tool. The other -o formats work as
they do for cub audit list.

Examples:
`+"```"+`
  # Who changed access in November
  cub audit report AccessChanges --since 2026-11-01T00:00:00Z --until 2026-12-01T00:00:00Z

  # What a Group's grants allowed, as CSV
  cub audit report GrantUsage --group 7c61…d308 --since 2026-11-01T00:00:00Z --until 2026-12-01T00:00:00Z -o csv

  # Everything one User did, or a bot or automation did for them
  cub audit report UserActivity --user jane@example.com --since 2026-11-01T00:00:00Z --until 2026-12-01T00:00:00Z
`+"```"+`
`, ""),
	Args: cobra.ExactArgs(1),
	RunE: auditReportCmdRun,
}

var (
	auditReportSince string
	auditReportUntil string
	auditReportUser  string
	auditReportSpace string
	auditReportGroup string
)

// auditReportCSV is the -o value that writes a report as CSV.
const auditReportCSV = "csv"

func init() {
	addStandardListDisplayFlags(auditReportCmd)
	auditReportCmd.Flags().StringVar(&auditReportSince, "since", "", "report the events that occurred at or after this RFC 3339 time (required)")
	auditReportCmd.Flags().StringVar(&auditReportUntil, "until", "", "report the events that occurred before this RFC 3339 time (required)")
	// -o is the standard flag, with the one more format the report writes.
	if output := auditReportCmd.Flags().Lookup("output"); output != nil {
		output.Usage += ", " + auditReportCSV
	}
	auditReportCmd.Flags().StringVar(&auditReportUser, "user", "", "the User to report on, by username or ID: for UserActivity, and to narrow Denied. A User no longer in the organization is named by ID")
	auditReportCmd.Flags().StringVar(&auditReportSpace, "space", "", "the Space to report on, by slug or ID: for SpaceChanges. A deleted Space is named by ID")
	auditReportCmd.Flags().StringVar(&auditReportGroup, "group", "", "the Group to report on, by slug or ID: for GrantUsage. A Group you are not in is named by ID")
	for _, flag := range []string{"since", "until"} {
		if err := auditReportCmd.MarkFlagRequired(flag); err != nil {
			panic(err)
		}
	}
	auditCmd.AddCommand(auditReportCmd)
}

// auditReportList lists the reports for the command's help.
func auditReportList() string {
	var list strings.Builder
	for _, report := range cubapi.AuditReports {
		requires := ""
		if report.Requires != "" {
			requires = " (--" + report.Requires + ")"
		}
		fmt.Fprintf(&list, "  %s%s: %s\n", report.Name, requires, report.Description)
	}
	return list.String()
}

func auditReportCmdRun(cmd *cobra.Command, args []string) error {
	report, ok := cubapi.FindAuditReport(args[0])
	if !ok {
		names := make([]string, 0, len(cubapi.AuditReports))
		for _, known := range cubapi.AuditReports {
			names = append(names, known.Name)
		}
		return fmt.Errorf("no audit report %q; the reports are %s", args[0], strings.Join(names, ", "))
	}
	if err := checkAuditReportFlags(report, auditReportUser, auditReportSpace, auditReportGroup); err != nil {
		return err
	}
	since, err := time.Parse(time.RFC3339, auditReportSince)
	if err != nil {
		return fmt.Errorf("--since must be an RFC 3339 time, such as 2026-11-01T00:00:00Z: %w", err)
	}
	until, err := time.Parse(time.RFC3339, auditReportUntil)
	if err != nil {
		return fmt.Errorf("--until must be an RFC 3339 time, such as 2026-12-01T00:00:00Z: %w", err)
	}

	params, err := resolveAuditReportParams()
	if err != nil {
		return err
	}
	auditEvents, err := cubapi.RunAuditReport(ctx, cubClient, report, params, since, until)
	if err != nil {
		return err
	}

	names := auditReportNames()
	if outputFormat == auditReportCSV {
		return writeAuditReportCSV(os.Stdout, auditEvents, names)
	}
	displayListResults(auditEvents, getNameForAuditEvent, func(auditEvents []*goclientnew.ExtendedAuditEvent) {
		if displayRequestedColumns(auditEvents, auditEventAliases, nil) {
			return
		}
		table := tableView()
		if !noheader {
			table.SetHeader(auditReportHeader)
		}
		table.AppendBulk(auditReportRows(auditEvents, names))
		table.Render()
	})
	return nil
}

// checkAuditReportFlags refuses a report run without the parameter it requires, or with one it
// does not take, which would otherwise be ignored and leave the reader thinking it was applied.
func checkAuditReportFlags(report *cubapi.AuditReport, user, space, group string) error {
	given := map[string]string{
		cubapi.AuditReportRequiresUser:  user,
		cubapi.AuditReportRequiresSpace: space,
		cubapi.AuditReportRequiresGroup: group,
	}
	if report.Requires != "" && given[report.Requires] == "" {
		return fmt.Errorf("report %s needs --%s", report.Name, report.Requires)
	}
	for param, value := range given {
		takes := param == report.Requires || param == report.Optional
		if value != "" && !takes {
			return fmt.Errorf("report %s does not take --%s", report.Name, param)
		}
	}
	return nil
}

// resolveAuditReportParams resolves --user, --space and --group to the IDs the filters name. An ID
// is taken as given rather than looked up: the audit log outlives what it names, so a User who has
// left the Organization, a deleted Space, and a Group the caller is not in, which cannot be read,
// are reported on by their IDs. A name is looked up among what can be read now.
func resolveAuditReportParams() (cubapi.AuditReportParams, error) {
	var params cubapi.AuditReportParams
	if auditReportUser != "" {
		ref := cubapi.ParseRef(auditReportUser)
		if ref.ID != (goclientnew.UUID{}) {
			params.UserID = ref.ID
		} else {
			user, err := cubapi.ResolveUser(ctx, cubClient, ref, cubapi.ResolveOpts{})
			if err != nil {
				return params, err
			}
			params.UserID = user.User.UserID
		}
	}
	if auditReportSpace != "" {
		ref := cubapi.ParseRef(auditReportSpace)
		if ref.ID != (goclientnew.UUID{}) {
			params.SpaceID = ref.ID
		} else {
			space, err := cubapi.ResolveSpace(ctx, cubClient, ref, cubapi.ResolveOpts{})
			if err != nil {
				return params, err
			}
			params.SpaceID = space.Space.SpaceID
		}
	}
	if auditReportGroup != "" {
		ref := cubapi.ParseRef(auditReportGroup)
		if ref.ID != (goclientnew.UUID{}) {
			params.GroupID = ref.ID
		} else {
			group, err := cubapi.ResolveGroup(ctx, cubClient, ref, cubapi.ResolveOpts{})
			if err != nil {
				return params, err
			}
			params.GroupID = group.Group.GroupID
		}
	}
	return params, nil
}

// auditReportNames reads the names a report shows for User and Group IDs: the Organization's
// Users and the caller's Groups. One that cannot be read is shown by its ID.
func auditReportNames() map[goclientnew.UUID]string {
	names := map[goclientnew.UUID]string{}
	if users, err := cubapi.ListUsers(ctx, cubClient, cubapi.NewWhere(""), cubapi.ListOpts{}); err == nil {
		for _, user := range users {
			if user.User != nil {
				names[user.User.UserID] = user.User.Username
			}
		}
	}
	if groups, err := cubapi.ListGroups(ctx, cubClient, cubapi.NewWhere(""), cubapi.ListOpts{}); err == nil {
		for _, group := range groups {
			if group.Group != nil {
				names[group.Group.GroupID] = group.Group.Slug
			}
		}
	}
	return names
}

var auditReportHeader = []string{"Occurred-At", "Origin", "Action", "Entity-Type", "Entity", "Outcome",
	"User", "On-Behalf-Of", "Groups", "Revision-ID", "ID"}

// auditReportRows renders each event as a row of auditReportHeader. Groups are those whose grants
// allowed the action; Revision-ID is the Revision that holds a Unit's data change.
func auditReportRows(auditEvents []*goclientnew.ExtendedAuditEvent, names map[goclientnew.UUID]string) [][]string {
	named := func(id *goclientnew.UUID) string {
		if id == nil {
			return ""
		}
		if name, ok := names[*id]; ok {
			return name
		}
		return id.String()
	}
	rows := make([][]string, 0, len(auditEvents))
	for _, extendedAuditEvent := range auditEvents {
		auditEvent := extendedAuditEvent.AuditEvent
		if auditEvent == nil {
			continue
		}
		var groups []string
		for _, grant := range auditEvent.Grants {
			if grant.GroupID != nil {
				groups = append(groups, named(grant.GroupID))
			}
		}
		rows = append(rows, []string{
			auditEvent.OccurredAt.Format(time.RFC3339),
			string(auditEvent.Origin),
			auditEvent.Action,
			auditEvent.SubjectEntityType,
			auditEvent.SubjectSlug,
			auditEvent.Outcome,
			named(auditEvent.UserID),
			named(auditEvent.OnBehalfOfUserID),
			strings.Join(groups, ";"),
			uuidPtrString(auditEvent.RevisionID),
			auditEvent.AuditEventID.String(),
		})
	}
	return rows
}

// writeAuditReportCSV writes the report as CSV, with a header row unless --noheader is given.
func writeAuditReportCSV(out io.Writer, auditEvents []*goclientnew.ExtendedAuditEvent, names map[goclientnew.UUID]string) error {
	writer := csv.NewWriter(out)
	if !noheader {
		if err := writer.Write(auditReportHeader); err != nil {
			return err
		}
	}
	if err := writer.WriteAll(auditReportRows(auditEvents, names)); err != nil {
		return err
	}
	return writer.Error()
}
