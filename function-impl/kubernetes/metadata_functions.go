// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package kubernetes

import (
	"fmt"
	"log/slog"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/cockroachdb/errors"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/function/handler"
	"github.com/confighub/sdk/core/third_party/gaby"
	"github.com/confighub/sdk/function-impl/generic"
)

func registerMetadataFunctions(fh handler.FunctionRegistry, rp *k8skit.K8sResourceProviderType) {
	if err := fh.RegisterFunction("ensure-namespaces", &handler.FunctionRegistration{
		FunctionSignature: api.FunctionSignature{
			FunctionName: "ensure-namespaces",
			Parameters: []api.FunctionParameter{
				{
					ParameterName: "cluster-scoped-types",
					Required:      false,
					Description:   "Additional Kubernetes resource types to treat as cluster-scoped. " + clusterScopedTypesDescription,
					DataType:      api.DataTypeCSV,
					Example:       clusterScopedTypesExample,
				},
			},
			Mutating:              true,
			Validating:            false,
			Hermetic:              true,
			Idempotent:            true,
			Description:           "Ensure every namespaced resource has a namespace field by adding one with the placeholder value if it is not present",
			FunctionType:          api.FunctionTypeCustom,
			AffectedResourceTypes: []api.ResourceType{api.ResourceTypeAny}, // technically only namespace-scoped resources
		},
		Function: makeK8sFnEnsureNamespaces(rp),
	}); err != nil {
		slog.Error("failed to register function", "error", err)
	}
	if err := fh.RegisterFunction("vet-namespace", &handler.FunctionRegistration{
		FunctionSignature: api.FunctionSignature{
			FunctionName: "vet-namespace",
			Parameters: []api.FunctionParameter{
				{
					ParameterName: "cluster-scoped-types",
					Required:      false,
					Description:   "Additional Kubernetes resource types to treat as cluster-scoped, which need no namespace. " + clusterScopedTypesDescription,
					DataType:      api.DataTypeCSV,
					Example:       clusterScopedTypesExample,
				},
			},
			OutputInfo: &api.FunctionOutput{
				ResultName:  "passed",
				Description: "True if every namespaced resource sets metadata.namespace, false otherwise",
				OutputType:  api.OutputTypeValidationResult,
				Schema:      &api.ValidationResultListSchema,
			},
			Mutating:              false,
			Validating:            true,
			Hermetic:              true,
			Idempotent:            true,
			Description:           "Validates that every resource not known to be cluster-scoped, from ConfigHub's resource types or cluster-scoped-types, sets metadata.namespace, reporting each one that does not as a failed attribute. A placeholder namespace counts as set; vet-placeholders reports it. To fix a failure, set-namespace sets the namespace of every namespaced resource, and ensure-namespaces adds a placeholder namespace to fill in later.",
			FunctionType:          api.FunctionTypeCustom,
			AffectedResourceTypes: []api.ResourceType{api.ResourceTypeAny},
		},
		Function: func(fArgs handler.FunctionImplementationArguments) (gaby.Container, any, error) {
			return k8sFnVetNamespace(rp, fArgs.Options, fArgs.ParsedData, fArgs.Arguments)
		},
	}); err != nil {
		slog.Error("failed to register function", "error", err)
	}
	// NOTE: set-namespace does not set the name of Namespace resources
	// TODO: use OpenAPI schemas to determine namespaced vs cluster scope
	// TODO: skip local config units
	// It sets the metadata.namespace field in all resources that have one except known cluster-scoped resource types.
	// Other references also need to be updated.
	// RoleBinding and ClusterRoleBinding are example resources that can have such a reference.
	// kpt's set-namespace:
	// https://github.com/GoogleContainerTools/kpt-functions-catalog/blob/master/functions/go/set-namespace/transformer/namespace.go
	// kustomize's:
	// https://github.com/kubernetes-sigs/kustomize/blob/master/api/filters/namespace/namespace.go
	// A rigorous check of whether a resource type was cluster-scoped or not would require something like:
	// https://github.com/kubernetes-sigs/kustomize/blob/master/kyaml/resid/gvk.go
	namespaceParameters := []api.FunctionParameter{
		{
			ParameterName: "namespace-name",
			Required:      true,
			Description:   "Value of namespace fields in the resources",
			DataType:      api.DataTypeString,
		},
	}
	// Register only get-namespace via the generic helper. set-namespace is registered
	// as a custom function below because it does more than a path-registry update:
	// it renames v1/Namespace, upserts subjects[*].namespace on RBAC bindings for
	// ServiceAccount subjects, and rewrites Service DNS names in pod-spec
	// command/args/env values.
	generic.RegisterPathSetterAndGetter(fh, "namespace", namespaceParameters,
		" the namespace attributes in resource", AttributeNameNamespaceNameReference, rp, false, false, false)
	setNamespaceParameters := []api.FunctionParameter{
		{
			ParameterName: "namespace-name",
			Required:      true,
			Description:   "New namespace value to set on namespaced resources and namespace-typed references",
			DataType:      api.DataTypeString,
		},
		{
			ParameterName: "old-namespace",
			Required:      false,
			Description:   "Namespace to move. When given, only resources in this namespace, in none, or in the placeholder namespace, the v1/Namespace of this name, and references to these change; resources and references in other namespaces are left alone. When empty, every namespace changes, and each resource's existing metadata.namespace is the one looked for in pod-spec command/args/env Service DNS names.",
			DataType:      api.DataTypeString,
		},
		{
			ParameterName: "cluster-scoped-types",
			Required:      false,
			Description:   "Additional Kubernetes resource types to treat as cluster-scoped, and so leave without a namespace. " + clusterScopedTypesDescription,
			DataType:      api.DataTypeCSV,
			Example:       clusterScopedTypesExample,
		},
	}
	setNamespaceResourceTypes := yamlkit.ResourceTypesForAttribute(AttributeNameNamespaceNameReference, rp)
	if err := fh.RegisterFunction("set-namespace", &handler.FunctionRegistration{
		FunctionSignature: api.FunctionSignature{
			FunctionName:          "set-namespace",
			Parameters:            setNamespaceParameters,
			Mutating:              true,
			Hermetic:              true,
			Idempotent:            true,
			Description:           "Set the namespace on every namespaced resource, the name on v1/Namespace resources, and Service DNS references in pod-spec command/args/env values; with old-namespace, only what is in or refers to that namespace",
			FunctionType:          api.FunctionTypeCustom,
			AttributeName:         AttributeNameNamespaceNameReference,
			AffectedResourceTypes: setNamespaceResourceTypes,
		},
		Function: makeK8sFnSetNamespace(rp),
	}); err != nil {
		slog.Error("failed to register function", "error", err)
	}
	registerSetNamePrefix(fh, rp)
	nameParameters := []api.FunctionParameter{
		{
			ParameterName: "name",
			Required:      true,
			Description:   "Value of metadata.name in the resources",
			DataType:      api.DataTypeString,
		},
	}
	generic.RegisterPathSetterAndGetter(fh, "name", nameParameters,
		" metadata.name in resources. Use --where-resource to scope to a specific resource type.",
		AttributeNameMetadataName, rp, true, false, false)
	api.InitTypeSchemas()
	annotationParameters := []api.FunctionParameter{
		{
			ParameterName: "annotation-key",
			Required:      true,
			Description:   "Key of annotation to ", // verb will be appended
			DataType:      api.DataTypeString,
		},
		{
			ParameterName: "annotation-value",
			Required:      true,
			Description:   "Value of the specified annotation",
			DataType:      api.DataTypeString,
		},
	}
	generic.RegisterPathSetterAndGetter(fh, "annotation", annotationParameters,
		" an annotation", AttributeNameAnnotationValue, rp, true, true, false)

	labelParameters := []api.FunctionParameter{
		{
			ParameterName: "label-key",
			Required:      true,
			Description:   "Key of label to ", // verb will be appended
			DataType:      api.DataTypeString,
		},
		{
			ParameterName: "label-value",
			Required:      true,
			Description:   "Value of the specified label",
			DataType:      api.DataTypeString,
		},
	}
	generic.RegisterPathSetterAndGetter(fh, "label", labelParameters,
		" a label", AttributeNameLabelValue, rp, true, true, false)

	workloadLabelResourceTypes := unionResourceTypes(
		k8skit.DeclaredAttributePaths(k8skit.AttributeNamePodTemplateLabels),
		k8skit.DeclaredAttributePaths(k8skit.AttributeNamePodLabelSelector),
	)
	if err := fh.RegisterFunction("get-workload-labels", &handler.FunctionRegistration{
		FunctionSignature: api.FunctionSignature{
			FunctionName: "get-workload-labels",
			OutputInfo: &api.FunctionOutput{
				ResultName:  "workload-labels",
				Description: "Pod-template labels and pod label-selectors on workload controllers and resources that select pods, one AttributeValue per map path as YAML",
				OutputType:  api.OutputTypeAttributeValueList,
				Schema:      &api.AttributeValueListSchema,
			},
			Mutating:              false,
			Validating:            false,
			Hermetic:              true,
			Idempotent:            true,
			Description:           "Get pod-template labels and pod label-selectors on workload controllers and resources that select pods. Returns one AttributeValue per labels/selector map path; the value is the YAML serialization of the map.",
			FunctionType:          api.FunctionTypeCustom,
			AffectedResourceTypes: workloadLabelResourceTypes,
		},
		Function: makeK8sFnGetWorkloadLabels(rp),
	}); err != nil {
		slog.Error("failed to register function", "error", err)
	}
	if err := fh.RegisterFunction("set-workload-labels", &handler.FunctionRegistration{
		FunctionSignature: api.FunctionSignature{
			FunctionName: "set-workload-labels",
			Parameters: []api.FunctionParameter{
				{
					ParameterName: "label-key-value",
					Required:      true,
					Description:   "key=value to upsert; empty value (key=) removes the entry. Applied to the pod-template labels and any pod label-selector on the resource.",
					DataType:      api.DataTypeString,
					Example:       "app.kubernetes.io/name=myapp",
				},
			},
			VarArgs:               true,
			Mutating:              true,
			Validating:            false,
			Hermetic:              true,
			Idempotent:            true,
			Description:           "Set pod-template labels and pod label-selectors on workload controllers and resources that select pods, using <key>=<value> syntax",
			FunctionType:          api.FunctionTypeCustom,
			AffectedResourceTypes: workloadLabelResourceTypes,
		},
		Function: makeK8sFnSetWorkloadLabels(rp),
	}); err != nil {
		slog.Error("failed to register function", "error", err)
	}
}

