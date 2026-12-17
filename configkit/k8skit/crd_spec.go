// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package k8skit

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/function/api"
	"sigs.k8s.io/yaml"
)

// A CustomResourceDefinition already carries most of a resource-type spec. Its structural schema
// says which arrays are keyed and by what, which sibling fields are mutually exclusive, which
// objects are freeform maps, and -- for CRDs written against a modern apiserver -- which fields
// cannot change after creation. Reading it is what makes registering a type something a user can
// prepare rather than something transcribed by hand from validation source, which is how the
// built-in types' immutable fields had to be collected.
//
// What a CRD does not usually say is which of its fields name *other* resources, what its apply
// order is, and which types it is interchangeable with. Those are the fields a human adds, and
// this leaves them out rather than guessing. The exception is a CRD that upjet generated -- the
// Crossplane providers for AWS, GCP, Azure and the rest -- which describes every reference field
// in one fixed sentence naming the kind it refers to; those are read (see readReference).
//
// See §8 of docs/design/resource-type-specs.md.

// CRDSpec is one resource type's generated spec: one per version the CRD declares, since a
// version is part of the resource type.
type CRDSpec struct {
	// Spec holds what the schema states outright. Everything in it was read, not inferred.
	Spec yamlkit.ResourceTypeSpec

	// SuggestedEmbeds are the shapes a structural match found -- an object with a containers
	// array whose items have name and image is a PodSpec. This is a heuristic and is reported
	// separately so a caller can present it as something to confirm: a wrong embed is a wrong
	// merge key, which is worse than none.
	SuggestedEmbeds []yamlkit.ShapeEmbed

	// Notes are what the reader saw and declined to decide. Each is a sentence for a human.
	Notes []string
}

// CRDSpecOptions controls the reading.
type CRDSpecOptions struct {
	// MatchPodSpec runs the structural PodSpec match. With it off, the arrays inside a pod
	// spec are declared explicitly instead, which is what a caller wants when the match is
	// wrong for their type.
	MatchPodSpec bool

	// TargetCRDs are CustomResourceDefinitions read only to resolve references: a reference to a
	// kind defined in one of them is written, and no spec is written for the kind itself. A
	// provider's types refer to types in services the caller is not registering, and naming
	// those services' CRDs here keeps the references without registering the services.
	TargetCRDs []byte
}

// DefaultCRDSpecOptions returns the options the command line uses.
func DefaultCRDSpecOptions() CRDSpecOptions {
	return CRDSpecOptions{MatchPodSpec: true}
}

// SpecsFromCRD reads every CustomResourceDefinition in a YAML document and returns one CRDSpec
// per declared version. A document holding anything else is an error rather than an empty
// result, since a caller who pointed at the wrong file should hear about it.
func SpecsFromCRD(data []byte, options CRDSpecOptions) ([]CRDSpec, error) {
	crds, err := readCRDs(data)
	if err != nil {
		return nil, err
	}
	if len(crds) == 0 {
		return nil, fmt.Errorf("no CustomResourceDefinition found")
	}

	// A reference names its target by group and kind; the version comes from the target's own
	// CRD, which is why the CRDs read together are indexed before any is read.
	known := knownTypes{}
	for _, crd := range crds {
		known.add(crd)
	}
	if len(options.TargetCRDs) > 0 {
		targets, err := readCRDs(options.TargetCRDs)
		if err != nil {
			return nil, fmt.Errorf("reading target CRDs: %w", err)
		}
		for _, crd := range targets {
			known.add(crd)
		}
	}

	var specs []CRDSpec
	for _, crd := range crds {
		versionSpecs, err := specsFromOneCRD(crd, options, known)
		if err != nil {
			return nil, err
		}
		specs = append(specs, versionSpecs...)
	}
	return specs, nil
}

// readCRDs returns the CustomResourceDefinitions in a multi-document YAML stream, skipping
// anything else in it.
func readCRDs(data []byte) ([]map[string]any, error) {
	documents, err := splitYAMLDocuments(data)
	if err != nil {
		return nil, err
	}
	var crds []map[string]any
	for _, document := range documents {
		var crd map[string]any
		if err := yaml.Unmarshal(document, &crd); err != nil {
			return nil, fmt.Errorf("parsing document: %w", err)
		}
		if stringAt(crd, "kind") == "CustomResourceDefinition" {
			crds = append(crds, crd)
		}
	}
	return crds, nil
}

// knownTypes maps "group/Kind" to the resource type a reference to that kind names: its storage
// version, the one the API server keeps it in. Reference matching ignores versions, so any served
// version would match; the storage version is the one that is always there.
type knownTypes map[string]api.ResourceType

