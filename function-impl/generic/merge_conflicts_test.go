// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package generic

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
)

// vet-no-merge-conflicts is the policy hook for unresolved merges: whether a Unit whose
// last merge could not apply part of its patch should be allowed to reach a cluster is a
// question for the Space, not for the merge, so it is answered by a Trigger.
func TestVetNoMergeConflicts(t *testing.T) {
	parsed, err := gaby.ParseAll([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm\n"))
	require.NoError(t, err)

	conflicts := api.MutationConflictList{
		{
			Reason:   api.ConflictReasonUnresolvedPath,
			Resource: api.ResourceInfo{ResourceName: "ns/web", ResourceType: "apps/v1/Deployment"},
			Path:     "spec.replicas",
			Source:   api.MutationInfo{MutationType: api.MutationTypeUpdate},
		},
		{
			Reason:   api.ConflictReasonSubtracted,
			Resource: api.ResourceInfo{ResourceName: "ns/web", ResourceType: "apps/v1/Deployment"},
			Path:     "spec.template.spec.containers.0.image",
			Source:   api.MutationInfo{MutationType: api.MutationTypeUpdate},
		},
		{
			Reason:   api.ConflictReasonGuarded,
			Resource: api.ResourceInfo{ResourceName: "ns/web", ResourceType: "apps/v1/Deployment"},
			Path:     "spec.template.spec.securityContext.runAsNonRoot",
			Source:   api.MutationInfo{MutationType: api.MutationTypeUpdate},
			Guards:   []api.WithheldGuard{{Key: "policy-exception", Value: "legacy-image"}},
		},
		{
			Reason:   api.ConflictReasonGuardWithheld,
			Resource: api.ResourceInfo{ResourceName: "ns/web", ResourceType: "apps/v1/Deployment"},
			Path:     "spec.template.spec.hostNetwork",
			Guards:   []api.WithheldGuard{{Key: "owner", Value: "platform"}},
		},
	}

	t.Run("a unit with no conflicts passes", func(t *testing.T) {
		_, result, err := genericFnVetNoMergeConflicts(nil, &api.FunctionContext{}, parsed, nil)
		require.NoError(t, err)
		assert.True(t, result.(api.ValidationResult).Passed)
	})

	t.Run("every conflict a guard did not cause fails when no reasons are given", func(t *testing.T) {
		_, result, err := genericFnVetNoMergeConflicts(nil,
			&api.FunctionContext{Conflicts: conflicts}, parsed, nil)
		require.NoError(t, err)
		validation := result.(api.ValidationResult)
		assert.False(t, validation.Passed)
		require.Len(t, validation.Issues, 2, "each conflict is reported, so the gate says which")
		assert.Contains(t, validation.Issues[0].Message, "ns/web spec.replicas")
		assert.Equal(t, "Subtracted", validation.Issues[1].Identifier)
	})

	t.Run("conflicts a guard caused pass when no reasons are given", func(t *testing.T) {
		// A guard withholding the change that would overwrite what it guards is the guard
		// working, so it does not gate the Unit unless a Space asks for that.
		_, result, err := genericFnVetNoMergeConflicts(nil,
			&api.FunctionContext{Conflicts: conflicts[2:]}, parsed, nil)
		require.NoError(t, err)
		assert.True(t, result.(api.ValidationResult).Passed)
	})

	t.Run("conflicts a guard caused fail when named", func(t *testing.T) {
		_, result, err := genericFnVetNoMergeConflicts(nil,
			&api.FunctionContext{Conflicts: conflicts}, parsed,
			[]api.FunctionArgument{{Value: "Guarded,GuardWithheld"}})
		require.NoError(t, err)
		validation := result.(api.ValidationResult)
		assert.False(t, validation.Passed)
		require.Len(t, validation.Issues, 2)
		assert.Equal(t, "Guarded", validation.Issues[0].Identifier)
		assert.Equal(t, "GuardWithheld", validation.Issues[1].Identifier)
	})

	t.Run("only the named reasons fail", func(t *testing.T) {
		// Subtracted means the downstream's own value was preserved on purpose, which a
		// Space may well not want to block on. Naming the reasons is how it says so.
		_, result, err := genericFnVetNoMergeConflicts(nil,
			&api.FunctionContext{Conflicts: conflicts}, parsed,
			[]api.FunctionArgument{{Value: "UnresolvedPath"}})
		require.NoError(t, err)
		validation := result.(api.ValidationResult)
		assert.False(t, validation.Passed)
		require.Len(t, validation.Issues, 1)
		assert.Equal(t, "UnresolvedPath", validation.Issues[0].Identifier)
	})

	t.Run("a reason nothing matches passes", func(t *testing.T) {
		_, result, err := genericFnVetNoMergeConflicts(nil,
			&api.FunctionContext{Conflicts: conflicts}, parsed,
			[]api.FunctionArgument{{Value: "DeleteShadowed"}})
		require.NoError(t, err)
		assert.True(t, result.(api.ValidationResult).Passed)
	})

	t.Run("reasons are trimmed and may be listed", func(t *testing.T) {
		_, result, err := genericFnVetNoMergeConflicts(nil,
			&api.FunctionContext{Conflicts: conflicts}, parsed,
			[]api.FunctionArgument{{Value: " UnresolvedPath , Subtracted "}})
		require.NoError(t, err)
		assert.Len(t, result.(api.ValidationResult).Issues, 2)
	})
}

// The reasons argument is checked against the reasons a merge reports, so a misspelled one fails
// the invocation rather than selecting nothing and passing every Unit.
func TestVetNoMergeConflictsReasonsRegexp(t *testing.T) {
	pattern := regexp.MustCompile(conflictReasonsRegexp())
	for _, valid := range []string{"", "UnresolvedPath", "UnresolvedPath,DeleteShadowed",
		" UnresolvedPath , Subtracted ", "Guarded,GuardWithheld,ReplayFailed", "ExclusiveWithheld,ExclusiveCleared,ProtectedPath"} {
		assert.True(t, pattern.MatchString(valid), "%q is a list of reasons", valid)
	}
	for _, invalid := range []string{"Unresolved", "UnresolvedPath,", ",UnresolvedPath", "UnresolvedPath,,Subtracted",
		"unresolvedpath", "UnresolvedPath;Subtracted", "Dismissed"} {
		assert.False(t, pattern.MatchString(invalid), "%q is not a list of reasons", invalid)
	}
}
