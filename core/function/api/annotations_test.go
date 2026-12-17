// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package api_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/function/api"
)

func guardAnnotations(entries map[string]string) api.PathAnnotations {
	return api.PathAnnotations{api.AnnotationKindGuard: entries}
}

// inheritedGuardAnnotations is guardAnnotations with every guard marked inherited.
func inheritedGuardAnnotations(entries map[string]string) api.PathAnnotations {
	markers := map[string]string{}
	for key := range entries {
		markers[key] = ""
	}
	return api.PathAnnotations{api.AnnotationKindGuard: entries, api.AnnotationKindGuardInherited: markers}
}

func TestValidatePathAnnotationsAcceptsTheMotivatingCases(t *testing.T) {
	// The two classes §4 names, and a key whose presence is the whole statement.
	for _, entries := range []map[string]string{
		{"owner": "transform-link"},
		{"policy-exception": "host-network"},
		{"policy-exception": "run-as-root", "owner": "transform-link"},
		{"reviewed": ""},
		{"pinned-to": "1.21.4"},
	} {
		assert.NoError(t, api.ValidateUserPathAnnotations(guardAnnotations(entries)), "%v", entries)
	}
}

func TestValidatePathAnnotationsRejectsUnregisteredKind(t *testing.T) {
	err := api.ValidatePathAnnotations(api.PathAnnotations{
		api.AnnotationKind("Placeholder"): {"was": "confighubplaceholder"},
	})
	require.Error(t, err, "a kind no reader understands must not be storable")
	assert.Contains(t, err.Error(), "unknown annotation kind")
}

// TestValidateAnnotationValueRejectsExpressionSeparators is the reason values are restricted at
// all: a value travels through `In (a, b)` lists and --where-style expressions, so a value
// carrying one of those separators would parse as two.
func TestValidateAnnotationValueRejectsExpressionSeparators(t *testing.T) {
	for _, value := range []string{"host,network", "host network", "host'network", "a=b", "(a)", "a/b"} {
		assert.Error(t, api.ValidateAnnotationValue("policy-exception", value),
			"value %q carries a separator an expression form parses on", value)
	}
	// A dot is deliberately allowed -- it is what a version or a field name needs, and no
	// expression form splits on it.
	assert.NoError(t, api.ValidateAnnotationValue("pinned-to", "1.21.4"))
}

func TestValidateAnnotationKeyCharacterClassAndLength(t *testing.T) {
	assert.Error(t, api.ValidateAnnotationKey(""), "an empty key names no class of reason")
	assert.Error(t, api.ValidateAnnotationKey("-leading"), "must start alphanumeric, as AttributeName does")
	assert.Error(t, api.ValidateAnnotationKey("has.dot"), "a key takes the AttributeName class, which has no dot")
	assert.Error(t, api.ValidateAnnotationKey("has/slash"), "the namespace separator is deferred, not allowed")
	assert.NoError(t, api.ValidateAnnotationKey("policy-exception"))
	assert.NoError(t, api.ValidateAnnotationKey("owner_2"))

	atLimit := "k" + strings.Repeat("x", api.MaxAnnotationKeyLength-1)
	assert.NoError(t, api.ValidateAnnotationKey(atLimit))
	assert.Error(t, api.ValidateAnnotationKey(atLimit+"x"))

	valueAtLimit := strings.Repeat("v", api.MaxAnnotationValueLength)
	assert.NoError(t, api.ValidateAnnotationValue("k", valueAtLimit))
	assert.Error(t, api.ValidateAnnotationValue("k", valueAtLimit+"v"))
}

// TestReservedNamespaceIsClosedToUsers covers what §4 says must not be deferred: the room for a
// well-known key has to be taken before anyone authors keys in it, or adding one later collides
// with a key someone is already using.
func TestReservedNamespaceIsClosedToUsers(t *testing.T) {
	reserved := guardAnnotations(map[string]string{api.ReservedAnnotationKeyPrefix + "protected": "true"})

	err := api.ValidateUserPathAnnotations(reserved)
	require.Error(t, err, "a user must not be able to author a reserved key")
	assert.Contains(t, err.Error(), "reserved")

	assert.NoError(t, api.ValidatePathAnnotations(reserved),
		"ConfigHub's own writes use the same namespace, so the check belongs to the user path only")

	// Case is not a way around it.
	assert.Error(t, api.ValidateUserPathAnnotations(
		guardAnnotations(map[string]string{"ConfigHub-Protected": "true"})))
}

func TestValidatePathAnnotationsBoundsCounts(t *testing.T) {
	entries := map[string]string{}
	for i := range api.MaxAnnotationsPerPath {
		entries[string(rune('a'+i%26))+strings.Repeat("k", i/26+1)] = "v"
	}
	require.Len(t, entries, api.MaxAnnotationsPerPath)
	assert.NoError(t, api.ValidatePathAnnotations(guardAnnotations(entries)))

	entries["one-too-many"] = "v"
	assert.Error(t, api.ValidatePathAnnotations(guardAnnotations(entries)),
		"the column cannot be allowed to grow without limit")
}

func TestValidatePathAnnotationListNamesWhereItFailed(t *testing.T) {
	list := api.PathAnnotationList{{
		Resource: api.ResourceInfo{ResourceType: "apps/v1/Deployment", ResourceName: "ns/web"},
		PathAnnotationMap: map[api.ResolvedPath]api.PathAnnotations{
			"spec.template.spec.containers.?name=app.image": guardAnnotations(
				map[string]string{"owner": "transform,link"}),
		},
	}}
	err := api.ValidatePathAnnotationList(list, true)
	require.Error(t, err)
	// An error a person can act on says which resource and which path, not just that
	// something somewhere was malformed.
	assert.Contains(t, err.Error(), "ns/web")
	assert.Contains(t, err.Error(), "containers.?name=app.image")
}

