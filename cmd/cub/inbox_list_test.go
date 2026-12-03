// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
)

var inboxTestNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

var inboxDana = goclientnew.UUID(uuid.MustParse("11111111-1111-1111-1111-111111111111"))

func inboxTestItems() []goclientnew.InboxItem {
	return []goclientnew.InboxItem{
		{
			Reason: "ReviewWaiting", SubjectType: "ChangeSet", WaitsOn: "ReviewRequests",
			SubjectSpaceSlug: "payments", SubjectSlug: "rotate-keys",
			WaitingSince: inboxTestNow.Add(-49 * time.Hour),
		},
		{
			Reason: "ReviewWaiting", SubjectType: "ChangeOrder", WaitsOn: "ReleasePrerequisites", Stage: "prod",
			SubjectSpaceSlug: "web-base", SubjectSlug: "bump-image", SpaceCount: 12,
			RequestedByUserID: &inboxDana, RequestedAt: inboxTestNow.Add(-15 * time.Hour),
			WaitingSince: inboxTestNow.Add(-14 * time.Hour),
		},
		{
			Reason: "ReviewWaiting", SubjectType: "ChangeOrder", WaitsOn: "Prerequisites", Stage: "Public",
			SubjectSpaceSlug: "base-confighub-app", SubjectSlug: "release-v1.2.3", SpaceCount: 1,
			WaitingSince: inboxTestNow.Add(-35 * time.Minute),
		},
	}
}

func renderInboxForTest(resp *goclientnew.InboxResponse, agent bool) (string, string) {
	var out, errOut bytes.Buffer
	renderInbox(&out, &errOut, resp, inboxTestNow, map[goclientnew.UUID]string{inboxDana: "dana"}, agent)
	return out.String(), errOut.String()
}

func TestInboxListTableGolden(t *testing.T) {
	out, errOut := renderInboxForTest(&goclientnew.InboxResponse{Items: inboxTestItems()}, false)
	want := `NEEDS YOU
  REASON           SUBJECT                              DETAIL                                           WAIT
  ReviewWaiting    payments/rotate-keys                 ChangeSet                                        2d
  ReviewWaiting    web-base/bump-image                  release, stage prod, 12 Spaces, asked by dana    14h
  ReviewWaiting    base-confighub-app/release-v1.2.3    stage Public, 1 Space                            35m
`
	if out != want {
		t.Errorf("table:\n%s\nwant:\n%s", out, want)
	}
	if errOut != "" {
		t.Errorf("stderr = %q, want empty", errOut)
	}
}

func TestInboxListAgentRowsNameTheCommandThatOpensThem(t *testing.T) {
	out, _ := renderInboxForTest(&goclientnew.InboxResponse{Items: inboxTestItems()}, true)
	for _, want := range []string{
		"cub changeset get --space payments rotate-keys",
		"cub changeorder get --space web-base bump-image",
		"cub changeorder get --space base-confighub-app release-v1.2.3",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("agent output lacks %q:\n%s", want, out)
		}
	}
	lines := strings.Split(out, "\n")
	if !strings.Contains(lines[2], "payments/rotate-keys") || !strings.Contains(lines[3], "cub changeset get") {
		t.Errorf("a command does not follow its row:\n%s", out)
	}
	plain, _ := renderInboxForTest(&goclientnew.InboxResponse{Items: inboxTestItems()}, false)
	if strings.Contains(plain, "cub changeset get") {
		t.Errorf("commands shown without CONFIGHUB_AGENT:\n%s", plain)
	}
}

func TestInboxListEmpty(t *testing.T) {
	out, errOut := renderInboxForTest(&goclientnew.InboxResponse{}, false)
	if out != "Nothing needs you.\n" || errOut != "" {
		t.Errorf("stdout %q, stderr %q", out, errOut)
	}
}