func (k knownTypes) add(crd map[string]any) {
	spec := mapAt(crd, "spec")
	group := stringAt(spec, "group")
	kind := stringAt(mapAt(spec, "names"), "kind")
	versions, _ := spec["versions"].([]any)
	for _, entry := range versions {
		version, _ := entry.(map[string]any)
		if storage, _ := version["storage"].(bool); storage {
			k[group+"/"+kind] = api.ResourceType(group + "/" + stringAt(version, "name") + "/" + kind)
		}
	}
}

func specsFromOneCRD(crd map[string]any, options CRDSpecOptions, known knownTypes) ([]CRDSpec, error) {
	spec, _ := crd["spec"].(map[string]any)
	group := stringAt(spec, "group")
	kind := stringAt(mapAt(spec, "names"), "kind")
	if group == "" || kind == "" {
		return nil, fmt.Errorf("CustomResourceDefinition %q declares no spec.group or spec.names.kind",
			stringAt(mapAt(crd, "metadata"), "name"))
	}

	// A CRD's own scope is the one fact about the type that needs no inference at all.
	scope := yamlkit.Scope(stringAt(spec, "scope"))

	versions, _ := spec["versions"].([]any)
	if len(versions) == 0 {
		return nil, fmt.Errorf("CustomResourceDefinition %s/%s declares no versions", group, kind)
	}

	specs := make([]CRDSpec, 0, len(versions))
	for _, entry := range versions {
		version, _ := entry.(map[string]any)
		name := stringAt(version, "name")
		if name == "" {
			continue
		}
		schema := mapAt(mapAt(version, "schema"), "openAPIV3Schema")
		resourceType := api.ResourceType(group + "/" + name + "/" + kind)
		var generated CRDSpec
		if len(schema) == 0 {
			generated = CRDSpec{
				Spec:  yamlkit.ResourceTypeSpec{Type: resourceType, Scope: scope},
				Notes: []string{"version " + name + " declares no schema, so only its scope could be read"},
			}
		} else {
			generated = specFromSchema(resourceType, group, scope, schema, options, known)
		}
		// A version the CRD deprecates, as kubebuilder's deprecatedversion marker declares one,
		// is a deprecated type, since the version is part of the type.
		if deprecated, _ := version["deprecated"].(bool); deprecated {
			generated.Spec.Deprecated = true
			generated.Spec.DeprecationWarning = stringAt(version, "deprecationWarning")
		}
		specs = append(specs, generated)
	}
	return specs, nil
}

// reader accumulates what one version's schema states.
type reader struct {
	mergeKeys       []yamlkit.MergeKeyField
	exclusiveFields []yamlkit.ExclusiveFieldGroup
	mapKeyPaths     []string
	immutablePaths  []string
	references      []yamlkit.AttributePath
	podSpecPaths    []string
	notes           []string
	options         CRDSpecOptions
	// group is the API group of the type being read, which a reference to a kind in the same
	// group leaves unsaid.
	group string
	known knownTypes
}

