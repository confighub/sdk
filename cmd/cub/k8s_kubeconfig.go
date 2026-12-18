// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"

	// Registers the auth-provider plugins a kubeconfig can name, such as oidc, as kubectl does.
	_ "k8s.io/client-go/plugin/pkg/client/auth"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// loadKubeRESTConfig builds a rest.Config from the kubeconfig, with kubectl's
// loading precedence:
//
//  1. kubeconfig, the --kubeconfig flag (highest priority, no merging)
//  2. KUBECONFIG environment variable (merges multiple files)
//  3. $HOME/.kube/config (default)
//
// kubeContext, when set, overrides the kubeconfig's current context.
func loadKubeRESTConfig(kubeconfig, kubeContext string) (*rest.Config, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		loadingRules.ExplicitPath = kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{}
	if kubeContext != "" {
		overrides.CurrentContext = kubeContext
	}
	restConfig, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to get Kubernetes config: %w", err)
	}
	return restConfig, nil
}