// unionResourceTypes returns the resource types appearing in any of the given path maps, as
// yamlkit.ResourceTypesForPathMap lists them.
func unionResourceTypes(pathMaps ...map[api.ResourceType][]string) []api.ResourceType {
	union := map[api.ResourceType][]string{}
	for _, pathMap := range pathMaps {
		for rt := range pathMap {
			union[rt] = nil
		}
	}
	return yamlkit.ResourceTypesForPathMap(union)
}

const AttributeNameNamespaceNameReference = api.AttributeName("namespace-name-reference")
const AttributeNameAnnotationValue = api.AttributeNameAnnotationValue
const AttributeNameLabelValue = api.AttributeNameLabelValue
const AttributeNameMetadataName = api.AttributeName("metadata-name")

// The attributes carrying pod labels are declared in k8skit, beside the specs that say where
// they live. workload-labels is the group standing for both.
const (
	AttributeNameWorkloadLabels = k8skit.AttributeNameWorkloadLabels
)

func initMetadataFunctions(rp *k8skit.K8sResourceProviderType) {
	namespaceResourceType := api.ResourceType("v1/Namespace")

	// Register metadata.name on every Kubernetes resource type so that set-name / get-name
	// can target it. Callers should use --where-resource to scope the operation to a single
	// resource type (otherwise every resource would receive the same name).
	yamlkit.RegisterPathsByAttributeName(rp, AttributeNameMetadataName, api.ResourceType(api.ResourceTypeAny), api.PathToVisitorInfoType{
		api.UnresolvedPath("metadata.name"): {
			Path:          api.UnresolvedPath("metadata.name"),
			AttributeName: AttributeNameMetadataName,
			DataType:      api.DataTypeString,
		},
	}, nil, false, false)

	// The type-specific namespace fields are declared in the resource-type specs, as
	// resource-name paths naming a v1/Namespace and namespace-name-reference paths both. These
	// two are not.
	//
	// metadata.namespace is registered against every resource type at once and skipped on the
	// cluster-scoped ones. The exceptions come from the specs' declared scope, plus a predicate
	// for the families too large to enumerate, such as Crossplane's group-suffix convention.
	// Without them set-namespace would write a namespace into cluster-scoped resources.
	//
	// A Namespace's own metadata.name is a namespace field that is not a reference to a
	// Namespace -- it is the Namespace -- so it has no target to declare. set-namespace renames
	// it; get-references leaves it alone, which is what makes a Namespace not refer to itself.
	namespaceFieldPaths := map[api.ResourceType]api.PathToVisitorInfoType{
		api.ResourceType(api.ResourceTypeAny): {
			api.UnresolvedPath("metadata.namespace"): {
				Path:              api.UnresolvedPath("metadata.namespace"),
				AttributeName:     api.AttributeNameResourceName,
				DataType:          api.DataTypeString,
				TypeExceptions:    k8skit.ClusterScopedResourceTypeSet(),
				TypeExceptionFunc: api.TypeExceptionPredicate(k8skit.IsResourceTypeClusterScoped),
			},
		},
		namespaceResourceType: {
			api.UnresolvedPath("metadata.name"): {
				Path:          api.UnresolvedPath("metadata.name"),
				AttributeName: api.AttributeNameResourceName,
				DataType:      api.DataTypeString,
			},
		},
	}
	namespaceIsRequired := api.AttributeNeedsProvidesDetails{
		NeededRequired: map[string]string{api.PropertyKeyResourceType: string(namespaceResourceType)},
	}
	// Both registrations of metadata.namespace state the requirement rather than relying on
	// the other to state it. The registry is read one attribute at a time -- set-namespace
	// reads namespace-name-reference on its own -- as well as merged across all of them, so a
	// requirement stated only under the other name is absent from half the answers.
	for _, attributeName := range []api.AttributeName{
		AttributeNameNamespaceNameReference,
		api.AttributeNameResourceName,
	} {
		yamlkit.RegisterPathsByAttributeName(
			rp,
			attributeName,
			api.ResourceType(api.ResourceTypeAny),
			namespaceFieldPaths[api.ResourceType(api.ResourceTypeAny)],
			&yamlkit.AttributeRegistrationDetails{
				AttributeNeedsProvidesDetails: namespaceIsRequired,
			},
			true, false,
		)
	}

	// A Namespace's own name is neither needed nor provided as a namespace reference. It is not
	// a reference -- it is the Namespace -- so it states no required resource type, and it is
	// not needed, because nothing provides a name for it: a Link that filled it in would be one
	// Namespace taking another's name. set-namespace still renames it -- it reads this registry
	// directly and does not consult the flag.
	yamlkit.RegisterPathsByAttributeName(
		rp,
		AttributeNameNamespaceNameReference,
		namespaceResourceType,
		namespaceFieldPaths[namespaceResourceType],
		nil,
		false, false,
	)

	attributePath := api.UnresolvedPath("metadata.annotations.@%s:annotation-key")
	var resourceTypeToAnnotationPath = api.ResourceTypeToPathToVisitorInfoType{
		api.ResourceTypeAny: {
			attributePath: {
				Path:          attributePath,
				AttributeName: AttributeNameAnnotationValue,
				DataType:      api.DataTypeString,
			},
		},
	}
	pathInfos := resourceTypeToAnnotationPath[api.ResourceTypeAny]
	yamlkit.RegisterPathsByAttributeName(
		rp,
		AttributeNameAnnotationValue,
		api.ResourceTypeAny,
		pathInfos,
		nil,
		false, false,
	)

	attributePath = api.UnresolvedPath("metadata.labels.@%s:label-key")
	var resourceTypeToLabelPath = api.ResourceTypeToPathToVisitorInfoType{
		api.ResourceTypeAny: {
			attributePath: {
				Path:          attributePath,
				AttributeName: AttributeNameLabelValue,
				DataType:      api.DataTypeString,
			},
		},
	}
	pathInfos = resourceTypeToLabelPath[api.ResourceTypeAny]
	yamlkit.RegisterPathsByAttributeName(
		rp,
		AttributeNameLabelValue,
		api.ResourceTypeAny,
		pathInfos,
		nil,
		false, false,
	)

	// Cross-resource reference fields (kustomize NameReferenceFieldSpecs and CRDs) are
	// registered in initReferenceFunctions (reference_functions.go).
}