func specFromSchema(resourceType api.ResourceType, group string, scope yamlkit.Scope,
	schema map[string]any, options CRDSpecOptions, known knownTypes) CRDSpec {
	r := &reader{options: options, group: group, known: known}
	// metadata is registered universally and status is not authored configuration, so neither
	// is read. Everything else under the root is.
	for _, property := range sortedKeys(mapAt(schema, "properties")) {
		switch property {
		case "apiVersion", "kind", "metadata":
			continue
		case "status":
			r.note("status is not authored configuration and was not read")
			continue
		}
		r.walk(mapAt(mapAt(schema, "properties"), property), property)
	}

	generated := CRDSpec{
		Spec: yamlkit.ResourceTypeSpec{Type: resourceType, Scope: scope},
	}
	if scope == "" {
		r.note("the CRD declares no spec.scope, so the type states none")
	}

	embeds := r.shapeEmbeds()
	// A shape declares the structure beneath it, so declaring it again per type would be two
	// statements of one fact -- which is what specs exist to stop. Paths the suggested embed
	// covers are dropped from what is emitted explicitly.
	//
	// An embed covers only the fields its shape speaks for. A pod template holds nothing but its
	// metadata and its pod spec, but a custom resource can put a pod spec's fields straight into
	// its own spec, beside fields of its own -- a Prometheus's scrapeClasses and externalLabels
	// sit next to its containers and volumes -- and those are the type's to declare.
	covered := func(path string) bool {
		for _, embed := range embeds {
			if path == embed.Path {
				return true
			}
			rest := path
			if embed.Path != "" {
				var under bool
				if rest, under = strings.CutPrefix(path, embed.Path+"."); !under {
					continue
				}
			}
			if shapeSpeaksFor(embed.Shape, rest) {
				return true
			}
		}
		return false
	}

	for _, mergeKey := range r.mergeKeys {
		if !covered(mergeKey.Path) {
			generated.Spec.MergeKeys = append(generated.Spec.MergeKeys, mergeKey)
		}
	}
	for _, group := range r.exclusiveFields {
		if !covered(group.Path) {
			generated.Spec.ExclusiveFields = append(generated.Spec.ExclusiveFields, group)
		}
	}
	for _, path := range r.mapKeyPaths {
		if !covered(strings.TrimSuffix(path, ".*")) {
			generated.Spec.MapKeyPaths = append(generated.Spec.MapKeyPaths, path)
		}
	}
	// Immutability and references are the CRD's own statements about its fields, not part of
	// any shape, so they survive the embed.
	if len(r.immutablePaths) > 0 || len(r.references) > 0 {
		generated.Spec.Attributes = map[api.AttributeName][]yamlkit.AttributePath{}
	}
	if len(r.immutablePaths) > 0 {
		attributePaths := make([]yamlkit.AttributePath, 0, len(r.immutablePaths))
		for _, path := range r.immutablePaths {
			attributePaths = append(attributePaths, yamlkit.AttributePath{Path: path})
		}
		generated.Spec.Attributes[AttributeNameImmutable] = attributePaths
	}
	if len(r.references) > 0 {
		generated.Spec.Attributes[api.AttributeNameResourceName] = r.references
	}

	generated.SuggestedEmbeds = embeds
	generated.Notes = r.notes
	return generated
}

// shapeEmbeds turns the structural matches into embeds. A match at a path ending in ".spec" is a
// PodTemplateSpec's spec, so the shape to embed is PodTemplate one level up -- which is what puts
// the pod template's own metadata.labels where the pod-template-labels attribute expects it.
func (r *reader) shapeEmbeds() []yamlkit.ShapeEmbed {
	if !r.options.MatchPodSpec || len(r.podSpecPaths) == 0 {
		return nil
	}
	var embeds []yamlkit.ShapeEmbed
	for _, path := range r.podSpecPaths {
		if parent, found := strings.CutSuffix(path, ".spec"); found {
			embeds = append(embeds, yamlkit.ShapeEmbed{Shape: ShapePodTemplate, Path: parent})
			continue
		}
		embeds = append(embeds, yamlkit.ShapeEmbed{Shape: ShapePodSpec, Path: path})
	}
	return embeds
}

// shapeSpeaksFor says whether the built-in shape declares anything about the field that path,
// relative to where the shape is embedded, starts with.
func shapeSpeaksFor(shape, path string) bool {
	fields := builtinShapeFields()[shape]
	field, _, _ := strings.Cut(path, ".")
	return fields[field] || fields["*"]
}

// builtinShapeFields maps each built-in shape to the fields at its root that it declares
// anything about. A shape stated at an array rather than an object starts its paths at the
// element, with a wildcard or a selector, and so speaks for all of it; that is recorded as "*".
var builtinShapeFields = sync.OnceValue(func() map[string]map[string]bool {
	set, err := BuiltinSpecSet()
	if err != nil {
		// compiledK8sSpecs compiles the same set at init and panics if it cannot, so this is
		// unreachable.
		return nil
	}
	shapeFields := make(map[string]map[string]bool, len(set.Shapes))
	for name, declaration := range set.Shapes {
		var paths []string
		for _, embed := range declaration.Embeds {
			paths = append(paths, embed.Path)
		}
		for _, field := range declaration.MergeKeys {
			paths = append(paths, field.Path)
		}
		for _, field := range declaration.ListTypes {
			paths = append(paths, field.Path)
		}
		for _, group := range declaration.ExclusiveFields {
			paths = append(paths, group.Path)
		}
		paths = append(paths, declaration.MapKeyPaths...)
		for _, attributePaths := range declaration.Attributes {
			for _, attributePath := range attributePaths {
				paths = append(paths, attributePath.Path)
			}
		}
		fields := map[string]bool{}
		for _, path := range paths {
			field, _, _ := strings.Cut(path, ".")
			if field == "*" || strings.HasPrefix(field, "?") {
				field = "*"
			}
			fields[field] = true
		}
		shapeFields[name] = fields
	}
	return shapeFields
})

