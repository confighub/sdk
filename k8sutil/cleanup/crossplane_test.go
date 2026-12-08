// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cleanup

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// A Crossplane NodeGroup as the cluster holds it: applied with references to the cluster, its
// role and its subnets; those references resolved and the values written back by Crossplane's
// reference resolver; and the fields the user left unset filled in by the provider's late
// initialization, with the external name, under the provider's own manager.
const liveCrossplaneNodeGroup = `
apiVersion: eks.aws.upbound.io/v1beta2
kind: NodeGroup
metadata:
  name: system
  annotations:
    crossplane.io/external-name: system
    team: platform
  finalizers:
  - finalizer.managedresource.crossplane.io
  managedFields:
  - apiVersion: eks.aws.upbound.io/v1beta2
    fieldsType: FieldsV1
    fieldsV1:
      f:metadata:
        f:annotations:
          f:team: {}
      f:spec:
        f:forProvider:
          f:clusterNameRef:
            f:name: {}
          f:instanceTypes: {}
          f:nodeRoleArnRef:
            f:name: {}
          f:region: {}
          f:scalingConfig:
            f:maxSize: {}
            f:minSize: {}
          f:subnetIdRefs: {}
    manager: argocd-controller
    operation: Apply
  - apiVersion: eks.aws.upbound.io/v1beta2
    fieldsType: FieldsV1
    fieldsV1:
      f:spec:
        f:forProvider:
          f:clusterName: {}
          f:nodeRoleArn: {}
          f:subnetIds: {}
    manager: managed.crossplane.io/api-simple-reference-resolver
    operation: Apply
  - apiVersion: eks.aws.upbound.io/v1beta2
    fieldsType: FieldsV1
    fieldsV1:
      f:metadata:
        f:annotations:
          f:crossplane.io/external-name: {}
        f:finalizers:
          .: {}
          v:"finalizer.managedresource.crossplane.io": {}
      f:spec:
        f:forProvider:
          f:amiType: {}
          f:diskSize: {}
          f:releaseVersion: {}
          f:scalingConfig:
            f:desiredSize: {}
    manager: provider
    operation: Update
spec:
  forProvider:
    region: us-west-2
    amiType: AL2023_x86_64_STANDARD
    clusterName: prod
    clusterNameRef:
      name: prod
    diskSize: 20
    instanceTypes:
    - m6i.large
    nodeRoleArn: arn:aws:iam::123456789012:role/prod-nodes
    nodeRoleArnRef:
      name: prod-nodes
    releaseVersion: 1.34.1-20261201
    scalingConfig:
      desiredSize: 2
      maxSize: 6
      minSize: 2
    subnetIds:
    - subnet-0a1
    - subnet-0b2
    subnetIdRefs:
    - name: prod-private-a
    - name: prod-private-b
status:
  atProvider:
    arn: arn:aws:eks:us-west-2:123456789012:nodegroup/prod/system/abc
`

// What was applied, and nothing Crossplane wrote after.
const authoredCrossplaneNodeGroup = `
apiVersion: eks.aws.upbound.io/v1beta2
kind: NodeGroup
metadata:
  name: system
  annotations:
    team: platform
spec:
  forProvider:
    region: us-west-2
    clusterNameRef:
      name: prod
    instanceTypes:
    - m6i.large
    nodeRoleArnRef:
      name: prod-nodes
    scalingConfig:
      maxSize: 6
      minSize: 2
    subnetIdRefs:
    - name: prod-private-a
    - name: prod-private-b
`

// Refreshing a Crossplane managed resource keeps what was applied and drops what Crossplane wrote
// back, so a referenced or late-initialized field is not drift.
func TestCrossplaneManagedResourceCleanup(t *testing.T) {
	var live, authored map[string]interface{}
	require.NoError(t, yaml.Unmarshal([]byte(liveCrossplaneNodeGroup), &live))
	require.NoError(t, yaml.Unmarshal([]byte(authoredCrossplaneNodeGroup), &authored))

	result := ExtraCleanupObjects([]*unstructured.Unstructured{{Object: live}})
	require.Len(t, result, 1)
	assert.Equal(t, authored, result[0].Object)
}

// An external name the user applied, to adopt an existing cloud resource, is configuration: the
// applier owns it as well as the provider, and refresh keeps it.
func TestCrossplaneAppliedExternalNameKept(t *testing.T) {
	live := strings.Replace(liveCrossplaneNodeGroup, `      f:metadata:
        f:annotations:
          f:team: {}`, `      f:metadata:
        f:annotations:
          f:crossplane.io/external-name: {}
          f:team: {}`, 1)
	require.NotEqual(t, liveCrossplaneNodeGroup, live)
	authored := strings.Replace(authoredCrossplaneNodeGroup, `  annotations:
    team: platform`, `  annotations:
    crossplane.io/external-name: system
    team: platform`, 1)
	require.NotEqual(t, authoredCrossplaneNodeGroup, authored)

	var liveObject, authoredObject map[string]interface{}
	require.NoError(t, yaml.Unmarshal([]byte(live), &liveObject))
	require.NoError(t, yaml.Unmarshal([]byte(authored), &authoredObject))

	result := ExtraCleanupObjects([]*unstructured.Unstructured{{Object: liveObject}})
	require.Len(t, result, 1)
	assert.Equal(t, authoredObject, result[0].Object)
}
