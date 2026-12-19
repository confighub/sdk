// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package api

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// NOTE: Move is not currently supported.

// Mutation Type is the type of mutation performed on the associated configuration element.
type MutationType string

const (
	// No mutations at the level.
	MutationTypeNone MutationType = "None"
	// Add new configuration at the level.
	MutationTypeAdd MutationType = "Add"
	// Update part of the configuration at the level.
	MutationTypeUpdate MutationType = "Update"
	// Replace all of the configuration at the level (equivalent of Delete + Add).
	MutationTypeReplace MutationType = "Replace"
	// Delete the configuration at the level.
	MutationTypeDelete MutationType = "Delete"
)

type ResourceMutation struct {
	Resource             ResourceInfo              `description:"Identifiers of the resource to which the mutations correspond"`
	ResourceMutationInfo MutationInfo              `description:"Resource-level mutation information, such as for Add, Delete, or Replace"`
	PathMutationMap      MutationMap               `description:"Path-level mutation information; more deeply nested paths override values represented at higher levels"`
	ArrayOrders          ArrayOrderMap             `json:",omitempty" description:"For merge-keyed arrays whose element set or order changed in this mutation: the desired sequence of merge-key values in source order, keyed by the array's parent path. PatchMutations applies this as a reorder pass after path mutations so positional associative arrays (e.g., Kubernetes initContainers, env, ports) preserve source-side ordering rather than landing append-on-clash."`
	ArrayElementAliases  ArrayElementAliasMap      `json:",omitempty" description:"For merge-keyed arrays in which an element was renamed (its merge-key value changed): the array parent path mapped to a previous-merge-key -> new-merge-key map. PatchMutations rewrites the matched element's merge-key field accordingly so child paths and ArrayOrders entries resolve under the new key."`
	Aliases              map[ResourceName]struct{} `json:",omitempty" description:"Names (with scopes, if any) used in current and prior revisions of this resource"`
	AliasesWithoutScopes map[ResourceName]struct{} `json:",omitempty" description:"Names without scopes used in current and prior revisions of this resource"`
}
type ResourceMutationList []ResourceMutation

type MutationMap map[ResolvedPath]MutationInfo

// ResourceProtection specifies, for the deprecated /protection API, which paths of one resource
// are local overrides a merge must not overwrite. Each entry in Protected maps a path to its new
// value: true gives the path the Unit's Override guard, false removes it.
//
// The empty ResolvedPath addresses the resource as a whole, as it does in ResourceGuards. A
// merge withholds every change to a resource protected as a whole -- its deletion and its
// replacement included -- whatever its path entries say, which is the only way to protect a
// resource a change added whole, since that has no path entries of its own.
//
// Consumed by the set-protection function via yamlkit.SetProtection.
type ResourceProtection struct {
	Resource  ResourceInfo          `description:"The resource whose protection is being set: ResourceName, its whole name (namespace/name) or a name it had before a rename, or ResourceNameWithoutScope, a name without its namespace that has to match one resource; ResourceType, in any API version, is optional"`
	Protected map[ResolvedPath]bool `description:"Map of path to whether it is a local override: true gives the path the Unit's Override guard, false removes it. A list element is named by merge key or by position, and * stands for every element or key there is. The empty path addresses the resource as a whole"`
}

// ArrayOrderMap records, for each merge-keyed array path whose element set or
// order changed in a ResourceMutation, the desired sequence of merge-key values
// in source order. PatchMutations consumes this to reorder the target's array
// after path mutations are applied, so positional associative arrays (e.g.,
// Kubernetes initContainers, env, ports) preserve source-side ordering rather
// than collecting Adds at the end.
type ArrayOrderMap map[ResolvedPath][]string

// ArrayElementAliasMap records merge-key renames detected at the element level
// inside a merge-keyed array. The outer key is the array's parent path; the
// inner map is from the previous merge-key value to the new merge-key value.
// PatchMutations rewrites the merge-key field on each affected element after
// applying path mutations and before the reorder pass, so child paths and
// ArrayOrders entries (which use the new key) resolve correctly while
// SubtractMutations (which compares paths between source and target diffs)
// can keep using the previous key — the diff path encoded in PathMutationMap
// stays under the previous key for that reason.
type ArrayElementAliasMap map[ResolvedPath]map[string]string

// TODO: should Value be []byte?
// NOTE: If we put a comment on MutationType, then the go client generator incorrectly wraps
// it with an object and the JSON can't be decoded properly.
// Comment: type of mutation performed on the associated configuration element

