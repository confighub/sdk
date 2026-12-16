// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

// Package appyamlkit is used to interpret AppConfig/YAML configuration units.
package appyamlkit

import (
	"github.com/confighub/sdk/core/configkit"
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

type AppConfigYAMLResourceProviderType struct {
	yamlkit.ResourceProviderRegistry
}

// NewAppConfigYAMLResourceProvider creates a new AppConfigYAMLResourceProviderType with its own path registry.
func NewAppConfigYAMLResourceProvider() *AppConfigYAMLResourceProviderType {
	return &AppConfigYAMLResourceProviderType{
		ResourceProviderRegistry: yamlkit.NewResourceProviderRegistry(workerapi.ToolchainAppConfigYAML),
	}
}

// DefaultResourceCategory returns the default resource category to asssume, which is AppConfig in this case.
func (*AppConfigYAMLResourceProviderType) DefaultResourceCategory() api.ResourceCategory {
	return api.ResourceCategoryAppConfig
}

// ResourceCategoryGetter just returns ResourceCategoryAppConfig for AppConfigYAML documents.
func (*AppConfigYAMLResourceProviderType) ResourceCategoryGetter(doc *gaby.YamlDoc) (api.ResourceCategory, error) {
	// TODO: check that the document is non-empty?
	return api.ResourceCategoryAppConfig, nil
}

const (
	ResourceTypeNoSchema = api.ResourceType("NoSchema")
	ResourceNameNoName   = api.ResourceName("NoName")
	ConfigSchemaPath     = api.ResolvedPath("configHub.configSchema")
	ConfigNamePath       = api.ResolvedPath("configHub.configName")
)

// ResourceTypeGetter extracts the property EntityType, and returns NoEntityType if not present.
func (*AppConfigYAMLResourceProviderType) ResourceTypeGetter(doc *gaby.YamlDoc) (api.ResourceType, error) {
	// TODO: Decide how to use this. It would be useful to be able to distinguish different
	// app schemas from one another.
	schemaType, hasSchema, err := yamlkit.YamlSafePathGetValue[string](doc, ConfigSchemaPath, true)
	if err != nil {
		return "", err
	}
	if hasSchema {
		return api.ResourceType(schemaType), nil
	}
	return ResourceTypeNoSchema, nil
}

// ResourceNameGetter extracts the property Slug, and returns NoName if not present.
func (*AppConfigYAMLResourceProviderType) ResourceNameGetter(doc *gaby.YamlDoc) (api.ResourceName, error) {
	// TODO: Decide how to use this. It would be useful to be able to distinguish different
	// files for different purposes from one another.
	name, hasName, err := yamlkit.YamlSafePathGetValue[string](doc, ConfigNamePath, true)
	if err != nil {
		return "", err
	}
	if hasName {
		return api.ResourceName(name), nil
	}
	return ResourceNameNoName, nil
}

func (*AppConfigYAMLResourceProviderType) ScopelessResourceNamePath() api.ResolvedPath {
	return ConfigNamePath
}

func (*AppConfigYAMLResourceProviderType) SetResourceName(doc *gaby.YamlDoc, name string) error {
	_, err := doc.SetP(name, string(ConfigNamePath))
	return err
}

func (rp *AppConfigYAMLResourceProviderType) ResourceNameStableCoreGetter(doc *gaby.YamlDoc) (api.ResourceName, error) {
	resourceNameStableCorePath := rp.ContextPath(constants.ResourceNameStableCoreKeySuffix)
	name, found, err := yamlkit.YamlSafePathGetValue[string](doc, api.ResolvedPath(resourceNameStableCorePath), true)
	if err != nil || !found {
		return "", err
	}
	return api.ResourceName(name), nil
}

func (*AppConfigYAMLResourceProviderType) TypeDescription() string {
	return "Schema"
}

const nameSeparatorString = ""

func (*AppConfigYAMLResourceProviderType) NormalizeName(name string) string {
	// Virtually all characters are valid
	return name
}

func (*AppConfigYAMLResourceProviderType) NameSeparator() string {
	return nameSeparatorString
}

const (
	contextPathPrefx = "configHub."
)

func (*AppConfigYAMLResourceProviderType) ContextPath(contextField string) string {
	return contextPathPrefx + yamlkit.LowerFirst(contextField)
}

// ResourceAndCategoryTypeMaps returns maps of all resources in the provided list of parsed YAML
// documents, from from names to categories+types and categories+types to names.
func (rp *AppConfigYAMLResourceProviderType) ResourceAndCategoryTypeMaps(docs gaby.Container) (resourceMap yamlkit.ResourceNameToCategoryTypesMap, categoryTypeMap yamlkit.ResourceCategoryTypeToNamesMap, err error) {
	return yamlkit.ResourceAndCategoryTypeMaps(docs, rp)
}

func (c *AppConfigYAMLResourceProviderType) RemoveScopeFromResourceName(resourceName api.ResourceName) api.ResourceName {
	return resourceName
}

// RemoveAPIVersionFromResourceType removes the version from a configuration schema, such as
// v1alpha3 from registrybot.confighub.com/v1alpha3 (see yamlkit.RemoveSchemaVersionSegments).
func (*AppConfigYAMLResourceProviderType) RemoveAPIVersionFromResourceType(resourceType api.ResourceType) api.ResourceType {
	return yamlkit.RemoveSchemaVersionSegments(resourceType)
}

func (rp *AppConfigYAMLResourceProviderType) ResourceTypesAreSimilar(resourceTypeA, resourceTypeB api.ResourceType) bool {
	return api.SameResourceType(rp, resourceTypeA, resourceTypeB)
}

// NativeToYAML returns the data as it is: it is YAML already, and its comments are read where the
// parser puts them (see configkit.YAMLNativeToYAML).
func (*AppConfigYAMLResourceProviderType) NativeToYAML(data []byte) ([]byte, error) {
	return configkit.YAMLNativeToYAML(data)
}

// YAMLToNative returns YAML as it is, with any $comment$ map keys it holds turned into YAML comments.
func (*AppConfigYAMLResourceProviderType) YAMLToNative(yamlData []byte) ([]byte, error) {
	return configkit.YAMLYAMLToNative(yamlData)
}

// TreeToNative turns any $comment$ map keys of the documents it is given into YAML comments, and
// renders them.
func (*AppConfigYAMLResourceProviderType) TreeToNative(docs gaby.Container) ([]byte, error) {
	return configkit.YAMLTreeToNative(docs)
}

var _ configkit.TreeConverter = (*AppConfigYAMLResourceProviderType)(nil)

func (*AppConfigYAMLResourceProviderType) DataType() api.DataType {
	return api.DataTypeYAML
}

func (*AppConfigYAMLResourceProviderType) GetToolchainType() workerapi.ToolchainType {
	return workerapi.ToolchainAppConfigYAML
}
