// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"
	"fmt"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// PromoteReasonDeferred is the Reason of a Space, Unit, or Link a Resumable promotion ran out of
// time before writing, which sending the request again writes.
const PromoteReasonDeferred = "Deferred"

// PromoteToCompletion is [Promote] for a promotion that may take longer than one request has to
// respond: it asks the server to stop writing in time, and sends the request again until nothing
// is left, returning what every request did as one result. A dry run is one request.
//
// It stops early, returning a result that is still Incomplete, when a request neither writes
// anything nor fails a write that had not failed before: the server plans a failed write again
// first, so sending the request again would only repeat the same failure.
func PromoteToCompletion(ctx context.Context, c *Client, req goclientnew.PromoteRequest, dryRun bool,
	with ...func(*goclientnew.PromoteParams)) (*goclientnew.PromoteResult, error) {
	if dryRun || req.DryRun {
		return Promote(ctx, c, req, dryRun, with...)
	}
	req.Resumable = true
	result, err := Promote(ctx, c, req, false, with...)
	if err != nil {
		return nil, err
	}
	// What was written no longer matches the previewed plan, which the first request checked.
	req.ExpectedPlan = ""
	failed := map[string]bool{}
	promoteProgressed(result, failed)
	for result.Incomplete {
		next, err := Promote(ctx, c, req, false, with...)
		if err != nil {
			return result, err
		}
		progressed := promoteProgressed(next, failed)
		MergePromoteResults(result, next)
		if !progressed {
			break
		}
	}
	return result, nil
}

// promoteProgressed says whether a request of a promotion wrote a Unit, or failed to write one
// that had not failed before, adding the Units that failed to failed.
func promoteProgressed(result *goclientnew.PromoteResult, failed map[string]bool) bool {
	progressed := false
	for _, space := range result.Spaces {
		for _, unit := range space.Units {
			if unit.Reason == PromoteReasonDeferred || !promoteUnitWrites(unit.Action) {
				continue
			}
			if unit.Error == nil {
				progressed = true
				continue
			}
			key := space.SpaceID.String() + "/" + unit.Slug
			if !failed[key] {
				failed[key] = true
				progressed = true
			}
		}
	}
	return progressed
}

func promoteUnitWrites(action string) bool {
	return action != "" && action != "Unchanged" && action != "Skip"
}

// MergePromoteResults adds what the promotion next did to what earlier requests of the same
// promotion did, so that a promotion sent in parts reports as one. A Space, Unit, or Link reported
// again keeps what was first done to it: a Unit written by one request is Unchanged in the next,
// and the write is what happened. What was Deferred or failed is replaced, since it was not
// written and the next request planned it again: its outcome there is the one that stands. The Space's own action,
// reason, and error are the latest request's, except that a Space promoted into stays promoted.
func MergePromoteResults(into, next *goclientnew.PromoteResult) {
	at := make(map[goclientnew.UUID]int, len(into.Spaces))
	for i, space := range into.Spaces {
		at[space.SpaceID] = i
	}
	for _, space := range next.Spaces {
		i, ok := at[space.SpaceID]
		if !ok {
			at[space.SpaceID] = len(into.Spaces)
			into.Spaces = append(into.Spaces, space)
			continue
		}
		mergePromoteSpace(&into.Spaces[i], space)
	}
	// The Stage entered is the first request's; the Final gates, evaluated once every Stage has
	// the change, are read best by the last.
	if len(into.Stages) == 0 {
		into.Stages = next.Stages
	}
	if len(next.Final) > 0 {
		into.Final = next.Final
	}
	into.Complete = into.Complete || next.Complete
	into.Incomplete = next.Incomplete
	if next.Error != nil {
		into.Error = next.Error
	}
}

func mergePromoteSpace(into *goclientnew.PromoteSpaceResult, next goclientnew.PromoteSpaceResult) {
	promoted := into.Action == "Promote"
	units := mergeKept(into.Units, next.Units,
		func(u goclientnew.PromoteUnitResult) string { return u.Slug },
		func(u goclientnew.PromoteUnitResult) bool { return u.Reason == PromoteReasonDeferred || u.Error != nil })
	links := mergeKept(into.Links, next.Links, promoteLinkKey,
		func(l goclientnew.PromoteLinkResult) bool { return l.Reason == PromoteReasonDeferred || l.Error != nil })
	*into = next
	into.Units, into.Links = units, links
	if promoted && into.Action == "Unchanged" {
		into.Action = "Promote"
	}
}

func promoteLinkKey(link goclientnew.PromoteLinkResult) string {
	switch {
	case link.UpstreamLinkID != nil:
		return link.UpstreamLinkID.String()
	case link.LinkID != nil:
		return link.LinkID.String()
	}
	return link.Slug
}