type MutationInfo struct {
	MutationType MutationType `description:"Type of mutation performed on the associated configuration element: Add, Update, Replace, Delete, or None, if no change"`
	Index        int64        `description:"Function index or sequence number corresponding to the change"`
	// Protected says an operation must leave the path alone. In the protection argument of the
	// patch-mutations and reset functions it is set per operation, from the Mutations the
	// operation selects. On a Unit's stored MutationSources it said the target chose the value
	// locally, and is deprecated and no longer read there: a local override is an Override
	// guard, on the Unit's PathAnnotations. Values stored before that are kept as they were.
	Protected bool   `json:",omitempty" description:"In the protection argument of the patch-mutations and reset functions, that the operation must leave the path alone. On a Unit's stored MutationSources, deprecated and no longer read: a local override a merge must not overwrite is an Override guard, in the Unit's PathAnnotations. True on paths stored as local overrides before that"`
	Value     string `description:"Removed configuration data if MutationType is Delete and otherwise the new data. Empty on the resource-level entry of a Unit's or Revision's stored MutationSources, which records which Mutation added, replaced or deleted a resource, or, as an Update, which push of an external source took over a resource that was already there, but not its body: read the body from the data of that Mutation's Revision, or of the Revision before it for a Delete"`
	Patch     string `json:",omitempty" description:"Line-level patch for multi-line string updates, in unified diff format. When present on an Update, PatchMutations applies this to the target value instead of replacing with Value. Falls back to Value if the patch cannot be applied cleanly."`
}

type MutationMapEntry struct {
	Path         ResolvedPath
	MutationInfo *MutationInfo
}

// ConflictReason describes why a mutation was dropped from a patch instead of
// being applied. Surfaced via SubtractMutations and PatchMutations.
type ConflictReason string

const (
	// ConflictReasonSubtracted: the source mutation was removed by
	// SubtractMutations because the target had its own mutation at the same
	// path or under an ancestor of the source path.
	ConflictReasonSubtracted ConflictReason = "Subtracted"
	// ConflictReasonDeleteShadowed: the source mutation was a Delete on a
	// path or resource and the target had child mutations under it. The
	// Delete still applies (what the target edited has nowhere to live once
	// it is gone); this conflict surfaces each lost target mutation so the
	// caller can see what was discarded. A Delete of a map or of a list with
	// a merge key removes only the keys and elements the source had, so a
	// key or element only the target added is kept and not reported. The
	// conflict's Path is the displaced target path; Source is the
	// source-side parent Delete; Target is the displaced target mutation.
	ConflictReasonDeleteShadowed ConflictReason = "DeleteShadowed"
	// ConflictReasonProtectedPath: a path or resource in the patch was
	// skipped by PatchMutations because its protection argument -- a Link's
	// WhereMutation -- had Protected=true on it (directly or via an ancestor
	// path). A local override is an Override guard, reported as Guarded.
	ConflictReasonProtectedPath ConflictReason = "ProtectedPath"
	// ConflictReasonUnresolvedPath: a path in the patch couldn't be fully
	// resolved against the target document — typically because the
	// merge-key value at an associative segment didn't match any element
	// in the target. PatchMutations skips Update and Delete in this case.
	// (Add/Replace falls back to appending instead and does not produce
	// this conflict.)
	ConflictReasonUnresolvedPath ConflictReason = "UnresolvedPath"
	// ConflictReasonExclusiveWithheld: the patch set one member of a set of
	// mutually exclusive sibling fields and the target owned another, so the
	// patch's member was withheld — the target keeps the source it chose.
	// Applying this conflict performs the switch: replayed on its own there
	// is no ownership to withhold it, so the patch's member lands and the
	// target's is cleared.
	ConflictReasonExclusiveWithheld ConflictReason = "ExclusiveWithheld"
	// ConflictReasonExclusiveCleared: a member of a set of mutually exclusive
	// sibling fields was removed from the target because nothing could keep
	// it — the discriminator the merge left in place does not permit it, or
	// the patch set a member the target had no claim to. Target carries the
	// removed value. This is the reverse of every other reason: the patch
	// applied, and what is reported is what the target lost to it.
	ConflictReasonExclusiveCleared ConflictReason = "ExclusiveCleared"
	// ConflictReasonGuarded: a path in the patch carried a guard -- a recorded reason its
	// value is what it is -- that the operation's Clearance did not cover, so the write was
	// withheld. The conflict carries the guard in Guard, so the report can say which reason
	// stopped it rather than only that something did.
	//
	// Distinct from ProtectedPath, which says the target claimed the path and gives no
	// reason. A guarded path names its reason, and an operation that knows about that reason
	// may write it.
	ConflictReasonGuarded ConflictReason = "Guarded"
	// ConflictReasonGuardWithheld: a guard *change* the source made did not propagate,
	// because the operation was not cleared for the guards the target already has at that
	// path. GuardChange carries the withheld delta.
	//
	// Distinct from Guarded, which is a *value* a guard stopped. The two occur
	// independently: a merge can land the value and withhold the guard change, or the
	// reverse. Reporting it is not optional -- a base that adds a policy exception and a
	// variant that silently does not receive it is exactly the failure the guard exists to
	// prevent, and it would otherwise be invisible, since the data merged cleanly and
	// nothing else would say a word.
	ConflictReasonGuardWithheld ConflictReason = "GuardWithheld"
	// ConflictReasonReplayFailed: a replayed function errored against the target,
	// as distinct from finding nothing to do. The merge falls back to the anchored
	// patch for that Mutation, and reports this so the failure is visible: a
	// function that cannot run here is worth looking at, while one that runs and
	// matches nothing deliberately is not (see docs/design/function-replayability.md).
	ConflictReasonReplayFailed ConflictReason = "ReplayFailed"
)