func makeK8sFnEnsureNamespaces(rp *k8skit.K8sResourceProviderType) handler.FunctionImplementation {
	return func(fArgs handler.FunctionImplementationArguments) (gaby.Container, any, error) {
		return k8sFnEnsureNamespaces(rp, fArgs.Options, fArgs.ParsedData, fArgs.Arguments)
	}
}

// clusterScopedTypesDescription and clusterScopedTypesExample describe the cluster-scoped-types
// parameter, which the namespace functions share.
const (
	clusterScopedTypesDescription = "A comma-separated list of apiVersion/Kind, each naming its kind in every version " +
		"(e.g. \"example.com/v1/Foo\"). An entry with *, ? or [...] is a pattern over group/version/Kind, matched " +
		"segment by segment as by path.Match: \"platform.example.com/*/X*\" names every kind whose name starts " +
		"with X in that group, as a platform's Crossplane composite resources do and its claims do not, and " +
		"\"*.example.com/*/*\" every kind in every group under example.com."
	clusterScopedTypesExample = "example.com/v1/Foo,platform.example.com/*/X*"
)

// clusterScopedTypes is what the cluster-scoped-types argument names: types, each in every
// version, and patterns over group/version/Kind. The zero value names none.
type clusterScopedTypes struct {
	types    map[api.ResourceType]bool
	patterns []string
}

