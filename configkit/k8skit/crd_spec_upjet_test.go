// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package k8skit

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/function/api"
)

// upjetCRD is a CRD shaped as upjet writes them: a managed resource whose forProvider fields
// refer to other managed resources through fooRef and fooRefs companions, each described in
// upjet's fixed sentence. refFields is the schema of one reference object's properties, which is
// name and policy on a cluster-scoped type and adds namespace on a namespaced one.
func upjetCRD(group, kind, scope, refFields, forProvider string) string {
	return `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
spec:
  group: ` + group + `
  names:
    kind: ` + kind + `
  scope: ` + scope + `
  versions:
    - name: v1beta1
      served: true
      storage: false
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              properties:
                forProvider:
                  type: object
                  properties: {}
    - name: v1beta2
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              properties:
                forProvider:
                  type: object
                  properties:
` + indent(strings.ReplaceAll(forProvider, "REF_FIELDS", refFields), 20) + `
`
}

func indent(text string, spaces int) string {
	prefix := strings.Repeat(" ", spaces)
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, line := range lines {
		lines[i] = prefix + line
	}
	return strings.Join(lines, "\n")
}

const upjetClusterRefFields = `{name: {type: string}, policy: {type: object}}`

const upjetNamespacedRefFields = `{name: {type: string}, namespace: {type: string}, policy: {type: object}}`

// The node group's references: one to a kind in the same service, said with the service named,
// one into another service, a list of references, and one in the shorter sentence upjet writes for
// a target in the referring type's own group.
const upjetNodeGroupForProvider = `clusterName: {type: string}
clusterNameRef:
  description: Reference to a Cluster in eks to populate clusterName.
  type: object
  properties: REF_FIELDS
nodeRoleArnRef:
  description: Reference to a Role in iam to populate nodeRoleArn.
  type: object
  properties: REF_FIELDS
subnetIdRefs:
  description: References to Subnet in ec2 to populate subnetIds.
  type: array
  items:
    type: object
    properties: REF_FIELDS
launchTemplateRef:
  description: Reference to a LaunchTemplate to populate launchTemplate.
  type: object
  properties: REF_FIELDS
providerConfigRef:
  description: ProviderConfigReference specifies how the provider is configured.
  type: object
  properties: REF_FIELDS`

func upjetBundle(suffix, scope, refFields string) string {
	nodeGroup := upjetCRD("eks."+suffix, "NodeGroup", scope, refFields, upjetNodeGroupForProvider)
	cluster := upjetCRD("eks."+suffix, "Cluster", scope, "", "version: {type: string}")
	launchTemplate := upjetCRD("eks."+suffix, "LaunchTemplate", scope, "", "version: {type: string}")
	return nodeGroup + "---\n" + cluster + "---\n" + launchTemplate
}

func upjetTargets(suffix, scope string) string {
	return upjetCRD("iam."+suffix, "Role", scope, "", "name: {type: string}") + "---\n" +
		upjetCRD("ec2."+suffix, "Subnet", scope, "", "cidrBlock: {type: string}")
}

func referencesOf(t *testing.T, specs []CRDSpec, resourceType api.ResourceType) ([]yamlkit.AttributePath, []string) {
	t.Helper()
	for _, generated := range specs {
		if generated.Spec.Type == resourceType {
			return generated.Spec.Attributes[api.AttributeNameResourceName], generated.Notes
		}
	}
	require.Failf(t, "no spec", "for %s", resourceType)
	return nil, nil
}

