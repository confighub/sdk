// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package impl

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/workerapi"
)

// delete-path's empty-parent-depth deletes the parents a deletion leaves empty, nearest first, up
// to that many levels, and stops at the first parent that still holds something.
func TestDeletePathEmptyParents(t *testing.T) {
	executor := NewStandardExecutor(nil, true)
	run := func(data, path string, depth int) string {
		t.Helper()
		args := []api.FunctionArgument{
			{ParameterName: "resource-type", Value: "v1/ConfigMap"},
			{ParameterName: "path", Value: path},
		}
		if depth >= 0 {
			args = append(args, api.FunctionArgument{ParameterName: "empty-parent-depth", Value: depth})
		}
		resp, err := executor.Invoke(context.Background(), &api.FunctionInvocationRequest{
			FunctionContext:     api.FunctionContext{ToolchainType: workerapi.ToolchainKubernetesYAML},
			ConfigData:          data,
			FunctionInvocations: []api.FunctionInvocation{{FunctionName: "delete-path", Arguments: args}},
		})
		require.NoError(t, err)
		require.True(t, resp.Success, "errors: %v", resp.ErrorMessages)
		return resp.ResultData(data)
	}

	const configMap = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  annotations:\n    note: x\ndata:\n  app.properties: |\n    port=8080\n"

	assert.Equal(t, "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  annotations:\n    note: x\ndata: {}\n",
		run(configMap, "data.app~1properties", -1), "without the parameter the emptied map stays")
	assert.Equal(t, "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  annotations:\n    note: x\n",
		run(configMap, "data.app~1properties", 1), "the emptied parent is deleted")
	assert.Equal(t, "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\ndata:\n  app.properties: |\n    port=8080\n",
		run(configMap, "metadata.annotations.note", 3), "deletion stops at the first parent that holds something")
	assert.Equal(t, "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  annotations: {}\ndata:\n  app.properties: |\n    port=8080\n",
		run(configMap, "metadata.annotations.note", 0), "a depth of 0 deletes only the path")
}
