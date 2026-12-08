// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

// Snapshots (snapshot.go) read a fleet-wide view of ConfigHub configuration: the
// units a filter selects, the resources inside them, and the unit / space /
// target metadata that says where each one lives.
//
// It is the part of a fleet-wide tool that is not about any particular kind of
// configuration. A caller supplies the resource types it cares about and a
// function that turns one resource into its own model; everything between --
// scoping, the two queries, the join, the cluster key -- is here.
package cubapi

import (
	"context"
	"fmt"
	"sort"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// ClusterNone is the cluster key for units a snapshot cannot attribute to a
// cluster: their space has no release target, so there is nothing to name. They
// group under one bucket rather than each space standing in for a cluster of its
// own, which would count things that are not clusters.
const ClusterNone = "None"

// snapshotUnitInclude expands the two related entities a snapshot cannot read off
// the unit row. Space is included for its ReleaseTargetID, which says whether the
// space deploys anywhere, and its Labels -- not for its slug, which the unit
// carries as SpaceSlug. Target is included for its slug, the cluster key, which the
// unit has no field for.
//
// Fetching spaces and targets separately instead was measured and is slower at
// this shape: two more round trips cost more than the joins do over hundreds of
// unit rows.
const snapshotUnitInclude = "SpaceID,TargetID"

// snapshotUnitSelect are the unit fields [UnitMeta] carries. Naming them keeps a
// fleet-wide list from serializing every column of every unit, which is most of
// what a snapshot costs.
const snapshotUnitSelect = "UnitID,SpaceID,SpaceSlug,Slug,TargetID,Labels,ValidationErrors,ValidationWarnings," +
	"HeadRevisionNum,LastReleasedRevisionNum,UpstreamRevisionNum,LastChangeDescription"

// resourceOrderBy makes the fetch reproducible. An unordered query comes back in
// "the database's default order", which the API documents as no promise at all,
// and a caller's own sorts tie-break on the order they were handed. ResourceID
// is the primary key, so ordering by it alone is a total order.
var resourceOrderBy = "ResourceID"

// Origin is where one resource came from: the ConfigHub entities that hold it
// and the cluster a snapshot attributes it to.
type Origin struct {
	// Cluster is the key resources are grouped by, [ClusterNone] when the unit's
	// space has no release target.
	Cluster string
	// Target is the unit's target slug, empty when it has none.
	Target       string
	Space        string
	SpaceID      string
	SpaceLabels  map[string]string
	UnitID       string
	UnitSlug     string
	ResourceName string
	ResourceType string
	// Canonical marks a definition in a space that deploys nowhere, such as a
	// base: shown in inventories, kept out of cluster analysis.
	Canonical bool
}

// UnitMeta is the per-unit metadata a snapshot joins onto resources. It also
// stands on its own: a unit holding none of the resource types a caller asked
// for still appears here, which is what lets a fleet inventory count units the
// resource query cannot see.
type UnitMeta struct {
	UnitID                  string            `json:"unitId"`
	Slug                    string            `json:"slug"`
	SpaceID                 string            `json:"spaceId"`
	SpaceSlug               string            `json:"spaceSlug"`
	SpaceLabels             map[string]string `json:"spaceLabels,omitempty"`
	TargetID                string            `json:"targetId,omitempty"`
	TargetSlug              string            `json:"targetSlug,omitempty"`
	Labels                  map[string]string `json:"labels,omitempty"`
	GateCount               int               `json:"gateCount"`
	WarningCount            int               `json:"warningCount,omitempty"`
	HeadRevisionNum         int64             `json:"headRevisionNum"`
	LastReleasedRevisionNum int64             `json:"lastReleasedRevisionNum,omitempty"`
	UpstreamRevisionNum     int64             `json:"upstreamRevisionNum,omitempty"`
	LastChangeDescription   string            `json:"lastChangeDescription,omitempty"`

	// SpaceReleaseTargetID is the release target of the unit's space, empty when
	// the space has none and so deploys nowhere.
	SpaceReleaseTargetID string `json:"spaceReleaseTargetId,omitempty"`

	// TargetSpaceSlug is the slug of the Space the unit's target is in.
	TargetSpaceSlug string `json:"targetSpaceSlug,omitempty"`
}

// Gated reports whether the unit has any ValidationErrors attached.
func (u UnitMeta) Gated() bool { return u.GateCount > 0 }

// Unreleased reports whether the unit's head revision has not been captured by a
// release. Publishing a release advances LastReleasedRevisionNum, so it is the
// field that answers "is what is authored here the thing that was published". For
// a backing Unit, which holds a ConfigHub entity's configuration and is never
// released, it is the revision the entity last took.
func (u UnitMeta) Unreleased() bool {
	return u.LastReleasedRevisionNum == 0 || u.LastReleasedRevisionNum < u.HeadRevisionNum
}

// Snapshot is one fleet-wide read: every resource a caller asked for, and the
// metadata of every unit in scope.
type Snapshot[R any] struct {
	// Resources is every resource that was read, canonical ones included.
	Resources []R
	// Units is in-scope unit metadata by UnitID.
	Units map[string]UnitMeta
	// Filter is the unit `where` predicate the snapshot was scoped by; empty
	// means the whole fleet the caller can view.
	Filter string `json:"filter,omitempty"`
}

// IsCanonicalUnit reports whether a unit's space holds definitions rather than
// deployed configuration: it has no release target, so nothing in it is
// delivered anywhere. That is the space's own record of being a base, and needs
// no label to be set on it.
func IsCanonicalUnit(meta UnitMeta) bool {
	return meta.SpaceReleaseTargetID == ""
}

// IsCanonicalSpace reports whether a space is labeled as holding definitions
// rather than deployed configuration: the standard Variant=base label marks a
// base or template space, and a `role` label of base or policy is treated the
// same way. It is for a [SnapshotLoader.Canonical] that goes by labels, where a
// fleet's bases have release targets of their own.
func IsCanonicalSpace(labels map[string]string) bool {
	switch labels["Variant"] {
	case "base":
		return true
	}
	switch labels["role"] {
	case "base", "policy":
		return true
	}
	return false
}

// DefaultClusterKey names the cluster a unit's resources belong to: its target
// slug, or [ClusterNone] when its space has no release target. Where targets in
// several Spaces share a slug, as every cluster "cub cluster up" makes names its
// target "target", the loader qualifies it with the target's Space instead:
// see [QualifiedClusterKey].
func DefaultClusterKey(meta UnitMeta) string {
	if meta.TargetSlug != "" {
		return meta.TargetSlug
	}
	return ClusterNone
}

// QualifiedClusterKey names the cluster of a unit whose target slug other
// targets share: <target space>/<target slug>.
func QualifiedClusterKey(meta UnitMeta) string {
	if meta.TargetSlug == "" || meta.TargetSpaceSlug == "" {
		return DefaultClusterKey(meta)
	}
	return meta.TargetSpaceSlug + "/" + meta.TargetSlug
}

// SnapshotLoader reads a fleet snapshot. The zero value is not usable: New is
// required, and so is one of ResourceTypes or ResourceWhere.
type SnapshotLoader[R any] struct {
	// ResourceTypes are the exact ResourceTypes to read, e.g.
	// "apps/v1/Deployment". They become one IN clause, which is how a union of
	// values is written in a filter language that has no OR. Naming versions
	// exactly means a new API version has to be added here.
	ResourceTypes []string

	// ResourceWhere replaces ResourceTypes with a raw clause, for a set that
	// cannot be enumerated -- an API group whose kinds are open-ended, say.
	// Prefer ResourceTypes: an exact list needs no pattern and no re-matching.
	ResourceWhere string

	// Toolchain scopes both queries to one toolchain type, e.g.
	// "Kubernetes/YAML". Defaults to [DefaultToolchainType].
	//
	// It is a field rather than a clause in UnitWhere because ToolchainType is a
	// column on the resource as well as on the unit, so naming it once puts the
	// term in both queries, where each is narrowed by it in SQL.
	Toolchain string

	// UnitWhere further scopes which units are in scope at all, ANDed with the
	// caller's predicate. Empty means the toolchain alone decides.
	UnitWhere string

	// ClusterKey names the cluster a unit's resources belong to. Defaults to
	// [DefaultClusterKey], or [QualifiedClusterKey] for a target whose slug a
	// target in another Space shares. Override it where the cluster a caller
	// reports is not the target the configuration is delivered to.
	//
	// The default depends on targets outside the snapshot: creating a target
	// whose slug another Space's target already has renames that cluster from
	// <slug> to <space>/<slug>, and the shared slugs are judged from the targets
	// the caller can view. A caller that keys anything durable on the cluster
	// name, or that needs it the same for every user, should set ClusterKey.
	ClusterKey func(UnitMeta) string

	// Canonical reports whether a space holds definitions rather than deployed
	// configuration, from its labels. When it is nil, [IsCanonicalUnit] decides,
	// by whether the space has a release target.
	Canonical func(spaceLabels map[string]string) bool

	// Keep, when set, decides whether a resource that came back is kept. Use it
	// where ResourceWhere is broader than the set actually wanted: a filter
	// literal cannot carry a backslash, so a pattern's dots match any character
	// and the clause can only be written broader than intended, never narrower.
	Keep func(Origin) bool

	// New builds the caller's own resource from its origin and its
	// configuration, which arrives as already-parsed JSON. It is called once per
	// resource read, in the order the query returned them.
	New func(Origin, map[string]any) R
}

func (l SnapshotLoader[R]) toolchain() string {
	if l.Toolchain != "" {
		return l.Toolchain
	}
	return DefaultToolchainType
}

func (l SnapshotLoader[R]) clusterKey(meta UnitMeta, shared map[string]bool) string {
	if l.ClusterKey != nil {
		return l.ClusterKey(meta)
	}
	if shared[meta.TargetSlug] {
		return QualifiedClusterKey(meta)
	}
	return DefaultClusterKey(meta)
}

// sharedTargetSlugs are the slugs of the in-scope units' targets that targets in
// more than one Space have. It asks the organization's targets rather than
// judging from the units in scope, so a cluster is named the same whatever a
// caller's predicate selects.
//
// The slugs are named in the query only when the filter fits: going over
// [MaxFilterLength] is a 400, so a fleet with more distinct slugs than fit reads
// every target instead. Only the selected columns come back, and slugs out of
// scope are never looked up.
func sharedTargetSlugs(ctx context.Context, c *Client, inScope map[string]UnitMeta) (map[string]bool, error) {
	seen := map[string]bool{}
	var slugs []string
	for _, m := range inScope {
		if m.TargetSlug != "" && !seen[m.TargetSlug] {
			seen[m.TargetSlug] = true
			slugs = append(slugs, m.TargetSlug)
		}
	}
	shared := map[string]bool{}
	if len(slugs) == 0 {
		return shared, nil
	}
	sort.Strings(slugs)
	targets, err := ListTargets(ctx, c, targetSlugWhere(slugs), ListOpts{Select: "TargetID,SpaceID,Slug"})
	if err != nil {
		return nil, fmt.Errorf("list targets: %w", err)
	}
	return sharedSlugs(targets), nil
}

// targetSlugWhere names the slugs when the filter fits in [MaxFilterLength], and
// is empty, every target, when it does not.
func targetSlugWhere(slugs []string) Where {
	if named := (Where{}).InStrings("Slug", slugs); len(named.String()) <= MaxFilterLength {
		return named
	}
	return Where{}
}

// sharedSlugs are the slugs more than one of the targets has.
func sharedSlugs(targets []*goclientnew.ExtendedTarget) map[string]bool {
	spaces := map[string]map[string]bool{}
	for _, t := range targets {
		if t.Target == nil {
			continue
		}
		if spaces[t.Target.Slug] == nil {
			spaces[t.Target.Slug] = map[string]bool{}
		}
		spaces[t.Target.Slug][t.Target.SpaceID.String()] = true
	}
	shared := map[string]bool{}
	for slug, s := range spaces {
		if len(s) > 1 {
			shared[slug] = true
		}
	}
	return shared
}

func (l SnapshotLoader[R]) canonical(meta UnitMeta) bool {
	if l.Canonical != nil {
		return l.Canonical(meta.SpaceLabels)
	}
	return IsCanonicalUnit(meta)
}

// resourceWhere is the clause selecting the resource types to read. A type name
// that cannot appear in a filter literal is reported through the returned
// filter's [Where.Err].
func (l SnapshotLoader[R]) resourceWhere() (Where, error) {
	if l.ResourceWhere != "" {
		return NewWhere(l.ResourceWhere), nil
	}
	if len(l.ResourceTypes) == 0 {
		return Where{}, fmt.Errorf("cubapi: snapshot loader needs ResourceTypes or ResourceWhere")
	}
	w := Where{}.InStrings("ResourceType", l.ResourceTypes)
	return w, w.Err()
}

// Load reads the snapshot, scoped by a single ConfigHub unit `where` predicate;
// empty means everything the caller can view. The predicate may reference unit,
// space and target metadata, and the server applies it.
//
// Where it applies it is worth knowing when a scope can be written more than one
// way. A term naming the unit's own columns -- Slug, Labels, ToolchainType,
// SpaceID -- is compiled into the SQL query. A term prefixed with another entity
// -- Space.Labels.Environment, Target.Slug -- cannot be, so the server
// expands that entity for every row the SQL query returned and evaluates the
// term afterwards. Both answer the same question; only the first narrows the
// read. Prefer a unit-level term where the caller has the choice.
func (l SnapshotLoader[R]) Load(ctx context.Context, c *Client, where string) (*Snapshot[R], error) {
	if l.New == nil {
		return nil, fmt.Errorf("cubapi: snapshot loader needs New")
	}
	resourceWhere, err := l.resourceWhere()
	if err != nil {
		return nil, err
	}

	units, err := ListUnits(ctx, c, Where{}.Eq("ToolchainType", l.toolchain()).And(l.UnitWhere).And(where),
		ListOpts{Include: snapshotUnitInclude, Select: snapshotUnitSelect})
	if err != nil {
		return nil, fmt.Errorf("list units: %w", err)
	}

	inScope := make(map[string]UnitMeta, len(units))
	unitIDs := make([]goclientnew.UUID, 0, len(units))
	for _, eu := range units {
		if eu.Unit == nil || eu.Unit.UnitID == (goclientnew.UUID{}) {
			continue
		}
		meta := newUnitMeta(eu)
		inScope[meta.UnitID] = meta
		unitIDs = append(unitIDs, eu.Unit.UnitID)
	}

	shared := map[string]bool{}
	if l.ClusterKey == nil {
		if shared, err = sharedTargetSlugs(ctx, c, inScope); err != nil {
			return nil, err
		}
	}

	extended, err := listSnapshotResources(ctx, c,
		resourceWhere.Eq("ToolchainType", l.toolchain()), unitIDs)
	if err != nil {
		return nil, fmt.Errorf("list resources: %w", err)
	}

	resources := make([]R, 0, len(extended))
	for _, er := range extended {
		if er.Resource == nil || er.Resource.Data == nil {
			continue
		}
		r := er.Resource
		meta, ok := inScope[r.UnitID.String()]
		if !ok {
			continue // out of scope
		}
		space := r.SpaceSlug
		if space == "" {
			space = meta.SpaceSlug
		}
		origin := Origin{
			Cluster:      l.clusterKey(meta, shared),
			Target:       meta.TargetSlug,
			Space:        space,
			SpaceID:      r.SpaceID.String(),
			SpaceLabels:  meta.SpaceLabels,
			UnitID:       r.UnitID.String(),
			UnitSlug:     firstNonEmpty(r.UnitSlug, meta.Slug),
			ResourceName: r.ResourceName,
			ResourceType: r.ResourceType,
			Canonical:    l.canonical(meta),
		}
		if l.Keep != nil && !l.Keep(origin) {
			continue
		}
		resources = append(resources, l.New(origin, r.Data))
	}

	return &Snapshot[R]{Resources: resources, Units: inScope, Filter: where}, nil
}

// listSnapshotResources reads the resources inside the in-scope units from the
// Resource entity, which mirrors the configuration in each unit's data and is
// queried in SQL.
//
// The units are named by ID rather than by re-sending the caller's predicate:
// that predicate selects units and is written against unit attributes, which the
// resource query would need re-spelled with a `Unit.` prefix, and the IDs are
// already in hand from the unit list a snapshot needs anyway.
//
// Correctness comes from the join onto the in-scope unit metadata, not from this
// query: a resource whose unit is out of scope is dropped when the two are
// joined. The clauses here are what keep the server from sending rows that would
// only be discarded. ResourceType, ToolchainType and UnitID are all columns on
// the resource, so all three narrow the read in SQL.
//
// The UnitID list is the one clause that cannot always be sent: it grows with
// the fleet, and going over [MaxFilterLength] is a 400, not a truncated answer.
// So it goes in only when the rendered filter fits without it, and a fleet-wide
// run simply reads more rows and discards them.
func listSnapshotResources(ctx context.Context, c *Client, where Where, unitIDs []goclientnew.UUID) ([]*goclientnew.ExtendedResource, error) {
	if len(unitIDs) == 0 {
		return nil, nil
	}
	if scoped := where.In("UnitID", unitIDs); len(scoped.String()) <= MaxFilterLength {
		where = scoped
	}

	// No Include: the space and unit slugs are columns on the row, and the target
	// slug comes from the unit metadata already loaded. No RawData either: Data
	// is the resource's configuration as parsed JSON, which is what a caller
	// walks.
	return ListResources(ctx, c, where, ListOpts{},
		func(p *goclientnew.ListAllResourcesParams) { p.OrderBy = &resourceOrderBy })
}

func newUnitMeta(eu *goclientnew.ExtendedUnit) UnitMeta {
	meta := UnitMeta{
		UnitID:                  eu.Unit.UnitID.String(),
		Slug:                    eu.Unit.Slug,
		SpaceID:                 eu.Unit.SpaceID.String(),
		SpaceSlug:               eu.Unit.SpaceSlug,
		Labels:                  eu.Unit.Labels,
		GateCount:               len(eu.Unit.ValidationErrors),
		WarningCount:            len(eu.Unit.ValidationWarnings),
		HeadRevisionNum:         eu.Unit.HeadRevisionNum,
		LastReleasedRevisionNum: eu.Unit.LastReleasedRevisionNum,
		UpstreamRevisionNum:     eu.Unit.UpstreamRevisionNum,
		LastChangeDescription:   eu.Unit.LastChangeDescription,
	}
	if eu.Unit.TargetID != nil {
		meta.TargetID = eu.Unit.TargetID.String()
	}
	if eu.Space != nil {
		meta.SpaceLabels = eu.Space.Labels
		if eu.Space.ReleaseTargetID != nil {
			meta.SpaceReleaseTargetID = eu.Space.ReleaseTargetID.String()
		}
	}
	if eu.Target != nil {
		meta.TargetSlug = eu.Target.Slug
		meta.TargetSpaceSlug = eu.Target.SpaceSlug
	}
	return meta
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