// isEmpty reports whether the argument named nothing.
func (c clusterScopedTypes) isEmpty() bool {
	return len(c.types) == 0 && len(c.patterns) == 0
}

// matches reports whether the argument names a resource type.
func (c clusterScopedTypes) matches(rp *k8skit.K8sResourceProviderType, resourceType api.ResourceType) bool {
	if c.types[rp.RemoveAPIVersionFromResourceType(resourceType)] {
		return true
	}
	for _, pattern := range c.patterns {
		// A pattern cannot have syntax errors here: clusterScopedTypesArgument checked it.
		if matched, _ := path.Match(pattern, string(resourceType)); matched {
			return true
		}
	}
	return false
}

// clusterScopedTypesArgument returns what the cluster-scoped-types argument names. A type is
// keyed without the API version, since it names its kind in every version. A pattern has to name
// all three of group, version and Kind: a type without a group is a core type, every one of which
// ConfigHub already knows the scope of.
func clusterScopedTypesArgument(rp *k8skit.K8sResourceProviderType, args []api.FunctionArgument) (clusterScopedTypes, error) {
	var named clusterScopedTypes
	for _, arg := range args {
		if arg.ParameterName != "cluster-scoped-types" {
			continue
		}
		entries, err := api.ParseStringArrayCSV(arg.Value)
		if err != nil {
			return clusterScopedTypes{}, fmt.Errorf("cluster-scoped-types: %w", err)
		}
		for _, entry := range entries {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			if !strings.ContainsAny(entry, "*?[") {
				if named.types == nil {
					named.types = make(map[api.ResourceType]bool)
				}
				named.types[rp.RemoveAPIVersionFromResourceType(api.ResourceType(entry))] = true
				continue
			}
			if strings.Count(entry, "/") != 2 {
				return clusterScopedTypes{}, fmt.Errorf("cluster-scoped-types: pattern %q does not name group/version/Kind; "+
					"write a version as * to match every one, as in platform.example.com/*/X*", entry)
			}
			if _, err := path.Match(entry, ""); err != nil {
				return clusterScopedTypes{}, fmt.Errorf("cluster-scoped-types: pattern %q: %w", entry, err)
			}
			named.patterns = append(named.patterns, entry)
		}
	}
	return named, nil
}

