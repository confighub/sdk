// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

// A kubeconfig whose user names an auth-provider loads without error even when
// the provider isn't registered; client-go fails only when it builds the
// transport. Building an HTTP client is what shows the provider is registered.
func TestBuildRESTConfigAuthProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(path, []byte(`apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: https://127.0.0.1:6443
contexts:
- name: test
  context:
    cluster: test
    user: oidc-user
current-context: test
users:
- name: oidc-user
  user:
    auth-provider:
      name: oidc
      config:
        idp-issuer-url: https://issuer.example.com
        client-id: test-client
        id-token: test-token
`), 0o600))

	oldKubeconfig, oldContext := flagKubeconfig, flagContext
	t.Cleanup(func() { flagKubeconfig, flagContext = oldKubeconfig, oldContext })
	flagKubeconfig, flagContext = path, ""

	restConfig, err := buildRESTConfig()
	require.NoError(t, err)
	require.NotNil(t, restConfig.AuthProvider)
	_, err = rest.HTTPClientFor(restConfig)
	require.NoError(t, err)
}