func TestHasPathAnnotationsIsFalseForAnEmptyTable(t *testing.T) {
	assert.False(t, api.HasPathAnnotations(nil))
	assert.False(t, api.HasPathAnnotations(api.PathAnnotationList{}))
	assert.False(t, api.HasPathAnnotations(api.PathAnnotationList{{
		Resource:          api.ResourceInfo{ResourceName: "ns/web"},
		PathAnnotationMap: map[api.ResolvedPath]api.PathAnnotations{},
	}}), "a resource entry carrying nothing is not an annotation")

	assert.True(t, api.HasPathAnnotations(api.PathAnnotationList{{
		Resource:            api.ResourceInfo{ResourceName: "ns/web"},
		ResourceAnnotations: guardAnnotations(map[string]string{"owner": "transform-link"}),
	}}))
}

// TestClonePathAnnotationListSharesNothing is what clone, restore, and every transient copy
// depend on: the maps go three deep, so a shallow copy aliases the annotations themselves and
// an edit to the copy reaches the stored value.
func TestClonePathAnnotationListSharesNothing(t *testing.T) {
	original := api.PathAnnotationList{{
		Resource:             api.ResourceInfo{ResourceType: "apps/v1/Deployment", ResourceName: "ns/web"},
		ResourceAnnotations:  guardAnnotations(map[string]string{"owner": "base"}),
		AliasesWithoutScopes: map[api.ResourceName]struct{}{"web": {}},
		PathAnnotationMap: map[api.ResolvedPath]api.PathAnnotations{
			"spec.template.spec.containers.?name=app.image": guardAnnotations(
				map[string]string{"owner": "transform-link"}),
		},
	}}

	cloned := api.ClonePathAnnotationList(original)
	require.Equal(t, original, cloned, "a clone is equal to what it copied")

	const path = api.ResolvedPath("spec.template.spec.containers.?name=app.image")
	cloned[0].PathAnnotationMap[path][api.AnnotationKindGuard]["owner"] = "someone-else"
	cloned[0].ResourceAnnotations[api.AnnotationKindGuard]["owner"] = "someone-else"
	cloned[0].AliasesWithoutScopes["renamed"] = struct{}{}
	cloned[0].PathAnnotationMap["spec.replicas"] = guardAnnotations(map[string]string{"owner": "new"})

	assert.Equal(t, "transform-link", original[0].PathAnnotationMap[path][api.AnnotationKindGuard]["owner"])
	assert.Equal(t, "base", original[0].ResourceAnnotations[api.AnnotationKindGuard]["owner"])
	assert.NotContains(t, original[0].AliasesWithoutScopes, api.ResourceName("renamed"))
	assert.NotContains(t, original[0].PathAnnotationMap, api.ResolvedPath("spec.replicas"))

	assert.Nil(t, api.ClonePathAnnotationList(nil), "nil clones to nil, so an absent table stays absent")
}

// ---------------------------------------------------------------------------
// Clearances
// ---------------------------------------------------------------------------

func clearance(requirements ...api.ClearanceRequirement) api.Clearance {
	return api.Clearance(requirements)
}

func exists(key string) api.ClearanceRequirement {
	return api.ClearanceRequirement{Key: key, Operator: api.ClearanceOperatorExists}
}

func in(key string, values ...string) api.ClearanceRequirement {
	return api.ClearanceRequirement{Key: key, Operator: api.ClearanceOperatorIn, Values: values}
}

func notIn(key string, values ...string) api.ClearanceRequirement {
	return api.ClearanceRequirement{Key: key, Operator: api.ClearanceOperatorNotIn, Values: values}
}

func doesNotExist(key string) api.ClearanceRequirement {
	return api.ClearanceRequirement{Key: key, Operator: api.ClearanceOperatorDoesNotExist}
}

// TestAnEmptyClearanceClearsNothing is the protect-by-default rule, and the reason a guard is
// worth anything: an operation that says nothing about guards cannot write a guarded path.
func TestAnEmptyClearanceClearsNothing(t *testing.T) {
	guards := map[string]string{"owner": "transform-link"}

	admitted, withheld := api.Clearance(nil).Admits(guards)
	assert.False(t, admitted)
	assert.Equal(t, "owner", withheld.Key)

	// An unguarded path is admitted by an empty clearance, which is the overwhelming
	// majority of paths and the case that has to stay free.
	admitted, _ = api.Clearance(nil).Admits(nil)
	assert.True(t, admitted)
}

func TestClearanceOperatorsAdmitTheRightValues(t *testing.T) {
	guards := map[string]string{"policy-exception": "host-network"}

	for _, tc := range []struct {
		name   string
		c      api.Clearance
		admits bool
	}{
		{"Exists admits any value", clearance(exists("policy-exception")), true},
		{"In admits a listed value", clearance(in("policy-exception", "host-network")), true},
		{"In refuses an unlisted value", clearance(in("policy-exception", "run-as-root")), false},
		{"NotIn admits an unlisted value", clearance(notIn("policy-exception", "run-as-root")), true},
		{"NotIn refuses a listed value", clearance(notIn("policy-exception", "host-network")), false},
		{"a requirement for another key clears nothing", clearance(exists("owner")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admitted, _ := tc.c.Admits(guards)
			assert.Equal(t, tc.admits, admitted)
		})
	}
}

