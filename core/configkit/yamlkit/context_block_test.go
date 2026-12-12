// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package yamlkit

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/third_party/gaby"
)

// prefixContextProvider keeps its context values under keys with a prefix, as Kubernetes keeps
// them in annotations, rather than in a block of their own.
type prefixContextProvider struct{ *testResourceProvider }

func (prefixContextProvider) ContextPath(field string) string { return "metadata.ctx-" + field }

func TestDeleteContextBlock(t *testing.T) {
	assert.Equal(t, "metadata", ContextBlockPath(testProvider))

	docs, err := gaby.ParseAll([]byte("metadata:\n  configName: app\nport: 8080\n---\nport: 9090\n"))
	require.NoError(t, err)
	deleted, err := DeleteContextBlock(docs, testProvider)
	require.NoError(t, err)
	assert.True(t, deleted)
	assert.Equal(t, "port: 8080\n---\nport: 9090\n", docs.String())

	deleted, err = DeleteContextBlock(docs, testProvider)
	require.NoError(t, err)
	assert.False(t, deleted, "a document without the block is left as it is")

	prefixed := prefixContextProvider{testProvider}
	assert.Equal(t, "", ContextBlockPath(prefixed), "context values under a key prefix are not a block")
	docs, err = gaby.ParseAll([]byte("metadata:\n  name: app\n"))
	require.NoError(t, err)
	deleted, err = DeleteContextBlock(docs, prefixed)
	require.NoError(t, err)
	assert.False(t, deleted)
	assert.Equal(t, "metadata:\n  name: app\n", docs.String())
}
