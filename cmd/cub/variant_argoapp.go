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

// Auto-creation of the Argo CD Application when a deployment variant is attached
// to a cub-cluster target (issue #4783). `cub cluster up` wires a cluster whose
// root "app of apps" watches an apps Space; deploying a variant to that cluster
// means adding one Argo CD Application Unit to that apps Space and republishing
// its Release. This file folds that manual step into `cub variant create
// --target`, so creating a deployment variant makes the cluster aware of it in
// one command.
//
// The signal is the confighub.com/apps-space annotation `cub cluster up` stamps
// on the OCI target, with confighub.com/cluster-controller argo, naming the
// Space that holds the Argo Application Units. Any other target is not an Argo
// cluster target and this is a no-op, so non-cluster variant creates are
// unaffected.

// variantArgoAppManifest returns the YAML for the Argo CD Application that pulls
// a deployment variant's Release bundle. It matches the shape documented in the
// Go-Live tutorial: named after the variant Space, sourced from that Space's OCI
// Release, auto-synced with self-heal. allowEmpty lets Argo sync the Application
// before the variant's first Release is published (the OCI endpoint serves an
// empty bundle until then) instead of erroring on a resource-less sync. It
// applies server-side, with the root Application's sync options: CRDs and other
// large objects would exceed the annotation client-side apply records, and
// fields another manager owns are taken over rather than failing the sync.
//
// The Application always has Argo's resources finalizer, so deleting it deletes
// what it deployed, as `argocd app delete` does by default. prune decides only
// whether a resource that leaves the Release is deleted. Together with
// allowEmpty, prune means an empty Release deletes the deployment.
func variantArgoAppManifest(appName, ociRepoURL string, prune bool) []byte {
	pruneLine := ""
	if prune {
		pruneLine = "      prune: true\n"
	}
	return fmt.Appendf(nil, `apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: %s
  namespace: %s
  finalizers:
    - resources-finalizer.argocd.argoproj.io
spec:
  project: default
  source:
    repoURL: %s
    targetRevision: latest
    path: .
  destination:
    server: https://kubernetes.default.svc
  syncPolicy:
    automated:
      selfHeal: true
%s      allowEmpty: true
    syncOptions:
      - ServerSideApply=true
      - ServerSideApply.ForceConflicts=true
      - RespectIgnoreDifferences=true
      - CreateNamespace=false
`, appName, clusterArgoNamespace, ociRepoURL, pruneLine)
}

// createVariantArgoApp auto-creates the Argo CD Application Unit for a deployment
// variant when its target is a cub-cluster Argo target. It reports whether it did
// anything: a target that is not a cub-cluster Argo target returns (false, nil)
// and the caller stays silent.
//
// The Application is named after the variant Space and pulls that Space's Release
// from the OCI endpoint. It is created as a Unit in the cluster's apps Space
// (resolved from the target annotation) and bound to the same OCI target, so it
// lands in the apps Space's Release bundle the root app-of-apps syncs. The apps
// Space's Release is then republished so the root app picks up the new
// Application on its next reconcile.
//
// The Application gets prune when prune is set (--prune) or the target carries
// confighub.com/cluster-prune, which `cub cluster up --prune` stamps so every
// deployment on that cluster gets it.
func createVariantArgoApp(out io.Writer, target *goclientnew.Target, variantSpace *goclientnew.Space, targetID uuid.UUID, prune bool) (bool, error) {
	appsSpaceSlug := clusterAppsSpaceSlug(target, clusterControllerArgo)
	if appsSpaceSlug == "" {
		return false, nil
	}
	prune = prune || target.Annotations[clusterAnnotationPrune] == "true"

	appsSpace, err := resolveSpace(appsSpaceSlug, "SpaceID")
	if err != nil {
		return false, fmt.Errorf("resolve argo-apps space %q from target annotation: %w", appsSpaceSlug, err)
	}

	// The Application Unit's slug in the apps Space equals the variant Space
	// slug (also the Argo CD Application name). With --allow-exists, re-running
	// against an existing deployment is a no-op rather than a conflict.
	if allowExists {
		if existing, _ := resolveUnit(variantSpace.Slug, appsSpace.Space.SpaceID.String(), "UnitID"); existing != nil {
			if !jsonOutput {
				fmt.Fprintf(out, "Argo CD Application Unit %q already exists in apps space %q; skipping.\n", variantSpace.Slug, appsSpaceSlug)
			}
			return true, nil
		}
	}

	// OCI endpoint as Argo (in-cluster) reaches it: the registry the server
	// advertises, with loopback rewritten to host.docker.internal for a local
	// kind cluster. The bundle is served at /space/<variant-space-slug>.
	ociServerURL, err := clusterOCIServerURL()
	if err != nil {
		return false, err
	}
	ociURLForArgo, err := clusterOCIEndpointFromContainer(ociServerURL, clusterServerURL())
	if err != nil {
		return false, err
	}
	repoURL := strings.TrimRight(ociURLForArgo, "/") + "/space/" + variantSpace.Slug

	if !jsonOutput {
		pruneNote := ""
		if prune {
			pruneNote = " (prune)"
		}
		fmt.Fprintf(out, "Creating Argo CD Application Unit %q in apps space %q%s...\n", variantSpace.Slug, appsSpaceSlug, pruneNote)
	}
	manifest := variantArgoAppManifest(variantSpace.Slug, repoURL, prune)
	unitID, err := clusterCreateK8sYAMLUnit(appsSpace.Space.SpaceID, variantSpace.Slug, variantSpace.Slug,
		clusterUnitTargetUIAnnotations(target.Annotations, variantSpace.Slug), manifest)
	if err != nil {
		return false, fmt.Errorf("create Argo Application unit: %w", err)
	}
	if err := clusterSetClusterUnitID(variantSpace.SpaceID, unitID); err != nil {
		return false, err
	}

	// Republish the apps Space's Release so the root app-of-apps picks up the
	// new Application on its next sync. Wait for the new Unit's triggers to
	// settle first so the published bundle carries its post-trigger revision.
	if err := clusterWaitUnitTriggers(appsSpace.Space.SpaceID, unitID); err != nil {
		return false, err
	}
	if !jsonOutput {
		fmt.Fprintf(out, "Publishing apps space %q Release...\n", appsSpaceSlug)
	}
	if err := clusterPublishRelease(appsSpace.Space.SpaceID); err != nil {
		return false, err
	}
	if !jsonOutput {
		fmt.Fprintf(out, "Argo CD Application %q created; Argo syncs it on its next reconcile.\n", variantSpace.Slug)
	}
	return true, nil
}

