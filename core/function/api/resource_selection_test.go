// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package api_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/function/api"
)

// A request recording something about one resource is refused when its selector matches several,
// and is told what would tell them apart: for a whole name, only the type can.
func TestOneSelectedResource(t *testing.T) {
	deployment := api.ResourceInfo{ResourceType: "apps/v1/Deployment", ResourceName: "flux-system/podinfo"}
	service := api.ResourceInfo{ResourceType: "v1/Service", ResourceName: "flux-system/podinfo"}

	resource, err := api.OneSelectedResource(api.ResourceInfo{ResourceName: "flux-system/podinfo"},
		[]api.ResourceInfo{deployment})
	require.NoError(t, err)
	assert.Equal(t, deployment, resource)

	_, err = api.OneSelectedResource(api.ResourceInfo{ResourceName: "flux-system/podinfo"},
		[]api.ResourceInfo{deployment, service})
	assert.ErrorContains(t, err, "matches 2 resources")
	assert.ErrorContains(t, err, "; give its type")
	assert.NotContains(t, err.Error(), "whole name")

	_, err = api.OneSelectedResource(api.ResourceInfo{ResourceNameWithoutScope: "podinfo"},
		[]api.ResourceInfo{deployment, service})
	assert.ErrorContains(t, err, "name one by its whole name, or give its type")

	_, err = api.OneSelectedResource(api.ResourceInfo{ResourceNameWithoutScope: "podinfo"}, nil)
	assert.ErrorIs(t, err, api.ErrNoSelectedResource)
	assert.ErrorContains(t, err, "the unit has no resource podinfo")
}
