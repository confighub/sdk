// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"os"
	"path/filepath"
	"testing"

	"k8s.io/client-go/rest"
)

// A kubeconfig whose user names an auth-provider loads without error even when
// the provider isn't registered; client-go fails only when it builds the
// transport. Building an HTTP client is what shows the provider is registered.
func TestLoadKubeRESTConfigAuthProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(`apiVersion: v1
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
`), 0o600); err != nil {
		t.Fatal(err)
	}

	restConfig, err := loadKubeRESTConfig(path, "")
	if err != nil {
		t.Fatalf("loadKubeRESTConfig: %v", err)
	}
	if restConfig.AuthProvider == nil || restConfig.AuthProvider.Name != "oidc" {
		t.Fatalf("AuthProvider = %+v, want oidc", restConfig.AuthProvider)
	}
	if _, err := rest.HTTPClientFor(restConfig); err != nil {
		t.Fatalf("HTTPClientFor: %v", err)
	}
}
