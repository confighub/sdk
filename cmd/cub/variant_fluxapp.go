// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/confighub/sdk/core/third_party/gaby"
	"github.com/google/uuid"
)

// Auto-creation of a deployment's Flux OCIRepository and Kustomization when a
// deployment variant is attached to a `cub cluster up --controller flux` target:
// the Flux counterpart of createVariantArgoApp. The cluster's root Kustomization
// applies an apps Space; deploying a variant to that cluster means adding one
// Unit holding the pair to that apps Space and republishing its Release.
//
// The pair is released at once, as an Argo CD Application is, when the variant
// has a Release to pull: the server gives a Space an empty one with its release
// Target. An OCIRepository whose Release does not exist fails, and Flux retries
// it with an exponential backoff of up to 15 minutes. So for a variant with no
// Release -- its creator may not publish it, or the server predates the empty
// Release -- the Unit is only added, and the variant's first `cub release
// publish` republishes the apps Space with it (publishVariantClusterUnit), as
// with Sveltos.
//
// The signal is the confighub.com/apps-space annotation `cub cluster up` stamps
// on the OCI target, with confighub.com/cluster-controller flux. Any other
// target is not a Flux cluster target and this is a no-op.

// createVariantFluxApp adds the Flux Unit for a deployment variant to the
// cluster's apps Space when its target is a cub-cluster Flux target, and
// republishes the apps Space with it when the variant has a Release. It reports
// whether it did anything.
//
// The Kustomization prunes what it applied when prune is set (--prune) or the
// target carries confighub.com/cluster-prune, which `cub cluster up --controller
// flux --prune` stamps so every deployment on that cluster prunes.
func createVariantFluxApp(out io.Writer, target *goclientnew.Target, variantSpace *goclientnew.Space, targetID uuid.UUID, prune bool) (bool, error) {
	appsSpaceSlug := clusterAppsSpaceSlug(target, clusterControllerFlux)
	if appsSpaceSlug == "" {
		return false, nil
	}
	prune = prune || target.Annotations[clusterAnnotationPrune] == "true"

	appsSpace, err := resolveSpace(appsSpaceSlug, "SpaceID")
	if err != nil {
		return false, fmt.Errorf("resolve flux-apps space %q from target annotation: %w", appsSpaceSlug, err)
	}

	if allowExists {
		if existing, _ := resolveUnit(variantSpace.Slug, appsSpace.Space.SpaceID.String(), "UnitID"); existing != nil {
			if !jsonOutput {
				fmt.Fprintf(out, "Flux Unit %q already exists in apps space %q; skipping.\n", variantSpace.Slug, appsSpaceSlug)
			}
			return true, nil
		}
	}

	// OCI endpoint as Flux (in-cluster) reaches it, and its transport, the same
	// way `cub cluster up` derived them for the root.
	ociServerURL, err := clusterOCIServerURL()
	if err != nil {
		return false, err
	}
	ociURLForCluster, err := clusterOCIEndpointFromContainer(ociServerURL, clusterServerURL())
	if err != nil {
		return false, err
	}
	insecure, err := clusterOCIInsecure(ociServerURL, clusterServerURL())
	if err != nil {
		return false, err
	}
	repoURL := strings.TrimRight(ociURLForCluster, "/") + "/space/" + variantSpace.Slug

	if !jsonOutput {
		pruneNote := ""
		if prune {
			pruneNote = " (prune)"
		}
		fmt.Fprintf(out, "Creating Flux OCIRepository and Kustomization Unit %q in apps space %q%s...\n", variantSpace.Slug, appsSpaceSlug, pruneNote)
	}
	manifest := clusterFluxChildManifest(variantSpace.Slug, repoURL, clusterFluxPollIntervalOf(target), insecure, prune)
	unitID, err := clusterCreateK8sYAMLUnit(appsSpace.Space.SpaceID, variantSpace.Slug, variantSpace.Slug, nil, manifest)
	if err != nil {
		return false, fmt.Errorf("create Flux unit: %w", err)
	}
	if err := clusterSetClusterUnitID(variantSpace.SpaceID, unitID); err != nil {
		return false, err
	}

	if err := clusterWaitUnitTriggers(appsSpace.Space.SpaceID, unitID); err != nil {
		return false, err
	}
	hasRelease, err := variantHasRelease(variantSpace.SpaceID)
	if err != nil {
		return false, err
	}
	if !hasRelease {
		if !jsonOutput {
			fmt.Fprintf(out, "Flux Unit %q added; \"cub release publish %s\" releases it with the variant's first Release.\n",
				variantSpace.Slug, variantSpace.Slug)
		}
		return true, nil
	}
	if !jsonOutput {
		fmt.Fprintf(out, "Publishing apps space %q Release...\n", appsSpaceSlug)
	}
	if err := clusterPublishRelease(appsSpace.Space.SpaceID); err != nil {
		return false, err
	}
	if !jsonOutput {
		fmt.Fprintf(out, "Flux Kustomization %q created; Flux deploys it on its next poll.\n", variantSpace.Slug)
	}
	return true, nil
}