// argoResourcesFinalizer makes Argo delete what an Application deployed when
// the Application is deleted. Argo also accepts it with a /background or
// /foreground suffix.
const argoResourcesFinalizer = "resources-finalizer.argocd.argoproj.io"

// deleteVariantArgoApp is the inverse of createVariantArgoApp, run by `cub
// variant delete` (see deleteVariantClusterApp) before it deletes the variant
// Space. It writes only to ConfigHub: it takes the Application's Unit out of
// the apps Space's Release, and the cluster does the rest.
//
// A root with prune deletes the Application when it syncs that Release, and the
// Application's resources finalizer then decides whether what it deployed goes
// too. So with --orphan the finalizer has to be off the live Application first,
// which cub cannot see: the first run releases the Unit without it and stops,
// for the person to check, and the next one removes the Unit. A cluster set up by
// an earlier cub has Argo ignore every finalizer, so there the Release never
// takes it off and the person has to.
//
// A root without prune leaves the Application, so the person is told how to
// delete it. That goes to stderr, since the workloads are still running and
// out is discarded with -o json.
func deleteVariantArgoApp(out io.Writer, app *variantClusterApp, cascade bool) error {
	rootPrunes := app.target.Annotations[clusterAnnotationPrune] == "true"
	if !cascade && rootPrunes {
		if err := app.releaseWithoutArgoFinalizer(out); err != nil {
			return err
		}
	}
	if err := app.removeUnit(out, "Argo CD Application"); err != nil {
		return err
	}
	if rootPrunes {
		what := "with what it deployed if it has Argo's resources finalizer"
		if !cascade {
			what = "leaving what it deployed running unless it still has Argo's resources finalizer"
		}
		fmt.Fprintf(out, "Root Application %q deletes Application %q on its next sync, %s.\n", app.appsSpaceSlug, app.name, what)
		return nil
	}

	finalizers, what := `["`+argoResourcesFinalizer+`"]`, "with what it deployed"
	if !cascade {
		finalizers, what = "null", "leaving what it deployed running"
	}
	fmt.Fprintf(os.Stderr, "Application %[1]q and what it deployed are still running in cluster %[2]q, whose root Application does not prune.\n"+
		"Once root Application %[3]q has synced the new Release, delete it, %[4]s:\n"+
		"  kubectl patch application %[1]s -n %[5]s --type merge -p '{\"metadata\":{\"finalizers\":%[6]s}}'\n"+
		"  kubectl delete application %[1]s -n %[5]s\n",
		app.name, app.clusterName, app.appsSpaceSlug, what, clusterArgoNamespace, finalizers)
	return nil
}

// releaseWithoutArgoFinalizer returns nil when the last Release of the apps
// Space has the Application without the resources finalizer. Otherwise it
// publishes one that does, and returns an error saying what to check before the
// delete is run again.
func (app *variantClusterApp) releaseWithoutArgoFinalizer(out io.Writer) error {
	released, err := app.releaseForDelete(out, "Argo CD Application", "remove the resources finalizer", withoutArgoResourcesFinalizer)
	if err != nil || !released {
		return err
	}
	return fmt.Errorf("variant %[1]s is not deleted yet: Application %[1]q was released without Argo's resources finalizer, which has to be off it in cluster %[2]q before the delete is run again: while it is there, the delete also deletes what %[1]q deployed. Once root Application %[3]q has synced, check whether this prints %[4]s:\n"+
		"  kubectl get application %[1]s -n %[5]s -o jsonpath='{.metadata.finalizers}'\n"+
		"If it does, remove it. That is always needed in a cluster set up by an earlier version of cub, where Argo CD ignores the change to the finalizer:\n"+
		"  kubectl patch application %[1]s -n %[5]s --type merge -p '{\"metadata\":{\"finalizers\":null}}'\n"+
		"Then run the delete again.",
		app.name, app.clusterName, app.appsSpaceSlug, argoResourcesFinalizer, clusterArgoNamespace)
}

// withoutArgoResourcesFinalizer returns data without the resources finalizer on
// its Applications, and whether it had one.
func withoutArgoResourcesFinalizer(data string) (string, bool, error) {
	docs, err := gaby.ParseAll([]byte(data))
	if err != nil {
		return "", false, err
	}
	changed := false
	for _, doc := range docs {
		if kind, _ := doc.Path("kind").Data().(string); kind != "Application" {
			continue
		}
		finalizers := doc.Path("metadata.finalizers").Children()
		for i := len(finalizers) - 1; i >= 0; i-- {
			name, _ := finalizers[i].Data().(string)
			if name != argoResourcesFinalizer && !strings.HasPrefix(name, argoResourcesFinalizer+"/") {
				continue
			}
			if err := doc.ArrayRemoveP(i, "metadata.finalizers"); err != nil {
				return "", false, err
			}
			changed = true
		}
	}
	if !changed {
		return data, false, nil
	}
	return docs.String(), true, nil
}
