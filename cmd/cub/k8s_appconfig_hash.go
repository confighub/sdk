// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/cubapi"
	"github.com/confighub/sdk/core/function/api"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/confighub/sdk/core/third_party/gaby"
	"github.com/confighub/sdk/core/workerapi"
	"github.com/confighub/sdk/managerkit/configmaps"
	"github.com/google/uuid"
)

// setConfigMapHashAnnotations is the function that gives a pod template its hash annotation for a
// ConfigMap, which a hash Link fills.
const setConfigMapHashAnnotations = "set-configmap-hash-annotations"

// findHashWorkloads finds the Units whose workloads use the ConfigMap named name in configMapUnit:
// those with a NeedsProvides Link to configMapUnit whose resolution binds resource-name to it.
// A workload whose Unit has no such Link is not found.
func findHashWorkloads(configMapUnit *goclientnew.Unit, name string) ([]*goclientnew.Unit, error) {
	links, err := cubapi.ListLinks(ctx, cubClient,
		cubapi.Where{}.Eq("ToUnitID", configMapUnit.UnitID.String()).Eq("UpdateType", "NeedsProvides"),
		cubapi.ListOpts{Include: "FromUnitID"})
	if err != nil {
		return nil, err
	}
	var found []*goclientnew.Unit
	seen := map[uuid.UUID]bool{}
	for _, l := range links {
		if l.Link == nil || l.FromUnit == nil || seen[l.Link.FromUnitID] || !bindsConfigMapName(l.Link, name) {
			continue
		}
		seen[l.Link.FromUnitID] = true
		found = append(found, l.FromUnit)
	}
	return found, nil
}

// bindsConfigMapName reports whether the Link binds resource-name to the ConfigMap named name, in
// whatever namespace, since a namespace a Link fills may not be filled yet.
func bindsConfigMapName(link *goclientnew.Link, name string) bool {
	if link.Bindings == nil {
		return false
	}
	for _, b := range *link.Bindings {
		if b.AttributeName != string(api.AttributeNameResourceName) || b.ProvidedResource == nil ||
			b.ProvidedResource.ResourceType != configMapResourceType {
			continue
		}
		provided := b.ProvidedResource.ResourceName
		if i := strings.LastIndex(provided, "/"); i >= 0 {
			provided = provided[i+1:]
		}
		if provided == name {
			return true
		}
	}
	return false
}

// ensureHashLinks has each workload that uses the ConfigMap named name in configMapUnit roll its
// pods when the ConfigMap changes: it gives the workload's pod templates the hash annotation for
// the ConfigMap with set-configmap-hash-annotations, and creates the hash Link that fills it with
// the ConfigMap's hash. A workload that has a TransformPaths Link to the ConfigMap's Unit already
// is left as it is. With --dry-run it says what it would do. It notes when it finds no workload.
func ensureHashLinks(configMapUnit *goclientnew.Unit, name, changeDescription, changeSet string) error {
	workloads, err := findHashWorkloads(configMapUnit, name)
	if err != nil {
		return err
	}
	if len(workloads) == 0 {
		if !quiet {
			fmt.Fprintf(os.Stderr, "Note: no workload was found using ConfigMap %s, so none rolls its pods when it changes. "+
				"A workload is found by a NeedsProvides link from its unit to unit %s that fills the ConfigMap's name "+
				"(cub link create); create one, then run cub k8s appconfig configmap on the AppConfig unit again to add "+
				"the hash link, or upload again.\n", name, configMapUnit.Slug)
		}
		return nil
	}
	for _, w := range workloads {
		existing, err := cubapi.ListLinks(ctx, cubClient,
			cubapi.Where{}.Eq("FromUnitID", w.UnitID.String()).Eq("ToUnitID", configMapUnit.UnitID.String()).
				Eq("UpdateType", configmaps.HashLinkUpdateType),
			cubapi.ListOpts{Select: "LinkID,Slug"})
		if err != nil {
			return err
		}
		if len(existing) > 0 {
			if !quiet {
				tprint("Unit %s has a hash link to unit %s already, link %s", w.Slug, configMapUnit.Slug, existing[0].Link.Slug)
			}
			continue
		}
		if dryRun {
			if !quiet {
				tprint("Would annotate the pod templates of unit %s for ConfigMap %s, and create a hash link from it to unit %s",
					w.Slug, name, configMapUnit.Slug)
			}
			continue
		}
		link, err := createHashLink(w, configMapUnit, name, changeDescription, changeSet)
		if err != nil {
			return fmt.Errorf("unit %s: %w", w.Slug, err)
		}
		if link != nil && !quiet {
			tprint("Created hash link %s, which fills the hash annotation for ConfigMap %s on the pod templates of unit %s",
				link.Slug, name, w.Slug)
		}
	}
	return nil
}

