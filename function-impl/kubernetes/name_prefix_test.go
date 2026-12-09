// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package kubernetes

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
)

func invokeSetNamePrefix(t *testing.T, input, oldPrefix, newPrefix string) gaby.Container {
	t.Helper()
	req := &api.FunctionInvocationRequest{
		ConfigData: input,
		FunctionInvocations: []api.FunctionInvocation{{
			FunctionName: "set-name-prefix",
			Arguments: []api.FunctionArgument{
				{ParameterName: "name-prefix", Value: newPrefix},
				{ParameterName: "old-name-prefix", Value: oldPrefix},
			},
		}},
	}
	resp, err := testFunctionHandler.InvokeCore(context.Background(), req)
	require.NoError(t, err)
	require.True(t, resp.Success, "set-name-prefix should succeed; errors: %v", resp.ErrorMessages)
	docs, err := gaby.ParseAll([]byte(resp.ConfigData))
	require.NoError(t, err)
	return docs
}

// An EKS cluster's resources as cub-eks-cp generates them name each other by reference. Renaming
// the cluster renames every resource and every reference, and leaves what names something
// outside the set, or merely shares the first letters, alone.
func TestSetNamePrefixCrossplane(t *testing.T) {
	const input = `apiVersion: iam.aws.upbound.io/v1beta1
kind: Role
metadata:
  name: base-cluster-role
spec:
  forProvider:
    assumeRolePolicy: "{}"
---
apiVersion: iam.aws.upbound.io/v1beta1
kind: RolePolicyAttachment
metadata:
  name: base-cluster-role-amazoneksclusterpolicy
spec:
  forProvider:
    policyArn: arn:aws:iam::aws:policy/AmazonEKSClusterPolicy
    roleRef:
      name: base-cluster-role
---
apiVersion: eks.aws.upbound.io/v1beta2
kind: Cluster
metadata:
  name: base
spec:
  forProvider:
    region: us-east-1
    roleArnRef:
      name: base-cluster-role
    vpcConfig:
      subnetIdRefs:
        - name: base-private-a
        - name: shared-private-b
---
apiVersion: ec2.aws.upbound.io/v1beta1
kind: Subnet
metadata:
  name: baseline-private-a
spec:
  forProvider:
    region: us-east-1
    vpcIdRef:
      name: base-vpc
`
	docs := invokeSetNamePrefix(t, input, "base", "prod-us-1")
	require.Len(t, docs, 4)

	assert.Equal(t, "prod-us-1-cluster-role", docs[0].Path("metadata.name").Data())
	assert.Equal(t, "prod-us-1-cluster-role-amazoneksclusterpolicy", docs[1].Path("metadata.name").Data())
	assert.Equal(t, "prod-us-1-cluster-role", docs[1].Path("spec.forProvider.roleRef.name").Data())
	assert.Equal(t, "arn:aws:iam::aws:policy/AmazonEKSClusterPolicy", docs[1].Path("spec.forProvider.policyArn").Data(),
		"a field that is not a name or a reference is left alone")

	assert.Equal(t, "prod-us-1", docs[2].Path("metadata.name").Data(), "a name that is the prefix is renamed")
	assert.Equal(t, "prod-us-1-cluster-role", docs[2].Path("spec.forProvider.roleArnRef.name").Data())
	assert.Equal(t, "prod-us-1-private-a", docs[2].Path("spec.forProvider.vpcConfig.subnetIdRefs.0.name").Data())
	assert.Equal(t, "shared-private-b", docs[2].Path("spec.forProvider.vpcConfig.subnetIdRefs.1.name").Data(),
		"a reference without the prefix is left alone")

	assert.Equal(t, "baseline-private-a", docs[3].Path("metadata.name").Data(),
		"a name that only begins with the same letters is not renamed")
	assert.Equal(t, "prod-us-1-vpc", docs[3].Path("spec.forProvider.vpcIdRef.name").Data(),
		"a reference to a resource in another Unit is renamed too")
}

// The references Kubernetes resources make are renamed the same way, including a namespace,
// which is a reference to a Namespace.
func TestSetNamePrefixKubernetes(t *testing.T) {
	const input = `apiVersion: v1
kind: ServiceAccount
metadata:
  name: app-runner
  namespace: app-system
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: app-runner.binding
  namespace: app-system
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: app-reader
subjects:
  - kind: ServiceAccount
    name: app-runner
    namespace: app-system
  - kind: ServiceAccount
    name: default
    namespace: app-system
`
	docs := invokeSetNamePrefix(t, input, "app", "shop")
	require.Len(t, docs, 2)

	assert.Equal(t, "shop-runner", docs[0].Path("metadata.name").Data())
	assert.Equal(t, "shop-system", docs[0].Path("metadata.namespace").Data())
	assert.Equal(t, "shop-runner.binding", docs[1].Path("metadata.name").Data(), "a . after the prefix counts as a separator")
	assert.Equal(t, "shop-reader", docs[1].Path("roleRef.name").Data())
	assert.Equal(t, "shop-runner", docs[1].Path("subjects.0.name").Data())
	assert.Equal(t, "shop-system", docs[1].Path("subjects.0.namespace").Data())
	assert.Equal(t, "default", docs[1].Path("subjects.1.name").Data())
}

func TestReplaceNamePrefix(t *testing.T) {
	for name, want := range map[string]string{
		"base":         "new",
		"base-vpc":     "new-vpc",
		"base.example": "new.example",
		"baseline":     "baseline",
		"my-base-vpc":  "my-base-vpc",
		"":             "",
	} {
		assert.Equal(t, want, replaceNamePrefix(name, "base", "new"), name)
	}
	// A new prefix that begins with the old one: a second run changes nothing.
	for name, want := range map[string]string{
		"base":          "base-prod",
		"base-vpc":      "base-prod-vpc",
		"base-prod":     "base-prod",
		"base-prod-vpc": "base-prod-vpc",
		"base-product":  "base-prod-product",
	} {
		assert.Equal(t, want, replaceNamePrefix(name, "base", "base-prod"), name)
	}
	// A new prefix that is a shorter form of the old one: everything with the old prefix is renamed,
	// and a renamed name no longer has it, so a second run changes nothing.
	for name, want := range map[string]string{
		"app-base":     "app",
		"app-base-vpc": "app-vpc",
		"app-vpc":      "app-vpc",
		"app":          "app",
	} {
		assert.Equal(t, want, replaceNamePrefix(name, "app-base", "app"), name)
		assert.Equal(t, want, replaceNamePrefix(want, "app-base", "app"), "second run: "+name)
	}
}