// ReplayOutcome records what a merge did with one Mutation of the source range: whether the
// invocation that produced it was re-executed against the target, and if not, why not.
//
// It is not derivable after the fact from the resulting data, and it is the first thing anyone
// debugging a surprising merge wants. ReplayedNoEffect in particular is worth recording
// precisely because it is silent by design -- a function that matched nothing produces no
// error and no change.
type ReplayOutcome string

const (
	// ReplayOutcomeReplayed: the stored invocation was re-executed against the target and
	// changed something.
	ReplayOutcomeReplayed ReplayOutcome = "Replayed"
	// ReplayOutcomeReplayedNoEffect: re-executed, and matched nothing. Usually a resource or
	// element the target has renamed or does not have. Deliberately not a conflict.
	ReplayOutcomeReplayedNoEffect ReplayOutcome = "ReplayedNoEffect"
	// ReplayOutcomeNotReplayable: excluded before execution -- the function does not declare
	// Replayable, or the stored invocation disqualifies itself. ReplayReason says which.
	ReplayOutcomeNotReplayable ReplayOutcome = "NotReplayable"
	// ReplayOutcomeUnavailable: replay was not possible here rather than not allowed -- the
	// function no longer exists, its signature no longer accepts the stored arguments, or it
	// ran on a Channel's client.
	ReplayOutcomeUnavailable ReplayOutcome = "ReplayUnavailable"
	// ReplayOutcomeFailed: executed and errored. The patch ran instead, and a
	// ConflictReasonReplayFailed was recorded.
	ReplayOutcomeFailed ReplayOutcome = "ReplayFailed"
	// ReplayOutcomePatched: never a replay candidate -- an opaque Revision, or a Mutation
	// produced by a Trigger or a Link, or one in a Revision that fell back as a whole. A
	// merge run without replay records no outcome at all rather than this one, so that a
	// merge that never considered replay stays distinguishable from one that declined.
	ReplayOutcomePatched ReplayOutcome = "Patched"
)