// mergeKept is earlier with each item of later added, or put in place of an item of the same key
// that was not written; an item of the same key that was written is kept.
func mergeKept[T any](earlier, later []T, key func(T) string, unwritten func(T) bool) []T {
	merged := append([]T(nil), earlier...)
	at := make(map[string]int, len(merged))
	for i, item := range merged {
		at[key(item)] = i
	}
	for _, item := range later {
		i, ok := at[key(item)]
		switch {
		case !ok:
			at[key(item)] = len(merged)
			merged = append(merged, item)
		case unwritten(merged[i]):
			merged[i] = item
		}
	}
	return merged
}

// PromoteSpaceBySpace promotes into the Spaces a selector picks one Space at a time, each Space
// after the selected Space it takes from, so that every Space has a request of its own and a
// large promotion is not limited by what one request can do. A last request with the selector
// itself then promotes whatever the Spaces listed here missed or failed to finish: the server
// decides what the selector picks, and blocks a Space whose upstream failed, so the result is
// what one request would have done. Use it only to apply a promotion without a ChangeOrder or a
// previewed plan, both of which describe the whole selection.
func PromoteSpaceBySpace(ctx context.Context, c *Client, req goclientnew.PromoteRequest,
	with ...func(*goclientnew.PromoteParams)) (*goclientnew.PromoteResult, error) {
	opts := ListOpts{IncludeHidden: "*", Select: "SpaceID,Slug,UpstreamSpaceID,Annotations"}
	if req.SpaceFilterID != nil {
		opts.Filter = req.SpaceFilterID.String()
	}
	spaces, err := ListSpaces(ctx, c, NewWhere(req.WhereSpace), opts)
	if err != nil {
		return nil, err
	}
	result := &goclientnew.PromoteResult{}
	for _, space := range OrderSpacesByUpstream(spaces) {
		one := req
		one.WhereSpace = fmt.Sprintf("SpaceID = '%s'", space.Space.SpaceID)
		one.SpaceFilterID = nil
		next, err := PromoteToCompletion(ctx, c, one, false, with...)
		if next != nil {
			MergePromoteResults(result, next)
		}
		if err != nil || next.Incomplete || promoteFailed(next) {
			// The last request promotes the rest, with what the server makes of the failure.
			break
		}
	}
	next, err := PromoteToCompletion(ctx, c, req, false, with...)
	if next != nil {
		MergePromoteResults(result, next)
	}
	return result, err
}

// promoteFailed says whether any write of a promotion failed or a Space was not promoted into for
// a reason other than having nothing to do.
func promoteFailed(result *goclientnew.PromoteResult) bool {
	for _, space := range result.Spaces {
		if space.Error != nil || space.Action == "Failed" || space.Action == "Blocked" {
			return true
		}
		for _, unit := range space.Units {
			if unit.Error != nil {
				return true
			}
		}
		for _, link := range space.Links {
			if link.Error != nil {
				return true
			}
		}
	}
	return false
}

// OrderSpacesByUpstream orders Spaces so that each comes after the Space it takes from, when that
// Space is among them, and otherwise keeps their order. Spaces that take from each other are left
// in the order given, for the server to report.
func OrderSpacesByUpstream(spaces []*goclientnew.ExtendedSpace) []*goclientnew.ExtendedSpace {
	among := make(map[goclientnew.UUID]bool, len(spaces))
	for _, space := range spaces {
		if space.Space != nil {
			among[space.Space.SpaceID] = true
		}
	}
	upstreamOf := func(space *goclientnew.ExtendedSpace) (goclientnew.UUID, bool) {
		if space.Space == nil {
			return goclientnew.UUID{}, false
		}
		if space.Space.UpstreamSpaceID != nil {
			return *space.Space.UpstreamSpaceID, among[*space.Space.UpstreamSpaceID]
		}
		if raw := space.Space.Annotations[AnnotationUpstreamSpaceID]; raw != "" {
			var id goclientnew.UUID
			if err := id.UnmarshalText([]byte(raw)); err == nil {
				return id, among[id]
			}
		}
		return goclientnew.UUID{}, false
	}

	ordered := make([]*goclientnew.ExtendedSpace, 0, len(spaces))
	placed := make(map[goclientnew.UUID]bool, len(spaces))
	remaining := spaces
	for len(remaining) > 0 {
		var held []*goclientnew.ExtendedSpace
		for _, space := range remaining {
			if upstream, ok := upstreamOf(space); ok && !placed[upstream] {
				held = append(held, space)
				continue
			}
			ordered = append(ordered, space)
			if space.Space != nil {
				placed[space.Space.SpaceID] = true
			}
		}
		if len(held) == len(remaining) {
			// A cycle: nothing left can be placed after its upstream.
			return append(ordered, held...)
		}
		remaining = held
	}
	return ordered
}
