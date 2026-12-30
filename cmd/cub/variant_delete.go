// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

var variantDeleteCmd = &cobra.Command{
	Use:         "delete <variant>",
	Short:       "Delete a variant and its configuration",
	Annotations: map[string]string{"OrgLevel": ""},
	Long: `Delete a variant: the space that holds it, with every unit and other entity in it.

The variant is named as <component>/<variant>, or by its space slug. Unlike "cub space
delete", which refuses a space with entities in it unless --recursive is given, a variant
is its configuration, so deleting it always deletes the units; a unit with a delete gate
still stops it unless --force is given, before anything is taken off a cluster. A release
puts the Released delete gate on each unit it deploys, so a released deployment is
emptied and released first, which removes what it deployed, or deleted with --force.

A base is not deleted while deployments cloned from it remain: their units still point
at its units as their upstream. The error names them. Delete the deployments first, or
pass --detach to delete the base anyway and leave the clones without an upstream.

A deployment on a cluster wired with "cub cluster up" or "cub cluster attach" is taken off the
cluster first: its Argo CD Application unit, Flux OCIRepository and Kustomization unit, or Sveltos
ClusterProfile unit, is deleted from the cluster's apps space and the apps space's release
republished. --orphan leaves what it deployed running. The command changes only ConfigHub, and the
cluster does the rest.

On an Argo CD or Flux cluster wired with --prune, the root then deletes the deployment's
Application or Kustomization, with everything it deployed. On one wired without, the deployment
keeps running, and the command prints the kubectl commands that remove it. With --orphan on a
cluster wired with --prune, the first run releases the Application without Argo's resources
finalizer, or the Kustomization with prune off, and stops, saying what to check in the cluster;
run it again to delete the variant. In an Argo CD cluster set up by an earlier version of cub,
Argo CD ignores the change, and the finalizer always has to be removed with the kubectl command
printed.

On a Sveltos cluster the root always deletes the ClusterProfile, whose stopMatchingBehavior
decides whether what it deployed goes too. When that is not what was asked, as for a delete
without --orphan on a cluster wired without --prune, the first run releases the ClusterProfile
with it changed and stops, saying what to check in the cluster; run it again to delete the
variant.

When the first run stops, do the check before running it again. Until the change is in the
cluster, the second run does the opposite of what was asked: with --orphan it deletes what was
deployed, and without it on a Sveltos cluster it leaves that running. If the apps space's last
release already has the change, the first run does not stop and deletes the variant, so check the
cluster before running it.

Examples:
` + "```" + `
  # Delete a deployment
  cub variant delete web/dev

  # Delete a deployment, leaving what its cluster deployed for it running
  cub variant delete --orphan web/dev

  # Delete the base after its deployments are gone
  cub variant delete web/base

  # Delete a base whose deployments stay, detaching them from it
  cub variant delete --detach web/base
` + "```" + `
`,
	Args: cobra.ExactArgs(1),
	RunE: variantDeleteCmdRun,
}

var (
	variantDeleteForce  bool
	variantDeleteOrphan bool
)

func init() {
	addStandardDeleteFlags(variantDeleteCmd)
	variantDeleteCmd.Flags().BoolVar(&variantDeleteForce, "force", false,
		"delete the variant's units even if some have delete gates")
	variantDeleteCmd.Flags().BoolVar(&variantDeleteOrphan, "orphan", false,
		"for a deployment on a cub cluster, delete its Argo CD Application, Flux Kustomization or Sveltos ClusterProfile but leave what it deployed running")
	addDetachFlag(variantDeleteCmd)
	variantCmd.AddCommand(variantDeleteCmd)
}

func variantDeleteCmdRun(cmd *cobra.Command, args []string) error {
	space, err := resolveVariantOrSpace(args[0], "SpaceID,Slug,Annotations,ReleaseTargetID")
	if err != nil {
		return err
	}
	if !variantDeleteForce {
		if err := refuseGatedVariantUnits(space.Space); err != nil {
			return err
		}
	}
	if err := deleteVariantClusterApp(cmd.OutOrStdout(), space.Space, !variantDeleteOrphan); err != nil {
		return err
	}
	params := &goclientnew.DeleteSpaceParams{DryRun: dryRunParam()}
	recursiveParam := "true"
	params.Recursive = &recursiveParam
	if variantDeleteForce {
		params.RecursiveForce = &recursiveParam
	}
	params.Detach = detachParam()
	deleteRes, err := cubClientNew.DeleteSpaceWithResponse(ctx, space.Space.SpaceID, params)
	if cubapi.IsAPIError(err, deleteRes) {
		return cubapi.InterpretErrorGeneric(err, deleteRes)
	}
	displayDeleteResults("variant", args[0], space.Space.SpaceID.String(), deleteRes)
	return nil
}