// MutationConflict records that a mutation in a patch was not applied because
// of an interaction with the target's own state (subtraction, the target's protection,
// or unresolved associative path). Conflicts are advisory: the patched output
// is correct as-is, but the conflict tells the caller what part of the patch
// they wanted to apply was dropped, so they can surface it as a merge issue.
type MutationConflict struct {
	Reason   ConflictReason `description:"Why the mutation was dropped"`
	Resource ResourceInfo   `description:"Resource the mutation applied to"`
	Path     ResolvedPath   `json:",omitempty" description:"Path of the mutation; empty for resource-level conflicts"`
	// Source.Index is the MutationNum of the Mutation that made the withheld change: of the Unit
	// UnitID names, or of this Unit when UnitID is zero. A replay reads it to withhold what the
	// source withheld from the change it re-runs. Zero on conflicts recorded before it was set.
	Source MutationInfo  `description:"The dropped source-side mutation. Its Index is the MutationNum of the Mutation that made the change: of the unit UnitID names, or of this unit when UnitID is not set; 0 when unknown"`
	Target *MutationInfo `json:",omitempty" description:"The target-side mutation that caused the drop, when applicable (Subtracted, DeleteShadowed)"`
	// UnitID identifies the other unit involved in this conflict (the upstream
	// unit for upgrade/merge, or the link target for resolve). Set by the
	// caller after PatchMutations returns; PatchMutations itself doesn't know
	// about ConfigHub units. Zero when not set or not applicable.
	UnitID uuid.UUID `json:",omitempty,omitzero" description:"ID of the other unit involved in the conflict (upstream for upgrade/merge, link target for resolve)"`
	// Details carries text the Reason alone cannot: which invocation failed and what it
	// reported, for ReplayFailed, and for UnresolvedPath at a string holding a document, such as
	// JSON in a ConfigMap, which paths inside the document had no place in the target. The other
	// path-level conflicts need no explanation beyond Reason, Resource, and Path, and leave this
	// empty.
	Details string `json:",omitempty" description:"Explanation the Reason alone cannot carry, such as the error text of a failed replay"`
	// Guard is the guard that withheld the write, for Guarded. Typed rather than folded into
	// Details because it is matched on, not only read: deciding what to do about a withheld
	// change starts with which class of reason stopped it.
	Guard *WithheldGuard `json:",omitempty" description:"For Guarded: the guard the operation's clearance did not cover"`
	// Guards is every guard that withheld the write, of which Guard is the first. A path can
	// carry several the operation was not cleared for, and each is a reason: deciding the
	// conflict is understood, or recording that it is, has to be about all of them.
	Guards []WithheldGuard `json:",omitempty" description:"For Guarded and GuardWithheld: every guard the operation's clearance did not cover, those it forbade with DoesNotExist first and then in key order. Guard is the first of them."`
	// GuardChange is the withheld guard delta, for GuardWithheld. Typed rather than
	// serialized into Source.Value, which is a MutationInfo and cannot describe a delta:
	// applying this conflict has to know the direction, so that an applied removal removes.
	GuardChange *GuardDelta `json:",omitempty" description:"For GuardWithheld: the guard change that did not propagate"`
}

type MutationConflictList []MutationConflict

func HasMutations(mutations ResourceMutationList) bool {
	for i := range mutations {
		if mutations[i].ResourceMutationInfo.MutationType != MutationTypeNone {
			return true
		}
	}
	return false
}

// SortedMutationMapEntries returns the entries of a MutationMap sorted by path.
// Paths are split into segments on "." (dots within segments are escaped as ~1).
// Numeric segments are compared numerically so that array indices sort correctly
// (e.g., "env.2" < "env.10"). Parent paths sort before children.
func SortedMutationMapEntries(m MutationMap) []MutationMapEntry {
	entries := make([]MutationMapEntry, 0, len(m))
	for path, info := range m {
		infoCopy := info
		entries = append(entries, MutationMapEntry{Path: path, MutationInfo: &infoCopy})
	}
	slices.SortFunc(entries, func(a, b MutationMapEntry) int {
		return comparePathsNumerically(string(a.Path), string(b.Path))
	})
	return entries
}

// comparePathsNumerically compares two dot-separated paths segment by segment.
// Numeric segments are compared as integers; non-numeric segments are compared
// lexicographically. Shorter paths sort before longer paths when all leading
// segments are equal (parent before child).
func comparePathsNumerically(a, b string) int {
	segsA := strings.Split(a, ".")
	segsB := strings.Split(b, ".")
	n := min(len(segsA), len(segsB))
	for k := range n {
		sa, sb := segsA[k], segsB[k]
		na, errA := strconv.Atoi(sa)
		nb, errB := strconv.Atoi(sb)
		if errA == nil && errB == nil {
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
			continue
		}
		if sa != sb {
			if sa < sb {
				return -1
			}
			return 1
		}
	}
	if len(segsA) < len(segsB) {
		return -1
	}
	if len(segsA) > len(segsB) {
		return 1
	}
	return 0
}

// PathPrefixIndex provides efficient lookup of child paths (paths that start with a
// given prefix + ".") using binary search on a sorted slice of paths. It is built from
// a MutationMap and used by AddMutations and SubtractMutations to avoid iterating over
// all paths when checking for prefix relationships.
type PathPrefixIndex struct {
	SortedPaths []ResolvedPath
}

