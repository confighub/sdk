// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package yamlkit

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/third_party/gaby"
)

func TestElementPathSegment(t *testing.T) {
	parsed, err := gaby.ParseAll([]byte("- name: a\n  value: x\n- value: y\n"))
	require.NoError(t, err)
	elements := parsed[0].Children()
	assert.Equal(t, "?name=a;@0", ElementPathSegment(elements, 0, []string{"name"}))
	assert.Equal(t, "1", ElementPathSegment(elements, 1, []string{"name"}), "an element without its merge keys")
	assert.True(t, strings.HasPrefix(ElementPathSegment(elements, 1, nil), "?~"), "a list without merge keys")
}
