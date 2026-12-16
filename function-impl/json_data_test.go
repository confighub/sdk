// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package impl

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/workerapi"
)

const appJSON = `{
  "configHub": {
    "configName": "web",
    "configSchema": "SimpleApp"
  },
  "database": {
    "host": "localhost",
    "port": 5432
  },
  "flags": {
    "debug": "true",
    "legacy": "yes",
    "ratio": "1:20",
    "label": "a: b",
    "empty": ""
  }
}
`

func invokeJSON(t *testing.T, data string, invocations ...api.FunctionInvocation) *api.FunctionInvocationResponse {
	t.Helper()
	resp, err := NewStandardExecutor(nil, true).Invoke(context.Background(), &api.FunctionInvocationRequest{
		FunctionContext:     api.FunctionContext{ToolchainType: workerapi.ToolchainAppConfigJSON},
		ConfigData:          data,
		FunctionInvocations: invocations,
	})
	require.NoError(t, err)
	require.True(t, resp.Success, "errors: %v", resp.ErrorMessages)
	return resp
}

func setStringPath(path, value string) api.FunctionInvocation {
	return api.FunctionInvocation{
		FunctionName: "set-string-path",
		Arguments:    []api.FunctionArgument{{Value: "SimpleApp"}, {Value: path}, {Value: value}},
	}
}

// Functions read a JSON Unit directly, rather than converted to YAML text and parsed. A change is
// written back as JSON, with the strings YAML would read as other types still strings.
func TestJSONChangeIsWrittenAsJSON(t *testing.T) {
	resp := invokeJSON(t, appJSON, setStringPath("database.host", "db: primary"))
	require.NotEmpty(t, resp.ConfigData)
	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(resp.ConfigData), &got))
	assert.Equal(t, "db: primary", got["database"].(map[string]any)["host"])
	assert.Equal(t, map[string]any{"debug": "true", "legacy": "yes", "ratio": "1:20", "label": "a: b", "empty": ""}, got["flags"])
	assert.EqualValues(t, 5432, got["database"].(map[string]any)["port"])
	assert.Equal(t, string(api.HashConfigDataSHA256(resp.ConfigData)), string(resp.DataHash))
	require.Len(t, resp.Mutations, 1)
	mutation, found := resp.Mutations[0].PathMutationMap["database.host"]
	require.True(t, found, "mutations: %v", resp.Mutations[0].PathMutationMap)
	assert.Equal(t, "'db: primary'\n", mutation.Value)
}

// A mutating function that changes nothing returns no data, whether the JSON is laid out as a change
// would write it or not.
func TestJSONMutationThatChangesNothing(t *testing.T) {
	compact := `{"configHub": {"configName": "web", "configSchema": "SimpleApp"}, "database": {"host": "localhost", "port": 5432}, "flags": {"debug": "true", "label": "a: b"}}`
	for name, data := range map[string]string{"as written back": appJSON, "compact": compact} {
		t.Run(name, func(t *testing.T) {
			resp := invokeJSON(t, data, setStringPath("database.host", "localhost"))
			assert.Empty(t, resp.ConfigData)
			assert.Equal(t, string(api.HashConfigDataSHA256(data)), string(resp.DataHash))
			assert.False(t, resp.HasNewMutations)
		})
	}
}

// JSON that does not parse is reported as before, whether or not a function would read it.
func TestJSONThatDoesNotParse(t *testing.T) {
	_, err := NewStandardExecutor(nil, true).Invoke(context.Background(), &api.FunctionInvocationRequest{
		FunctionContext:     api.FunctionContext{ToolchainType: workerapi.ToolchainAppConfigJSON},
		ConfigData:          `{"a": 1,}`,
		FunctionInvocations: []api.FunctionInvocation{setStringPath("database.host", "x")},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "error parsing JSON")
}

// A Unit of any toolchain but Kubernetes/YAML and AppConfig/YAML holds one document, so a function
// that adds another, as upsert-resource does for a resource the Unit lacks, fails and leaves the
// Unit as it was.
func TestFunctionThatAddsADocumentToAJSONUnitFails(t *testing.T) {
	added, err := json.Marshal(api.ResourceList{{
		ResourceInfo: api.ResourceInfo{ResourceType: "OtherApp", ResourceName: "other", ResourceNameWithoutScope: "other"},
		ResourceBody: `{"configHub": {"configName": "other", "configSchema": "OtherApp"}, "x": 1}`,
	}})
	require.NoError(t, err)
	resp, err := NewStandardExecutor(nil, true).Invoke(context.Background(), &api.FunctionInvocationRequest{
		FunctionContext: api.FunctionContext{ToolchainType: workerapi.ToolchainAppConfigJSON},
		ConfigData:      appJSON,
		FunctionInvocations: []api.FunctionInvocation{
			{FunctionName: "upsert-resource", Arguments: []api.FunctionArgument{
				{Value: string(added)}, {Value: "OtherApp"}, {Value: "other"}}},
			{FunctionName: "get-resources"},
		},
	})
	require.NoError(t, err)
	assert.False(t, resp.Success)
	assert.Equal(t, []string{"the result has 2 documents, but AppConfig/JSON data holds one"}, resp.ErrorMessages)
	assert.False(t, resp.HasNewMutations)
	assert.Empty(t, resp.ConfigData)
	assert.Equal(t, string(api.HashConfigDataSHA256(appJSON)), string(resp.DataHash))
	var resources api.ResourceList
	require.NoError(t, json.Unmarshal(resp.Outputs[api.OutputTypeResourceList], &resources))
	assert.Len(t, resources, 1)
}

// An AppConfig/YAML Unit may hold several documents, so the same function adds one to it.
func TestFunctionThatAddsADocumentToAnAppConfigYAMLUnitAddsIt(t *testing.T) {
	added, err := json.Marshal(api.ResourceList{{
		ResourceInfo: api.ResourceInfo{ResourceType: "OtherApp", ResourceName: "other", ResourceNameWithoutScope: "other"},
		ResourceBody: "configHub:\n  configName: other\n  configSchema: OtherApp\nx: 1\n",
	}})
	require.NoError(t, err)
	data := "configHub:\n  configName: app\n  configSchema: App\nport: 1\n"
	resp, err := NewStandardExecutor(nil, true).Invoke(context.Background(), &api.FunctionInvocationRequest{
		FunctionContext: api.FunctionContext{ToolchainType: workerapi.ToolchainAppConfigYAML},
		ConfigData:      data,
		FunctionInvocations: []api.FunctionInvocation{
			{FunctionName: "upsert-resource", Arguments: []api.FunctionArgument{
				{Value: string(added)}, {Value: "OtherApp"}, {Value: "other"}}},
		},
	})
	require.NoError(t, err)
	require.True(t, resp.Success, resp.ErrorMessages)
	assert.Equal(t, data+"---\nconfigHub:\n  configName: other\n  configSchema: OtherApp\nx: 1\n", string(resp.ConfigData))
}
