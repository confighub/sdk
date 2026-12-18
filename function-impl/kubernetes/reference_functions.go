// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package kubernetes

import (
	"fmt"
	"sort"
	"strings"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/constants"
	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
)

// This file registers every cross-resource name reference, needs and provides. A reference is
// a resource-name path declared with the type it names, so what to register is read from the
// resource-type specs rather than assembled here.
//
// For each declared path we register a Needs; for each type named by one we register
// metadata.name as a Provides, so a resource of that type can satisfy references to it. Both
// sides carry a ResourceType property naming the target, which is what the resolver matches on.
//
// A path declared as provided names a resource its resource creates -- the Secret a cert-manager
// Certificate's spec.secretName names, which cert-manager writes -- and is registered as a
// Provides of that type rather than a Needs, so a reference to the created resource is satisfied
// by what creates it, and the creator is not expected to find it provided.

// referenceSpec describes a single referring field path and the resource type it points at.
// attributeName is the attribute the path is a path of: resource-name for a plain reference,
// and a second, narrower name for a path that is also something else -- a namespace field is a
// reference to a Namespace and the resource's own namespace, and get-namespace reads it under
// the second name.
type referenceSpec struct {
	referrer      api.ResourceType
	attributeName api.AttributeName
	path          api.UnresolvedPath
	target        api.ResourceType
	// targetScope is where, relative to the object holding the reference, it names its
	// target's namespace. Empty for a reference within the referrer's own namespace.
	targetScope string
	// defaultTarget says target is the one a reference with no kind beside its name names.
	defaultTarget bool
}

