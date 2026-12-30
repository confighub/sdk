// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"slices"
	"strings"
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
	if len(root.Metadata.Finalizers) != 0 {
		t.Errorf("root finalizers %v, want none", root.Metadata.Finalizers)
	}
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
		if !slices.Contains(app.Metadata.Finalizers, "resources-finalizer.argocd.argoproj.io") {
			t.Errorf("prune=%v: finalizers %v lack the resources finalizer", prune, app.Metadata.Finalizers)
		}
	}
}

// --orphan takes only the resources finalizer out of the Application's Unit.
func TestWithoutArgoResourcesFinalizer(t *testing.T) {
	manifest := string(variantArgoAppManifest("app-dev", "oci://registry/space/app-dev", true))
	withOther := strings.Replace(manifest, "  finalizers:\n", "  finalizers:\n    - example.com/keep\n", 1)
	stripped, changed, err := withoutArgoResourcesFinalizer(withOther)
	if err != nil || !changed {
		t.Fatalf("changed %v, err %v, want a change", changed, err)
	}
	app := parseArgoAppForTest(t, []byte(stripped))
	if !slices.Equal(app.Metadata.Finalizers, []string{"example.com/keep"}) {
		t.Errorf("finalizers %v, want only example.com/keep", app.Metadata.Finalizers)
	}
	if !app.Spec.SyncPolicy.Automated.Prune {
		t.Error("the rest of the Application changed")
	}
	if again, changed, err := withoutArgoResourcesFinalizer(stripped); err != nil || changed || again != stripped {
		t.Errorf("second pass: changed %v, err %v, want no change", changed, err)
	}
}