// needsNamespace reports whether a resource lacks the namespace it should have: it sets none, and
// its type is neither known to be cluster-scoped nor named in extraClusterScoped.
func needsNamespace(rp *k8skit.K8sResourceProviderType, resourceInfo *api.ResourceInfo, extraClusterScoped clusterScopedTypes) (bool, error) {
	nameSegments := strings.Split(string(resourceInfo.ResourceName), "/")
	if len(nameSegments) != 2 {
		return false, fmt.Errorf("improperly formatted resource name %s", string(resourceInfo.ResourceName))
	}
	if nameSegments[0] != "" {
		return false, nil
	}
	return !k8skit.IsResourceTypeClusterScoped(resourceInfo.ResourceType) &&
		!extraClusterScoped.matches(rp, resourceInfo.ResourceType), nil
}

func k8sFnEnsureNamespaces(rp *k8skit.K8sResourceProviderType, options *api.FunctionOptions, parsedData gaby.Container, args []api.FunctionArgument) (gaby.Container, any, error) {
	extraClusterScoped, err := clusterScopedTypesArgument(rp, args)
	if err != nil {
		return parsedData, nil, err
	}

	_, err = yamlkit.VisitResourcesFiltered(parsedData, nil, rp, options, func(doc *gaby.YamlDoc, output any, index int, resourceInfo *api.ResourceInfo) (any, []error) {
		needs, err := needsNamespace(rp, resourceInfo, extraClusterScoped)
		if err != nil {
			return output, []error{err}
		}
		if needs {
			if _, err := doc.SetP(yamlkit.PlaceHolderBlockApplyString, ".metadata.namespace"); err != nil {
				return output, []error{err}
			}
		}
		return output, nil
	})
	if err != nil {
		return parsedData, nil, err
	}
	return parsedData, nil, nil
}

// k8sFnVetNamespace is the implementation of vet-namespace: it fails each resource
// ensure-namespaces would give a namespace, at metadata.namespace.
func k8sFnVetNamespace(rp *k8skit.K8sResourceProviderType, options *api.FunctionOptions, parsedData gaby.Container, args []api.FunctionArgument) (gaby.Container, any, error) {
	extraClusterScoped, err := clusterScopedTypesArgument(rp, args)
	if err != nil {
		return parsedData, api.ValidationResultFalse, err
	}

	details := []string{}
	failedAttributes := api.AttributeValueList{}
	_, err = yamlkit.VisitResourcesFiltered(parsedData, nil, rp, options, func(doc *gaby.YamlDoc, output any, index int, resourceInfo *api.ResourceInfo) (any, []error) {
		needs, err := needsNamespace(rp, resourceInfo, extraClusterScoped)
		if err != nil {
			return output, []error{err}
		}
		if !needs {
			return output, nil
		}
		details = append(details, fmt.Sprintf("%s %s sets no metadata.namespace", resourceInfo.ResourceType, resourceInfo.ResourceNameWithoutScope))
		// Whatever is there -- nothing, null or an empty string -- is what has to change.
		value, _, _ := yamlkit.YamlSafePathGetValueAnyType(doc, "metadata.namespace", true)
		failedAttributes = append(failedAttributes, api.AttributeValue{
			AttributeInfo: api.AttributeInfo{
				AttributeIdentifier: api.AttributeIdentifier{
					ResourceInfo: *resourceInfo,
					Path:         "metadata.namespace",
				},
				AttributeMetadata: api.AttributeMetadata{AttributeName: AttributeNameNamespaceNameReference, DataType: api.DataTypeString},
			},
			Value: value,
		})
		return output, nil
	})
	if err != nil {
		return parsedData, api.ValidationResultFalse, err
	}
	if len(failedAttributes) == 0 {
		return parsedData, api.ValidationResultTrue, nil
	}
	result := api.ValidationResultFalse
	result.Details = details
	result.FailedAttributes = failedAttributes
	return parsedData, result, nil
}