// NewPathPrefixIndex builds a PathPrefixIndex from a MutationMap.
func NewPathPrefixIndex(m MutationMap) *PathPrefixIndex {
	paths := make([]ResolvedPath, 0, len(m))
	for path := range m {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return &PathPrefixIndex{SortedPaths: paths}
}

// HasChildPath returns true if any path in the index starts with prefix + ".".
// Uses binary search for O(log n) performance.
func (idx *PathPrefixIndex) HasChildPath(prefix ResolvedPath) bool {
	target := prefix + "."
	// Binary search for the first path >= target
	i := sort.Search(len(idx.SortedPaths), func(i int) bool {
		return idx.SortedPaths[i] >= target
	})
	return i < len(idx.SortedPaths) && strings.HasPrefix(string(idx.SortedPaths[i]), string(target))
}

// ChildPaths returns all paths in the index that start with prefix + ".".
// Uses binary search to find the range, returning O(log n + k) where k is the result count.
func (idx *PathPrefixIndex) ChildPaths(prefix ResolvedPath) []ResolvedPath {
	target := prefix + "."
	// Binary search for the first path >= target
	start := sort.Search(len(idx.SortedPaths), func(i int) bool {
		return idx.SortedPaths[i] >= target
	})
	var result []ResolvedPath
	for i := start; i < len(idx.SortedPaths); i++ {
		if !strings.HasPrefix(string(idx.SortedPaths[i]), string(target)) {
			break
		}
		result = append(result, idx.SortedPaths[i])
	}
	return result
}

// FindAncestorPath walks up from path to find the most specific ancestor (or exact match)
// present in the map. It iteratively removes the last path segment and checks for a match.
// Since dots within segments are escaped as ~1, splitting on "." is safe.
// Returns the matching path, its MutationInfo, and whether a match was found.
func FindAncestorPath(m MutationMap, path ResolvedPath) (ResolvedPath, MutationInfo, bool) {
	p := string(path)
	for {
		if info, ok := m[ResolvedPath(p)]; ok {
			return ResolvedPath(p), info, true
		}
		lastDot := strings.LastIndex(p, ".")
		if lastDot < 0 {
			break
		}
		p = p[:lastDot]
	}
	return "", MutationInfo{}, false
}

// HasAncestorPath returns true if any ancestor of path (not including path itself) exists
// in the map. An ancestor is a path formed by removing one or more trailing segments.
func HasAncestorPath(m MutationMap, path ResolvedPath) bool {
	p := string(path)
	for {
		lastDot := strings.LastIndex(p, ".")
		if lastDot < 0 {
			break
		}
		p = p[:lastDot]
		if _, ok := m[ResolvedPath(p)]; ok {
			return true
		}
	}
	return false
}

// IsUUID returns true if s looks like a valid UUID (8-4-4-4-12 hex format).
// Used to avoid matching on placeholder or other non-UUID ResourceID values.
func IsUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
		} else if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// ResourceMutationIndex provides efficient lookup of resources in a ResourceMutationList. It is
// used by AddMutations, SubtractMutations, PatchMutations, and FindMutationIndex to match
// resources consistently. Resources are matched as ResourceIndex matches them -- the type
// without its API version, and the name with its scope or, when that names one resource,
// without it -- and then by the names they had before a rename, recorded in
// AliasesWithoutScopes.
type ResourceMutationIndex struct {
	resources *ResourceIndex
	// aliases maps a name an indexed resource had, without its scope, to the resource's
	// position.
	aliases map[ResourceTypeAndName][]int
}

// Resources lists the resources a ResourceMutationList records.
func (mutations ResourceMutationList) Resources() []ResourceInfo {
	resources := make([]ResourceInfo, len(mutations))
	for i := range mutations {
		resources[i] = mutations[i].Resource
	}
	return resources
}

// NewResourceMutationIndex builds an index from a ResourceMutationList. Of several entries for
// one resource, the last is found, unless Choose says otherwise.
func NewResourceMutationIndex(identifier ResourceIdentifier, mutations ResourceMutationList) *ResourceMutationIndex {
	idx := &ResourceMutationIndex{
		resources: NewResourceIndex(identifier, mutations.Resources()),
		aliases:   make(map[ResourceTypeAndName][]int, len(mutations)),
	}
	for i := range mutations {
		for alias := range mutations[i].AliasesWithoutScopes {
			aliasKey := idx.keyWithoutScope(mutations[i].Resource, alias)
			idx.aliases[aliasKey] = append(idx.aliases[aliasKey], i)
		}
	}
	return idx
}

