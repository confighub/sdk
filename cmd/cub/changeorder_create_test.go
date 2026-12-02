// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"slices"
	"strings"
	"testing"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
)

// What each space has of the change reads as one line per space, by name, and leaving spaces out is
// suggested only when one has all of it.
func TestChangeOrderDestinationStartLines(t *testing.T) {
	dev, prod, web, api, db := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	slugs := map[uuid.UUID]string{dev: "app-dev", prod: "app-prod", web: "web", api: "api", db: "db"}
	slug := func(id uuid.UUID) string { return slugs[id] }
	behind := goclientnew.ChangeOrderDestinationStart{SpaceID: prod, Has: "None", Units: []goclientnew.ChangeOrderDestinationStartUnit{
		{UnitID: web, Pending: 2, PendingBeforeStart: 1}, {UnitID: api, Pending: 1}, {UnitID: db, Missing: true},
	}}

	lines := changeOrderDestinationStartLines([]goclientnew.ChangeOrderDestinationStart{behind, {SpaceID: dev, Has: "All"}}, slug, slug)
	want := []string{
		"  app-dev: has all of it",
		"  app-prod: has none of it (api lacks 1 revision; db is missing; web lacks 2 revisions, 1 before the start)",
	}
	if !slices.Equal(lines[1:3], want) {
		t.Errorf("lines are %q, want %q", lines[1:3], want)
	}
	if !strings.Contains(lines[3], "before the start") || !strings.Contains(lines[4], "missing unit") {
		t.Errorf("lines are %q, want what becomes of what is before the start and of a missing unit", lines)
	}
	last := lines[len(lines)-1]
	if !strings.Contains(last, "--in-scope-space") || !strings.Contains(last, "--where-space-field") {
		t.Errorf("%q does not suggest leaving out the space that has all of it", last)
	}

	lines = changeOrderDestinationStartLines([]goclientnew.ChangeOrderDestinationStart{behind, {SpaceID: dev, Has: "Some", Units: []goclientnew.ChangeOrderDestinationStartUnit{
		{UnitID: api, Pending: 1},
	}}}, slug, slug)
	if lines[1] != "  app-dev: has some of it (api lacks 1 revision)" {
		t.Errorf("unexpected line %q", lines[1])
	}
	last = lines[len(lines)-1]
	if strings.Contains(last, "--in-scope-space") || !strings.Contains(last, "--start") {
		t.Errorf("%q suggests leaving out spaces, none of which has all of it", last)
	}
}
