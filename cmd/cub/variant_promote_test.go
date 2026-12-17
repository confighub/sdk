// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// The promote summary counts the units upgraded, added, emptied, and revived, and the links copied
// and archived, and leaves the rest to --verbose. A unit that already had the change is not counted
// as upgraded.
func TestDisplayPromoteSpaceSummary(t *testing.T) {
	upstream := uuid.New()
	space := &goclientnew.PromoteSpaceResult{
		SpaceSlug:       "prod",
		UpstreamSpaceID: &upstream,
		Units: []goclientnew.PromoteUnitResult{
			{Slug: "upgraded", Action: promoteUnitActionUpgrade},
			{Slug: "had-it", Action: promoteUnitActionUpgrade, Reason: "NoChange"},
			{Slug: "emptied", Action: promoteUnitActionEmpty},
			{Slug: "revived", Action: promoteUnitActionRevive},
			{Slug: "added", Action: promoteUnitActionClone},
			{Slug: "marked", Action: promoteUnitActionMark},
			{Slug: "outside", Action: promoteUnitActionSkip, Reason: "CreatedAfterChangeOrder"},
		},
		Links: []goclientnew.PromoteLinkResult{
			{Slug: "copied", Action: promoteLinkActionCreate},
			{Slug: "orphan", Action: promoteLinkActionArchive, Message: "the link it was copied from no longer exists"},
			{Slug: "matched", Action: promoteLinkActionUnchanged, Reason: "Adopted"},
			{Slug: "far", Action: promoteLinkActionSkip, Message: "the unit it points at has no copy in this space"},
		},
	}
	summary := []string{
		"Upgraded 3 unit(s) behind their upstream",
		"  1 of them emptied, as their upstream units were",
		"  1 of them revived, as their upstream units have content again",
		"Adding 1 unit(s) from upstream",
	}
	unitDetails := []string{
		"  + added",
		"1 unit(s) already had the change, and were marked without a new revision",
		"Marked 1 unit(s) the change order covers and carries no changes for",
		"Leaving 1 upstream unit(s) outside the change order uncloned; promote without --change-order to add them:",
		"  - outside",
	}
	links := []string{
		"Copied 1 link(s) from upstream",
		"Archived 1 link(s) copied from links archived or deleted upstream:",
		"  - orphan: the link it was copied from no longer exists",
	}
	linkDetails := []string{
		"Recorded 1 existing link(s) as the copies of the upstream links they match",
		"Not copying 1 link(s):",
		"  - far: the unit it points at has no copy in this space",
	}

	saved := verbose
	t.Cleanup(func() { verbose = saved })
	for _, v := range []bool{false, true} {
		verbose = v
		want := append(append([]string{}, summary...), links...)
		if v {
			want = append(append(append(append([]string{}, summary...), unitDetails...), links...), linkDetails...)
		}
		got := captureStdout(t, func() { displayPromoteSpaceSummary(space, false, false) })
		if got != strings.Join(want, "\n")+"\n" {
			t.Errorf("verbose=%v: got\n%s\nwant\n%s", v, got, strings.Join(want, "\n"))
		}
	}
}