// createHashLink annotates the workload Unit's pod templates for the ConfigMap and creates the
// hash Link that fills the annotations it gave them. It returns no Link when every annotation for
// the ConfigMap holds a value its author set, which is left alone.
func createHashLink(workloadUnit, configMapUnit *goclientnew.Unit, name, changeDescription, changeSet string) (*goclientnew.Link, error) {
	if changeDescription == "" {
		changeDescription = fmt.Sprintf("Add the hash annotation for ConfigMap %s, which a hash link fills", name)
	}
	result, err := cubapi.InvokeFunction(ctx, cubClient, api.FunctionInvocation{
		FunctionName: setConfigMapHashAnnotations,
		Arguments:    []api.FunctionArgument{{ParameterName: "configmap-name", Value: name}},
	}, cubapi.Selector{
		Where:         fmt.Sprintf("UnitID = '%s'", workloadUnit.UnitID),
		ToolchainType: string(workerapi.ToolchainKubernetesYAML),
	}, cubapi.Change{Description: changeDescription, ChangeSet: changeSet})
	if err != nil {
		return nil, fmt.Errorf("annotating its pod templates: %w", err)
	}
	if failed := result.Failed(); len(failed) > 0 {
		return nil, fmt.Errorf("annotating its pod templates: %s", failed[0].Error)
	}
	data, err := fetchUnitData(workloadUnit.SpaceID, workloadUnit.UnitID)
	if err != nil {
		return nil, err
	}
	paths, err := hashAnnotationPaths(data, name)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		fmt.Fprintf(os.Stderr, "Warning: every hash annotation for ConfigMap %s in unit %s holds a value its author set, so no hash link was created.\n",
			name, workloadUnit.Slug)
		return nil, nil
	}
	getter, err := hashLinkGetter()
	if err != nil {
		return nil, err
	}
	link := goclientnew.Link{
		SpaceID:         workloadUnit.SpaceID,
		Slug:            cubapi.LinkName(workloadUnit.Slug, configMapUnit.Slug, workloadUnit.SpaceID.String(), configMapUnit.SpaceID.String(), configmaps.HashLinkSuffix),
		FromUnitID:      workloadUnit.UnitID,
		ToSpaceID:       configMapUnit.SpaceID,
		ToUnitID:        configMapUnit.UnitID,
		UpdateType:      configmaps.HashLinkUpdateType,
		AutoUpdate:      true,
		UpstreamGetters: []goclientnew.NamedFunctionResult{getter},
	}
	for _, p := range paths {
		resource := p.resource
		link.DownstreamPaths = append(link.DownstreamPaths, goclientnew.PathExpression{
			Path:       p.path,
			Resource:   &resource,
			Expression: configmaps.HashLinkExpression,
			Evaluator:  string(api.EvaluatorTemplate),
			Parameters: []string{configmaps.HashLinkGetter},
			DataType:   string(api.DataTypeString),
		})
	}
	res, err := cubClientNew.CreateLinkWithResponse(ctx, workloadUnit.SpaceID, nil, link)
	if cubapi.IsAPIError(err, res) {
		return nil, fmt.Errorf("the pod templates were annotated, but the hash link was not created: %w", cubapi.InterpretErrorGeneric(err, res))
	}
	return res.JSON200, nil
}

// hashLinkGetter is the getter of a hash Link, in the client's types.
func hashLinkGetter() (goclientnew.NamedFunctionResult, error) {
	var invocation goclientnew.FunctionInvocation
	if err := convertJSON(configmaps.HashLinkGetterInvocation(), &invocation); err != nil {
		return goclientnew.NamedFunctionResult{}, err
	}
	return goclientnew.NamedFunctionResult{Name: configmaps.HashLinkGetter, FunctionInvocation: &invocation}, nil
}

// hashAnnotationPath is a hash annotation of one workload, which a hash Link fills.
type hashAnnotationPath struct {
	resource goclientnew.ResourceInfo
	path     string
}

// hashAnnotationPaths finds the hash annotations for the ConfigMap that hold the initial value
// set-configmap-hash-annotations gives them, on the pod templates of the workloads in data.
func hashAnnotationPaths(data, name string) ([]hashAnnotationPath, error) {
	docs, err := gaby.ParseAll([]byte(data))
	if err != nil {
		return nil, err
	}
	provider := k8skit.NewK8sResourceProvider()
	annotation := yamlkit.EscapeDotsInPathSegment(k8skit.ConfigMapHashAnnotation(name))
	var paths []hashAnnotationPath
	for _, doc := range docs {
		if doc == nil {
			continue
		}
		info, err := yamlkit.GetResourceInfo(doc, provider)
		if err != nil {
			continue
		}
		for _, template := range k8skit.PodTemplatePaths(info.ResourceType) {
			path := template + ".metadata.annotations." + annotation
			node := doc.Path(path)
			if node == nil {
				continue
			}
			if value, ok := node.Data().(string); !ok || value != k8skit.InitialConfigMapHash {
				continue
			}
			paths = append(paths, hashAnnotationPath{
				resource: goclientnew.ResourceInfo{ResourceType: string(info.ResourceType), ResourceName: string(info.ResourceName)},
				path:     path,
			})
		}
	}
	return paths, nil
}
