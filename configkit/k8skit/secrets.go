// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package k8skit

import (
	"fmt"

	"sigs.k8s.io/yaml"
)

// SecretHoldsValues reports whether a Kubernetes resource document is a
// v1/Secret with an entry in data or stringData. Such a Secret carries secret
// material, which belongs in a secret store rather than in configuration.
//
// A Secret with neither carries none. Charts create Secrets that way for a
// controller to fill in on the cluster, such as a webhook's TLS certificates
// or a server's signing key, because a pod does not start until the Secrets
// its volumes name exist. Such a Secret can be configuration like any other
// resource. Any other resource returns false.
func SecretHoldsValues(doc []byte) (bool, error) {
	var secret struct {
		APIVersion string         `json:"apiVersion"`
		Kind       string         `json:"kind"`
		Data       map[string]any `json:"data"`
		StringData map[string]any `json:"stringData"`
	}
	if err := yaml.Unmarshal(doc, &secret); err != nil {
		return false, fmt.Errorf("parse resource: %w", err)
	}
	if secret.APIVersion != "v1" || secret.Kind != "Secret" {
		return false, nil
	}
	return len(secret.Data) > 0 || len(secret.StringData) > 0, nil
}