// refuseGatedVariantUnits refuses the delete of a variant whose units have delete gates, which
// the Space's delete would refuse, before the deployment is taken off its cluster: refused after
// that, the delete would leave the variant in place and its deployment gone.
func refuseGatedVariantUnits(space *goclientnew.Space) error {
	units, err := cubapi.ListUnits(ctx, cubClient, cubapi.NewWhere("").SpaceID(space.SpaceID),
		cubapi.ListOpts{Select: "UnitID,Slug,DeleteGates"})
	if err != nil {
		return err
	}
	var gated []string
	gates := map[string]bool{}
	for _, extendedUnit := range units {
		if unit := extendedUnit.Unit; unit != nil && len(unit.DeleteGates) > 0 {
			gated = append(gated, unit.Slug)
			for gate := range unit.DeleteGates {
				gates[gate] = true
			}
		}
	}
	if len(gated) == 0 {
		return nil
	}
	slices.Sort(gated)
	message := fmt.Sprintf("variant %s has units with delete gates (%s): %s",
		space.Slug, strings.Join(slices.Sorted(maps.Keys(gates)), ", "), strings.Join(gated, ", "))
	if gates[releasedDeleteGate] {
		message += "; the Released gate comes off a unit when a release bundles it empty, which removes what it deployed"
	}
	return errors.Newf("%s. Remove the gates first, or pass --force to delete the variant with them", message)
}

// releasedDeleteGate is the delete gate a release puts on each unit it bundles with configuration.
const releasedDeleteGate = "Released"

// variantClusterApp is what deploys a variant on a cub cluster: the Unit in the
// cluster's apps Space holding its Argo CD Application, its Flux OCIRepository
// and Kustomization, or its Sveltos ClusterProfile.
type variantClusterApp struct {
	target        *goclientnew.Target
	unitID        string // the variant Space's ClusterUnitID
	appsSpaceSlug string
	// name is the variant Space slug, which names the Application, the
	// OCIRepository and Kustomization, or the ClusterProfile in the cluster.
	name        string
	clusterName string
}

// deleteVariantClusterApp takes a deployment off the cub cluster that deploys
// it, before `cub variant delete` deletes its Space: through
// deleteVariantArgoApp on an Argo CD cluster, deleteVariantFluxApp on a Flux
// one, deleteVariantSveltosProfile on a Sveltos one. Each writes only to
// ConfigHub, so the delete does the same on every machine. A Space that no
// cluster controller deploys is left alone.
//
// Everything is found from the Space itself, its release target and
// ClusterUnitID, so a delete that stopped after removing the Unit can be run
// again.
func deleteVariantClusterApp(out io.Writer, space *goclientnew.Space, cascade bool) error {
	unitID := space.Annotations[clusterAnnotationClusterUnitID]
	if unitID == "" || space.ReleaseTargetID == nil {
		return nil
	}
	target, err := resolveTargetCore(space.ReleaseTargetID.String(), "", "TargetID,Slug,SpaceID,Annotations")
	if err != nil {
		return fmt.Errorf("resolve the release target of space %q: %w", space.Slug, err)
	}
	app := &variantClusterApp{target: target, unitID: unitID, name: space.Slug}
	var deleteApp func(io.Writer, *variantClusterApp, bool) error
	switch {
	case clusterAppsSpaceSlug(target, clusterControllerArgo) != "":
		app.appsSpaceSlug, deleteApp = clusterAppsSpaceSlug(target, clusterControllerArgo), deleteVariantArgoApp
	case clusterAppsSpaceSlug(target, clusterControllerFlux) != "":
		app.appsSpaceSlug, deleteApp = clusterAppsSpaceSlug(target, clusterControllerFlux), deleteVariantFluxApp
	case clusterAppsSpaceSlug(target, clusterControllerSveltos) != "":
		app.appsSpaceSlug, deleteApp = clusterAppsSpaceSlug(target, clusterControllerSveltos), deleteVariantSveltosProfile
	default:
		return nil
	}
	if jsonOutput {
		out = io.Discard
	}
	if dryRun {
		if !quiet {
			fmt.Fprintf(out, "Would take %q off its cluster, through apps space %q\n", space.Slug, app.appsSpaceSlug)
		}
		return nil
	}

	clusterSpace, err := resolveSpace(target.SpaceID.String(), "SpaceID,Slug,Annotations")
	if err != nil {
		return fmt.Errorf("resolve the cluster space of target %q: %w", target.Slug, err)
	}
	app.clusterName = clusterSpace.Space.Annotations[clusterAnnotationName]
	if app.clusterName == "" {
		app.clusterName = clusterSpace.Space.Slug
	}
	return deleteApp(out, app, cascade)
}