func makeK8sFnSetNamespace(rp *k8skit.K8sResourceProviderType) handler.FunctionImplementation {
	return func(fArgs handler.FunctionImplementationArguments) (gaby.Container, any, error) {
		return k8sFnSetNamespace(rp, fArgs.Options, fArgs.ParsedData, fArgs.Arguments)
	}
}

// dnsLabelPrefixPattern matches one or more DNS labels (the service name, plus
// optionally a leading hostname.subdomain) preceding `.<oldns>.svc`. Captured as
// group 1 so it can be preserved verbatim during the replacement.
const dnsLabelPrefixPattern = `((?:[a-z0-9](?:[-a-z0-9]*[a-z0-9])?\.)+)`

// dnsSvcSuffixPattern matches `.svc` at the end of the host or followed by
// another DNS label / port / path boundary (captured as group 3).
const dnsSvcSuffixPattern = `(\.svc(?:[.:/]|$))`

// k8sFnSetNamespace is the implementation of `set-namespace`. In order:
//  1. Snapshot each resource's existing metadata.namespace (used as the
//     fall-back "old namespace" for the DNS pass below).
//  2. Update every path registered under
//     AttributeNameNamespaceNameReference — this renames v1/Namespace, upserts
//     metadata.namespace on every namespace-scoped resource, sets
//     subjects[*].namespace on ServiceAccount RBAC subjects, and rewrites the
//     handful of cross-resource Service-namespace references (webhook configs,
//     APIService, FluxCD Kustomization/HelmRelease). With an explicit
//     `old-namespace`, a value is changed only if it is that namespace, unset,
//     or the placeholder, which stands for a namespace not yet decided (as in
//     the ConfigMap render-configmap produces), so a component's resources in
//     other namespaces, such as a RoleBinding in kube-system, stay where they are.
//  3. For each resource that has containers, rewrite Service DNS names of the
//     form `<service>.<oldns>.svc[.cluster.local]` (and the headless
//     `hostname.subdomain.<oldns>.svc[...]` form) embedded in container
//     `command`, `args`, and `env[].value` strings. The "old namespace" comes
//     from the explicit `old-namespace` argument when provided, otherwise from
//     the snapshot taken in step 1.
func k8sFnSetNamespace(rp *k8skit.K8sResourceProviderType, options *api.FunctionOptions, parsedData gaby.Container, args []api.FunctionArgument) (gaby.Container, any, error) {
	var newNamespace, explicitOldNamespace string
	for _, arg := range args {
		switch arg.ParameterName {
		case "namespace-name", "":
			if newNamespace == "" {
				if s, ok := arg.Value.(string); ok {
					newNamespace = s
				}
			}
		case "old-namespace":
			if s, ok := arg.Value.(string); ok {
				explicitOldNamespace = s
			}
		}
	}
	extraClusterScoped, err := clusterScopedTypesArgument(rp, args)
	if err != nil {
		return parsedData, nil, errors.Wrap(err, "set-namespace")
	}
	if newNamespace == "" {
		return parsedData, nil, errors.New("set-namespace: namespace-name is required")
	}

	// Snapshot per-resource old namespace before the registry update overwrites it.
	oldNamespaces := map[int]string{}
	_, snapErr := yamlkit.VisitResourcesFiltered(parsedData, nil, rp, options, func(doc *gaby.YamlDoc, output any, index int, resourceInfo *api.ResourceInfo) (any, []error) {
		segments := strings.SplitN(string(resourceInfo.ResourceName), "/", 2)
		if len(segments) == 2 && segments[0] != "" {
			oldNamespaces[index] = segments[0]
		}
		return output, nil
	})
	if snapErr != nil {
		return parsedData, nil, snapErr
	}

	resourceTypeToPaths := yamlkit.GetPathRegistryForAttributeName(rp, AttributeNameNamespaceNameReference)
	if !extraClusterScoped.isEmpty() {
		resourceTypeToPaths = overlayClusterScopedExceptions(rp, resourceTypeToPaths, extraClusterScoped)
	}
	updater := func(current string) string {
		if explicitOldNamespace != "" && current != "" && current != explicitOldNamespace &&
			!yamlkit.IsStringPlaceHolderValue(current) {
			return current
		}
		return newNamespace
	}
	if err := yamlkit.UpdateStringPathsFunction(parsedData, resourceTypeToPaths, []any{}, rp, updater, true, options); err != nil {
		return parsedData, nil, err
	}

	var dnsErrs []error
	_, err = yamlkit.VisitResourcesFiltered(parsedData, nil, rp, options, func(doc *gaby.YamlDoc, output any, index int, resourceInfo *api.ResourceInfo) (any, []error) {
		oldNS := explicitOldNamespace
		if oldNS == "" {
			oldNS = oldNamespaces[index]
		}
		if oldNS == "" || oldNS == newNamespace {
			return output, nil
		}
		errs := rewriteContainerDNS(doc, resourceInfo.ResourceType, oldNS, newNamespace)
		// A resource still in the placeholder namespace names its Services there too.
		if oldNS != oldNamespaces[index] && yamlkit.IsStringPlaceHolderValue(oldNamespaces[index]) {
			errs = append(errs, rewriteContainerDNS(doc, resourceInfo.ResourceType, oldNamespaces[index], newNamespace)...)
		}
		return output, errs
	})
	if err != nil {
		dnsErrs = append(dnsErrs, err)
	}
	if len(dnsErrs) > 0 {
		return parsedData, nil, errors.WithStack(errors.Join(dnsErrs...))
	}
	return parsedData, nil, nil
}

