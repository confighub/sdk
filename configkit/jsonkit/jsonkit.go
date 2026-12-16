// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

// Package jsonkit is used to interpret AppConfig/JSON configuration units.
package jsonkit

import (
	"bytes"
	"fmt"

	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/constants"
	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
	"github.com/confighub/sdk/core/workerapi"
)

// User data errors should not be logged here. They will be logged by the caller.
// Errors indicate that the operation could not be completed.
// Messages should be acceptable to return to the user, and should indicate the
// location of the problem in the configuration data.

type JSONResourceProviderType struct {
	yamlkit.ResourceProviderRegistry
}

// NewJSONResourceProvider creates a new JSONResourceProviderType with its own path registry.
func NewJSONResourceProvider() *JSONResourceProviderType {
	return &JSONResourceProviderType{
		ResourceProviderRegistry: yamlkit.NewResourceProviderRegistry(workerapi.ToolchainAppConfigJSON),
	}
}

// DefaultResourceCategory returns the default resource category to assume, which is AppConfig in this case.
func (*JSONResourceProviderType) DefaultResourceCategory() api.ResourceCategory {
	return api.ResourceCategoryAppConfig
}

// ResourceCategoryGetter just returns ResourceCategoryAppConfig for JSON documents.
func (*JSONResourceProviderType) ResourceCategoryGetter(doc *gaby.YamlDoc) (api.ResourceCategory, error) {
	return api.ResourceCategoryAppConfig, nil
}

const (
	ResourceTypeNoSchema = api.ResourceType("NoSchema")
	ResourceNameNoName   = api.ResourceName("NoName")
	ConfigSchemaPath     = api.ResolvedPath("configHub.configSchema")
	ConfigNamePath       = api.ResolvedPath("configHub.configName")
)

// ResourceTypeGetter extracts the property configHub.configSchema, and returns NoSchema if not present.
func (*JSONResourceProviderType) ResourceTypeGetter(doc *gaby.YamlDoc) (api.ResourceType, error) {
	schemaType, hasSchema, err := yamlkit.YamlSafePathGetValue[string](doc, ConfigSchemaPath, true)
	if err != nil {
		return "", err
	}
	if hasSchema {
		return api.ResourceType(schemaType), nil
	}
	return ResourceTypeNoSchema, nil
}

// ResourceNameGetter extracts the property configHub.configName, and returns NoName if not present.
func (*JSONResourceProviderType) ResourceNameGetter(doc *gaby.YamlDoc) (api.ResourceName, error) {
	name, hasName, err := yamlkit.YamlSafePathGetValue[string](doc, ConfigNamePath, true)
	if err != nil {
		return "", err
	}
	if hasName {
		return api.ResourceName(name), nil
	}
	return ResourceNameNoName, nil
}

func (*JSONResourceProviderType) ScopelessResourceNamePath() api.ResolvedPath {
	return ConfigNamePath
}

func (*JSONResourceProviderType) SetResourceName(doc *gaby.YamlDoc, name string) error {
	_, err := doc.SetP(name, string(ConfigNamePath))
	return err
}

func (rp *JSONResourceProviderType) ResourceNameStableCoreGetter(doc *gaby.YamlDoc) (api.ResourceName, error) {
	resourceNameStableCorePath := rp.ContextPath(constants.ResourceNameStableCoreKeySuffix)
	name, found, err := yamlkit.YamlSafePathGetValue[string](doc, api.ResolvedPath(resourceNameStableCorePath), true)
	if err != nil || !found {
		return "", err
	}
	return api.ResourceName(name), nil
}

func (*JSONResourceProviderType) TypeDescription() string {
	return "Schema"
}

const nameSeparatorString = ""

func (*JSONResourceProviderType) NormalizeName(name string) string {
	return name
}

func (*JSONResourceProviderType) NameSeparator() string {
	return nameSeparatorString
}

const (
	contextPathPrefx = "configHub."
)

func (*JSONResourceProviderType) ContextPath(contextField string) string {
	return contextPathPrefx + yamlkit.LowerFirst(contextField)
}

