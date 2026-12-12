// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package configmaps

import (
	"testing"

	api "github.com/confighub/sdk/core/function/api"
)

// Each Trigger is cleared for the guards it states, or it could not rewrite what it wrote.
func TestTriggersAreClearedForTheirOwnGuards(t *testing.T) {
	for _, trigger := range Triggers() {
		if err := api.CheckGuardStampCleared(trigger.Guards, trigger.Clearance); err != nil {
			t.Errorf("%s: %v", trigger.Slug, err)
		}
	}
}

// An Insert Link is cleared for the guard it states on the data key, which its next write needs.
func TestInsertLinkIsClearedForItsOwnGuard(t *testing.T) {
	if err := api.CheckGuardStampCleared(InsertGuards(), InsertClearance(nil)); err != nil {
		t.Error(err)
	}
	if got := DataKeyPath("app.properties"); got != "data.app~1properties" {
		t.Errorf("DataKeyPath escapes the key's dots as %q", got)
	}
}

// Prune removes renderings the Upsert Link that rendered them guards with Link=Upsert.
func TestPruneIsClearedForTheRenderingsLinkGuard(t *testing.T) {
	if admitted, _ := Prune.Clearance.Admits(map[string]string{api.GuardKeyLink: "Upsert"}); !admitted {
		t.Errorf("Prune's clearance %v does not admit Link=Upsert", Prune.Clearance)
	}
}
