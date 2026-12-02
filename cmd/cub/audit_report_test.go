// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/csv"
	"strings"
	"testing"
	"time"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
)

func auditReportForTest(t *testing.T, name string) *cubapi.AuditReport {
	t.Helper()
	report, ok := cubapi.FindAuditReport(name)
	if !ok {
		t.Fatalf("no report %s", name)
	}
	return report
}

// TestAuditReportFlags: a report is refused without the parameter it needs, and with one it does
// not take, rather than run as if it had been applied.
func TestAuditReportFlags(t *testing.T) {
	tests := []struct {
		report, user, space, group string
		wantErr                    string
	}{
		{report: "AccessChanges"},
		{report: "UserActivity", user: "jane", wantErr: ""},
		{report: "UserActivity", wantErr: "needs --user"},
		{report: "SpaceChanges", wantErr: "needs --space"},
		{report: "GrantUsage", wantErr: "needs --group"},
		{report: "Denied"},
		{report: "Denied", user: "jane"},
		{report: "Deletions", space: "prod", wantErr: "does not take --space"},
		{report: "GrantUsage", group: "ops", user: "jane", wantErr: "does not take --user"},
	}
	for _, tt := range tests {
		err := checkAuditReportFlags(auditReportForTest(t, tt.report), tt.user, tt.space, tt.group)
		switch {
		case tt.wantErr == "" && err != nil:
			t.Errorf("%s user=%q space=%q group=%q: %v", tt.report, tt.user, tt.space, tt.group, err)
		case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
			t.Errorf("%s user=%q space=%q group=%q: got %v, want %q", tt.report, tt.user, tt.space, tt.group, err, tt.wantErr)
		}
	}
}

func TestAuditReportHelpListsEveryReport(t *testing.T) {
	list := auditReportList()
	for _, report := range cubapi.AuditReports {
		if !strings.Contains(list, report.Name) {
			t.Errorf("the help does not list %s", report.Name)
		}
	}
	if !strings.Contains(list, "GrantUsage (--group)") {
		t.Errorf("the help does not say what GrantUsage needs:\n%s", list)
	}
	if output := auditReportCmd.Flags().Lookup("output"); output == nil || !strings.HasSuffix(output.Usage, ", csv") {
		t.Errorf("-o's help does not list csv: %v", output)
	}
	if output := auditListCmd.Flags().Lookup("output"); output == nil || strings.Contains(output.Usage, "csv") {
		t.Errorf("-o's help lists csv on a command that does not write it: %v", output)
	}
}

// TestAuditReportRowsAndCSV: Users and Groups are shown by name where they were read and by ID
// otherwise, and -o csv writes the same rows, quoted where they need it.
func TestAuditReportRowsAndCSV(t *testing.T) {
	userID, botID, groupID, otherGroupID, revisionID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	names := map[goclientnew.UUID]string{userID: "jane@example.com", groupID: "ops"}
	occurredAt := time.Date(2026, 11, 3, 9, 30, 0, 0, time.UTC)
	auditEvents := []*goclientnew.ExtendedAuditEvent{{AuditEvent: &goclientnew.AuditEvent{
		AuditEventID: uuid.New(), OccurredAt: occurredAt, Origin: "API", Action: "Update",
		SubjectEntityType: "Unit", SubjectSlug: "web, frontend", Outcome: "Succeeded",
		UserID: &botID, OnBehalfOfUserID: &userID, RevisionID: &revisionID,
		Grants: []goclientnew.AuditGrant{{GroupID: &groupID}, {GroupID: &otherGroupID}, {Source: "Role"}},
	}}}

	rows := auditReportRows(auditEvents, names)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	row := rows[0]
	want := map[string]string{
		"Occurred-At":  "2026-11-03T09:30:00Z",
		"User":         botID.String(),
		"On-Behalf-Of": "jane@example.com",
		"Groups":       "ops;" + otherGroupID.String(),
		"Revision-ID":  revisionID.String(),
	}
	for i, column := range auditReportHeader {
		if value, ok := want[column]; ok && row[i] != value {
			t.Errorf("%s = %q, want %q", column, row[i], value)
		}
	}

	var out bytes.Buffer
	if err := writeAuditReportCSV(&out, auditEvents, names); err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(&out).ReadAll()
	if err != nil {
		t.Fatalf("not CSV: %v\n%s", err, out.String())
	}
	if len(records) != 2 || strings.Join(records[0], ",") != strings.Join(auditReportHeader, ",") {
		t.Fatalf("want a header and one row, got %q", records)
	}
	if strings.Join(records[1], "\x00") != strings.Join(row, "\x00") {
		t.Errorf("the CSV row %q is not the table row %q", records[1], row)
	}
}
