// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"io"
	"strings"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
)

// Auto-creation of the Sveltos ClusterProfile when a deployment variant is
// attached to a `cub cluster up --controller sveltos` target: the Sveltos
// counterpart of createVariantArgoApp. The cluster's root ClusterProfile
// watches an apps Space; deploying a variant to that cluster means adding one
// ClusterProfile Unit to that apps Space and republishing its Release.
//
// The profile is released at once, as an Argo Application is, when the variant
// has a Release to pull: the server gives a Space an empty one with its release
// Target. A ClusterProfile whose Release does not exist fails, and Sveltos backs
// a failed profile off for 10 to 60 seconds, skipping any redeploy k8sbot asks
// for in the meantime. So for a variant with no Release -- its creator may not
// publish it, or the server predates the empty Release -- the Unit is only
// added, and the variant's first `cub release publish` republishes the apps
// Space with it (publishVariantClusterUnit).
//
// The signal is the confighub.com/apps-space annotation `cub cluster up` stamps
// on the OCI target, with confighub.com/cluster-controller sveltos. Any other
// target is not a Sveltos cluster target and this is a no-op.

// createVariantSveltosProfile adds the ClusterProfile Unit for a deployment
// variant to the cluster's apps Space when its target is a cub-cluster Sveltos
// target, and republishes the apps Space with it when the variant has a Release.
// It reports whether it did anything.
//
// The profile is named after the variant Space and pulls that Space's Release
// from the OCI endpoint. It is created as a Unit in the cluster's apps Space and
// bound to the same OCI target, so it lands in the apps Space's Release bundle
// the root profile deploys.
//
// The profile withdraws what it deployed when it is deleted when prune is set
// (--prune) or the target carries confighub.com/cluster-prune, which `cub
// cluster up --controller sveltos --prune` stamps; otherwise it has
// LeavePolicies.
func createVariantSveltosProfile(out io.Writer, target *goclientnew.Target, variantSpace *goclientnew.Space, targetID uuid.UUID, prune bool) (bool, error) {
	appsSpaceSlug := clusterAppsSpaceSlug(target, clusterControllerSveltos)
	if appsSpaceSlug == "" {
		return false, nil
	}
	prune = prune || target.Annotations[clusterAnnotationPrune] == "true"

	appsSpace, err := resolveSpace(appsSpaceSlug, "SpaceID")
	if err != nil {
		return false, fmt.Errorf("resolve sveltos-apps space %q from target annotation: %w", appsSpaceSlug, err)
	}

	if allowExists {
		if existing, _ := resolveUnit(variantSpace.Slug, appsSpace.Space.SpaceID.String(), "UnitID"); existing != nil {
			if !jsonOutput {
				fmt.Fprintf(out, "Sveltos ClusterProfile Unit %q already exists in apps space %q; skipping.\n", variantSpace.Slug, appsSpaceSlug)
			}
			return true, nil
		}
	}

	// OCI endpoint as Sveltos (in-cluster) reaches it, and its transport, the
	// same way `cub cluster up` derived them for the root profile.
	ociServerURL, err := clusterOCIServerURL()
	if err != nil {
		return false, err
	}
	ociURLForCluster, err := clusterOCIEndpointFromContainer(ociServerURL, clusterServerURL())
	if err != nil {
		return false, err
	}
	plainHTTP, err := clusterOCIInsecure(ociServerURL, clusterServerURL())
	if err != nil {
		return false, err
	}
	repoURL := strings.TrimRight(ociURLForCluster, "/") + "/space/" + variantSpace.Slug

	if !jsonOutput {
		pruneNote := ""
		if prune {
			pruneNote = " (prune)"
		}
		fmt.Fprintf(out, "Creating Sveltos ClusterProfile Unit %q in apps space %q%s...\n", variantSpace.Slug, appsSpaceSlug, pruneNote)
	}
	manifest := clusterSveltosChildProfileManifest(variantSpace.Slug, repoURL, clusterSveltosPollIntervalOf(target), plainHTTP, prune)
	unitID, err := clusterCreateK8sYAMLUnit(appsSpace.Space.SpaceID, variantSpace.Slug, variantSpace.Slug,
		clusterUnitTargetUIAnnotations(target.Annotations, variantSpace.Slug), manifest)
	if err != nil {
		return false, fmt.Errorf("create Sveltos ClusterProfile unit: %w", err)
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
			fmt.Fprintf(out, "Sveltos ClusterProfile Unit %q added; \"cub release publish %s\" releases it with the variant's first Release.\n",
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
		fmt.Fprintf(out, "Sveltos ClusterProfile %q created; Sveltos deploys it on its next poll.\n", variantSpace.Slug)
	}
	return true, nil
}

// variantHasRelease reports whether the variant Space has a published Release
// for a controller to pull. The server gives a Space an empty one with its
// release Target, but not when the caller may not publish it, and a server from
// before that gives none.
func variantHasRelease(spaceID uuid.UUID) (bool, error) {
	releases, err := apiListReleases(spaceID.String(), "Published = true", "ReleaseID", "", "")
	if err != nil {
		return false, fmt.Errorf("look for a Release of the variant: %w", err)
	}
	return len(releases) > 0, nil
}

// publishVariantClusterUnit releases the Unit a Sveltos or Flux cluster's apps
// Space holds for the Space spaceID, when it has not been released yet, by
// republishing the apps Space. It runs after `cub release publish` of the
// Space, for the Unit createVariantSveltosProfile or createVariantFluxApp left
// unreleased because the Space had no Release, or a cub from before the empty
// Release always left. It is a no-op for a Space that does not release to such
// a cluster, or whose Unit was released already.
func publishVariantClusterUnit(out io.Writer, spaceID uuid.UUID) error {
	space, err := resolveSpace(spaceID.String(), "SpaceID,Slug,ReleaseTargetID")
	if err != nil {
		return err
	}
	if space.Space.ReleaseTargetID == nil {
		return nil
	}
	// This runs after every publish. A release target the caller cannot read is
	// not one this can act on, and must not turn a published Release into an
	// error.
	target, err := resolveTarget(space.Space.ReleaseTargetID.String(), "", "TargetID,SpaceID,Annotations")
	if err != nil {
		return nil
	}
	appsSpaceSlug, kind := clusterDeferredAppsSpace(target.Target)
	if appsSpaceSlug == "" {
		return nil
	}
	appsSpace, err := resolveSpace(appsSpaceSlug, "SpaceID")
	if err != nil {
		return fmt.Errorf("resolve apps space %q from target annotation %s: %w", appsSpaceSlug, clusterAnnotationAppsSpace, err)
	}
	unit, err := resolveUnit(space.Space.Slug, appsSpace.Space.SpaceID.String(), "UnitID,HeadRevisionNum,LastReleasedRevisionNum")
	if err != nil || unit.Unit.LastReleasedRevisionNum >= unit.Unit.HeadRevisionNum {
		// No Unit for this Space, or it is released already.
		return nil
	}

	if !quiet && !isAlternativeOutput() {
		fmt.Fprintf(out, "Publishing apps space %q Release, with %s %q...\n", appsSpaceSlug, kind, space.Space.Slug)
	}
	return clusterPublishRelease(appsSpace.Space.SpaceID)
}

// clusterDeferredAppsSpace returns the apps Space slug of a cluster whose
// controller fails on a Release that does not exist, Sveltos or Flux, and the
// kind of object a deployment's Unit there holds; or "" for any other target.
// An Argo CD Application syncs an empty source, so its Unit is never left
// unreleased.
func clusterDeferredAppsSpace(target *goclientnew.Target) (appsSpaceSlug, kind string) {
	if slug := clusterAppsSpaceSlug(target, clusterControllerSveltos); slug != "" {
		return slug, "Sveltos ClusterProfile"
	}
	if slug := clusterAppsSpaceSlug(target, clusterControllerFlux); slug != "" {
		return slug, "Flux Kustomization"
	}
	return "", ""
}

// deleteVariantSveltosProfile is the inverse of createVariantSveltosProfile,
// run by `cub variant delete` (see deleteVariantClusterApp) before it deletes
// the variant Space: the Sveltos counterpart of deleteVariantArgoApp.
//
// Sveltos's root deletes a ClusterProfile as soon as it applies a Release
// without the profile's Unit, and whether what the profile deployed goes with
// it is up to the profile's stopMatchingBehavior. So that is set first, then
// the Unit is removed and the Release republished, and then the profile is
// deleted here rather than on the root's next poll. Unlike Argo CD's, the root
// does not re-create a child deleted from under it.
//
// Without the cluster's kubeconfig the profile cannot be set, and the root
// deletes it as it was created: so a delete that asks for the other outcome is
// refused before anything changes.
func deleteVariantSveltosProfile(out io.Writer, app *variantClusterApp, cascade bool) error {
	clusterPrunes := app.target.Annotations[clusterAnnotationPrune] == "true"
	if !app.inCluster && cascade && !clusterPrunes {
		return fmt.Errorf("cluster %q does not prune, so without its kubeconfig (%s) the ClusterProfile %q would be deleted leaving what it deployed running; run this where the cluster was brought up, or pass --orphan",
			app.clusterName, app.kubeconfigPath, app.name)
	}
	if !app.inCluster && !cascade && clusterPrunes {
		return fmt.Errorf("cluster %q prunes ClusterProfiles, so without its kubeconfig (%s) the ClusterProfile %q cannot be kept from withdrawing what it deployed; run this where the cluster was brought up, or drop --orphan",
			app.clusterName, app.kubeconfigPath, app.name)
	}

	if app.inCluster {
		if _, err := clusterSveltosSetCascade(ctx, app.kubeconfigPath, app.name, cascade); err != nil {
			return err
		}
	}
	if err := app.removeUnit(out, "Sveltos ClusterProfile"); err != nil {
		return err
	}
	if !app.inCluster {
		fmt.Fprintf(out, "No kubeconfig for cluster %q at %s, so the root ClusterProfile deletes %q on its next poll.\n", app.clusterName, app.kubeconfigPath, app.name)
		return nil
	}
	_, err := clusterSveltosDeleteProfile(ctx, app.kubeconfigPath, app.name, cascade, out)
	return err
}

// clusterAppsSpaceSlug returns the apps Space slug the OCI target of a cluster
// running controller names, or "" when target is not one.
func clusterAppsSpaceSlug(target *goclientnew.Target, controller string) string {
	if target.Annotations[clusterAnnotationController] != controller {
		return ""
	}
	return target.Annotations[clusterAnnotationAppsSpace]
}