// TestEveryGuardKeyMustBeCleared is rule 1: a clearance that covers one reason but not another
// does not get to write the path. This is what makes a narrow clearance narrow.
func TestEveryGuardKeyMustBeCleared(t *testing.T) {
	guards := map[string]string{"owner": "transform-link", "policy-exception": "host-network"}

	admitted, withheld := clearance(exists("owner")).Admits(guards)
	assert.False(t, admitted, "clearing one of two reasons is not clearing the path")
	assert.Equal(t, "policy-exception", withheld.Key)

	admitted, _ = clearance(exists("owner"), in("policy-exception", "host-network")).Admits(guards)
	assert.True(t, admitted, "both reasons covered")
}

// TestDoesNotExistIsAPrecondition is rule 2: it expresses "I am cleared for owner guards, but
// never touch anything carrying a policy-exception", so it withholds regardless of what else
// the clearance covers.
func TestDoesNotExistIsAPrecondition(t *testing.T) {
	guards := map[string]string{"owner": "transform-link", "policy-exception": "host-network"}

	c := clearance(exists("owner"), doesNotExist("policy-exception"))
	admitted, withheld := c.Admits(guards)
	assert.False(t, admitted)
	assert.Equal(t, "policy-exception", withheld.Key)
	assert.True(t, withheld.Precondition,
		"the report distinguishes a key the operation forbade from one it merely did not mention")

	// It only fires on a path that actually carries the key.
	admitted, _ = c.Admits(map[string]string{"owner": "transform-link"})
	assert.True(t, admitted)

	// A clearance that both forbids a key and would otherwise clear it reports the
	// forbidding, being the more deliberate of the two statements.
	both := clearance(exists("policy-exception"), doesNotExist("policy-exception"))
	admitted, withheld = both.Admits(map[string]string{"policy-exception": "host-network"})
	assert.False(t, admitted)
	assert.True(t, withheld.Precondition)
}

// TestTheMotivatingLinkCase is §5's example in executable form: guard the image with
// owner=transform-link, give the TransformPaths link that clearance and the UpgradeUnit link
// nothing, and the upgrade stops overwriting the image while the transform still maintains it.
func TestTheMotivatingLinkCase(t *testing.T) {
	imageGuards := map[string]string{"owner": "transform-link"}

	transformLink := clearance(in("owner", "transform-link"))
	admitted, _ := transformLink.Admits(imageGuards)
	assert.True(t, admitted, "the link that maintains the field may write it")

	upgradeLink := api.Clearance(nil)
	admitted, withheld := upgradeLink.Admits(imageGuards)
	assert.False(t, admitted, "the upgrade is not cleared, so it does not overwrite the image")
	assert.Equal(t, "owner", withheld.Key)
	assert.Equal(t, "transform-link", withheld.Value)
}

func TestValidateClearance(t *testing.T) {
	assert.NoError(t, api.ValidateClearance(clearance(exists("owner"), in("policy-exception", "host-network"))))
	assert.Error(t, api.ValidateClearance(clearance(api.ClearanceRequirement{Key: "owner", Operator: "Maybe"})),
		"an unknown operator must not be silently ignored")
	assert.Error(t, api.ValidateClearance(clearance(api.ClearanceRequirement{
		Key: "owner", Operator: api.ClearanceOperatorIn})), "In with no values admits nothing and is a mistake")
	assert.Error(t, api.ValidateClearance(clearance(api.ClearanceRequirement{
		Key: "owner", Operator: api.ClearanceOperatorExists, Values: []string{"x"}})),
		"Exists takes no values, and accepting them would suggest they mattered")
	assert.Error(t, api.ValidateClearance(clearance(exists("bad.key"))))
}

// ---------------------------------------------------------------------------
// Guard resolution
// ---------------------------------------------------------------------------

// TestGuardsForPathInheritsDownTheChain covers what makes a guard forward-looking policy: a
// guard on a subtree covers what is inside it, including what is added later.
func TestGuardsForPathInheritsDownTheChain(t *testing.T) {
	entry := &api.ResourcePathAnnotations{
		Resource:            api.ResourceInfo{ResourceName: "ns/web"},
		ResourceAnnotations: guardAnnotations(map[string]string{"owner": "platform"}),
		PathAnnotationMap: map[api.ResolvedPath]api.PathAnnotations{
			"spec.template.spec.containers": guardAnnotations(
				map[string]string{"policy-exception": "run-as-root"}),
			"spec.template.spec.containers.?name=app.image": guardAnnotations(
				map[string]string{"pinned-to": "1.21.4"}),
		},
	}

	// A container that did not exist when the guard was written still inherits it.
	guards := entry.GuardsForPath("spec.template.spec.containers.?name=future.image")
	assert.Equal(t, map[string]string{
		"policy-exception": "run-as-root",
		"owner":            "platform",
	}, guards)

	// A path with a guard of its own keeps the ones above it too: annotating a path is not a
	// way to escape the policy covering it.
	guards = entry.GuardsForPath("spec.template.spec.containers.?name=app.image")
	assert.Equal(t, map[string]string{
		"pinned-to":        "1.21.4",
		"policy-exception": "run-as-root",
		"owner":            "platform",
	}, guards)

	// A path outside the guarded subtree carries only the resource's.
	guards = entry.GuardsForPath("spec.replicas")
	assert.Equal(t, map[string]string{"owner": "platform"}, guards)
}

func TestGuardsForPathNearestWinsOnTheSameKey(t *testing.T) {
	entry := &api.ResourcePathAnnotations{
		ResourceAnnotations: guardAnnotations(map[string]string{"owner": "platform"}),
		PathAnnotationMap: map[api.ResolvedPath]api.PathAnnotations{
			"spec.template.spec.containers": guardAnnotations(map[string]string{"owner": "base"}),
			"spec.template.spec.containers.?name=app.image": guardAnnotations(
				map[string]string{"owner": "transform-link"}),
		},
	}
	guards := entry.GuardsForPath("spec.template.spec.containers.?name=app.image")
	assert.Equal(t, map[string]string{"owner": "transform-link"}, guards,
		"the more specific statement about the same class of reason wins")
}