// overlayClusterScopedExceptions returns a copy of the namespace path registry in which the
// ResourceTypeAny entry additionally skips the caller-supplied cluster-scoped types. The global
// registry is never mutated: it is shared process-wide, so a per-invocation parameter must not
// leak into other calls.
//
// Only the ResourceTypeAny entry is rewritten. Explicit per-type entries (v1/Namespace's
// metadata.name, a ClusterRoleBinding's subject namespaces) are registered deliberately for types
// that are themselves cluster-scoped, so they must keep applying.
func overlayClusterScopedExceptions(
	rp *k8skit.K8sResourceProviderType,
	registry api.ResourceTypeToPathToVisitorInfoType,
	extra clusterScopedTypes,
) api.ResourceTypeToPathToVisitorInfoType {
	anyPaths, ok := registry[api.ResourceType(api.ResourceTypeAny)]
	if !ok {
		return registry
	}
	out := make(api.ResourceTypeToPathToVisitorInfoType, len(registry))
	for rt, paths := range registry {
		out[rt] = paths
	}
	overlaid := make(api.PathToVisitorInfoType, len(anyPaths))
	for path, info := range anyPaths {
		clone := *info
		base := info
		clone.TypeExceptionFunc = api.TypeExceptionPredicate(func(rt api.ResourceType) bool {
			return extra.matches(rp, rt) || base.SkipsResourceType(rt)
		})
		overlaid[path] = &clone
	}
	out[api.ResourceType(api.ResourceTypeAny)] = overlaid
	return out
}

// rewriteContainerDNS scans container `command`, `args`, and `env[].value`
// strings on the given resource and replaces occurrences of
// `<service>.<oldNS>.svc[...]` with `<service>.<newNS>.svc[...]`. Returns nil
// (no errors) if the resource type has no container paths registered.
func rewriteContainerDNS(doc *gaby.YamlDoc, resourceType api.ResourceType, oldNS, newNS string) []error {
	containerPaths := k8skit.ContainerArrayPaths(resourceType)
	ok := len(containerPaths) > 0
	if !ok {
		return nil
	}
	re := regexp.MustCompile(dnsLabelPrefixPattern + regexp.QuoteMeta(oldNS) + dnsSvcSuffixPattern)
	replacement := "${1}" + newNS + "${2}"
	var errs []error
	rewriteString := func(s string) (string, bool) {
		newS := re.ReplaceAllString(s, replacement)
		return newS, newS != s
	}
	setIfChanged := func(path, s string) {
		newS, changed := rewriteString(s)
		if !changed {
			return
		}
		if _, err := doc.SetP(newS, path); err != nil {
			errs = append(errs, errors.Wrapf(err, "rewriting DNS at %s", path))
		}
	}
	for _, cp := range containerPaths {
		containersNode := doc.Path(cp)
		if containersNode == nil {
			continue
		}
		for ci, container := range containersNode.Children() {
			for _, field := range []string{"command", "args"} {
				arr := container.S(field)
				if arr == nil {
					continue
				}
				for ai, elem := range arr.Children() {
					s, ok := elem.Data().(string)
					if !ok {
						continue
					}
					setIfChanged(fmt.Sprintf("%s.%d.%s.%d", cp, ci, field, ai), s)
				}
			}
			envArr := container.S("env")
			if envArr == nil {
				continue
			}
			for ei, ev := range envArr.Children() {
				valNode := ev.S("value")
				if valNode == nil {
					continue
				}
				s, ok := valNode.Data().(string)
				if !ok {
					continue
				}
				setIfChanged(fmt.Sprintf("%s.%d.env.%d.value", cp, ci, ei), s)
			}
		}
	}
	return errs
}

func makeK8sFnSetWorkloadLabels(rp *k8skit.K8sResourceProviderType) handler.FunctionImplementation {
	return func(fArgs handler.FunctionImplementationArguments) (gaby.Container, any, error) {
		return k8sFnSetWorkloadLabels(rp, fArgs.Options, fArgs.ParsedData, fArgs.Arguments)
	}
}

