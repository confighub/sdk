// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

func TestSnapshotResourceWhere(t *testing.T) {
	l := SnapshotLoader[any]{ResourceTypes: []string{"v1/Pod", "apps/v1/Deployment"}}
	got, err := l.resourceWhere()
	if err != nil {
		t.Fatalf("resourceWhere: %v", err)
	}
	want := "ResourceType IN ('v1/Pod', 'apps/v1/Deployment')"
	if got.String() != want {
		t.Errorf("got %q, want %q", got.String(), want)
	}
}

// A filter string literal admits no quote or backslash. Catching it here beats a
// 400 from the server with a query nobody can read.
func TestSnapshotResourceWhereRejectsUnsendableType(t *testing.T) {
	for _, bad := range []string{`v1/Po'd`, `v1/Po\d`} {
		l := SnapshotLoader[any]{ResourceTypes: []string{bad}}
		if _, err := l.resourceWhere(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The toolchain scopes both queries, so naming it once puts a term in each. It
// is a column on the resource as well as on the unit, so each query is narrowed
// by it in SQL rather than after the fact.
func TestSnapshotToolchainDefaultsAndOverrides(t *testing.T) {
	if got := (SnapshotLoader[any]{}).toolchain(); got != DefaultToolchainType {
		t.Errorf("default toolchain = %q, want %q", got, DefaultToolchainType)
	}
	if got := (SnapshotLoader[any]{Toolchain: "OpenTofu/HCL"}).toolchain(); got != "OpenTofu/HCL" {
		t.Errorf("override = %q", got)
	}
}

func TestSnapshotResourceWhereOverride(t *testing.T) {
	l := SnapshotLoader[any]{ResourceWhere: "ResourceType ~* '^eks'"}
	got, err := l.resourceWhere()
	if err != nil || got.String() != "ResourceType ~* '^eks'" {
		t.Errorf("got %q, %v", got.String(), err)
	}
}

func TestSnapshotResourceWhereNeedsOne(t *testing.T) {
	if _, err := (SnapshotLoader[any]{}).resourceWhere(); err == nil {
		t.Error("a loader with neither ResourceTypes nor ResourceWhere was accepted")
	}
}

func TestDefaultClusterKey(t *testing.T) {
	if got := DefaultClusterKey(UnitMeta{TargetSlug: "prod-oci"}); got != "prod-oci" {
		t.Errorf("bound unit: got %q", got)
	}
	// A space with no release target names no cluster, and every such unit shares
	// the one bucket rather than standing in for a cluster of its own.
	if got := DefaultClusterKey(UnitMeta{SpaceSlug: "some-space"}); got != ClusterNone {
		t.Errorf("unbound unit: got %q, want %q", got, ClusterNone)
	}
}

// Every cluster "cub cluster up" makes names its target "target", so a slug alone
// would merge their resources into one cluster.
func TestQualifiedClusterKey(t *testing.T) {
	meta := UnitMeta{TargetSlug: "target", TargetSpaceSlug: "prod-us-1"}
	if got := QualifiedClusterKey(meta); got != "prod-us-1/target" {
		t.Errorf("got %q", got)
	}
	if got := QualifiedClusterKey(UnitMeta{SpaceSlug: "base"}); got != ClusterNone {
		t.Errorf("unbound unit: got %q, want %q", got, ClusterNone)
	}
}

func TestSharedSlugs(t *testing.T) {
	target := func(space, slug string) *goclientnew.ExtendedTarget {
		return &goclientnew.ExtendedTarget{Target: &goclientnew.Target{
			Slug: slug, SpaceID: goclientnew.UUID(uuid.NewSHA1(uuid.Nil, []byte(space)))}}
	}
	shared := sharedSlugs([]*goclientnew.ExtendedTarget{
		target("prod-us-1", "target"), target("prod-eu-1", "target"),
		target("fleet", "prod-oci"), {},
	})
	if !shared["target"] || shared["prod-oci"] || len(shared) != 1 {
		t.Errorf("got %v, want only target shared", shared)
	}
}

// A fleet with more distinct target slugs than fit in one filter reads every
// target rather than failing with a 400.
func TestTargetSlugWhereFallsBackWhenTooLong(t *testing.T) {
	if got := targetSlugWhere([]string{"target", "prod-oci"}).String(); !strings.Contains(got, "'target'") {
		t.Errorf("short list: got %q, want the slugs named", got)
	}
	var slugs []string
	for i := 0; len(strings.Join(slugs, ",")) <= MaxFilterLength; i++ {
		slugs = append(slugs, fmt.Sprintf("cluster-target-%04d", i))
	}
	if got := targetSlugWhere(slugs).String(); got != "" {
		t.Errorf("long list: got a %d-character filter, want none", len(got))
	}
}

func TestSnapshotClusterKeyQualifiesSharedSlugs(t *testing.T) {
	l := SnapshotLoader[int]{}
	meta := UnitMeta{TargetSlug: "target", TargetSpaceSlug: "prod-eu-1"}
	if got := l.clusterKey(meta, map[string]bool{"target": true}); got != "prod-eu-1/target" {
		t.Errorf("shared slug: got %q", got)
	}
	if got := l.clusterKey(meta, nil); got != "target" {
		t.Errorf("unshared slug: got %q", got)
	}
	l.ClusterKey = func(UnitMeta) string { return "mine" }
	if got := l.clusterKey(meta, map[string]bool{"target": true}); got != "mine" {
		t.Errorf("caller's ClusterKey: got %q", got)
	}
}

func TestIsCanonicalSpace(t *testing.T) {
	for _, tc := range []struct {
		labels map[string]string
		want   bool
	}{
		{nil, false},
		{map[string]string{"Variant": "base"}, true},
		{map[string]string{"Variant": "prod"}, false},
		{map[string]string{"role": "base"}, true},
		{map[string]string{"role": "policy"}, true},
		{map[string]string{"role": "app"}, false},
		{map[string]string{"Environment": "prod"}, false},
	} {
		if got := IsCanonicalSpace(tc.labels); got != tc.want {
			t.Errorf("IsCanonicalSpace(%v) = %v, want %v", tc.labels, got, tc.want)
		}
	}
}

func TestUnitMetaState(t *testing.T) {
	for _, tc := range []struct {
		name       string
		u          UnitMeta
		gated      bool
		unreleased bool
	}{
		{"never released", UnitMeta{HeadRevisionNum: 3, LastReleasedRevisionNum: 0}, false, true},
		{"behind", UnitMeta{HeadRevisionNum: 5, LastReleasedRevisionNum: 4}, false, true},
		{"in sync", UnitMeta{HeadRevisionNum: 5, LastReleasedRevisionNum: 5}, false, false},
		{"gated", UnitMeta{HeadRevisionNum: 5, LastReleasedRevisionNum: 5, GateCount: 2}, true, false},
	} {
		if got := tc.u.Gated(); got != tc.gated {
			t.Errorf("%s: Gated() = %v, want %v", tc.name, got, tc.gated)
		}
		if got := tc.u.Unreleased(); got != tc.unreleased {
			t.Errorf("%s: Unreleased() = %v, want %v", tc.name, got, tc.unreleased)
		}
	}
}

// Every field UnitMeta reads off the unit row has to be named in the select, or
// it comes back zero with nothing to indicate the value was never fetched.
func TestSnapshotUnitSelectCoversUnitMeta(t *testing.T) {
	for _, field := range []string{
		"UnitID", "SpaceID", "SpaceSlug", "Slug", "TargetID", "Labels", "ValidationErrors",
		"ValidationWarnings", "HeadRevisionNum", "LastReleasedRevisionNum",
		"UpstreamRevisionNum", "LastChangeDescription",
	} {
		if !strings.Contains(snapshotUnitSelect, field) {
			t.Errorf("%s is read into UnitMeta but not selected", field)
		}
	}
}

// A space with no release target deploys nowhere, so its units hold definitions, whatever its
// labels say: ConfigHub's own bases are labeled Stage=base, which the label rule did not know.
func TestSnapshotCanonicalByReleaseTarget(t *testing.T) {
	releaseTargetID := uuid.New()
	base := newUnitMeta(&goclientnew.ExtendedUnit{
		Unit:  &goclientnew.Unit{UnitID: uuid.New(), SpaceID: uuid.New()},
		Space: &goclientnew.Space{Labels: map[string]string{"Stage": "base"}},
	})
	deployed := newUnitMeta(&goclientnew.ExtendedUnit{
		Unit:  &goclientnew.Unit{UnitID: uuid.New(), SpaceID: uuid.New()},
		Space: &goclientnew.Space{Labels: map[string]string{"Variant": "base"}, ReleaseTargetID: &releaseTargetID},
	})
	if deployed.SpaceReleaseTargetID != releaseTargetID.String() {
		t.Fatalf("SpaceReleaseTargetID = %q, want %q", deployed.SpaceReleaseTargetID, releaseTargetID)
	}

	var loader SnapshotLoader[string]
	if !loader.canonical(base) {
		t.Error("a unit in a space with no release target should be canonical")
	}
	if loader.canonical(deployed) {
		t.Error("a unit in a space with a release target should not be canonical, whatever its labels")
	}

	// A caller's own rule still decides, from the labels.
	loader.Canonical = IsCanonicalSpace
	if loader.canonical(base) {
		t.Error("the label rule does not know Stage=base")
	}
	if !loader.canonical(deployed) {
		t.Error("the label rule should mark Variant=base canonical")
	}
}