func (r *reader) note(note string) {
	r.notes = append(r.notes, note)
}

// walk reads one schema node and everything under it. path is where the node sits within the
// resource, in the dot syntax a spec uses, with "*" for an array element.
func (r *reader) walk(schema map[string]any, path string) {
	if len(schema) == 0 {
		return
	}
	r.readImmutability(schema, path)

	switch stringAt(schema, "type") {
	case "array":
		r.readMergeKeys(schema, path)
		r.walk(mapAt(schema, "items"), path+".*")
	case "object", "":
		r.readMapKeys(schema, path)
		r.readExclusiveFields(schema, path)
		if r.isPodSpec(schema) {
			r.podSpecPaths = append(r.podSpecPaths, path)
		}
		properties := mapAt(schema, "properties")
		for _, property := range sortedKeys(properties) {
			r.readReference(mapAt(properties, property), path, property)
			r.walk(mapAt(properties, property), path+"."+property)
		}
	}
}

// upjet, which generates the Crossplane providers backed by Terraform providers, describes each
// reference field in one of these sentences: a Ref to a single target, a Refs to a list of them.
// The service is left out when the target is in the referring type's own group.
var (
	upjetReferenceDescription     = regexp.MustCompile(`^Reference to a (\w+)(?: in (\w+))? to populate \w+\.$`)
	upjetReferenceListDescription = regexp.MustCompile(`^References to (\w+)(?: in (\w+))? to populate \w+\.$`)
)

// readReference reads a field upjet generated to reference another managed resource: fooRef, an
// object whose name is the target's metadata.name, or fooRefs, a list of them, each the
// companion of a field foo that the provider fills in from the target once it exists. A
// namespaced managed resource's reference carries the target's namespace beside the name, and
// takes its own when that is left out.
//
// The sentence names the target's kind and the service its group is for; the group itself is
// the service followed by what the referring group has after its own service, so ec2 from
// eks.aws.upbound.io is ec2.aws.upbound.io, and from the namespaced eks.aws.m.upbound.io is
// ec2.aws.m.upbound.io.
func (r *reader) readReference(schema map[string]any, path, property string) {
	description := strings.Join(strings.Fields(stringAt(schema, "description")), " ")
	var match []string
	referencePath := path + "." + property
	reference := schema
	switch {
	case strings.HasSuffix(property, "Refs"):
		match = upjetReferenceListDescription.FindStringSubmatch(description)
		referencePath += ".*"
		reference = mapAt(schema, "items")
	case strings.HasSuffix(property, "Ref"):
		match = upjetReferenceDescription.FindStringSubmatch(description)
	}
	if match == nil {
		return
	}
	fields := mapAt(reference, "properties")
	if _, named := fields["name"]; !named {
		r.note(referencePath + " is described as a reference but has no name field, so it was left out")
		return
	}

	kind, service := match[1], match[2]
	targetGroup := r.group
	if service != "" {
		_, providerSuffix, _ := strings.Cut(r.group, ".")
		targetGroup = service + "." + providerSuffix
	}
	target, known := r.known[targetGroup+"/"+kind]
	if !known {
		r.note(fmt.Sprintf("%s refers to a %s in %s, whose CRD was not read, so it was left out; "+
			"read that CRD too, as a target CRD if it is not to be registered, to include it", referencePath, kind, targetGroup))
		return
	}

	attributePath := yamlkit.AttributePath{Path: referencePath + ".name", Target: target}
	if _, scoped := fields["namespace"]; scoped {
		attributePath.TargetScope = "namespace"
	}
	r.references = append(r.references, attributePath)
}

// readMergeKeys reads the two spellings of "this array is keyed": the structural-schema one that
// a modern CRD carries, and the patch-strategy annotation that older generators emit.
func (r *reader) readMergeKeys(schema map[string]any, path string) {
	if stringAt(schema, "x-kubernetes-list-type") == "map" {
		if keys := stringsAt(schema, "x-kubernetes-list-map-keys"); len(keys) > 0 {
			// Nil rather than an empty slice for a single-key array, so a rendered spec says
			// nothing about extra keys instead of saying there are none.
			var extraKeys []string
			if len(keys) > 1 {
				extraKeys = keys[1:]
			}
			r.mergeKeys = append(r.mergeKeys, yamlkit.MergeKeyField{
				Path: path, Key: keys[0], ExtraKeys: extraKeys,
			})
			return
		}
		r.note(path + " is declared a list-type map with no x-kubernetes-list-map-keys, so it has no key")
	}
	if key := stringAt(schema, "x-kubernetes-patch-merge-key"); key != "" {
		r.mergeKeys = append(r.mergeKeys, yamlkit.MergeKeyField{Path: path, Key: key})
	}
}

