// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// fakePromoteServer promotes Units one per Resumable request, deferring the rest, as a server
// whose deadline has passed does. Spaces are promoted in the order the request selects them.
type fakePromoteServer struct {
	spaces  []goclientnew.Space
	pending map[uuid.UUID][]string
	// failing are Units whose write always fails, and failOnce those whose first write fails.
	failing  map[string]bool
	failOnce map[string]bool
	requests []goclientnew.PromoteRequest
	// written records the Space of each Unit write, in order.
	written []uuid.UUID
}

func (f *fakePromoteServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.HasSuffix(r.URL.Path, "/space"):
		var listed []goclientnew.ExtendedSpace
		for i := range f.spaces {
			listed = append(listed, goclientnew.ExtendedSpace{Space: &f.spaces[i]})
		}
		if err := json.NewEncoder(w).Encode(listed); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	case strings.HasSuffix(r.URL.Path, "/promote"):
		var req goclientnew.PromoteRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		f.requests = append(f.requests, req)
		if err := json.NewEncoder(w).Encode(f.promote(req)); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakePromoteServer) promote(req goclientnew.PromoteRequest) goclientnew.PromoteResult {
	result := goclientnew.PromoteResult{}
	wrote := false
	// Upstreams first, as the server orders them: the fake's Spaces are listed downstream first.
	for _, space := range slices.Backward(f.spaces) {
		if strings.HasPrefix(req.WhereSpace, "SpaceID = ") && !strings.Contains(req.WhereSpace, space.SpaceID.String()) {
			continue
		}
		spaceResult := goclientnew.PromoteSpaceResult{SpaceID: space.SpaceID, SpaceSlug: space.Slug, Action: "Unchanged"}
		var left []string
		for _, slug := range f.pending[space.SpaceID] {
			spaceResult.Action = "Promote"
			unit := goclientnew.PromoteUnitResult{Slug: slug, Action: "Upgrade"}
			switch {
			case req.Resumable && wrote:
				unit.Reason = PromoteReasonDeferred
				spaceResult.Reason = PromoteReasonDeferred
				result.Incomplete = true
				left = append(left, slug)
			case f.failing[slug] || f.failOnce[slug]:
				delete(f.failOnce, slug)
				wrote = true
				unit.Error = &goclientnew.ResponseError{Message: "conflict"}
				left = append(left, slug)
			default:
				wrote = true
				f.written = append(f.written, space.SpaceID)
			}
			spaceResult.Units = append(spaceResult.Units, unit)
		}
		f.pending[space.SpaceID] = left
		result.Spaces = append(result.Spaces, spaceResult)
	}
	return result
}