func TestGuardsForPathIsNilWhenThereAreNone(t *testing.T) {
	entry := &api.ResourcePathAnnotations{
		Resource: api.ResourceInfo{ResourceName: "ns/web"},
		PathAnnotationMap: map[api.ResolvedPath]api.PathAnnotations{
			"spec.replicas": guardAnnotations(map[string]string{"owner": "platform"}),
		},
	}
	assert.Nil(t, entry.GuardsForPath("spec.template.spec"),
		"an unguarded path costs nothing, which is the case almost every path is in")

	var absent *api.ResourcePathAnnotations
	assert.Nil(t, absent.GuardsForPath("spec.replicas"))
}

// ---------------------------------------------------------------------------
// Guard propagation
// ---------------------------------------------------------------------------

// table builds a one-resource table whose guards are all inherited, the only ones a merge carries.
func table(resource string, paths map[api.ResolvedPath]map[string]string) api.PathAnnotationList {
	entry := api.ResourcePathAnnotations{
		Resource:          api.ResourceInfo{ResourceType: "apps/v1/Deployment", ResourceName: api.ResourceName(resource)},
		PathAnnotationMap: map[api.ResolvedPath]api.PathAnnotations{},
	}
	for path, guards := range paths {
		entry.PathAnnotationMap[path] = inheritedGuardAnnotations(guards)
	}
	return api.PathAnnotationList{entry}
}

// localTable is table with no guard inherited.
func localTable(resource string, paths map[api.ResolvedPath]map[string]string) api.PathAnnotationList {
	list := table(resource, paths)
	for path := range list[0].PathAnnotationMap {
		delete(list[0].PathAnnotationMap[path], api.AnnotationKindGuardInherited)
	}
	return list
}

// TestDiffInheritedGuardsCarriesARemoval is why guards propagate by diff rather than by union. When a
// workload stops needing hostNetwork and the base drops the exception, the variants have to drop
// it too -- a union would leave every clone carrying a stale guard nobody can account for.
func TestDiffInheritedGuardsCarriesARemoval(t *testing.T) {
	base := table("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.template.spec": {"policy-exception": "host-network", "owner": "platform"},
	})
	end := table("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.template.spec": {"owner": "platform"},
	})

	diffs := api.DiffInheritedGuards(k8s, base, end)
	require.Len(t, diffs, 1)
	require.Len(t, diffs[0].Deltas, 1)
	assert.Equal(t, api.ResolvedPath("spec.template.spec"), diffs[0].Deltas[0].Path)
	assert.Equal(t, []string{"policy-exception"}, diffs[0].Deltas[0].Remove)
	assert.Empty(t, diffs[0].Deltas[0].Set)
}

func TestDiffInheritedGuardsCarriesAdditionsAndChanges(t *testing.T) {
	base := table("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas": {"owner": "platform"},
	})
	end := table("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas": {"owner": "sre"},
		"spec.template.spec.containers.?name=app.image": {"owner": "transform-link"},
	})

	diffs := api.DiffInheritedGuards(k8s, base, end)
	require.Len(t, diffs, 1)
	byPath := map[api.ResolvedPath]api.GuardDelta{}
	for _, delta := range diffs[0].Deltas {
		byPath[delta.Path] = delta
	}
	assert.Equal(t, map[string]string{"owner": "sre"}, byPath["spec.replicas"].Set,
		"a changed value is a change, not a no-op")
	assert.Equal(t, map[string]string{"owner": "transform-link"},
		byPath["spec.template.spec.containers.?name=app.image"].Set)
}

func TestDiffInheritedGuardsIsEmptyWhenNothingChanged(t *testing.T) {
	same := table("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas": {"owner": "platform"},
	})
	assert.Empty(t, api.DiffInheritedGuards(k8s, same, api.ClonePathAnnotationList(same)),
		"an unchanged table produces no work for the merge to do")
}

// TestDiffInheritedGuardsReportsAResourceThatIsGone covers the entry the end no longer has: everything it
// carried was removed, and the removal has to travel rather than being lost with the entry.
func TestDiffInheritedGuardsReportsAResourceThatIsGone(t *testing.T) {
	base := table("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas": {"owner": "platform"},
	})
	diffs := api.DiffInheritedGuards(k8s, base, nil)
	require.Len(t, diffs, 1)
	require.Len(t, diffs[0].Deltas, 1)
	assert.Equal(t, []string{"owner"}, diffs[0].Deltas[0].Remove)
}

func TestApplyGuardDeltaRoundTrips(t *testing.T) {
	base := table("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.template.spec": {"policy-exception": "host-network", "owner": "platform"},
	})
	end := table("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.template.spec":                            {"owner": "sre"},
		"spec.template.spec.containers.?name=app.image": {"owner": "transform-link"},
	})

	// Applying the base->end diff to a copy of base reproduces end. This is the property the
	// whole propagation rests on: what a downstream receives is what the upstream changed.
	downstream := api.ClonePathAnnotationList(base)
	for _, diff := range api.DiffInheritedGuards(k8s, base, end) {
		for i := range diff.Deltas {
			var changed bool
			downstream, changed = api.ApplyGuardDelta(k8s, downstream, diff.Resource, &diff.Deltas[i])
			assert.True(t, changed, "a delta the diff produced must change something")
		}
	}

	assert.Equal(t, map[string]string{"owner": "sre"},
		downstream[0].PathAnnotationMap["spec.template.spec"][api.AnnotationKindGuard])
	assert.Equal(t, map[string]string{"owner": "transform-link"},
		downstream[0].PathAnnotationMap["spec.template.spec.containers.?name=app.image"][api.AnnotationKindGuard])
}

