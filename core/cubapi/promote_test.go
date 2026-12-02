// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

func failedGate(variant, prerequisite, reason, message string) goclientnew.PromoteGateResult {
	return goclientnew.PromoteGateResult{
		Prerequisite: prerequisite,
		SpaceID:      uuid.NewSHA1(uuid.Nil, []byte(variant)),
		SpaceSlug:    variant,
		Variant:      variant,
		Reason:       reason,
		Message:      message,
	}
}

func TestPromoteRefusedErrorGroupsVariantsByReason(t *testing.T) {
	var gates []goclientnew.PromoteGateResult
	for _, variant := range []string{
		"storefront/us-east-dev1", "storefront/eu-west-dev1",
		"catalog-api/us-east-dev1", "catalog-api/eu-west-dev1",
		"checkout/us-east-dev1", "checkout/eu-west-dev1",
	} {
		gates = append(gates,
			goclientnew.PromoteGateResult{Prerequisite: "Promoted", Satisfied: true, Variant: variant},
			failedGate(variant, "Released", "NotReleased",
				"unable to promote to stage 'prod', Variant '"+variant+"' has taken change order 'co' but has not released it"),
			failedGate(variant, "Healthy", "NoRelease",
				"Variant '"+variant+"' has not published a release carrying change order 'co'"))
	}
	err := &PromoteRefusedError{Result: &goclientnew.PromoteResult{Stages: []goclientnew.PromoteStageResult{
		{Name: "prod", PreviousStage: "dev", Gates: gates},
	}}}
	assert.Equal(t, `unable to promote to stage 'prod': 6 variants in dev have taken the change order but have not released it:
  storefront/us-east-dev1, storefront/eu-west-dev1
  catalog-api/us-east-dev1, catalog-api/eu-west-dev1
  checkout/us-east-dev1, checkout/eu-west-dev1`, err.Error())
}

func TestPromoteRefusedErrorListsEachReason(t *testing.T) {
	err := &PromoteRefusedError{Result: &goclientnew.PromoteResult{Stages: []goclientnew.PromoteStageResult{
		{Name: "prod", PreviousStage: "staging", Gates: []goclientnew.PromoteGateResult{
			failedGate("web/staging-a", "Healthy", "Unhealthy", "Variant 'web/staging-a' release 3 is not healthy (Degraded)"),
			failedGate("web/staging-b", "Healthy", "NoRelease",
				"Variant 'web/staging-b' has not published a release carrying change order 'co'"),
			failedGate("staging-c", "Promoted", "NotPromoted",
				"unable to promote to stage 'prod', Variant 'staging-c' has not taken change order 'co'"),
		}},
	}}}
	assert.Equal(t, `unable to promote to stage 'prod':
  Variant 'web/staging-a' release 3 is not healthy (Degraded)
  Variant 'web/staging-b' in staging has not published a release carrying the change order
  Variant 'staging-c' in staging has not taken the change order`, err.Error())
}

func TestPromoteRefusedErrorFromServerWithoutVariant(t *testing.T) {
	gate := failedGate("", "Promoted", "NotPromoted", "unable to promote to stage 'dev', Variant 'base' has not taken change order 'co'")
	gate.SpaceSlug = "base"
	err := &PromoteRefusedError{Result: &goclientnew.PromoteResult{Stages: []goclientnew.PromoteStageResult{
		{Name: "dev", Gates: []goclientnew.PromoteGateResult{gate}},
	}}}
	assert.Equal(t, "unable to promote to stage 'dev': Variant 'base' has not taken the change order", err.Error())
}