// workloadLabelPathRegistry returns the registered pod-template-labels and pod-label-selector
// map paths, which workload-labels is the attribute group for. Both get-workload-labels and
// set-workload-labels read them together; they are separate attributes because only the
// template labels are safe to change freely.
func workloadLabelPathRegistry(rp *k8skit.K8sResourceProviderType) api.ResourceTypeToPathToVisitorInfoType {
	return yamlkit.GetPathRegistryForAttributeName(rp, AttributeNameWorkloadLabels)
}

func makeK8sFnGetWorkloadLabels(rp *k8skit.K8sResourceProviderType) handler.FunctionImplementation {
	return func(fArgs handler.FunctionImplementationArguments) (gaby.Container, any, error) {
		return k8sFnGetWorkloadLabels(rp, fArgs.Options, fArgs.ParsedData)
	}
}

// k8sFnGetWorkloadLabels returns the pod-template labels map and the pod label-selector
// map at each path registered for the resource type, one AttributeValue per map. The
// returned Value is the YAML serialization of the map (DataTypeYAML).
func k8sFnGetWorkloadLabels(rp *k8skit.K8sResourceProviderType, options *api.FunctionOptions, parsedData gaby.Container) (gaby.Container, any, error) {
	values, err := yamlkit.GetPathsAnyType(
		parsedData,
		workloadLabelPathRegistry(rp),
		[]any{},
		rp,
		api.DataTypeYAML,
		false, false,
		options,
	)
	return parsedData, values, err
}

// k8sFnSetWorkloadLabels upserts pod-template labels and pod label-selectors on
// each visited resource. Argument values must be key=value strings; an empty
// value (key=) removes the entry. The same change is applied to every path the
// resource type declares under workload-labels. Selectors that reference *other*
// workloads (NetworkPolicy ingress/egress podSelectors, ServiceMonitor service
// selectors) are deliberately not declared — see the attribute's description in
// k8skit's resource_type_specs.yaml.
func k8sFnSetWorkloadLabels(rp *k8skit.K8sResourceProviderType, options *api.FunctionOptions, parsedData gaby.Container, args []api.FunctionArgument) (gaby.Container, any, error) {
	multiErrs := []error{}
	pairs := map[string]string{}
	keys := make([]string, 0, len(args))
	for _, arg := range args {
		pairString, ok := arg.Value.(string)
		if !ok {
			multiErrs = append(multiErrs, fmt.Errorf("label-key-value argument must be a string, got %T", arg.Value))
			continue
		}
		kv := strings.SplitN(pairString, "=", 2)
		if len(kv) != 2 {
			multiErrs = append(multiErrs, fmt.Errorf("invalid key-value pair: %s", pairString))
			continue
		}
		if kv[0] == "" {
			multiErrs = append(multiErrs, fmt.Errorf("invalid key: %q", kv[0]))
			continue
		}
		if _, exists := pairs[kv[0]]; !exists {
			keys = append(keys, kv[0])
		}
		pairs[kv[0]] = kv[1]
	}
	if len(pairs) == 0 {
		if len(multiErrs) != 0 {
			return parsedData, nil, errors.WithStack(errors.Join(multiErrs...))
		}
		return parsedData, nil, errors.WithStack(errors.New("no valid key-value pairs"))
	}

	labelPaths := workloadLabelPathRegistry(rp)

	_, err := yamlkit.VisitResourcesFiltered(parsedData, nil, rp, options, func(doc *gaby.YamlDoc, output any, index int, resourceInfo *api.ResourceInfo) (any, []error) {
		var visitorErrs []error
		mapPaths := make([]string, 0, len(labelPaths[resourceInfo.ResourceType]))
		for path := range labelPaths[resourceInfo.ResourceType] {
			mapPaths = append(mapPaths, string(path))
		}
		sort.Strings(mapPaths)
		if len(mapPaths) == 0 {
			return output, nil
		}
		for _, mapPath := range mapPaths {
			for _, k := range keys {
				v := pairs[k]
				entryPath := mapPath + "." + yamlkit.EscapeDotsInPathSegment(k)
				if v == "" {
					if doc.ExistsP(entryPath) {
						if err := doc.DeleteP(entryPath); err != nil {
							visitorErrs = append(visitorErrs, errors.Wrapf(err, "error deleting %s on %s", entryPath, resourceInfo.ResourceType))
						}
					}
					continue
				}
				if _, err := doc.SetP(v, entryPath); err != nil {
					visitorErrs = append(visitorErrs, errors.Wrapf(err, "error setting %s on %s", entryPath, resourceInfo.ResourceType))
				}
			}
		}
		return output, visitorErrs
	})

	if err != nil {
		multiErrs = append(multiErrs, err)
	}
	if len(multiErrs) != 0 {
		return parsedData, nil, errors.WithStack(errors.Join(multiErrs...))
	}
	return parsedData, nil, nil
}