// TestApplyGuardDeltaIsIdempotent matters because a merge can be replayed, and a propagation
// that reported a change every time it re-ran would make every replay look like new work.
func TestApplyGuardDeltaIsIdempotent(t *testing.T) {
	downstream := api.PathAnnotationList{}
	resource := api.ResourceInfo{ResourceType: "apps/v1/Deployment", ResourceName: "ns/web"}
	delta := api.GuardDelta{
		Path: "spec.replicas",
		Set:  map[string]string{"owner": "platform"},
	}

	downstream, changed := api.ApplyGuardDelta(k8s, downstream, resource, &delta)
	assert.True(t, changed)

	_, changed = api.ApplyGuardDelta(k8s, downstream, resource, &delta)
	assert.False(t, changed, "applying the same delta again is not a change")
}

// ---------------------------------------------------------------------------
// Inherited guards
// ---------------------------------------------------------------------------

// A local guard is about the Unit that carries it, so a merge does not carry it, and neither a
// change to it nor its removal is anything downstream needs to hear about.
func TestDiffInheritedGuardsIgnoresLocalGuards(t *testing.T) {
	base := localTable("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas": {"Scale": "RegionSpecific"},
	})
	end := localTable("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas":      {"Scale": "Burst"},
		"spec.template.spec": {"Link": "TransformPaths"},
	})
	assert.Empty(t, api.DiffInheritedGuards(k8s, base, end))
}

// A guard that stops being inherited has stopped being policy for the Units downstream, so to
// them it reads as removed; the source keeps it as a guard of its own.
func TestDiffInheritedGuardsReadsUnmarkingAsRemoval(t *testing.T) {
	base := table("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.template.spec": {"RunAsRoot": "LegacyImage"},
	})
	end := localTable("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.template.spec": {"RunAsRoot": "LegacyImage"},
	})
	diffs := api.DiffInheritedGuards(k8s, base, end)
	require.Len(t, diffs, 1)
	require.Len(t, diffs[0].Deltas, 1)
	assert.Equal(t, []string{"RunAsRoot"}, diffs[0].Deltas[0].Remove)

	// And marking a local guard inherited reads as its arrival.
	diffs = api.DiffInheritedGuards(k8s, end, base)
	require.Len(t, diffs, 1)
	assert.Equal(t, map[string]string{"RunAsRoot": "LegacyImage"}, diffs[0].Deltas[0].Set)
}

// What arrives inherited stays inherited, so it travels on to the next Unit downstream; and an
// inherited removal leaves alone a downstream's own guard with the same key.
func TestApplyGuardDeltaKeepsInheritanceAndLocalGuards(t *testing.T) {
	resource := api.ResourceInfo{ResourceType: "apps/v1/Deployment", ResourceName: "ns/web"}
	downstream := localTable("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas": {"Scale": "RegionSpecific"},
	})

	downstream, changed := api.ApplyGuardDelta(k8s, downstream, resource, &api.GuardDelta{
		Path: "spec.template.spec", Set: map[string]string{"RunAsRoot": "LegacyImage"},
	})
	require.True(t, changed)
	assert.Equal(t, []string{"RunAsRoot"}, downstream[0].InheritedGuardKeysForPath("spec.template.spec.securityContext"))

	downstream, changed = api.ApplyGuardDelta(k8s, downstream, resource, &api.GuardDelta{
		Path: "spec.replicas", Remove: []string{"Scale"},
	})
	assert.False(t, changed, "the downstream's own guard is not the upstream's to retract")
	assert.Equal(t, map[string]string{"Scale": "RegionSpecific"},
		downstream[0].PathAnnotationMap["spec.replicas"][api.AnnotationKindGuard])

	downstream, changed = api.ApplyGuardDelta(k8s, downstream, resource, &api.GuardDelta{
		Path: "spec.template.spec", Remove: []string{"RunAsRoot"},
	})
	assert.True(t, changed)
	assert.Empty(t, downstream[0].PathAnnotationMap["spec.template.spec"][api.AnnotationKindGuard])
	assert.Empty(t, downstream[0].PathAnnotationMap["spec.template.spec"][api.AnnotationKindGuardInherited],
		"removing a guard removes its marker")
}

// A clone takes the inherited guards and nothing else of the table: not the local guards.
func TestInheritedGuardsIsWhatACloneTakes(t *testing.T) {
	list := api.PathAnnotationList{{
		Resource: api.ResourceInfo{ResourceType: "apps/v1/Deployment", ResourceName: "ns/web"},
		ResourceAnnotations: api.PathAnnotations{
			api.AnnotationKindGuard: {"Link": "TransformPaths"},
		},
		PathAnnotationMap: map[api.ResolvedPath]api.PathAnnotations{
			"spec.template.spec": {
				api.AnnotationKindGuard:          {"RunAsRoot": "LegacyImage", "Scale": "RegionSpecific"},
				api.AnnotationKindGuardInherited: {"RunAsRoot": ""},
			},
			"spec.replicas": {api.AnnotationKindGuard: {"Scale": "RegionSpecific"}},
		},
	}}
	inherited := api.InheritedGuards(list)
	require.Len(t, inherited, 1)
	assert.Nil(t, inherited[0].ResourceAnnotations)
	assert.Equal(t, map[api.ResolvedPath]api.PathAnnotations{
		"spec.template.spec": inheritedGuardAnnotations(map[string]string{"RunAsRoot": "LegacyImage"}),
	}, inherited[0].PathAnnotationMap)
	assert.Nil(t, api.InheritedGuards(localTable("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas": {"Scale": "RegionSpecific"},
	})), "a table with no inherited guard gives a clone nothing")
}

