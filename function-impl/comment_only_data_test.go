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

// A file that holds only a comment is still a document a function can add a value to, keeping the
// comment.
func TestSettingAValueInAFileOfCommentsAlone(t *testing.T) {
	for _, tc := range []struct {
		toolchain workerapi.ToolchainType
		data      string
		path      string
		want      string
	}{
		{workerapi.ToolchainAppConfigINI, "; c\n", "main.key", "[main]\nkey = v\n\n# c"},
		{workerapi.ToolchainAppConfigTOML, "# c\n", "key", "key = \"v\"\n# c\n"},
		{workerapi.ToolchainAppConfigProperties, "# c\n", "key", "key=v\n\n# c"},
		{workerapi.ToolchainAppConfigEnv, "# c\n", "KEY", "KEY=v\n\n# c"},
	} {
		t.Run(string(tc.toolchain), func(t *testing.T) {
			resp, err := NewStandardExecutor(nil, true).Invoke(context.Background(), &api.FunctionInvocationRequest{
				FunctionContext: api.FunctionContext{ToolchainType: tc.toolchain},
				ConfigData:      tc.data,
				FunctionInvocations: []api.FunctionInvocation{{
					FunctionName: "set-string-path",
					Arguments:    []api.FunctionArgument{{Value: "NoSchema"}, {Value: tc.path}, {Value: "v"}},
				}},
			})
			require.NoError(t, err)
			require.True(t, resp.Success, resp.ErrorMessages)
			assert.Equal(t, tc.want, string(resp.ConfigData))
		})
	}
}