// readMapKeys reads the two ways a CRD says "the children of this object are keys, not fields":
// an explicit additionalProperties schema, and preserve-unknown-fields on an object with no
// properties of its own. An object with both properties and unknown fields is not a map -- its
// children are a mix -- and is left alone.
func (r *reader) readMapKeys(schema map[string]any, path string) {
	if path == "" {
		return
	}
	if additional, present := schema["additionalProperties"]; present {
		if enabled, isBool := additional.(bool); !isBool || enabled {
			r.mapKeyPaths = append(r.mapKeyPaths, path+".*")
			return
		}
	}
	if preserve, _ := schema["x-kubernetes-preserve-unknown-fields"].(bool); preserve && len(mapAt(schema, "properties")) == 0 {
		r.mapKeyPaths = append(r.mapKeyPaths, path+".*")
	}
}

// readExclusiveFields reads a oneOf over sibling properties, which is how a CRD spells the union
// that Kubernetes' built-in types spell as retainKeys. Only the unambiguous form is taken: two or
// more branches, each naming exactly one property.
func (r *reader) readExclusiveFields(schema map[string]any, path string) {
	branches, _ := schema["oneOf"].([]any)
	if len(branches) < 2 {
		return
	}
	var members []string
	for _, entry := range branches {
		branch, _ := entry.(map[string]any)
		named := map[string]bool{}
		for _, required := range stringsAt(branch, "required") {
			named[required] = true
		}
		for _, property := range sortedKeys(mapAt(branch, "properties")) {
			named[property] = true
		}
		if len(named) != 1 {
			r.note(path + " has a oneOf this could not read as a set of mutually exclusive fields")
			return
		}
		for member := range named {
			members = append(members, member)
		}
	}
	sort.Strings(members)
	r.exclusiveFields = append(r.exclusiveFields, yamlkit.ExclusiveFieldGroup{Path: path, Members: members})
}

// readImmutability reads x-kubernetes-validations. A plain self == oldSelf is immutability stated
// outright. Anything else mentioning oldSelf is a conditional -- "immutable once set" is the
// common one -- and is reported rather than taken, because a field wrongly called immutable makes
// vet-immutable fail a change that is legal.
func (r *reader) readImmutability(schema map[string]any, path string) {
	validations, _ := schema["x-kubernetes-validations"].([]any)
	for _, entry := range validations {
		validation, _ := entry.(map[string]any)
		rule := strings.Join(strings.Fields(stringAt(validation, "rule")), " ")
		switch {
		case rule == "self == oldSelf":
			r.immutablePaths = append(r.immutablePaths, path)
		case strings.Contains(rule, "oldSelf"):
			r.note(path + " has the validation " + strconv.Quote(rule) +
				", which constrains changes without forbidding them; add it as immutable by hand if it means that")
		}
	}
}

// isPodSpec is the structural match: an object carrying a containers array whose elements have a
// name and an image is a pod spec, whatever the CRD calls it.
func (r *reader) isPodSpec(schema map[string]any) bool {
	containers := mapAt(mapAt(schema, "properties"), "containers")
	if stringAt(containers, "type") != "array" {
		return false
	}
	element := mapAt(mapAt(containers, "items"), "properties")
	if len(element) == 0 {
		return false
	}
	_, hasName := element["name"]
	_, hasImage := element["image"]
	return hasName && hasImage
}

// splitYAMLDocuments splits a multi-document YAML stream. A CRD bundle is the usual input and is
// commonly several documents in one file.
func splitYAMLDocuments(data []byte) ([][]byte, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, fmt.Errorf("input is empty")
	}
	var documents [][]byte
	for _, document := range strings.Split("\n"+string(data), "\n---") {
		if strings.TrimSpace(document) != "" {
			documents = append(documents, []byte(document))
		}
	}
	return documents, nil
}

func mapAt(parent map[string]any, key string) map[string]any {
	child, _ := parent[key].(map[string]any)
	return child
}

func stringAt(parent map[string]any, key string) string {
	value, _ := parent[key].(string)
	return value
}

func stringsAt(parent map[string]any, key string) []string {
	entries, _ := parent[key].([]any)
	values := make([]string, 0, len(entries))
	for _, entry := range entries {
		if value, isString := entry.(string); isString {
			values = append(values, value)
		}
	}
	return values
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