func TestValidatePathAnnotationsChecksInheritanceMarkers(t *testing.T) {
	require.NoError(t, api.ValidatePathAnnotations(
		inheritedGuardAnnotations(map[string]string{"RunAsRoot": "LegacyImage"})))
	assert.Error(t, api.ValidatePathAnnotations(api.PathAnnotations{
		api.AnnotationKindGuard:          {"Scale": "RegionSpecific"},
		api.AnnotationKindGuardInherited: {"RunAsRoot": ""},
	}), "a marker names a guard beside it")
	assert.Error(t, api.ValidatePathAnnotations(api.PathAnnotations{
		api.AnnotationKindGuard:          {"RunAsRoot": "LegacyImage"},
		api.AnnotationKindGuardInherited: {"RunAsRoot": "LegacyImage"},
	}), "a marker carries no value of its own")
}

// Set and SetInherited each say whether the guard travels as well as what it is, so the one
// re-setting a guard decides; and removing a guard takes its marker with it.
func TestSetGuardsWritesWhetherAGuardIsInherited(t *testing.T) {
	resource := api.ResourceInfo{ResourceType: "apps/v1/Deployment", ResourceName: "default/app"}
	path := api.ResolvedPath("spec.template.spec")
	identity := func(p api.ResolvedPath) api.ResolvedPath { return p }

	list := api.SetGuards(k8s, nil, []api.ResourceGuards{{
		Resource:     resource,
		Set:          map[api.ResolvedPath]map[string]string{path: {"Scale": "RegionSpecific"}},
		SetInherited: map[api.ResolvedPath]map[string]string{path: {"RunAsRoot": "LegacyImage"}},
	}}, identity)
	require.NoError(t, api.ValidatePathAnnotationList(list, true))
	assert.Equal(t, []string{"RunAsRoot"}, list[0].InheritedGuardKeysForPath(path))

	list = api.SetGuards(k8s, list, []api.ResourceGuards{{
		Resource: resource,
		Set:      map[api.ResolvedPath]map[string]string{path: {"RunAsRoot": "LegacyImage"}},
	}}, identity)
	assert.Empty(t, list[0].InheritedGuardKeysForPath(path), "Set makes an inherited guard local")

	list = api.SetGuards(k8s, list, []api.ResourceGuards{{
		Resource:     resource,
		SetInherited: map[api.ResolvedPath]map[string]string{path: {"RunAsRoot": "LegacyImage"}},
	}}, identity)
	list = api.SetGuards(k8s, list, []api.ResourceGuards{{
		Resource: resource,
		Remove:   map[api.ResolvedPath][]string{path: {"RunAsRoot"}},
	}}, identity)
	assert.Empty(t, list[0].PathAnnotationMap[path][api.AnnotationKindGuardInherited])
	require.NoError(t, api.ValidatePathAnnotationList(list, true))
}

func TestValidateResourceGuardsRefusesAKeySetBothWays(t *testing.T) {
	assert.Error(t, api.ValidateResourceGuards([]api.ResourceGuards{{
		Resource:     api.ResourceInfo{ResourceName: "web"},
		Set:          map[api.ResolvedPath]map[string]string{"spec": {"RunAsRoot": "LegacyImage"}},
		SetInherited: map[api.ResolvedPath]map[string]string{"spec": {"RunAsRoot": "LegacyImage"}},
	}}))
}

// Nearer wins on whether a key is inherited, as it does on the value.
func TestInheritedGuardKeysForPathNearestDecides(t *testing.T) {
	entry := api.ResourcePathAnnotations{
		ResourceAnnotations: inheritedGuardAnnotations(map[string]string{"RunAsRoot": "LegacyImage"}),
		PathAnnotationMap: map[api.ResolvedPath]api.PathAnnotations{
			"spec.template.spec.containers.?name=sidecar": guardAnnotations(map[string]string{"RunAsRoot": "Debug"}),
		},
	}
	assert.Equal(t, []string{"RunAsRoot"}, entry.InheritedGuardKeysForPath("spec.template.spec.containers.?name=app"))
	assert.Empty(t, entry.InheritedGuardKeysForPath("spec.template.spec.containers.?name=sidecar.image"))
}

// A change can state the reasons it has for what it writes -- the guard analogue of --protect.
// The stamp itself is validated like any other user-supplied annotation; what is its own is the
// merge rule, which decides what a Trigger running a stored Invocation ends up stating.

func TestValidateGuardStampTakesTheAnnotationRules(t *testing.T) {
	assert.NoError(t, api.ValidateGuardStamp(nil), "no guards is not an error; it is the default")
	assert.NoError(t, api.ValidateGuardStamp(api.GuardStamp{"owner": "transform-link"}))

	err := api.ValidateGuardStamp(api.GuardStamp{"confighub-owner": "x"})
	require.Error(t, err, "a change must not be able to author in the reserved namespace")
	assert.Contains(t, err.Error(), "reserved")

	err = api.ValidateGuardStamp(api.GuardStamp{"owner": "a,b"})
	require.Error(t, err, "a comma would not survive the In (a, b) form a clearance is written in")
}

func TestMergeGuardStampsLetsTheNearerStatementWin(t *testing.T) {
	invocation := api.GuardStamp{"owner": "library", "policy-exception": "host-network"}
	trigger := api.GuardStamp{"owner": "postclone"}

	merged := api.MergeGuardStamps(invocation, trigger)
	assert.Equal(t, api.GuardStamp{
		"owner":            "postclone",
		"policy-exception": "host-network",
	}, merged, "the later statement wins its own key and leaves the others alone")

	// Neither input is disturbed: the Invocation is stored and runs under other Triggers.
	assert.Equal(t, "library", invocation["owner"])
	assert.Len(t, trigger, 1)
}

