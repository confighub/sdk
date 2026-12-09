// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package kubernetes

import (
	"log/slog"
	"strings"

	"github.com/cockroachdb/errors"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/function/handler"
	"github.com/confighub/sdk/core/third_party/gaby"
)

func registerSetNamePrefix(fh handler.FunctionRegistry, rp *k8skit.K8sResourceProviderType) {
	if err := fh.RegisterFunction("set-name-prefix", &handler.FunctionRegistration{
		FunctionSignature: api.FunctionSignature{
			FunctionName: "set-name-prefix",
			Parameters: []api.FunctionParameter{
				{
					ParameterName: "name-prefix",
					Required:      true,
					Description:   "Prefix to give the names old-name-prefix begins",
					DataType:      api.DataTypeString,
					Example:       "prod-us-1",
				},
				{
					ParameterName: "old-name-prefix",
					Required:      true,
					Description:   "Prefix to replace: a name that is this, or begins with it followed by - or ., is renamed, and so is every reference with such a value. Other names and references are left alone, as are those that already begin with name-prefix when name-prefix begins with old-name-prefix.",
					DataType:      api.DataTypeString,
					Example:       "base",
				},
			},
			Mutating:              true,
			Hermetic:              true,
			Idempotent:            true,
			Description:           "Rename resources by replacing the prefix of their names, and every reference to them that ConfigHub's resource types declare, such as a RoleBinding's roleRef or a Crossplane resource's roleArnRef, so a copy of a set of resources that refer to each other can be given names of its own. Run it on every Unit that holds the resources or refers to them.",
			FunctionType:          api.FunctionTypeCustom,
			AttributeName:         AttributeNameMetadataName,
			AffectedResourceTypes: []api.ResourceType{api.ResourceTypeAny},
		},
		Function: func(fArgs handler.FunctionImplementationArguments) (gaby.Container, any, error) {
			return k8sFnSetNamePrefix(rp, fArgs.Options, fArgs.ParsedData, fArgs.Arguments)
		},
	}); err != nil {
		slog.Error("failed to register function", "error", err)
	}
}

// k8sFnSetNamePrefix renames every resource whose metadata.name has the old prefix, and every
// reference whose value has it. The references are the paths the resource-type specs declare
// as naming a resource of some type: the same ones get-references reports and Links check. A
// reference is renamed whatever Unit holds what it names, so a set of Units renamed with the
// same arguments still refer to each other.
func k8sFnSetNamePrefix(rp *k8skit.K8sResourceProviderType, options *api.FunctionOptions, parsedData gaby.Container, args []api.FunctionArgument) (gaby.Container, any, error) {
	var newPrefix, oldPrefix string
	for _, arg := range args {
		s, _ := arg.Value.(string)
		switch arg.ParameterName {
		case "name-prefix", "":
			if newPrefix == "" {
				newPrefix = s
			}
		case "old-name-prefix":
			oldPrefix = s
		}
	}
	if newPrefix == "" || oldPrefix == "" {
		return parsedData, nil, errors.New("set-name-prefix: name-prefix and old-name-prefix are required")
	}
	updater := func(current string) string {
		return replaceNamePrefix(current, oldPrefix, newPrefix)
	}
	if err := yamlkit.UpdateStringPathsFunction(parsedData, yamlkit.GetPathRegistryForAttributeName(rp, AttributeNameMetadataName),
		[]any{}, rp, updater, false, options); err != nil {
		return parsedData, nil, err
	}
	if err := yamlkit.UpdateStringPathsFunction(parsedData, yamlkit.GetRegisteredNeededPathsByProperty(rp, []string{"ResourceType"}),
		[]any{}, rp, updater, false, options); err != nil {
		return parsedData, nil, err
	}
	return parsedData, nil, nil
}

// replaceNamePrefix replaces oldPrefix with newPrefix in name when name is oldPrefix or begins
// with it followed by - or ., the separators Kubernetes names allow. Requiring a separator keeps
// a prefix of "prod" from renaming "production". When newPrefix extends oldPrefix, as "base-prod"
// does "base", a name that already has newPrefix is left alone, so that running the function again
// changes nothing. Otherwise a renamed name no longer has oldPrefix, so no guard is needed, and one
// would stop a shortening such as "app-base" to "app" from renaming anything.
func replaceNamePrefix(name, oldPrefix, newPrefix string) string {
	if !hasNamePrefix(name, oldPrefix) || (hasNamePrefix(newPrefix, oldPrefix) && hasNamePrefix(name, newPrefix)) {
		return name
	}
	return newPrefix + name[len(oldPrefix):]
}

func hasNamePrefix(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	return ok && (rest == "" || rest[0] == '-' || rest[0] == '.')
}
