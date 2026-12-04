// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"
	"fmt"
	"sort"
	"time"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// An audit report is a name for one or more where filters over the audit events. A where
// expression has no OR, so a report that needs one is several filters: each is run, and the
// events they return are merged in the order they occurred, each once.

// AuditReportParams are what a report is asked about: the User, Space or Group it reports on, for
// the reports that take one.
type AuditReportParams struct {
	UserID  goclientnew.UUID
	SpaceID goclientnew.UUID
	GroupID goclientnew.UUID
}

// What an AuditReport's Requires names.
const (
	AuditReportRequiresUser  = "user"
	AuditReportRequiresSpace = "space"
	AuditReportRequiresGroup = "group"
)

// AuditReport is a named question about the audit events.
type AuditReport struct {
	Name string
	// Description is what the report answers.
	Description string
	// Requires names the parameter the report cannot run without: user, space or group, or ""
	// for none.
	Requires string
	// Optional names a parameter the report narrows itself by when it is given, or "" for none.
	Optional string
	// Filters are the where expressions whose events the report merges.
	Filters func(params AuditReportParams) []string
}

// AuditReports are the reports, in the order they are listed.
var AuditReports = []AuditReport{
	{
		Name: "AccessChanges",
		Description: "Every Permission action, member add and remove, role change, Group bot change, a login's " +
			"change to a User's Groups, and credential create and delete",
		Filters: func(AuditReportParams) []string {
			return []string{
				"Action IN ('Permission', 'AddBotUser', 'RemoveBotUser')",
				"SubjectEntityType = 'OrganizationMember'",
				"SubjectEntityType = 'User' AND Action = 'Update'",
				"SubjectEntityType IN ('UserKey', 'UserToken', 'ServiceAccountKey', 'ServiceAccountToken', 'OAuthClient') " +
					"AND Action IN ('Create', 'Delete')",
			}
		},
	},
	{
		Name:        "PrivilegedActions",
		Description: "Everything done with the admin role, or by an operator",
		Filters: func(AuditReportParams) []string {
			return []string{"Role = 'admin'", "Origin IN ('AdminCLI', 'IdentityCLI')"}
		},
	},
	{
		Name:        "UserActivity",
		Description: "Every action by or on behalf of one User",
		Requires:    AuditReportRequiresUser,
		Filters: func(params AuditReportParams) []string {
			return []string{
				fmt.Sprintf("UserID = '%s'", params.UserID),
				fmt.Sprintf("OnBehalfOfUserID = '%s'", params.UserID),
			}
		},
	},
	{
		Name:        "SpaceChanges",
		Description: "Every action on a Space and the entities in it",
		Requires:    AuditReportRequiresSpace,
		Filters: func(params AuditReportParams) []string {
			return []string{
				fmt.Sprintf("SpaceID = '%s'", params.SpaceID),
				fmt.Sprintf("SubjectEntityType = 'Space' AND SubjectEntityID = '%s'", params.SpaceID),
			}
		},
	},
	{
		Name:        "Deletions",
		Description: "Every delete. Each event's Before holds the final state, which -o json and -o yaml show",
		Filters: func(AuditReportParams) []string {
			return []string{"Action = 'Delete'"}
		},
	},
	{
		Name:        "Archives",
		Description: "Every archive. Each event's Before and After hold the fields it changed, which -o json and -o yaml show",
		Filters: func(AuditReportParams) []string {
			return []string{"Action = 'Archive'"}
		},
	},
	{
		Name:        "Denied",
		Description: "Every refused write, with the User who attempted it, or only those of one User",
		Optional:    AuditReportRequiresUser,
		Filters: func(params AuditReportParams) []string {
			if params.UserID != (goclientnew.UUID{}) {
				return []string{fmt.Sprintf("Outcome = 'Denied' AND UserID = '%s'", params.UserID)}
			}
			return []string{"Outcome = 'Denied'"}
		},
	},
	{
		Name:        "GrantUsage",
		Description: "Every action a Group's grant allowed: what to review before removing someone from it",
		Requires:    AuditReportRequiresGroup,
		Filters: func(params AuditReportParams) []string {
			return []string{fmt.Sprintf("Grants.*.GroupID = '%s'", params.GroupID)}
		},
	},
}

// FindAuditReport returns the report of the name, or false when there is none.
func FindAuditReport(name string) (*AuditReport, bool) {
	for i := range AuditReports {
		if AuditReports[i].Name == name {
			return &AuditReports[i], true
		}
	}
	return nil, false
}

// CheckParams refuses params that lack the parameter the report requires, or that give one it
// neither requires nor narrows by: run as if it had been applied, either would answer a question
// nobody asked, with no error. given says which parameters were given; a caller that has resolved
// them passes params.Given().
func (report *AuditReport) CheckParams(given map[string]bool) error {
	if report.Requires != "" && !given[report.Requires] {
		return fmt.Errorf("report %s needs a %s", report.Name, report.Requires)
	}
	for _, param := range []string{AuditReportRequiresUser, AuditReportRequiresSpace, AuditReportRequiresGroup} {
		if given[param] && param != report.Requires && param != report.Optional {
			return fmt.Errorf("report %s does not take a %s", report.Name, param)
		}
	}
	return nil
}

// Given says which of the parameters are set.
func (params AuditReportParams) Given() map[string]bool {
	var zero goclientnew.UUID
	return map[string]bool{
		AuditReportRequiresUser:  params.UserID != zero,
		AuditReportRequiresSpace: params.SpaceID != zero,
		AuditReportRequiresGroup: params.GroupID != zero,
	}
}

// RunAuditReport runs the report's filters over the events that occurred at or after since and
// before until, and returns the events they matched, oldest first, each once. It refuses params
// CheckParams refuses.
func RunAuditReport(ctx context.Context, c *Client, report *AuditReport, params AuditReportParams,
	since, until time.Time) ([]*goclientnew.ExtendedAuditEvent, error) {
	if err := report.CheckParams(params.Given()); err != nil {
		return nil, err
	}
	byID := map[goclientnew.UUID]*goclientnew.ExtendedAuditEvent{}
	for _, filter := range report.Filters(params) {
		where := NewWhere(filter).
			And(fmt.Sprintf("OccurredAt >= '%s'", since.UTC().Format(time.RFC3339Nano))).
			And(fmt.Sprintf("OccurredAt < '%s'", until.UTC().Format(time.RFC3339Nano)))
		events, err := ListAuditEvents(ctx, c, where, ListOpts{OrderBy: "OccurredAt"})
		if err != nil {
			return nil, fmt.Errorf("report %s, filter %q: %w", report.Name, filter, err)
		}
		for _, event := range events {
			if event.AuditEvent != nil {
				byID[event.AuditEvent.AuditEventID] = event
			}
		}
	}
	merged := make([]*goclientnew.ExtendedAuditEvent, 0, len(byID))
	for _, event := range byID {
		merged = append(merged, event)
	}
	sort.Slice(merged, func(i, j int) bool {
		a, b := merged[i].AuditEvent, merged[j].AuditEvent
		if !a.OccurredAt.Equal(b.OccurredAt) {
			return a.OccurredAt.Before(b.OccurredAt)
		}
		return a.AuditEventID.String() < b.AuditEventID.String()
	})
	return merged, nil
}
