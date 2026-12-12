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

// delete-confighub-metadata reads each AppConfig format converted, so it removes the configHub
// block whatever the file's format, and writes the rest back in that format.
func TestDeleteConfigHubMetadata(t *testing.T) {
	executor := NewStandardExecutor(nil, true)
	run := func(toolchain workerapi.ToolchainType, data string) string {
		t.Helper()
		resp, err := executor.Invoke(context.Background(), &api.FunctionInvocationRequest{
			FunctionContext:     api.FunctionContext{ToolchainType: toolchain},
			ConfigData:          data,
			FunctionInvocations: []api.FunctionInvocation{{FunctionName: "delete-confighub-metadata"}},
		})
		require.NoError(t, err)
		require.True(t, resp.Success, "errors: %v", resp.ErrorMessages)
		return resp.ResultData(data)
	}

	got := run(workerapi.ToolchainAppConfigProperties, "port=8080\ngreeting=hello\nconfigHub.configName=app.properties\n")
	assert.NotContains(t, got, "configHub")
	assert.Contains(t, got, "port=8080")
	assert.Contains(t, got, "greeting=hello")

	assert.Equal(t, "port=8080\n", run(workerapi.ToolchainAppConfigProperties, "port=8080\n"),
		"a file without the block is left as it is")

	got = run(workerapi.ToolchainAppConfigYAML, "configHub:\n  configName: app\n  configSchema: App\nport: 8080\n")
	assert.Equal(t, "port: 8080\n", got)
}
