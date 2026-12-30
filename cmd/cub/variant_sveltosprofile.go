// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"io"
	"strings"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/confighub/sdk/core/third_party/gaby"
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
// Like it, it writes only to ConfigHub.
//
// Sveltos's root deletes a ClusterProfile as soon as it applies a Release
// without the profile's Unit, whether or not the cluster was wired with
// --prune, and whether what the profile deployed goes with it is up to the
// profile's stopMatchingBehavior. So when the Unit does not have the one this
// delete needs, the first run releases it with that and stops, for the person
// to check that the root has applied it, and the next one removes the Unit.
func deleteVariantSveltosProfile(out io.Writer, app *variantClusterApp, cascade bool) error {
	const kind = "Sveltos ClusterProfile"
	behavior, what, early := sveltosWithdrawPolicies, "with what it deployed", "leaves what it deployed running"
	if !cascade {
		behavior, what, early = sveltosLeavePolicies, "leaving what it deployed running", "also deletes what it deployed"
	}
	released, err := app.releaseForDelete(out, kind, "set stopMatchingBehavior to "+behavior, func(data string) (string, bool, error) {
		return withSveltosStopMatchingBehavior(data, behavior)
	})
	if err != nil {
		return err
	}
	if released {
		return fmt.Errorf("variant %[1]s is not deleted yet: ClusterProfile %[1]q was released with stopMatchingBehavior %[4]s, which has to reach cluster %[2]q before the delete is run again: until then, the delete %[5]s. Once root ClusterProfile %[3]q has applied the Release, check that this prints %[4]s:\n"+
			"  kubectl get clusterprofile %[1]s -o jsonpath='{.spec.stopMatchingBehavior}'\n"+
			"Then run the delete again.",
			app.name, app.clusterName, clusterSveltosRootProfile, behavior, early)
	}
	if err := app.removeUnit(out, kind); err != nil {
		return err
	}
	fmt.Fprintf(out, "Root ClusterProfile %q deletes ClusterProfile %q when it applies the new Release, %s if its stopMatchingBehavior there is %s.\n", clusterSveltosRootProfile, app.name, what, behavior)
	return nil
}

// A ClusterProfile's stopMatchingBehavior: whether deleting the profile
// withdraws what it deployed, the default, or leaves it.
const (
	sveltosWithdrawPolicies = "WithdrawPolicies"
	sveltosLeavePolicies    = "LeavePolicies"
)

// withSveltosStopMatchingBehavior returns data with stopMatchingBehavior set to
// behavior on its ClusterProfiles, and whether any had another. A profile
// without the field has Sveltos's default, WithdrawPolicies.
func withSveltosStopMatchingBehavior(data, behavior string) (string, bool, error) {
	docs, err := gaby.ParseAll([]byte(data))
	if err != nil {
		return "", false, err
	}
	changed := false
	for _, doc := range docs {
		if kind, _ := doc.Path("kind").Data().(string); kind != "ClusterProfile" {
			continue
		}
		current, _ := doc.Path("spec.stopMatchingBehavior").Data().(string)
		if current == "" {
			current = sveltosWithdrawPolicies
		}
		if current == behavior {
			continue
		}
		if _, err := doc.SetP(behavior, "spec.stopMatchingBehavior"); err != nil {
			return "", false, err
		}
		changed = true
	}
	if !changed {
		return data, false, nil
	}
	return docs.String(), true, nil
}

// clusterAppsSpaceSlug returns the apps Space slug the OCI target of a cluster
// running controller names, or "" when target is not one.
func clusterAppsSpaceSlug(target *goclientnew.Target, controller string) string {
	if target.Annotations[clusterAnnotationController] != controller {
		return ""
	}
	return target.Annotations[clusterAnnotationAppsSpace]
}
