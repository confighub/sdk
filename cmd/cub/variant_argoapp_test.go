// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"slices"
	"testing"

	"sigs.k8s.io/yaml"
)

type argoAppForTest struct {
	Metadata struct {
		Finalizers []string `json:"finalizers"`
	} `json:"metadata"`
	Spec struct {
		SyncPolicy struct {
			Automated struct {
				SelfHeal   bool `json:"selfHeal"`
				Prune      bool `json:"prune"`
				AllowEmpty bool `json:"allowEmpty"`
			} `json:"automated"`
			SyncOptions []string `json:"syncOptions"`
		} `json:"syncPolicy"`
	} `json:"spec"`
}

func parseArgoAppForTest(t *testing.T, manifest []byte) argoAppForTest {
	t.Helper()
	var app argoAppForTest
	if err := yaml.Unmarshal(manifest, &app); err != nil {
		t.Fatalf("manifest does not parse: %v\n%s", err, manifest)
	}
	return app
}

// A variant's Application applies as the cluster's root Application does:
// server-side, with the same sync options.
func TestVariantArgoAppManifestSyncsLikeTheRootApp(t *testing.T) {
	root := parseArgoAppForTest(t, clusterArgoRootAppManifest("cluster-apps", "oci://registry/space/cluster-apps", false))
	for _, prune := range []bool{false, true} {
		app := parseArgoAppForTest(t, variantArgoAppManifest("app-dev", "oci://registry/space/app-dev", prune))
		if !slices.Equal(app.Spec.SyncPolicy.SyncOptions, root.Spec.SyncPolicy.SyncOptions) {
			t.Errorf("prune=%v: syncOptions %v, want the root Application's %v", prune, app.Spec.SyncPolicy.SyncOptions, root.Spec.SyncPolicy.SyncOptions)
		}
		if !slices.Contains(app.Spec.SyncPolicy.SyncOptions, "ServerSideApply=true") {
			t.Errorf("prune=%v: syncOptions %v do not apply server-side", prune, app.Spec.SyncPolicy.SyncOptions)
		}
		automated := app.Spec.SyncPolicy.Automated
		if !automated.SelfHeal || !automated.AllowEmpty || automated.Prune != prune {
			t.Errorf("prune=%v: automated %+v, want selfHeal and allowEmpty, and prune %v", prune, automated, prune)
		}
		if finalizer := slices.Contains(app.Metadata.Finalizers, "resources-finalizer.argocd.argoproj.io"); finalizer != prune {
			t.Errorf("prune=%v: resources finalizer present %v, want %v", prune, finalizer, prune)
		}
	}
}