// initReferenceFunctions registers the needs and provides for every reference the
// resource-type specs declare.
func initReferenceFunctions(rp *k8skit.K8sResourceProviderType) {
	var needs, created []referenceSpec
	// targets is the set of every referenced resource type. Each provides its own
	// metadata.name so that a resource of that type can satisfy a reference to it.
	targets := map[api.ResourceType]struct{}{}
	// namespacedTargets are the types some reference names by namespace as well as by name.
	// Their names provide their namespace, which is what that reference's requirement matches.
	namespacedTargets := map[api.ResourceType]struct{}{}

	// Every declaring type and every target provides its own metadata.name. Registering
	// provides for a declaring type that is never itself a target (e.g. IngressRoute) is
	// harmless and lets it satisfy a reference should one be added later.
	for _, reference := range k8skit.DeclaredReferences() {
		// A wildcard type is not a resource type, so it provides no name of its own. A field
		// every resource has -- metadata.namespace -- is declared against it.
		if reference.ResourceType != api.ResourceTypeAny {
			targets[reference.ResourceType] = struct{}{}
		}
		targets[reference.Target] = struct{}{}
		if reference.TargetScope != "" {
			namespacedTargets[reference.Target] = struct{}{}
		}
		spec := referenceSpec{
			referrer:      reference.ResourceType,
			attributeName: reference.AttributeName,
			path:          api.UnresolvedPath(reference.Path),
			target:        reference.Target,
			targetScope:   reference.TargetScope,
			defaultTarget: reference.DefaultTarget,
		}
		if reference.Provided {
			created = append(created, spec)
			continue
		}
		needs = append(needs, spec)
	}

	// Register metadata.name as a Provides for every referenced resource type.
	//
	// Sorted, as are the needs below, because both are assembled by ranging over maps and a
	// path that several of them reach accumulates its setters and its required alternatives in
	// the order they arrive. Registration that differs run to run is a registry that differs
	// run to run, and it is served that way on /paths.
	sortedTargets := make([]api.ResourceType, 0, len(targets))
	for target := range targets {
		sortedTargets = append(sortedTargets, target)
	}
	sort.Slice(sortedTargets, func(i, j int) bool { return sortedTargets[i] < sortedTargets[j] })
	for _, target := range sortedTargets {
		// Attach the ConfigMap enricher for ConfigMap resource types.
		var enrichers []yamlkit.AttributeEnricher
		if target == "v1/ConfigMap" {
			enrichers = append(enrichers, configMapEnricher)
		}
		if _, named := namespacedTargets[target]; named {
			enrichers = append(enrichers, providedNamespaceEnricher(target))
		}
		enricher := chainEnrichers(enrichers...)
		pathInfos := api.PathToVisitorInfoType{
			api.UnresolvedPath("metadata.name"): {
				Path:          api.UnresolvedPath("metadata.name"),
				AttributeName: api.AttributeNameResourceName,
				DataType:      api.DataTypeString,
			},
		}
		yamlkit.RegisterPathsByAttributeName(rp, api.AttributeNameResourceName, target, pathInfos, &yamlkit.AttributeRegistrationDetails{
			Enricher: enricher,
			AttributeNeedsProvidesDetails: api.AttributeNeedsProvidesDetails{
				ProvidedProperties: map[string]string{"ResourceType": string(target)},
			},
		}, false, true)
	}

	// Register each path naming a resource its resource creates as a Provides of the created type.
	// DeclaredReferences is sorted, so created is too.
	for _, spec := range created {
		var enricher yamlkit.AttributeEnricher
		if _, named := namespacedTargets[spec.target]; named {
			enricher = providedNamespaceEnricher(spec.referrer)
		}
		pathInfos := api.PathToVisitorInfoType{
			spec.path: {
				Path:          spec.path,
				AttributeName: api.AttributeNameResourceName,
				DataType:      api.DataTypeString,
			},
		}
		yamlkit.RegisterPathsByAttributeName(rp, spec.attributeName, spec.referrer, pathInfos, &yamlkit.AttributeRegistrationDetails{
			Enricher: enricher,
			AttributeNeedsProvidesDetails: api.AttributeNeedsProvidesDetails{
				ProvidedProperties: map[string]string{"ResourceType": string(spec.target)},
			},
		}, false, true)
	}

	// Register each referring field path as a Needs.
	sort.Slice(needs, func(i, j int) bool {
		if needs[i].referrer != needs[j].referrer {
			return needs[i].referrer < needs[j].referrer
		}
		if needs[i].attributeName != needs[j].attributeName {
			return needs[i].attributeName < needs[j].attributeName
		}
		if needs[i].path != needs[j].path {
			return needs[i].path < needs[j].path
		}
		return needs[i].target < needs[j].target
	})
	// A path declared with several targets is registered once per target, and each registration
	// replaces the path's enricher, so the enricher is built from all of them together.
	type needKey struct {
		referrer      api.ResourceType
		attributeName api.AttributeName
		path          api.UnresolvedPath
	}
	needsByPath := map[needKey][]referenceSpec{}
	for _, spec := range needs {
		key := needKey{spec.referrer, spec.attributeName, spec.path}
		needsByPath[key] = append(needsByPath[key], spec)
	}
	enricherByPath := map[needKey]yamlkit.AttributeEnricher{}
	for key, specs := range needsByPath {
		var enrichers []yamlkit.AttributeEnricher
		var targetTypes []api.ResourceType
		var defaultType api.ResourceType
		configMap, targetScope := false, ""
		for _, spec := range specs {
			targetTypes = append(targetTypes, spec.target)
			if spec.defaultTarget {
				defaultType = spec.target
			}
			// Attach the ConfigMap enricher for needed paths that reference ConfigMaps.
			if spec.target == "v1/ConfigMap" {
				configMap = true
			}
			if spec.targetScope != "" {
				targetScope = spec.targetScope
			}
		}
		if configMap {
			enrichers = append(enrichers, configMapEnricher)
		}
		if targetScope != "" {
			enrichers = append(enrichers, neededNamespaceEnricher(targetScope))
		}
		if len(targetTypes) > 1 {
			enrichers = append(enrichers, neededKindEnricher(targetTypes, defaultType))
		}
		enricherByPath[key] = chainEnrichers(enrichers...)
	}
	for _, spec := range needs {
		enricher := enricherByPath[needKey{spec.referrer, spec.attributeName, spec.path}]
		pathInfos := api.PathToVisitorInfoType{
			spec.path: {
				Path:          spec.path,
				AttributeName: api.AttributeNameResourceName,
				DataType:      api.DataTypeString,
			},
		}
		yamlkit.RegisterPathsByAttributeName(rp, spec.attributeName, spec.referrer, pathInfos, &yamlkit.AttributeRegistrationDetails{
			// Function to set the value. The parameters are expected to match the
			// corresponding get function's parameters plus its result.
			Enricher: enricher,
			AttributeNeedsProvidesDetails: api.AttributeNeedsProvidesDetails{
				NeededRequired: map[string]string{"ResourceType": string(spec.target)},
			},
		}, true, false)
	}
}