// A full list that was cut shows the longest waits; a shorter one could not check every review.
func TestInboxListCut(t *testing.T) {
	full := make([]goclientnew.InboxItem, 0, inboxMaxItems)
	for len(full) < inboxMaxItems {
		full = append(full, inboxTestItems()[2])
	}
	out, _ := renderInboxForTest(&goclientnew.InboxResponse{Items: full, Cut: true}, false)
	if !strings.HasSuffix(out, "  ReviewWaiting    base-confighub-app/release-v1.2.3    stage Public, 1 Space    35m\nShowing the 200 longest waits.\n") {
		t.Errorf("a full cut list should end with the longest waits line:\n%s", out)
	}

	out, _ = renderInboxForTest(&goclientnew.InboxResponse{Items: inboxTestItems(), Cut: true}, false)
	want := `NEEDS YOU
  REASON           SUBJECT                              DETAIL                                           WAIT
  ReviewWaiting    payments/rotate-keys                 ChangeSet                                        2d
  ReviewWaiting    web-base/bump-image                  release, stage prod, 12 Spaces, asked by dana    14h
  ReviewWaiting    base-confighub-app/release-v1.2.3    stage Public, 1 Space                            35m
Not every review could be checked.
`
	if out != want {
		t.Errorf("a short cut list:\n%s\nwant:\n%s", out, want)
	}
}

func TestInboxListCutEmpty(t *testing.T) {
	out, errOut := renderInboxForTest(&goclientnew.InboxResponse{Cut: true}, false)
	if out != "Not every review could be checked.\n" || errOut != "" {
		t.Errorf("stdout %q, stderr %q", out, errOut)
	}
}

func TestInboxListServiceAccount(t *testing.T) {
	out, _ := renderInboxForTest(&goclientnew.InboxResponse{ServiceAccount: true}, false)
	if !strings.Contains(out, "This is the ServiceAccount's own inbox, not a person's.\n") {
		t.Errorf("no ServiceAccount line:\n%s", out)
	}
	if !strings.Contains(out, "Nothing needs you.") {
		t.Errorf("the empty line is missing:\n%s", out)
	}
}

func TestInboxListWarnsNotEvaluated(t *testing.T) {
	resp := &goclientnew.InboxResponse{
		Items:        inboxTestItems(),
		NotEvaluated: []goclientnew.InboxSubject{{}, {}, {}},
	}
	out, errOut := renderInboxForTest(resp, false)
	if want := "Could not check 3 items. Try again; if it stays, report it.\n"; errOut != want {
		t.Errorf("stderr = %q, want %q", errOut, want)
	}
	if strings.Contains(out, "Could not check") {
		t.Errorf("the warning is on stdout:\n%s", out)
	}
}

func TestInboxDetailFallsBackToTheUserID(t *testing.T) {
	var out, errOut bytes.Buffer
	renderInbox(&out, &errOut, &goclientnew.InboxResponse{Items: inboxTestItems()}, inboxTestNow, nil, false)
	if !strings.Contains(out.String(), "asked by "+inboxDana.String()) {
		t.Errorf("no User ID fallback:\n%s", out.String())
	}
}

func TestInboxDetailForOtherGates(t *testing.T) {
	cases := []struct {
		item goclientnew.InboxItem
		want string
	}{
		{goclientnew.InboxItem{SubjectType: "ChangeOrder", WaitsOn: "Final", Stage: "prod", SpaceCount: 3}, "final, stage prod, 3 Spaces"},
		{goclientnew.InboxItem{SubjectType: "ChangeOrder", WaitsOn: "ReviewRequests", SpaceCount: 2}, "2 Spaces"},
		{goclientnew.InboxItem{SubjectType: "ChangeOrder", WaitsOn: "ReviewRequests", Stage: "prod", SpaceCount: 1}, "stage prod, 1 Space"},
		{goclientnew.InboxItem{SubjectType: "ChangeSet", WaitsOn: "Final"}, "ChangeSet final"},
	}
	for _, c := range cases {
		if got := inboxDetail(c.item, nil); got != c.want {
			t.Errorf("%+v: detail %q, want %q", c.item, got, c.want)
		}
	}
}

func TestInboxWait(t *testing.T) {
	cases := map[time.Duration]string{
		-time.Minute:                    "0m",
		0:                               "0m",
		59 * time.Second:                "0m",
		time.Minute:                     "1m",
		35 * time.Minute:                "35m",
		59*time.Minute + 59*time.Second: "59m",
		time.Hour:                       "1h",
		14*time.Hour + 59*time.Minute:   "14h",
		24 * time.Hour:                  "1d",
		49 * time.Hour:                  "2d",
		30*24*time.Hour + 5*time.Hour:   "30d",
	}
	for d, want := range cases {
		if got := inboxWait(d); got != want {
			t.Errorf("inboxWait(%v) = %q, want %q", d, got, want)
		}
	}
}