// Choose sets how the index picks one of several entries that record the same resource, given
// their positions in ascending order.
func (idx *ResourceMutationIndex) Choose(choose func(positions []int) int) {
	idx.resources.Choose = choose
}

// Counterparts tells the index the resources it is matched against (see
// ResourceIndex.Counterparts).
func (idx *ResourceMutationIndex) Counterparts(resources []ResourceInfo) {
	idx.resources.Counterparts(resources)
}

// Find looks up a resource in the index using multiple strategies:
//  1. Its type and name, as ResourceIndex matches them
//  2. callerAliases against indexed mutation names
//  3. Indexed mutation aliases against the caller's name
//  4. callerAliases against indexed mutation aliases
//
// The last step pairs a resource that both sides renamed from a name they shared, as when a
// copy was given a prefixed name and its original was renamed later: neither side's current
// name is among the other's names, but both record the one they started from.
//
// A name that matches several resources without its scope matches none of them, and so do
// aliases that lead to several.
func (idx *ResourceMutationIndex) Find(resource ResourceInfo, callerAliases map[ResourceName]struct{}) (int, bool) {
	// 1. Type and name
	if i, ok := idx.resources.Find(resource); ok {
		return i, true
	}
	// 2. Caller's aliases against indexed names
	for _, alias := range slices.Sorted(maps.Keys(callerAliases)) {
		if match := idx.resources.MatchWithoutScope(idx.keyWithoutScope(resource, alias)); match.Found {
			return match.Position, true
		}
	}
	// 3. Indexed mutation aliases against caller's name
	key := ResourceTypeAndNameFromResourceInfo(idx.resources.identifier, resource)
	if idx.resources.counterparts != nil && len(idx.resources.counterparts[key]) > 1 {
		return 0, false
	}
	if match := idx.resources.unique(idx.aliases[key]); match.Found {
		return match.Position, true
	}
	// 4. Caller's aliases against indexed aliases
	var positions []int
	for alias := range callerAliases {
		for _, position := range idx.aliases[idx.keyWithoutScope(resource, alias)] {
			if !slices.Contains(positions, position) {
				positions = append(positions, position)
			}
		}
	}
	slices.Sort(positions)
	if match := idx.resources.unique(positions); match.Found {
		return match.Position, true
	}
	return 0, false
}

// keyWithoutScope is the key of a resource of the given resource's type under another name
// without scope.
func (idx *ResourceMutationIndex) keyWithoutScope(resource ResourceInfo, nameWithoutScope ResourceName) ResourceTypeAndName {
	return ResourceTypeAndNameFromResourceInfo(idx.resources.identifier, ResourceInfo{
		ResourceType:             resource.ResourceType,
		ResourceCategory:         resource.ResourceCategory,
		ResourceNameWithoutScope: nameWithoutScope,
	})
}

func OffsetMutations(mutations ResourceMutationList, offset int64) {
	for i := range mutations {
		mutations[i].ResourceMutationInfo.Index += offset
		for path, mutationInfo := range mutations[i].PathMutationMap {
			mutationInfo.Index += offset
			mutations[i].PathMutationMap[path] = mutationInfo
		}
	}
}

func NoMutations(mutations ResourceMutationList) bool {
	for _, resourceMutations := range mutations {
		if resourceMutations.ResourceMutationInfo.MutationType != MutationTypeNone {
			return false
		}
	}
	return true
}

// AttributeValueListToResourceMutationList converts an AttributeValueList to an equivalent
// ResourceMutationList by grouping attribute values by resource and creating Update mutations
// for each attribute path.
func AttributeValueListToResourceMutationList(identifier ResourceIdentifier, avl AttributeValueList) ResourceMutationList {
	resourceMap := make(map[ResourceTypeAndName]int)
	var mutations ResourceMutationList

	for _, av := range avl {
		key := ResourceTypeAndNameFromResourceInfo(identifier, av.ResourceInfo)
		idx, exists := resourceMap[key]
		if !exists {
			idx = len(mutations)
			resourceMap[key] = idx
			mutations = append(mutations, ResourceMutation{
				Resource:             av.ResourceInfo,
				ResourceMutationInfo: MutationInfo{MutationType: MutationTypeUpdate},
				PathMutationMap:      make(MutationMap),
			})
		}
		mutations[idx].PathMutationMap[av.Path] = MutationInfo{
			MutationType: MutationTypeUpdate,
			Value:        fmt.Sprint(av.Value),
		}
	}

	return mutations
}