// chainEnrichers runs each enricher in turn, or returns nil when there are none, so a path with
// nothing to enrich registers no enricher at all.
func chainEnrichers(enrichers ...yamlkit.AttributeEnricher) yamlkit.AttributeEnricher {
	switch len(enrichers) {
	case 0:
		return nil
	case 1:
		return enrichers[0]
	}
	return func(doc *gaby.YamlDoc, attr *api.AttributeValue, isProvided bool) error {
		for _, enrich := range enrichers {
			if err := enrich(doc, attr, isProvided); err != nil {
				return err
			}
		}
		return nil
	}
}

// neededNamespaceEnricher requires the namespace a reference names for its target, read from
// the field the spec's targetScope names beside the reference: a ClusterRoleBinding subject's
// subjects[*].namespace for its subjects[*].name. A placeholder, or no namespace at all, requires
// nothing, as for a ConfigMap reference: a placeholder is a namespace not yet decided, and the
// target's placeholder namespace provides none to match it.
func neededNamespaceEnricher(targetScope string) yamlkit.AttributeEnricher {
	return func(doc *gaby.YamlDoc, attr *api.AttributeValue, isProvided bool) error {
		if isProvided || doc == nil {
			return nil
		}
		path := string(attr.Path)
		dot := strings.LastIndex(path, ".")
		if dot < 0 {
			return nil
		}
		namespacePath := api.ResolvedPath(path[:dot+1] + targetScope)
		namespace, found, _ := yamlkit.YamlSafePathGetValue[string](doc, namespacePath, true)
		if !found || namespace == "" || yamlkit.IsStringPlaceHolderValue(namespace) {
			return nil
		}
		if attr.Details == nil {
			attr.Details = &api.AttributeDetails{}
		}
		if attr.Details.NeededRequired == nil {
			attr.Details.NeededRequired = make(map[string]string)
		}
		attr.Details.NeededRequired[api.PropertyKeyNamespace] = namespace
		return nil
	}
}

// neededKindEnricher narrows a reference that can name several types to the one whose kind the
// object holding the reference names beside it: a RoleBinding's roleRef.kind says whether
// roleRef.name is a Role or a ClusterRole, and an autoscaler's scaleTargetRef.kind which workload
// it scales. Without it the reference is satisfied by a resource of any of its types with that
// name, so a binding to a Role also matches a same-named ClusterRole. No kind at all requires
// defaultType, the type the API takes an omitted kind to mean -- an ExternalSecret's
// secretStoreRef names a SecretStore unless it says otherwise -- or, for a reference that has
// none, leaves every type acceptable, as does a kind that is not one of the types.
func neededKindEnricher(targetTypes []api.ResourceType, defaultType api.ResourceType) yamlkit.AttributeEnricher {
	return func(doc *gaby.YamlDoc, attr *api.AttributeValue, isProvided bool) error {
		if isProvided || doc == nil {
			return nil
		}
		path := string(attr.Path)
		dot := strings.LastIndex(path, ".")
		if dot < 0 {
			return nil
		}
		kind, found, _ := yamlkit.YamlSafePathGetValue[string](doc, api.ResolvedPath(path[:dot+1]+"kind"), true)
		if !found || kind == "" {
			if defaultType != "" {
				requireResourceType(attr, defaultType)
			}
			return nil
		}
		for _, targetType := range targetTypes {
			// A resource type ends with its kind: rbac.authorization.k8s.io/v1/Role.
			typeString := string(targetType)
			if !strings.EqualFold(typeString[strings.LastIndex(typeString, "/")+1:], kind) {
				continue
			}
			requireResourceType(attr, targetType)
			return nil
		}
		return nil
	}
}

// requireResourceType narrows a reference's ResourceType requirement to one type.
func requireResourceType(attr *api.AttributeValue, resourceType api.ResourceType) {
	if attr.Details == nil {
		attr.Details = &api.AttributeDetails{}
	}
	if attr.Details.NeededRequired == nil {
		attr.Details.NeededRequired = make(map[string]string)
	}
	attr.Details.NeededRequired[api.PropertyKeyResourceType] = string(resourceType)
}

// providedNamespaceEnricher offers a target's namespace on its name, for a type some reference
// names by namespace as well as by name, so that reference's Namespace requirement has
// something to match. A placeholder offers nothing, matching what a reference in the placeholder
// requires. provider is the type of the resources offering the name: the target itself, or what
// creates one, whose namespace is the created resource's.
func providedNamespaceEnricher(provider api.ResourceType) yamlkit.AttributeEnricher {
	return func(doc *gaby.YamlDoc, attr *api.AttributeValue, isProvided bool) error {
		if !isProvided || doc == nil || attr.ResourceType != provider {
			return nil
		}
		namespace, found, _ := yamlkit.YamlSafePathGetValue[string](doc, "metadata.namespace", true)
		if !found || namespace == "" || yamlkit.IsStringPlaceHolderValue(namespace) {
			return nil
		}
		if attr.Details == nil {
			attr.Details = &api.AttributeDetails{}
		}
		if attr.Details.ProvidedProperties == nil {
			attr.Details.ProvidedProperties = make(map[string]string)
		}
		attr.Details.ProvidedProperties[api.PropertyKeyNamespace] = namespace
		return nil
	}
}