func TestMergeGuardStampsIsNilSafe(t *testing.T) {
	stamp := api.GuardStamp{"owner": "transform-link"}
	assert.Equal(t, stamp, api.MergeGuardStamps(stamp, nil))
	assert.Equal(t, stamp, api.MergeGuardStamps(nil, stamp))
	assert.Nil(t, api.MergeGuardStamps(nil, nil))
}

func TestSetGuardsStampsPathsAndTheResourceAsAWhole(t *testing.T) {
	// What a stamp looks like by the time it reaches the table: one ResourceGuards per
	// resource the operation wrote, keyed by the paths its Mutations produced, with the empty
	// path standing for the resource as a whole.
	resource := api.ResourceInfo{ResourceType: "apps/v1/Deployment", ResourceName: "default/app"}
	imagePath := api.ResolvedPath("spec.template.spec.containers.?name=app.image")

	table := api.SetGuards(k8s, nil, []api.ResourceGuards{{
		Resource: resource,
		Set: map[api.ResolvedPath]map[string]string{
			"":        {"owner": "transform-link"},
			imagePath: {"owner": "transform-link"},
		},
	}}, func(p api.ResolvedPath) api.ResolvedPath { return p })

	require.Len(t, table, 1)
	assert.Equal(t, map[string]string{"owner": "transform-link"},
		table[0].ResourceAnnotations[api.AnnotationKindGuard])
	assert.Equal(t, map[string]string{"owner": "transform-link"},
		table[0].PathAnnotationMap[imagePath][api.AnnotationKindGuard])

	// A path with no entry of its own inherits the resource-level statement, which is why
	// stamping the resource entry is worth doing at all.
	assert.Equal(t, map[string]string{"owner": "transform-link"},
		table[0].GuardsForPath("spec.replicas"))
}

func TestSetGuardsOverwritesAKeyAndLeavesTheRestAlone(t *testing.T) {
	resource := api.ResourceInfo{ResourceType: "apps/v1/Deployment", ResourceName: "default/app"}
	path := api.ResolvedPath("spec.template.spec")
	identity := func(p api.ResolvedPath) api.ResolvedPath { return p }

	table := api.SetGuards(k8s, nil, []api.ResourceGuards{{
		Resource: resource,
		Set: map[api.ResolvedPath]map[string]string{
			path: {"owner": "trigger", "policy-exception": "host-network"},
		},
	}}, identity)

	// A second change states a different owner. Add and overwrite only: the exception it says
	// nothing about survives, which is what makes a stamp safe to run repeatedly.
	table = api.SetGuards(k8s, table, []api.ResourceGuards{{
		Resource: resource,
		Set:      map[api.ResolvedPath]map[string]string{path: {"owner": "link"}},
	}}, identity)

	assert.Equal(t, map[string]string{
		"owner":            "link",
		"policy-exception": "host-network",
	}, table[0].PathAnnotationMap[path][api.AnnotationKindGuard])
}

// A change has to be cleared for the guards it records: otherwise its own guard withholds it the
// next time it writes the same path.
func TestCheckGuardStampCleared(t *testing.T) {
	stamp := api.GuardStamp{"owner": "release", "policy-exception": "capacity"}
	tests := []struct {
		name      string
		stamp     api.GuardStamp
		clearance api.Clearance
		wantErr   string
	}{
		{name: "no guards need no clearance", stamp: nil, clearance: nil},
		{
			name:  "every key covered",
			stamp: stamp,
			clearance: api.Clearance{
				{Key: "owner", Operator: api.ClearanceOperatorIn, Values: []string{"release"}},
				{Key: "policy-exception", Operator: api.ClearanceOperatorExists},
			},
		},
		{
			name:      "no clearance names the first key in order",
			stamp:     stamp,
			clearance: nil,
			wantErr:   "the guards include owner=release, which the clearance does not cover; a change is withheld by guards it is not cleared for, including its own, so add the clearance owner=release",
		},
		{
			name:      "a key left uncovered",
			stamp:     stamp,
			clearance: api.Clearance{{Key: "owner", Operator: api.ClearanceOperatorExists}},
			wantErr:   "add the clearance policy-exception=capacity",
		},
		{
			name:      "a value outside the clearance",
			stamp:     api.GuardStamp{"owner": "release"},
			clearance: api.Clearance{{Key: "owner", Operator: api.ClearanceOperatorIn, Values: []string{"platform"}}},
			wantErr:   "add the clearance owner=release",
		},
		{
			name:  "a key the clearance forbids",
			stamp: api.GuardStamp{"owner": "release"},
			clearance: api.Clearance{
				{Key: "owner", Operator: api.ClearanceOperatorExists},
				{Key: "owner", Operator: api.ClearanceOperatorDoesNotExist},
			},
			wantErr: "which the clearance forbids with !owner",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := api.CheckGuardStampCleared(tt.stamp, tt.clearance)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// guardsAt returns the guards, and which are inherited, at one path of a one-resource table.
func guardsAt(list api.PathAnnotationList, path api.ResolvedPath) (map[string]string, map[string]string) {
	if len(list) == 0 {
		return nil, nil
	}
	annotations := list[0].PathAnnotationMap[path]
	return annotations[api.AnnotationKindGuard], annotations[api.AnnotationKindGuardInherited]
}

// A restore to a Revision from before a guard was set would remove the guard. Removing it is a
// guard edit, checked against the guards the path has now, so without a clearance covering them
// the path keeps its guard and the removal is reported; with one, the guard goes.
func TestRestoreGuardsWithholdsAnUnclearedRemoval(t *testing.T) {
	current := localTable("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas": {"Scale": "RegionSpecific"},
	})
	restored := localTable("ns/web", map[api.ResolvedPath]map[string]string{})

	result, withheld := api.RestoreGuards(k8s, current, restored, nil)
	guards, _ := guardsAt(result, "spec.replicas")
	assert.Equal(t, map[string]string{"Scale": "RegionSpecific"}, guards)
	require.Len(t, withheld, 1)
	require.Len(t, withheld[0].Deltas, 1)
	assert.Equal(t, []string{"Scale"}, withheld[0].Deltas[0].RemoveLocal)

	// The withheld change, applied later as a conflict is, makes the restore's change.
	applied, changed := api.ApplyGuardDelta(k8s, api.ClonePathAnnotationList(result),
		withheld[0].Resource, &withheld[0].Deltas[0])
	assert.True(t, changed)
	guards, _ = guardsAt(applied, "spec.replicas")
	assert.Empty(t, guards)

	cleared := api.Clearance{{Key: "Scale", Operator: api.ClearanceOperatorIn, Values: []string{"RegionSpecific"}}}
	result, withheld = api.RestoreGuards(k8s, current, restored, cleared)
	guards, _ = guardsAt(result, "spec.replicas")
	assert.Empty(t, guards)
	assert.Empty(t, withheld)
}

// A path with no guards now needs no clearance to be given the restored Revision's, and a guard
// whose inheritance alone the restore changes is a change to the path's guards like any other.
func TestRestoreGuardsAddsFreelyAndChecksInheritance(t *testing.T) {
	current := table("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas": {"Scale": "RegionSpecific"},
	})
	restored := localTable("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas":                  {"Scale": "RegionSpecific"},
		"spec.template.spec.hostNetwork": {"policy-exception": "host-network"},
	})

	result, withheld := api.RestoreGuards(k8s, current, restored, nil)
	guards, inherited := guardsAt(result, "spec.template.spec.hostNetwork")
	assert.Equal(t, map[string]string{"policy-exception": "host-network"}, guards)
	assert.Empty(t, inherited)
	// Made local by the restore, but not cleared for it: still inherited.
	guards, inherited = guardsAt(result, "spec.replicas")
	assert.Equal(t, map[string]string{"Scale": "RegionSpecific"}, guards)
	assert.Contains(t, inherited, "Scale")
	require.Len(t, withheld, 1)
	assert.Equal(t, map[string]string{"Scale": "RegionSpecific"}, withheld[0].Deltas[0].SetLocal)
}