// releaseForDelete readies a deployment that the cluster's root will delete:
// edit changes the Unit's configuration so that the root's delete does what was
// asked with what the deployment deployed, and the apps Space's Release carries
// that to the cluster. It reports whether it published: the delete then has to
// wait for the root to apply that Release, which cub cannot see. It publishes
// nothing when the last Release already has the change, or never had the Unit.
// kind and change name the Unit's object and the edit, for messages.
func (app *variantClusterApp) releaseForDelete(out io.Writer, kind, change string, edit func(string) (string, bool, error)) (bool, error) {
	appsSpace, err := resolveSpace(app.appsSpaceSlug, "SpaceID")
	if err != nil {
		return false, fmt.Errorf("resolve apps space %q from target annotation: %w", app.appsSpaceSlug, err)
	}
	extended, err := resolveUnit(app.unitID, appsSpace.Space.SpaceID.String(), "UnitID,SpaceID,Slug,HeadRevisionNum,LastReleasedRevisionNum")
	if cubapi.IsNotFoundError(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("resolve the %s Unit of space %q: %w", kind, app.name, err)
	}
	unit := extended.Unit
	if unit.LastReleasedRevisionNum == 0 {
		return false, nil
	}
	data, etag, err := fetchUnitDataForEdit(unit.SpaceID, unit.UnitID)
	if err != nil {
		return false, fmt.Errorf("read Unit %q: %w", unit.Slug, err)
	}
	if strings.TrimSpace(data) == "" {
		return false, nil
	}
	edited, changed, err := edit(data)
	if err != nil {
		return false, fmt.Errorf("%s in Unit %q: %w", change, unit.Slug, err)
	}
	if !changed && unit.LastReleasedRevisionNum >= unit.HeadRevisionNum {
		return false, nil
	}
	if changed {
		fmt.Fprintf(out, "Editing %s Unit %q in apps space %q: %s...\n", kind, unit.Slug, app.appsSpaceSlug, change)
		description := fmt.Sprintf("Before deleting %s, %s: cub variant delete", app.name, change)
		params := &goclientnew.UploadUnitDataParams{LastChangeDescription: &description}
		if etag != "" {
			params.IfMatch = &etag
		}
		if _, err := putUnitData(unit.SpaceID, unit.UnitID, edited, params); err != nil {
			return false, fmt.Errorf("%s in Unit %q: %w", change, unit.Slug, err)
		}
	}
	fmt.Fprintf(out, "Publishing apps space %q Release...\n", app.appsSpaceSlug)
	if err := clusterPublishRelease(unit.SpaceID); err != nil {
		return false, err
	}
	return true, nil
}

// removeUnit takes the deployment's Unit out of the apps Space's Release, so the
// cluster's root stops deploying it: it empties the Unit, republishes the apps
// Space's Release, and then deletes the Unit, which the Released delete gate
// refuses until a Release has bundled it empty. kind names what the Unit holds,
// for the output. A Unit already gone, from an earlier delete that stopped
// before the Space went, is not an error.
func (app *variantClusterApp) removeUnit(out io.Writer, kind string) error {
	appsSpace, err := resolveSpace(app.appsSpaceSlug, "SpaceID")
	if err != nil {
		return fmt.Errorf("resolve apps space %q from target annotation: %w", app.appsSpaceSlug, err)
	}
	unit, err := resolveUnit(app.unitID, appsSpace.Space.SpaceID.String(), "UnitID,SpaceID,Slug")
	if cubapi.IsNotFoundError(err) {
		fmt.Fprintf(out, "%s Unit for %q is already gone from apps space %q.\n", kind, app.name, app.appsSpaceSlug)
		return nil
	}
	if err != nil {
		return fmt.Errorf("resolve the %s Unit of space %q: %w", kind, app.name, err)
	}
	fmt.Fprintf(out, "Emptying %s Unit %q in apps space %q...\n", kind, unit.Unit.Slug, app.appsSpaceSlug)
	if _, err := cubapi.EmptyUnitData(ctx, cubClient, unit.Unit.SpaceID, unit.Unit.UnitID,
		fmt.Sprintf("Take %s off the cluster: cub variant delete", app.name)); err != nil {
		return fmt.Errorf("empty the %s Unit of space %q: %w", kind, app.name, err)
	}
	fmt.Fprintf(out, "Publishing apps space %q Release...\n", app.appsSpaceSlug)
	if err := clusterPublishRelease(appsSpace.Space.SpaceID); err != nil {
		return err
	}
	fmt.Fprintf(out, "Deleting %s Unit %q from apps space %q...\n", kind, unit.Unit.Slug, app.appsSpaceSlug)
	deleteRes, err := cubClientNew.DeleteUnitWithResponse(ctx, unit.Unit.SpaceID, unit.Unit.UnitID, &goclientnew.DeleteUnitParams{})
	if cubapi.IsAPIError(err, deleteRes) {
		return cubapi.InterpretErrorGeneric(err, deleteRes)
	}
	return nil
}
