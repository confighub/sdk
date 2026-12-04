// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"testing"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
)

// A promotion or demotion that failed exits 3 only when it wrote a Unit, so that a script reruns
// one that wrote nothing (1) and does not rerun one that wrote some of its Units. A Space that
// failed or was blocked before it was applied lists the Units it planned to write, which it did
// not write, and a dry run writes nothing.
func TestPromoteAndDemoteResultExitStatus(t *testing.T) {
	failure := &goclientnew.ResponseError{Message: "failed"}
	promoteUnit := func(action string, err *goclientnew.ResponseError) goclientnew.PromoteUnitResult {
		id := uuid.New()
		return goclientnew.PromoteUnitResult{Slug: action, Action: action, UnitID: &id, Error: err}
	}
	promoteSpace := func(action string, err *goclientnew.ResponseError, units ...goclientnew.PromoteUnitResult) goclientnew.PromoteSpaceResult {
		return goclientnew.PromoteSpaceResult{SpaceSlug: "prod", Action: action, Error: err, Units: units}
	}
	promotions := []struct {
		name   string
		result goclientnew.PromoteResult
		want   int
	}{
		{"a failed Space lists the Units it planned", goclientnew.PromoteResult{Spaces: []goclientnew.PromoteSpaceResult{
			promoteSpace(promoteSpaceActionFailed, failure, promoteUnit(promoteUnitActionUpgrade, nil)),
		}}, exitFailed},
		{"one Unit written and one failed", goclientnew.PromoteResult{Spaces: []goclientnew.PromoteSpaceResult{
			promoteSpace(promoteSpaceActionPromote, nil, promoteUnit(promoteUnitActionUpgrade, nil), promoteUnit(promoteUnitActionUpgrade, failure)),
		}}, exitPartial},
		{"the same, as a dry run", goclientnew.PromoteResult{DryRun: true, Spaces: []goclientnew.PromoteSpaceResult{
			promoteSpace(promoteSpaceActionPromote, nil, promoteUnit(promoteUnitActionUpgrade, nil), promoteUnit(promoteUnitActionUpgrade, failure)),
		}}, exitFailed},
		{"one Space written and another blocked", goclientnew.PromoteResult{Spaces: []goclientnew.PromoteSpaceResult{
			promoteSpace(promoteSpaceActionPromote, nil, promoteUnit(promoteUnitActionClone, nil)),
			promoteSpace(promoteSpaceActionBlocked, nil, promoteUnit(promoteUnitActionUpgrade, nil)),
		}}, exitPartial},
		{"only unchanged and skipped Units beside a failure", goclientnew.PromoteResult{Spaces: []goclientnew.PromoteSpaceResult{
			promoteSpace(promoteSpaceActionPromote, nil, promoteUnit(promoteUnitActionUnchanged, nil), promoteUnit(promoteUnitActionSkip, nil), promoteUnit(promoteUnitActionUpgrade, failure)),
		}}, exitFailed},
	}
	for _, tc := range promotions {
		t.Run("promote: "+tc.name, func(t *testing.T) {
			err := promoteResultError(&tc.result, false)
			if err == nil {
				t.Fatal("no error")
			}
			if got := exitStatusOf(err); got != tc.want {
				t.Errorf("exit status %d, want %d (%v)", got, tc.want, err)
			}
		})
	}

	demoteUnit := func(action string, err *goclientnew.ResponseError) goclientnew.DemoteUnitResult {
		return goclientnew.DemoteUnitResult{Slug: action, Action: action, UnitID: uuid.New(), Error: err}
	}
	demoteSpace := func(action string, err *goclientnew.ResponseError, units ...goclientnew.DemoteUnitResult) goclientnew.DemoteSpaceResult {
		return goclientnew.DemoteSpaceResult{SpaceSlug: "prod", Action: action, Error: err, Units: units}
	}
	demotions := []struct {
		name   string
		result goclientnew.DemoteResult
		want   int
	}{
		{"a failed Space lists the Units it planned", goclientnew.DemoteResult{Spaces: []goclientnew.DemoteSpaceResult{
			demoteSpace(demoteSpaceActionFailed, failure, demoteUnit(demoteUnitActionRestore, nil)),
		}}, exitFailed},
		{"one Unit restored and one failed", goclientnew.DemoteResult{Spaces: []goclientnew.DemoteSpaceResult{
			demoteSpace(demoteSpaceActionDemote, nil, demoteUnit(demoteUnitActionRestore, nil), demoteUnit(demoteUnitActionRestore, failure)),
		}}, exitPartial},
		{"one Unit marked and one failed", goclientnew.DemoteResult{Spaces: []goclientnew.DemoteSpaceResult{
			demoteSpace(demoteSpaceActionDemote, nil, demoteUnit(demoteUnitActionMark, nil), demoteUnit(demoteUnitActionRestore, failure)),
		}}, exitPartial},
		{"the same, as a dry run", goclientnew.DemoteResult{DryRun: true, Spaces: []goclientnew.DemoteSpaceResult{
			demoteSpace(demoteSpaceActionDemote, nil, demoteUnit(demoteUnitActionRestore, nil), demoteUnit(demoteUnitActionRestore, failure)),
		}}, exitFailed},
		{"only unchanged Units beside a failure", goclientnew.DemoteResult{Spaces: []goclientnew.DemoteSpaceResult{
			demoteSpace(demoteSpaceActionDemote, nil, demoteUnit(demoteUnitActionUnchanged, nil), demoteUnit(demoteUnitActionRestore, failure)),
		}}, exitFailed},
	}
	for _, tc := range demotions {
		t.Run("demote: "+tc.name, func(t *testing.T) {
			err := demoteResultError(&tc.result, false)
			if err == nil {
				t.Fatal("no error")
			}
			if got := exitStatusOf(err); got != tc.want {
				t.Errorf("exit status %d, want %d (%v)", got, tc.want, err)
			}
		})
	}
}