// configMapHashEnricher says which ConfigMap a hash is of, so that a pod template carrying one
// hash annotation per ConfigMap it uses gets each one's own.
//
// A ConfigMap's hash offers the ConfigMap's placeholder name, from its ResourceNameStableCore
// when it has one (a rendered ConfigMap, whose name may carry a hash of its content) and from
// its name otherwise. A needed hash that is a named placeholder requires that name rather than
// only preferring it: a hash from another ConfigMap would roll the pods on that ConfigMap's
// changes and not on the named one's, with nothing to show for it, where an unfilled
// placeholder is reported. The name is read from NeededPreferred, where
// yamlkit.PreferPlaceholderName puts it from the value the path held when found to be needed,
// so it holds after a resolve has written a hash over the placeholder.
func configMapHashEnricher(doc *gaby.YamlDoc, attr *api.AttributeValue, isProvided bool) error {
	if attr.Details == nil {
		attr.Details = &api.AttributeDetails{}
	}
	if !isProvided {
		name, named := attr.Details.NeededPreferred[api.PropertyKeyPlaceholderName]
		if !named {
			return nil
		}
		if attr.Details.NeededRequired == nil {
			attr.Details.NeededRequired = make(map[string]string)
		}
		attr.Details.NeededRequired[api.PropertyKeyPlaceholderName] = name
		return nil
	}
	if attr.ResourceType != "v1/ConfigMap" || doc == nil {
		return nil
	}
	name, found, _ := yamlkit.YamlSafePathGetValue[string](doc, api.ResolvedPath(k8skit.K8sContextPath(constants.ResourceNameStableCoreKeySuffix)), true)
	if !found || name == "" {
		name, found, _ = yamlkit.YamlSafePathGetValue[string](doc, "metadata.name", true)
	}
	if !found || name == "" {
		return nil
	}
	if attr.Details.ProvidedProperties == nil {
		attr.Details.ProvidedProperties = make(map[string]string)
	}
	attr.Details.ProvidedProperties[api.PropertyKeyPlaceholderName] = yamlkit.PlaceholderNameFor(name)
	return nil
}

