// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package appconfig

import (
	"log/slog"

	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/function/handler"
	"github.com/confighub/sdk/core/third_party/gaby"
)

func registerDeleteConfigHubMetadata(fh handler.FunctionRegistry, resourceProvider yamlkit.ResourceProvider) {
	if err := fh.RegisterFunction("delete-confighub-metadata", &handler.FunctionRegistration{
		FunctionSignature: api.FunctionSignature{
			FunctionName:          "delete-confighub-metadata",
			Parameters:            []api.FunctionParameter{},
			Mutating:              true,
			Validating:            false,
			Hermetic:              true,
			Idempotent:            true,
			Replayable:            true,
			Description:           "Removes the configHub block, which holds ConfigHub's metadata about the file, such as its configName, rather than the application's configuration, so that the file holds only what the application reads. A file an Insert Link writes into a ConfigMap is written as it is, so its configHub block would reach the application otherwise.",
			FunctionType:          api.FunctionTypeCustom,
			AffectedResourceTypes: []api.ResourceType{api.ResourceTypeAny},
		},
		Function: func(fArgs handler.FunctionImplementationArguments) (gaby.Container, any, error) {
			_, err := yamlkit.DeleteContextBlock(fArgs.ParsedData, resourceProvider)
			return fArgs.ParsedData, nil, err
		},
	}); err != nil {
		slog.Error("failed to register function", "error", err)
	}
}