// deleteVariantFluxApp is the inverse of createVariantFluxApp, run by `cub
// variant delete` (see deleteVariantClusterApp) before it deletes the variant
// Space: the Flux counterpart of deleteVariantArgoApp. Like it, it writes only
// to ConfigHub.
//
// A root with prune deletes the deployment's OCIRepository and Kustomization
// when it applies the Release without them, and the Kustomization's own prune
// then decides whether what it applied goes too. So with --orphan the first run
// releases the Unit with prune off and stops, for the person to check that the
// root has applied it, and the next one removes the Unit.
//
// A root without prune leaves both objects, so the person is told how to delete
// them, on stderr as for Argo CD.
func deleteVariantFluxApp(out io.Writer, app *variantClusterApp, cascade bool) error {
	const kind = "Flux OCIRepository and Kustomization"
	rootPrunes := app.target.Annotations[clusterAnnotationPrune] == "true"
	if !cascade && rootPrunes {
		released, err := app.releaseForDelete(out, kind, "turn prune off", withoutFluxPrune)
		if err != nil {
			return err
		}
		if released {
			return fmt.Errorf("variant %[1]s is not deleted yet: Kustomization %[1]q was released with prune off, which has to reach cluster %[2]q before the delete is run again: while prune is on there, the delete also deletes what %[1]q applied. Once root Kustomization %[3]q has applied the Release, check that this prints false:\n"+
				"  kubectl get kustomization %[1]s -n %[4]s -o jsonpath='{.spec.prune}'\n"+
				"Then run the delete again.",
				app.name, app.clusterName, clusterFluxRootName, clusterFluxNamespace)
		}
	}
	if err := app.removeUnit(out, kind); err != nil {
		return err
	}
	if rootPrunes {
		what := "with what it applied if it has prune"
		if !cascade {
			what = "leaving what it applied running unless it still has prune on"
		}
		fmt.Fprintf(out, "Root Kustomization %q deletes Kustomization %q when it applies the new Release, %s.\n", clusterFluxRootName, app.name, what)
		return nil
	}

	what := "with what it applied"
	if !cascade {
		what = "leaving what it applied running"
	}
	fmt.Fprintf(os.Stderr, "Kustomization %[1]q and what it applied are still running in cluster %[2]q, whose root Kustomization does not prune.\n"+
		"Once root Kustomization %[3]q has applied the new Release, delete it, %[4]s:\n"+
		"  kubectl patch kustomization %[1]s -n %[5]s --type merge -p '{\"spec\":{\"prune\":%[6]t,\"suspend\":false}}'\n"+
		"  kubectl delete kustomization %[1]s -n %[5]s\n"+
		"  kubectl delete ocirepository %[1]s -n %[5]s\n",
		app.name, app.clusterName, clusterFluxRootName, what, clusterFluxNamespace, cascade)
	return nil
}

// withoutFluxPrune returns data with prune off on its Kustomizations, and
// whether any had it on.
func withoutFluxPrune(data string) (string, bool, error) {
	docs, err := gaby.ParseAll([]byte(data))
	if err != nil {
		return "", false, err
	}
	changed := false
	for _, doc := range docs {
		if kind, _ := doc.Path("kind").Data().(string); kind != "Kustomization" {
			continue
		}
		if prune, _ := doc.Path("spec.prune").Data().(bool); !prune {
			continue
		}
		if _, err := doc.SetP(false, "spec.prune"); err != nil {
			return "", false, err
		}
		changed = true
	}
	if !changed {
		return data, false, nil
	}
	return docs.String(), true, nil
}