// configMapEnricher populates ProvidedProperties and NeededRequired/NeededPreferred
// for ConfigMap needs/provides matching. For provided ConfigMaps (metadata.name), it extracts
// ResourceNameStableCore (as Name and PlaceholderName), ConfigMapFormat, Namespace, and data keys. For needed ConfigMap
// references, it extracts Namespace and envFrom format requirements.
func configMapEnricher(doc *gaby.YamlDoc, attr *api.AttributeValue, isProvided bool) error {
	// Only enrich ConfigMap resources (provided) or references to ConfigMaps (needed).
	// GetPathVisitorInfo merges across all attribute names, so this enricher may be
	// invoked for non-ConfigMap resources (e.g., Namespace metadata.name).
	if isProvided && attr.ResourceType != "v1/ConfigMap" {
		return nil
	}
	if attr.Details == nil {
		attr.Details = &api.AttributeDetails{}
	}
	if isProvided {
		if attr.Details.ProvidedProperties == nil {
			attr.Details.ProvidedProperties = make(map[string]string)
		}
		// Provided Properties should be in the form expected by Needed Requirements and Preferences.

		// Extract ResourceNameStableCore to match with Name keys
		stableCorePath := k8skit.K8sContextPath(constants.ResourceNameStableCoreKeySuffix)
		if v, found, _ := yamlkit.YamlSafePathGetValue[string](doc, api.ResolvedPath(stableCorePath), true); found && v != "" {
			attr.Details.ProvidedProperties["Name"] = v
			// A reference to a ConfigMap whose name has a hash of its content in it can't be
			// written with that name, which changes with the content. It is written as the named
			// placeholder for the name without the hash instead, which every render offers.
			attr.Details.ProvidedProperties[api.PropertyKeyPlaceholderName] = yamlkit.PlaceholderNameFor(v)
		}
		// A ConfigMap rendered from AppConfig says which way it is meant to be consumed, so
		// that a Deployment linked to both renderings binds its envFrom to the key/value one and
		// its volume to the file one. Any other ConfigMap can be consumed either way.
		formatPath := k8skit.K8sContextPath(constants.ConfigMapFormatKeySuffix)
		if v, found, _ := yamlkit.YamlSafePathGetValue[string](doc, api.ResolvedPath(formatPath), true); found && v != "" {
			attr.Details.ProvidedProperties["ConfigMapFormat"] = v
		} else {
			attr.Details.ProvidedProperties["ConfigMapFormat"] = constants.ConfigMapFormatFile +
				api.PropertyValueSeparator + constants.ConfigMapFormatKeyValue
		}
		// Extract Namespace
		if v, found, _ := yamlkit.YamlSafePathGetValue[string](doc, "metadata.namespace", true); found && v != "" && v != yamlkit.PlaceHolderBlockApplyString {
			attr.Details.ProvidedProperties[api.PropertyKeyNamespace] = v
		}
		// Extract data keys for subPath matching
		dataDoc, found, _ := yamlkit.YamlSafePathGetDoc(doc, "data", true)
		if found && dataDoc != nil {
			if dataMap, ok := dataDoc.Data().(map[string]any); ok {
				for key := range dataMap {
					// Add the keys for subPath matching
					attr.Details.ProvidedProperties["SubPath-"+key] = "true"
				}
			}
		}
	} else {
		// Needed ConfigMap references
		if attr.Details.NeededRequired == nil {
			attr.Details.NeededRequired = make(map[string]string)
		}
		// Extract Namespace (only require matching when non-placeholder)
		if v, found, _ := yamlkit.YamlSafePathGetValue[string](doc, "metadata.namespace", true); found && v != "" && v != yamlkit.PlaceHolderBlockApplyString {
			attr.Details.NeededRequired[api.PropertyKeyNamespace] = v
		}
		// Detect envFrom references — these require key/value format
		if strings.Contains(string(attr.Path), "envFrom") || strings.Contains(string(attr.Path), "configMapRef") {
			attr.Details.NeededRequired["ConfigMapFormat"] = constants.ConfigMapFormatKeyValue
			return nil
		}
		// For volume ConfigMap references, look up volumeMount subPaths that reference
		// this volume name.
		if doc == nil || !strings.Contains(string(attr.Path), "volumes") {
			return nil
		}
		attr.Details.NeededRequired["ConfigMapFormat"] = constants.ConfigMapFormatFile
		volumeNamePath := api.ResolvedPath(strings.TrimRight(string(attr.Path), "configMap.name") + ".name")
		volumeNameDoc, found, _ := yamlkit.YamlSafePathGetDoc(doc, volumeNamePath, true)
		if !found {
			return nil
		}
		volumeNameData := volumeNameDoc.Data()
		if volumeNameData == nil {
			return nil
		}
		volumeName, ok := volumeNameData.(string)
		if !ok {
			return nil
		}
		if attr.Details.NeededPreferred == nil {
			attr.Details.NeededPreferred = make(map[string]string)
		}
		attr.Details.NeededPreferred["Name"] = volumeName
		containersPaths := k8skit.ContainerArrayPaths(attr.ResourceType)
		if len(containersPaths) == 0 {
			return nil
		}
		for _, containersPath := range containersPaths {
			// Iterate over all containers in this path
			containersDoc, found, _ := yamlkit.YamlSafePathGetDoc(doc, api.ResolvedPath(containersPath), true)
			if !found || containersDoc == nil {
				continue
			}
			containers := containersDoc.Children()
			for ci := range containers {
				// Check each volumeMount in this container
				vmPath := fmt.Sprintf("%s.%d.volumeMounts", containersPath, ci)
				vmDoc, found, _ := yamlkit.YamlSafePathGetDoc(doc, api.ResolvedPath(vmPath), true)
				if !found || vmDoc == nil {
					continue
				}
				mounts := vmDoc.Children()
				for _, mount := range mounts {
					mountName, found, _ := yamlkit.YamlSafePathGetValue[string](mount, "name", true)
					if !found || mountName != volumeName {
						continue
					}
					subPath, found, _ := yamlkit.YamlSafePathGetValue[string](mount, "subPath", true)
					if found && subPath != "" {
						attr.Details.NeededRequired["SubPath-"+subPath] = "true"
					}
				}
			}
		}
	}
	return nil
}
