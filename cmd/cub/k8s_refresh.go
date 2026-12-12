// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/function/api"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/confighub/sdk/k8sutil/cleanup"
	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

var k8sRefreshArgs struct {
	dryRun bool
}

var k8sRefreshCmd = &cobra.Command{
	Use:   "refresh <type> <name>",
	Short: "Bring cluster-side changes to one Kubernetes resource back into its unit",
	Long: `Read one Kubernetes resource from a live cluster, work out what changed in the
cluster since the unit's configuration was last released, and write just that back
into the unit.

The resource is traced back to its unit by the ConfigHub annotations the release
stamped on it: confighub.com/origin, or the legacy confighub.com/SpaceID and
confighub.com/UnitSlug pair. There is no --space flag; the annotations name the space.

What refresh actually does, in order:

  1. Reads the live resource and strips everything that is cluster state rather
     than configuration: status, managedFields, internal metadata, cluster-internal
     annotations and labels, and every field owned only by a controller (the
     workload controllers, HPA/VPA, cert-manager, the API server's own admission
     plugins, and a Crossplane provider resolving references and late-initializing
     fields). Resource quantities are normalized so "2000m" and "2" don't read
     as a change. A Secret's data and stringData are left out of the comparison:
     refresh neither copies values from the cluster into a unit, such as the
     certificates a controller writes into a Secret released empty, nor removes
     values a unit already holds.

     That includes a Crossplane external name the provider chose, such as a VPC
     ID, so the Unit does not record which cloud resource it maps to; recreate
     the managed resource from it and the provider creates a new one. Put the
     crossplane.io/external-name annotation in the Unit to keep it: one applied
     is kept, as configuration. One copied into a variant names the same cloud
     resource there. "k8s-mf cleanup" shows exactly this transformation.
  2. Diffs what is left against the unit's LastReleasedRevisionNum -- the revision
     the cluster was actually given. Diffing against the released revision rather
     than the unit's head is what isolates cluster-side drift from changes made in
     ConfigHub since the release.
  3. Patches that drift onto the unit's head, restricted to this one resource and
     to the paths that actually changed. A path with a guard, such as the Override
     guard on a value set on purpose, is not overwritten unless --clearance covers
     the guard, and is reported as a conflict instead.

A unit that has never been released has nothing to diff against, and refresh says so
rather than treating the whole live object as a change.

Only the named resource is touched. Other resources in the same unit are left alone
even when the unit holds several. Comments are left alone too: they live in the unit
and never reach the cluster, so nothing the cluster says is evidence about them.

One caveat worth knowing about ArgoCD. Its default resource tracking stamps
app.kubernetes.io/instance on everything it manages, and that is one of the Kubernetes
recommended labels -- Helm charts and hand-written manifests set it as real
configuration. Refresh cannot tell ArgoCD's bookkeeping copy from a value you meant, so
it brings the label back like any other field. Switching ArgoCD to annotation tracking
(application.resourceTrackingMethod: annotation in argocd-cm) avoids this: the
argocd.argoproj.io/tracking-id annotation it writes instead is stripped as cluster state.

Run it with --dry-run first: the mutation table names each path that drifted. Without it,
refresh writes a new revision of the unit, which still has to be released before the cluster
and ConfigHub agree again. Refresh reads one resource; to sweep a fleet, drive it from
"cub k8s get -o name", which prints one resource per line.

Examples:
` + "```" + `
  # Bring a deployment's cluster-side changes back into its unit
  cub k8s refresh deployment my-app --namespace my-namespace --change-desc "Take in the live changes to my-app"

  # See what refresh would change, without changing it
  cub k8s refresh deployment my-app -n prod --dry-run

  # A cluster-scoped resource
  cub k8s refresh clusterrole my-role --change-desc "Take in the live changes to my-role"

  # Read from a specific cluster
  cub k8s refresh deployment my-app --kubeconfig /path/to/config --kube-context prod --change-desc "Take in the live changes to my-app in prod"
` + "```" + `
`,
	Args:        cobra.ExactArgs(2),
	RunE:        k8sRefreshCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

func init() {
	addK8sClusterFlags(k8sRefreshCmd)
	addStandardDisplayFlags(k8sRefreshCmd)
	enableDisplayMutationsFlag(k8sRefreshCmd)
	addMergeClearanceFlag(k8sRefreshCmd)
	addGuardFlag(k8sRefreshCmd)
	addInheritedGuardFlag(k8sRefreshCmd)
	k8sRefreshCmd.Flags().StringVar(&changeDescription, "change-desc", "", "change description")
	requireForAgents(k8sRefreshCmd, "change-desc")
	k8sRefreshCmd.Flags().BoolVar(&k8sRefreshArgs.dryRun, "dry-run", false, "report what would change without writing it")
	k8sCmd.AddCommand(k8sRefreshCmd)
}

func k8sRefreshCmdRun(_ *cobra.Command, args []string) error {
	kind, name := args[0], args[1]

	dynamicClient, mapper, err := newK8sClusterClients()
	if err != nil {
		return err
	}
	live, err := getK8sResource(dynamicClient, mapper, kind, name, k8sNamespace, k8sApiVersion)
	if err != nil {
		return err
	}

	annotations := live.GetAnnotations()
	if annotations == nil {
		return fmt.Errorf("resource %s/%s has no annotations, so it cannot be traced back to a unit", kind, name)
	}
	spaceID, unitSlug, _, err := resolveConfigHubOrigin(annotations)
	if err != nil {
		return fmt.Errorf("resource %s/%s: %w", kind, name, err)
	}

	// The GVK of what came back, not what was asked for: the type name may have been a
	// short name or a Kind resolved against whatever version the cluster serves.
	gvk := live.GroupVersionKind()
	resourceType := string(cleanup.GvkToResourceType(&gvk))

	// Reduce the live object to the configuration someone authored. Field ownership is
	// what decides which fields survive, so this has to see the object with its
	// managedFields still on it -- ExtraCleanupObjects reads them and then strips them.
	cleaned := cleanup.ExtraCleanupObjects([]*unstructured.Unstructured{live})
	liveData, err := yaml.Marshal(cleaned[0].Object)
	if err != nil {
		return fmt.Errorf("failed to serialize the cleaned %s %s: %w", resourceType, name, err)
	}

	unit, err := resolveUnit(unitSlug, spaceID, "UnitID,SpaceID,Slug,LastReleasedRevisionNum")
	if err != nil {
		return fmt.Errorf("failed to get unit %s in space %s: %w", unitSlug, spaceID, err)
	}
	if unit.Unit.LastReleasedRevisionNum == 0 {
		return fmt.Errorf("unit %s has never been released, so there is no revision to compare the cluster against", unit.Unit.Slug)
	}

	releasedRevision, err := apiGetRevisionFromNumberInSpace(unit.Unit.LastReleasedRevisionNum, unit.Unit.UnitID.String(), spaceID, "RevisionID")
	if err != nil {
		return fmt.Errorf("failed to get revision %d of unit %s: %w", unit.Unit.LastReleasedRevisionNum, unit.Unit.Slug, err)
	}
	releasedData, err := fetchRevisionData(unit.Unit.SpaceID, unit.Unit.UnitID, releasedRevision.RevisionID)
	if err != nil {
		return fmt.Errorf("failed to read revision %d of unit %s: %w", unit.Unit.LastReleasedRevisionNum, unit.Unit.Slug, err)
	}

	drift, err := computeClusterDrift(releasedData, string(liveData), resourceType, name)
	if err != nil {
		return err
	}
	if len(drift) == 0 {
		if !quiet {
			tprint("%s %s matches revision %d of unit %s; nothing to refresh",
				resourceType, name, unit.Unit.LastReleasedRevisionNum, unit.Unit.Slug)
		}
		return nil
	}

	return applyClusterDrift(unit.Unit, spaceID, resourceType, name, drift)
}

// computeClusterDrift diffs the released revision against the cleaned live resource and
// returns the mutations that would carry the cluster's version of that one resource back.
//
// The diff runs locally rather than on the server because both sides are already in hand
// and compute-mutations is hermetic; this is the same local invocation "cub unit blame"
// uses to flatten a unit's fields.
//
// Two kinds of entry are dropped. The released revision may hold resources the live object
// does not, and compute-mutations reports each of those as a whole-resource deletion;
// WhereResource keeps them from being written either way, but a --dry-run that listed them
// would be describing a change refresh will not make. And compute-mutations reports every
// resource it walked, including one it found identical, as an entry with no path mutations
// and a resource-level type of None -- so "no drift" arrives as a no-op entry rather than as
// an empty list, and has to be recognized as such.
func computeClusterDrift(releasedData, liveData, resourceType, name string) (api.ResourceMutationList, error) {
	// Comments are an authoring artifact: they live in the unit and never reach the
	// cluster. Left in, every comment on the released side reads as a deletion, and a
	// refresh would silently strip the comments off the resource it refreshed. Stripping
	// them from the base is what the bridge's Refresh did, and it beats discarding comment
	// mutations afterwards -- the diff never sees an asymmetry it has to be told to ignore.
	// The unit's own data is untouched by this, so its comments survive the patch.
	baseData, err := yamlkit.StripComments([]byte(releasedData))
	if err != nil {
		return nil, fmt.Errorf("failed to strip comments from revision data: %w", err)
	}

	// Positionally: config-doc-list (the previous side), function-index, already-converted,
	// reverse. The unit's configuration is the previous side and the live object is the
	// modified side, so the mutations read released -> live.
	restore := quietSlog()
	resp, err := invokeLocalFunction(liveData, "compute-mutations",
		[]string{string(baseData), "0", "true", "false"}, "Kubernetes/YAML")
	restore()
	if err != nil {
		return nil, fmt.Errorf("failed to compare %s %s against the released revision: %w", resourceType, name, err)
	}
	if resp == nil || !resp.Success {
		message := "compute-mutations reported no result"
		if resp != nil && len(resp.ErrorMessages) > 0 {
			message = strings.Join(resp.ErrorMessages, "; ")
		}
		return nil, fmt.Errorf("failed to compare %s %s against the released revision: %s", resourceType, name, message)
	}
	raw, ok := resp.Outputs[api.OutputTypeResourceMutationList]
	if !ok || len(raw) == 0 {
		return nil, nil
	}
	var mutations api.ResourceMutationList
	if err := json.Unmarshal(raw, &mutations); err != nil {
		return nil, fmt.Errorf("failed to read the comparison of %s %s: %w", resourceType, name, err)
	}

	drift := make(api.ResourceMutationList, 0, 1)
	for _, rm := range mutations {
		if !api.SameResourceType(refreshResourceIdentifier, rm.Resource.ResourceType, api.ResourceType(resourceType)) ||
			!matchesResourceName(rm.Resource, name) {
			continue
		}
		if api.SameResourceType(refreshResourceIdentifier, rm.Resource.ResourceType, secretResourceType) {
			rm = withoutSecretValues(rm)
		}
		if isNoOpMutation(rm) {
			continue
		}
		drift = append(drift, rm)
	}
	return drift, nil
}

const secretResourceType api.ResourceType = "v1/Secret"

// withoutSecretValues drops a Secret's data and stringData from its mutations. Refresh never
// changes a Secret's values in a unit, in either direction: it never copies values a
// controller wrote on the cluster into the unit, and it never removes values a unit already
// holds, which the cleaned live object lacks because the cleanup strips them. A mutation left
// with nothing to change becomes a no-op.
func withoutSecretValues(rm api.ResourceMutation) api.ResourceMutation {
	var kept api.MutationMap
	for path, info := range rm.PathMutationMap {
		p := string(path)
		if p == "data" || p == "stringData" || strings.HasPrefix(p, "data.") || strings.HasPrefix(p, "stringData.") {
			continue
		}
		if kept == nil {
			kept = api.MutationMap{}
		}
		kept[path] = info
	}
	rm.PathMutationMap = kept
	if len(kept) == 0 && len(rm.ArrayOrders) == 0 && len(rm.ArrayElementAliases) == 0 &&
		rm.ResourceMutationInfo.MutationType == api.MutationTypeUpdate {
		rm.ResourceMutationInfo.MutationType = api.MutationTypeNone
	}
	return rm
}

// isNoOpMutation reports whether a resource mutation says nothing changed. Array ordering
// and element renames count as changes even with no path mutations: they are how a reordered
// or renamed list element is expressed.
func isNoOpMutation(rm api.ResourceMutation) bool {
	return rm.ResourceMutationInfo.MutationType == api.MutationTypeNone &&
		len(rm.PathMutationMap) == 0 &&
		len(rm.ArrayOrders) == 0 &&
		len(rm.ArrayElementAliases) == 0
}

// applyClusterDrift patches the drift onto the unit's head, scoped to the one resource.
func applyClusterDrift(unit *goclientnew.Unit, spaceID, resourceType, name string, drift api.ResourceMutationList) error {
	patchData, err := json.Marshal(drift)
	if err != nil {
		return fmt.Errorf("failed to encode the changes to %s %s: %w", resourceType, name, err)
	}

	// Nothing is protected by the patch itself: a path refresh may not overwrite is a guarded
	// one, and the server's guard filter withholds it unless the refresh is cleared for it.
	protectionData := []byte("[]")

	body := &goclientnew.FunctionInvocationsRequest{
		ToolchainType:     "Kubernetes/YAML",
		ChangeDescription: changeDescription,
		// This, not the shape of the patch, is what guarantees no other resource in the
		// unit is touched: patch-mutations skips every resource the filter excludes.
		WhereResource: whereResourceForOneResource(resourceType, name),
		FunctionInvocations: &[]goclientnew.FunctionInvocation{{
			FunctionName: "patch-mutations",
			Arguments: []goclientnew.FunctionArgument{
				argFromString("mutation-protection", string(protectionData)),
				argFromString("mutation-patch", string(patchData)),
			},
		}},
	}

	// The mutation table is not extra detail here, it is the answer -- which fields drifted
	// and what they became -- so refresh shows it unless the caller asked for another shape.
	showDrift := shouldDisplayMutations() || (!isAlternativeOutput() && !quiet)

	where := fmt.Sprintf("UnitID = '%s'", unit.UnitID.String())
	savedSpaceID := selectedSpaceID
	selectedSpaceID = spaceID
	defer func() { selectedSpaceID = savedSpaceID }()

	// Refresh brings in values from outside the unit's configuration, as an upload does, so it
	// is a merge: an Override guard holds a value set on purpose against it, and it is cleared
	// for one only by --clearance.
	clearance, err := clearanceJSON(true)
	if err != nil {
		return err
	}
	guards, err := guardsJSON()
	if err != nil {
		return err
	}
	inheritedGuards, err := inheritedGuardsJSON()
	if err != nil {
		return err
	}
	resp, err := invokeFunctionsOnUnits(&invokeArgs{
		Where:           where,
		DryRun:          k8sRefreshArgs.dryRun,
		Clearance:       clearance,
		Guards:          guards,
		InheritedGuards: inheritedGuards,
		Body:            body,
		IncludeDiff:     showDrift,
	})
	if err != nil {
		return err
	}
	if resp == nil {
		resp = &[]goclientnew.FunctionInvocationsResponse{}
	}

	if !renderFunctionResponse(resp, false) {
		verb := "Refreshed"
		if k8sRefreshArgs.dryRun {
			verb = "Would refresh"
		}
		tprint("%s %s %s in unit %s from the cluster", verb, resourceType, name, unit.Slug)
		reportRefreshConflicts(resp)
	}
	if showDrift {
		displayDiffsFromFunctionResponse(resp, "refresh")
	}
	return nil
}

// whereResourceForOneResource selects exactly the resource being refreshed.
//
// The name is matched without its scope because a unit's stored resource often has no
// metadata.namespace -- the applier supplies it -- and would then be "/name" where the live
// object is "namespace/name". Within one unit, type plus name identifies a resource.
func whereResourceForOneResource(resourceType, name string) string {
	return fmt.Sprintf("ConfigHub.ResourceType = '%s' AND ConfigHub.ResourceNameWithoutScope = '%s'",
		resourceType, name)
}

// refreshResourceIdentifier identifies the Kubernetes resources a refresh compares: the cluster
// may serve a resource in another API version than the Unit records it in.
var refreshResourceIdentifier api.ResourceIdentifier = k8skit.NewK8sResourceProvider()

// matchesResourceName reports whether a mutation's resource is the one named on the command
// line, comparing without scope for the same reason whereResourceForOneResource does.
func matchesResourceName(info api.ResourceInfo, name string) bool {
	return string(api.ResourceNameWithoutScopeFromResourceInfo(refreshResourceIdentifier, info)) == name
}

// reportRefreshConflicts prints the changes from the cluster the refresh did not write -- paths
// a guard withheld, and paths that no longer resolve against its data. They are the answer to "the cluster has this value but the unit
// still doesn't", so they are reported rather than left in an output blob nobody reads.
//
// Two sources, because the two filters run at different moments and neither set contains the
// other. Path resolution is applied by patch-mutations itself, and comes back in
// the invocation's outputs. Guards are applied by the server as it writes the invocation's
// result, and come back on the response. Reading only the outputs -- which is what this did --
// reported a guarded path as refreshed, because the mutations describe the change that was
// proposed rather than the one that landed.
func reportRefreshConflicts(resp *[]goclientnew.FunctionInvocationsResponse) {
	if quiet {
		return
	}
	for _, r := range *resp {
		if !r.Success {
			continue
		}
		conflicts := refreshConflictsFor(r)
		if len(conflicts) == 0 {
			continue
		}
		tprint("%d change(s) from the cluster were not written:", len(conflicts))
		for _, c := range conflicts {
			// A resource-level conflict carries no path; name the resource instead.
			subject := string(c.Path)
			if subject == "" {
				subject = string(c.Resource.ResourceType) + " " + string(c.Resource.ResourceName)
			}
			line := "  " + subject + ": " + string(c.Reason)
			if c.Details != "" {
				line += " (" + c.Details + ")"
			}
			tprintRaw(line)
		}
	}
}

// refreshConflictsFor gathers one unit's withheld changes from both places they are reported,
// dropping an entry that appears in both so a path is named once.
func refreshConflictsFor(r goclientnew.FunctionInvocationsResponse) api.MutationConflictList {
	var conflicts api.MutationConflictList
	if encoded, ok := r.Outputs[string(api.OutputTypeMutationConflictList)]; ok && encoded != "" {
		if decoded, err := base64.StdEncoding.DecodeString(encoded); err == nil {
			var fromOutputs api.MutationConflictList
			if err := json.Unmarshal(decoded, &fromOutputs); err == nil {
				conflicts = append(conflicts, fromOutputs...)
			}
		}
	}
	if r.Conflicts != nil {
		seen := map[string]bool{}
		for _, c := range conflicts {
			seen[refreshConflictKey(c)] = true
		}
		for _, c := range *r.Conflicts {
			converted := api.MutationConflict{
				Reason:   api.ConflictReason(c.Reason),
				Path:     api.ResolvedPath(c.Path),
				Details:  c.Details,
				Resource: api.ResourceInfo{},
			}
			if c.Resource != nil {
				converted.Resource = api.ResourceInfo{
					ResourceType: api.ResourceType(c.Resource.ResourceType),
					ResourceName: api.ResourceName(c.Resource.ResourceName),
				}
			}
			if seen[refreshConflictKey(converted)] {
				continue
			}
			conflicts = append(conflicts, converted)
		}
	}
	return conflicts
}

func refreshConflictKey(c api.MutationConflict) string {
	return string(c.Resource.ResourceType) + "\x00" + string(c.Resource.ResourceName) +
		"\x00" + string(c.Path) + "\x00" + string(c.Reason)
}