// ResourceAndCategoryTypeMaps returns maps of all resources in the provided list of parsed YAML
// documents, from from names to categories+types and categories+types to names.
func (rp *JSONResourceProviderType) ResourceAndCategoryTypeMaps(docs gaby.Container) (resourceMap yamlkit.ResourceNameToCategoryTypesMap, categoryTypeMap yamlkit.ResourceCategoryTypeToNamesMap, err error) {
	return yamlkit.ResourceAndCategoryTypeMaps(docs, rp)
}

func (*JSONResourceProviderType) RemoveScopeFromResourceName(resourceName api.ResourceName) api.ResourceName {
	return resourceName
}

// RemoveAPIVersionFromResourceType removes the version from a configuration schema, such as
// v1alpha3 from registrybot.confighub.com/v1alpha3 (see yamlkit.RemoveSchemaVersionSegments).
func (*JSONResourceProviderType) RemoveAPIVersionFromResourceType(resourceType api.ResourceType) api.ResourceType {
	return yamlkit.RemoveSchemaVersionSegments(resourceType)
}

func (rp *JSONResourceProviderType) ResourceTypesAreSimilar(resourceTypeA, resourceTypeB api.ResourceType) bool {
	return api.SameResourceType(rp, resourceTypeA, resourceTypeB)
}

func (*JSONResourceProviderType) DataType() api.DataType {
	return api.DataTypeJSON
}

func (*JSONResourceProviderType) GetToolchainType() workerapi.ToolchainType {
	return workerapi.ToolchainAppConfigJSON
}

// NativeToYAML converts JSON data to YAML. Object members keep their order,
// numbers keep the text they are written as, and the top-level value may be
// of any type (see gaby.ParseJSON).
func (*JSONResourceProviderType) NativeToYAML(data []byte) ([]byte, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return []byte{}, nil
	}
	doc, err := gaby.ParseJSON(data)
	if err != nil {
		return nil, fmt.Errorf("error parsing JSON: %w", err)
	}
	return doc.Bytes(), nil
}

// ParseNative reads JSON data as the document NativeToYAML's YAML parses to, without rendering
// it (see configkit.NativeParser). Its strings are left without a style, for rendering to quote
// those that need it, as NativeToYAML's rendering does.
func (*JSONResourceProviderType) ParseNative(data []byte) (gaby.Container, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return gaby.ParseAll(nil)
	}
	doc, err := gaby.ParseJSON(data)
	if err != nil {
		return nil, fmt.Errorf("error parsing JSON: %w", err)
	}
	return gaby.Container{doc}, nil
}

// YAMLToNative converts YAML data to JSON indented by two spaces. Keys keep
// their order, and a number is written as its YAML text when that is valid
// JSON (see gaby.NodeToJSON), so that YAMLToNative undoes NativeToYAML
// exactly for JSON in that layout.
func (*JSONResourceProviderType) YAMLToNative(yamlData []byte) ([]byte, error) {
	if len(yamlData) == 0 {
		return []byte{}, nil
	}
	doc, err := gaby.ParseYAML(yamlData)
	if err != nil {
		return nil, fmt.Errorf("error parsing YAML: %w", err)
	}
	out, err := gaby.NodeToJSON(doc.YNode(), "  ")
	if err != nil {
		return nil, fmt.Errorf("error converting YAML to JSON: %w", err)
	}
	return append(out, '\n'), nil
}

// TreeToNative renders documents as JSON from their nodes, without rendering them as YAML and
// parsing that, and leaves them unchanged (see configkit.TreeConverter). For a document whose YAML
// reads back as the same nodes it returns what YAMLToNative returns for that YAML. It differs only
// where the YAML would not read back as written: an untagged empty value in a flow collection,
// which YAML writes quoted and reads as a string where the node is null. JSON's own documents hold
// none. A "<<" key a function wrote without a tag is a merge key to both, as YAML reads it.
func (rp *JSONResourceProviderType) TreeToNative(docs gaby.Container) ([]byte, error) {
	switch {
	case len(docs) == 0:
		return []byte{}, nil
	case len(docs) > 1 || docs[0].IsEmptyDoc():
		// YAMLToNative reads only the first of several documents, and an empty one as YAML does.
		return rp.YAMLToNative(docs.Bytes())
	}
	out, err := gaby.NodeToJSON(docs[0].YNode(), "  ")
	if err != nil {
		return nil, fmt.Errorf("error converting YAML to JSON: %w", err)
	}
	return append(out, '\n'), nil
}