func TestDiffGuardsCoversLocalAndInherited(t *testing.T) {
	base := localTable("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas": {"owner": "platform", "Scale": "RegionSpecific"},
	})
	end := table("ns/web", map[api.ResolvedPath]map[string]string{
		"spec.replicas": {"owner": "platform"},
	})
	diffs := api.DiffGuards(k8s, base, end)
	require.Len(t, diffs, 1)
	require.Len(t, diffs[0].Deltas, 1)
	delta := diffs[0].Deltas[0]
	assert.Equal(t, map[string]string{"owner": "platform"}, delta.Set, "made inherited")
	assert.Equal(t, []string{"Scale"}, delta.RemoveLocal)
	assert.Empty(t, delta.Remove)
	assert.Empty(t, delta.SetLocal)
}

func TestClearanceAdmittingExtendsOnlyWhatItHasTo(t *testing.T) {
	admits := func(c api.Clearance, value string) bool {
		ok, _ := c.Admits(map[string]string{api.GuardKeyLink: value})
		return ok
	}

	added := api.ClearanceAdmitting(nil, api.GuardKeyLink, "Insert")
	assert.Equal(t, api.Clearance{{Key: api.GuardKeyLink, Operator: api.ClearanceOperatorIn, Values: []string{"Insert"}}}, added)

	original := api.Clearance{{Key: api.GuardKeyLink, Operator: api.ClearanceOperatorIn, Values: []string{"TransformPaths"}}}
	extended := api.ClearanceAdmitting(original, api.GuardKeyLink, "Upsert")
	assert.Equal(t, []string{"TransformPaths", "Upsert"}, extended[0].Values, "the requirement on the key takes the value")
	assert.Equal(t, []string{"TransformPaths"}, original[0].Values, "the clearance passed in is left alone")
	assert.True(t, admits(extended, "Upsert"))
	assert.True(t, admits(extended, "TransformPaths"))

	exists := api.Clearance{{Key: api.GuardKeyLink, Operator: api.ClearanceOperatorExists}}
	assert.Equal(t, exists, api.ClearanceAdmitting(exists, api.GuardKeyLink, "Upsert"), "already admitted")
}

// Every guard a clearance does not cover is reported, the ones it forbids first and each group in
// key order, so the same write withheld twice reports the same guards.
func TestClearanceWithheldReportsEveryGuardInOrder(t *testing.T) {
	guards := map[string]string{"zone": "a", "owner": "platform", "policy-exception": "host-network", "team": "web"}
	clearance := api.Clearance{
		{Key: "team", Operator: api.ClearanceOperatorExists},
		{Key: "zone", Operator: api.ClearanceOperatorDoesNotExist},
	}
	want := []api.WithheldGuard{
		{Key: "zone", Value: "a", Precondition: true},
		{Key: "owner", Value: "platform"},
		{Key: "policy-exception", Value: "host-network"},
	}
	for range 20 {
		assert.Equal(t, want, clearance.Withheld(guards))
		admitted, first := clearance.Admits(guards)
		assert.False(t, admitted)
		assert.Equal(t, want[0], first)
	}
	assert.Empty(t, clearance.Withheld(map[string]string{"team": "web"}))
}