func newFakePromote(t *testing.T) (*fakePromoteServer, *Client, uuid.UUID, uuid.UUID) {
	t.Helper()
	base, dev, prod := uuid.New(), uuid.New(), uuid.New()
	fake := &fakePromoteServer{
		spaces: []goclientnew.Space{
			{SpaceID: prod, Slug: "prod", UpstreamSpaceID: &dev},
			{SpaceID: dev, Slug: "dev", UpstreamSpaceID: &base},
		},
		pending: map[uuid.UUID][]string{dev: {"a", "b", "c"}, prod: {"a", "b"}},
		failing: map[string]bool{},
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	c, err := NewClient(ClientOptions{ServerURL: server.URL, Token: "t"})
	require.NoError(t, err)
	return fake, c, dev, prod
}

func TestPromoteToCompletionSendsAgainUntilComplete(t *testing.T) {
	fake, c, dev, prod := newFakePromote(t)
	result, err := PromoteToCompletion(context.Background(), c,
		goclientnew.PromoteRequest{WhereSpace: "Labels.Env != ''", ExpectedPlan: "digest"}, false)
	require.NoError(t, err)
	assert.False(t, result.Incomplete)
	require.Len(t, fake.requests, 5, "one Unit per request")
	assert.Equal(t, "digest", fake.requests[0].ExpectedPlan)
	for _, req := range fake.requests {
		assert.True(t, req.Resumable)
	}
	for _, req := range fake.requests[1:] {
		assert.Empty(t, req.ExpectedPlan, "the plan no longer matches once part of it is written")
	}
	assert.Equal(t, []uuid.UUID{dev, dev, dev, prod, prod}, fake.written)

	require.Len(t, result.Spaces, 2)
	for _, space := range result.Spaces {
		assert.Equal(t, "Promote", space.Action, space.SpaceSlug)
		assert.Empty(t, space.Reason, space.SpaceSlug)
		for _, unit := range space.Units {
			assert.Equal(t, "Upgrade", unit.Action, "%s/%s", space.SpaceSlug, unit.Slug)
			assert.Empty(t, unit.Reason, "%s/%s", space.SpaceSlug, unit.Slug)
		}
	}
	assert.Len(t, result.Spaces[0].Units, 3)
	assert.Len(t, result.Spaces[1].Units, 2)
}

func TestPromoteToCompletionStopsWithoutProgress(t *testing.T) {
	fake, c, _, _ := newFakePromote(t)
	fake.failing["a"] = true
	result, err := PromoteToCompletion(context.Background(), c, goclientnew.PromoteRequest{WhereSpace: "Labels.Env != ''"}, false)
	require.NoError(t, err)
	assert.True(t, result.Incomplete, "Unit a fails first every time, so nothing else is reached")
	assert.Len(t, fake.requests, 2)
	require.NotNil(t, result.Spaces[0].Units[0].Error)
}

func TestPromoteToCompletionDryRunIsOneRequest(t *testing.T) {
	fake, c, _, _ := newFakePromote(t)
	_, err := PromoteToCompletion(context.Background(), c, goclientnew.PromoteRequest{WhereSpace: "Labels.Env != ''"}, true)
	require.NoError(t, err)
	require.Len(t, fake.requests, 1)
	assert.False(t, fake.requests[0].Resumable)
}

func TestPromoteSpaceBySpace(t *testing.T) {
	fake, c, dev, prod := newFakePromote(t)
	selector := goclientnew.PromoteRequest{WhereSpace: "Labels.Env != ''"}
	result, err := PromoteSpaceBySpace(context.Background(), c, selector)
	require.NoError(t, err)
	assert.False(t, result.Incomplete)
	assert.Equal(t, []uuid.UUID{dev, dev, dev, prod, prod}, fake.written, "dev, which prod takes from, first")

	// Three requests for dev, two for prod, and the last with the selector, which finds nothing.
	require.Len(t, fake.requests, 6)
	for _, req := range fake.requests[:3] {
		assert.Equal(t, "SpaceID = '"+dev.String()+"'", req.WhereSpace)
	}
	for _, req := range fake.requests[3:5] {
		assert.Equal(t, "SpaceID = '"+prod.String()+"'", req.WhereSpace)
	}
	assert.Equal(t, selector.WhereSpace, fake.requests[5].WhereSpace)

	require.Len(t, result.Spaces, 2)
	assert.Equal(t, "dev", result.Spaces[0].SpaceSlug)
	for _, space := range result.Spaces {
		assert.Equal(t, "Promote", space.Action, "the last request found it Unchanged, after it was promoted")
		for _, unit := range space.Units {
			assert.Equal(t, "Upgrade", unit.Action, "%s/%s", space.SpaceSlug, unit.Slug)
		}
	}
}

// A write that fails in one request and succeeds when it is sent again is reported as written,
// so a promotion that completed does not report a failure.
func TestPromoteToCompletionReportsARetriedFailureAsWritten(t *testing.T) {
	fake, c, _, _ := newFakePromote(t)
	fake.failOnce = map[string]bool{"b": true}
	result, err := PromoteToCompletion(context.Background(), c, goclientnew.PromoteRequest{WhereSpace: "Labels.Env != ''"}, false)
	require.NoError(t, err)
	assert.False(t, result.Incomplete)
	require.Len(t, result.Spaces[0].Units, 3)
	for _, unit := range result.Spaces[0].Units {
		assert.Nil(t, unit.Error, unit.Slug)
		assert.Equal(t, "Upgrade", unit.Action, unit.Slug)
	}
}

func TestPromoteSpaceBySpaceLeavesAFailureToTheSelector(t *testing.T) {
	fake, c, dev, _ := newFakePromote(t)
	fake.failing["c"] = true
	result, err := PromoteSpaceBySpace(context.Background(), c, goclientnew.PromoteRequest{WhereSpace: "Labels.Env != ''"})
	require.NoError(t, err)
	// dev's three requests, then the selector's, which the server answers for both Spaces.
	require.Len(t, fake.requests, 5)
	assert.Equal(t, "SpaceID = '"+dev.String()+"'", fake.requests[2].WhereSpace)
	assert.Equal(t, "Labels.Env != ''", fake.requests[3].WhereSpace)
	assert.NotNil(t, result.Spaces[0].Units[2].Error)
}

func TestOrderSpacesByUpstream(t *testing.T) {
	base, a, b, c, d := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	space := func(id uuid.UUID, slug string, upstream *uuid.UUID, annotations map[string]string) *goclientnew.ExtendedSpace {
		return &goclientnew.ExtendedSpace{Space: &goclientnew.Space{SpaceID: id, Slug: slug, UpstreamSpaceID: upstream, Annotations: annotations}}
	}
	slugs := func(spaces []*goclientnew.ExtendedSpace) []string {
		var out []string
		for _, s := range spaces {
			out = append(out, s.Space.Slug)
		}
		return out
	}
	assert.Equal(t, []string{"a", "d", "c", "b"}, slugs(OrderSpacesByUpstream([]*goclientnew.ExtendedSpace{
		space(c, "c", &a, nil),
		space(b, "b", nil, map[string]string{AnnotationUpstreamSpaceID: c.String()}),
		space(a, "a", &base, nil),
		space(d, "d", nil, nil),
	})), "each after its upstream, which is by the annotation for b; otherwise as given")

	assert.Equal(t, []string{"c", "a", "b"}, slugs(OrderSpacesByUpstream([]*goclientnew.ExtendedSpace{
		space(a, "a", &b, nil),
		space(b, "b", &a, nil),
		space(c, "c", nil, nil),
	})), "a cycle is left as given, after what can be ordered")
}

func TestMergePromoteResultsKeepsWhatWasDone(t *testing.T) {
	space, linkID := uuid.New(), uuid.New()
	into := &goclientnew.PromoteResult{Incomplete: true, Spaces: []goclientnew.PromoteSpaceResult{{
		SpaceID: space, Action: "Promote", Reason: PromoteReasonDeferred,
		Units: []goclientnew.PromoteUnitResult{
			{Slug: "a", Action: "Upgrade"},
			{Slug: "b", Action: "Clone", Reason: PromoteReasonDeferred},
		},
		Links: []goclientnew.PromoteLinkResult{{UpstreamLinkID: &linkID, Action: "Create", Reason: PromoteReasonDeferred}},
	}}}
	MergePromoteResults(into, &goclientnew.PromoteResult{Spaces: []goclientnew.PromoteSpaceResult{{
		SpaceID: space, Action: "Promote",
		Units: []goclientnew.PromoteUnitResult{
			{Slug: "a", Action: "Unchanged"},
			{Slug: "b", Action: "Clone"},
		},
		Links: []goclientnew.PromoteLinkResult{{UpstreamLinkID: &linkID, Action: "Create", Slug: "b-to-a"}},
	}}})
	assert.False(t, into.Incomplete)
	require.Len(t, into.Spaces, 1)
	merged := into.Spaces[0]
	assert.Empty(t, merged.Reason)
	assert.Equal(t, []goclientnew.PromoteUnitResult{{Slug: "a", Action: "Upgrade"}, {Slug: "b", Action: "Clone"}}, merged.Units)
	require.Len(t, merged.Links, 1)
	assert.Equal(t, "b-to-a", merged.Links[0].Slug)
}