// upjet describes every reference field in one sentence naming the kind it refers to and the
// service that kind is in. The service plus the rest of the referring group is the target's group,
// and the target's own CRD gives the version: its storage version.
func TestCRDSpecReadsUpjetReferences(t *testing.T) {
	options := DefaultCRDSpecOptions()
	options.TargetCRDs = []byte(upjetTargets("aws.upbound.io", "Cluster"))
	specs, err := SpecsFromCRD([]byte(upjetBundle("aws.upbound.io", "Cluster", upjetClusterRefFields)), options)
	require.NoError(t, err)

	references, notes := referencesOf(t, specs, "eks.aws.upbound.io/v1beta2/NodeGroup")
	assert.Equal(t, []yamlkit.AttributePath{
		{Path: "spec.forProvider.clusterNameRef.name", Target: "eks.aws.upbound.io/v1beta2/Cluster"},
		{Path: "spec.forProvider.launchTemplateRef.name", Target: "eks.aws.upbound.io/v1beta2/LaunchTemplate"},
		{Path: "spec.forProvider.nodeRoleArnRef.name", Target: "iam.aws.upbound.io/v1beta2/Role"},
		{Path: "spec.forProvider.subnetIdRefs.*.name", Target: "ec2.aws.upbound.io/v1beta2/Subnet"},
	}, references, "providerConfigRef is Crossplane's, not upjet's, and is not described as a reference")
	assert.Empty(t, notes)

	for _, generated := range specs {
		if generated.Spec.Type == "iam.aws.upbound.io/v1beta2/Role" {
			assert.Fail(t, "a target CRD is read for its types, not given a spec")
		}
	}
}

// A namespaced managed resource refers to one in the namespaced groups, and its reference carries
// the target's namespace beside the name, which takes the referrer's own when left out.
func TestCRDSpecReadsNamespacedUpjetReferences(t *testing.T) {
	options := DefaultCRDSpecOptions()
	options.TargetCRDs = []byte(upjetTargets("aws.m.upbound.io", "Namespaced"))
	specs, err := SpecsFromCRD([]byte(upjetBundle("aws.m.upbound.io", "Namespaced", upjetNamespacedRefFields)), options)
	require.NoError(t, err)

	references, _ := referencesOf(t, specs, "eks.aws.m.upbound.io/v1beta2/NodeGroup")
	require.Len(t, references, 4)
	assert.Equal(t, yamlkit.AttributePath{
		Path: "spec.forProvider.nodeRoleArnRef.name", Target: "iam.aws.m.upbound.io/v1beta2/Role", TargetScope: "namespace",
	}, references[2])
	assert.Equal(t, yamlkit.AttributePath{
		Path: "spec.forProvider.subnetIdRefs.*.name", Target: "ec2.aws.m.upbound.io/v1beta2/Subnet", TargetScope: "namespace",
	}, references[3])
}

// A reference to a kind whose CRD was not read cannot be given a target type, so it is reported
// rather than guessed at.
func TestCRDSpecReportsUpjetReferencesItCannotResolve(t *testing.T) {
	specs, err := SpecsFromCRD([]byte(upjetBundle("aws.upbound.io", "Cluster", upjetClusterRefFields)), DefaultCRDSpecOptions())
	require.NoError(t, err)

	references, notes := referencesOf(t, specs, "eks.aws.upbound.io/v1beta2/NodeGroup")
	assert.Len(t, references, 2, "the eks references resolve against the CRDs read together")
	require.Len(t, notes, 2)
	assert.Contains(t, notes[0], "spec.forProvider.nodeRoleArnRef refers to a Role in iam.aws.upbound.io")
	assert.Contains(t, notes[1], "spec.forProvider.subnetIdRefs.* refers to a Subnet in ec2.aws.upbound.io")
}

// What crd-spec writes for an upjet provider compiles, and the references land where reference
// matching reads them.
func TestGeneratedUpjetSpecCompiles(t *testing.T) {
	options := DefaultCRDSpecOptions()
	options.TargetCRDs = []byte(upjetTargets("aws.upbound.io", "Cluster"))
	specs, err := SpecsFromCRD([]byte(upjetBundle("aws.upbound.io", "Cluster", upjetClusterRefFields)), options)
	require.NoError(t, err)

	set := yamlkit.SpecSet{ToolchainType: "Kubernetes/YAML"}
	for _, generated := range specs {
		set.ResourceTypes = append(set.ResourceTypes, generated.Spec)
	}
	compiled, err := yamlkit.CompileSpecSets(set)
	require.NoError(t, err)

	var found bool
	for _, reference := range compiled.ReferencePaths("Kubernetes/YAML") {
		if reference.ResourceType == "eks.aws.upbound.io/v1beta2/NodeGroup" &&
			reference.Path == "spec.forProvider.subnetIdRefs.*.name" {
			found = true
			assert.Equal(t, api.ResourceType("ec2.aws.upbound.io/v1beta2/Subnet"), reference.Target)
		}
	}
	assert.True(t, found)
}
