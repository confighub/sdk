// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package kubernetes

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
	"github.com/confighub/sdk/function-impl/generic"
)

// A node group as a Crossplane AWS provider user writes it: the cluster, role and subnets named
// by reference, the scaling settings beside them.
const crossplaneNodeGroup = `apiVersion: eks.aws.upbound.io/v1beta2
kind: NodeGroup
metadata:
  name: system
spec:
  forProvider:
    region: us-west-2
    clusterNameRef:
      name: prod
    nodeRoleArnRef:
      name: prod-nodes
    subnetIdRefs:
      - name: prod-private-a
      - name: prod-private-b
    instanceTypes:
      - m6i.large
    version: "1.34"
    scalingConfig:
      minSize: 2
      maxSize: 6
`

func crossplaneBaseline(t *testing.T) map[api.OtherDataSource]gaby.Container {
	t.Helper()
	baseline, err := gaby.ParseAll([]byte(crossplaneNodeGroup))
	require.NoError(t, err)
	return map[api.OtherDataSource]gaby.Container{"LastReleasedRevisionNum": baseline}
}

func crossplaneEdit(t *testing.T, from, to string) gaby.Container {
	t.Helper()
	require.Equal(t, 1, strings.Count(crossplaneNodeGroup, from), "%q is not in the fixture once", from)
	edited, err := gaby.ParseAll([]byte(strings.Replace(crossplaneNodeGroup, from, to, 1)))
	require.NoError(t, err)
	return edited
}

// The provider refuses a change that would replace a node group rather than make it, so
// vet-immutable reports it from the built-in declarations alone, and a scaling change passes.
func TestCrossplaneNodeGroupImmutableFields(t *testing.T) {
	result, err := generic.GenericVetImmutable(testResourceProvider,
		crossplaneEdit(t, "m6i.large", "m6i.2xlarge"), crossplaneBaseline(t), k8skit.AttributeNameImmutable, false, nil)
	require.NoError(t, err)
	assert.False(t, result.Passed, "instanceTypes cannot change on a node group")

	result, err = generic.GenericVetImmutable(testResourceProvider,
		crossplaneEdit(t, "name: prod-private-b", "name: prod-private-c"), crossplaneBaseline(t), k8skit.AttributeNameImmutable, false, nil)
	require.NoError(t, err)
	assert.False(t, result.Passed, "the subnets cannot change, named by reference or not")

	result, err = generic.GenericVetImmutable(testResourceProvider,
		crossplaneEdit(t, "maxSize: 6", "maxSize: 10"), crossplaneBaseline(t), k8skit.AttributeNameImmutable, false, nil)
	require.NoError(t, err)
	assert.True(t, result.Passed, "scaling is an in-place update")
}

// Replacing the node group is high, rolling its nodes to a new version is medium, and scaling
// it is neither.
func TestCrossplaneNodeGroupDisruptionTiers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		from, to string
		want     api.Score
	}{
		{"replacement", "m6i.large", "m6i.2xlarge", api.ScoreHigh},
		{"rolling update", `version: "1.34"`, `version: "1.35"`, api.ScoreMedium},
		{"scaling", "maxSize: 6", "maxSize: 10", api.ScoreNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := generic.GenericVetDisruption(testResourceProvider,
				crossplaneEdit(t, tc.from, tc.to), crossplaneBaseline(t),
				generic.DefaultDisruptionAttributePrefix, api.ScoreLow, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.want, result.MaxScore)
		})
	}
}

// The references upjet describes in the provider's CRDs are references here too, each to its
// target's type, so a Link to the Unit holding the cluster, the role or the subnets satisfies them.
func TestCrossplaneNodeGroupReferences(t *testing.T) {
	values := getReferencesFor(t, crossplaneNodeGroup)
	for path, target := range map[string]string{
		"spec.forProvider.clusterNameRef.name": "eks.aws.upbound.io/v1beta2/Cluster",
		"spec.forProvider.nodeRoleArnRef.name": "iam.aws.upbound.io/v1beta1/Role",
		"spec.forProvider.subnetIdRefs.0.name": "ec2.aws.upbound.io/v1beta1/Subnet",
		"spec.forProvider.subnetIdRefs.1.name": "ec2.aws.upbound.io/v1beta1/Subnet",
	} {
		found := findReferencesAtPath(values, "/system", path)
		require.NotEmpty(t, found, "%s is not read as a reference", path)
		assert.Equal(t, target, referenceTarget(found[0]), path)
	}
}
