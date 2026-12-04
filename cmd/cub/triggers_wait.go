// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"strings"
	"time"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

// DefaultTriggersTimeoutDuration is how long a command waits, by default, for the Triggers of the
// Units it wrote.
const DefaultTriggersTimeoutDuration = 2 * time.Minute

var (
	// triggersTimeout bounds the whole of a command's wait for Triggers, however many Units it
	// wrote, from when it starts waiting.
	triggersTimeout = DefaultTriggersTimeoutDuration
	// failOnTimeout makes a command whose wait ran out exit exitTriggersPending rather than 0.
	failOnTimeout bool

	triggersDeadline time.Time
	// unitsWithTriggersPending names, as space/unit, the Units whose Triggers had not finished
	// when the wait ran out, in the order found.
	unitsWithTriggersPending []string
	// unitsUnreadForTriggers names the Units the wait could not read, so whether their Triggers
	// finished is not known.
	unitsUnreadForTriggers []string
	triggersPendingNoted   = map[uuid.UUID]bool{}
	waitSpaceSlugs         = map[uuid.UUID]string{}
)

// pollIntervalMax caps the interval between reads of a Unit whose Triggers have not finished.
const pollIntervalMax = 500 * time.Millisecond

// enableTriggersTimeoutFlags adds the flags that bound a command's wait for the Triggers of the
// Units it writes.
func enableTriggersTimeoutFlags(cmd *cobra.Command) {
	cmd.Flags().DurationVar(&triggersTimeout, "timeout", DefaultTriggersTimeoutDuration,
		"how long to wait for the Triggers of the units the command writes, as a duration such as 30s or 2m. "+
			"The changes are saved whether or not the Triggers finish in time; when they do not, the command names the units and exits 0, unless --fail-on-timeout")
	cmd.Flags().BoolVar(&failOnTimeout, "fail-on-timeout", false,
		fmt.Sprintf("exit with status %d rather than 0 when the wait for Triggers runs out before they finish, or cannot read a unit to tell. "+
			"The changes are saved either way, so do not make them again", exitTriggersPending))
}

// printAwaitingTriggers says that the command is waiting for the triggers of the units it wrote.
// Every command that waits says it through here, so that none of them adds it to output a
// program parses.
func printAwaitingTriggers() {
	if showProgress() {
		tprintRaw("Awaiting triggers...")
	}
}

func triggersWaitDeadline() time.Time {
	if triggersDeadline.IsZero() {
		triggersDeadline = time.Now().Add(triggersTimeout)
	}
	return triggersDeadline
}

func unitAwaitingTriggers(unit *goclientnew.Unit) bool {
	_, awaiting := unit.ValidationErrors["awaiting/triggers"]
	return awaiting
}

// waitSpaceSlug is a Space's slug, or its ID when it cannot be read.
func waitSpaceSlug(spaceID uuid.UUID) string {
	spaceSlug, ok := waitSpaceSlugs[spaceID]
	if !ok {
		spaceSlug = changeorderSpaceSlug(spaceID)
		waitSpaceSlugs[spaceID] = spaceSlug
	}
	return spaceSlug
}

// qualifiedUnitName is a Unit's name as messages give it, space/unit.
func qualifiedUnitName(unit *goclientnew.Unit) string {
	return prefixedSlug(waitSpaceSlug(unit.SpaceID), unit.Slug)
}

// awaitTriggersRemoval waits for the Triggers of a Unit the command wrote to finish, and returns
// the Unit as it last read it, for the command to display.
//
// Nothing the wait finds fails the command: the write the command was asked for is saved, and
// the Triggers go on running on the server. A Unit whose Triggers have not finished when the
// command's wait runs out, or that the wait cannot read, is noted (notePendingTriggers,
// noteUnreadUnit), and the command goes on to report what it did.
func awaitTriggersRemoval(unit *goclientnew.Unit) *goclientnew.Unit {
	deadline := triggersWaitDeadline()
	interval := 25 * time.Millisecond
	read := false
	for unitAwaitingTriggers(unit) {
		// The Unit is read at least once, so that one the command wrote after its wait had run
		// out is judged by its state rather than by what the write returned.
		if read && !time.Now().Before(deadline) {
			notePendingTriggers(unit)
			return unit
		}
		if remaining := time.Until(deadline); remaining > 0 {
			time.Sleep(min(interval, remaining))
		}
		interval = min(2*interval, pollIntervalMax)
		resolved, err := resolveUnit(unit.UnitID.String(), unit.SpaceID.String(), "*")
		if err != nil {
			noteUnreadUnit(unit.UnitID, qualifiedUnitName(unit), err)
			return unit
		}
		unit, read = resolved.Unit, true
	}
	if len(unit.ValidationErrors) > 0 && showProgress() {
		tprint("Unit %s (%s) has validation errors: %s", qualifiedUnitName(unit), unit.UnitID.String(), validationErrorsToString(unit.ValidationErrors))
	}
	if len(unit.ValidationWarnings) > 0 && showProgress() {
		tprint("Unit %s (%s) has validation warnings: %s", qualifiedUnitName(unit), unit.UnitID.String(), validationErrorsToString(unit.ValidationWarnings))
	}
	return unit
}

// notePendingTriggers records a Unit whose Triggers had not finished when the wait ran out, and
// says so on stderr, where it reaches a person whether or not a program reads stdout.
func notePendingTriggers(unit *goclientnew.Unit) {
	if triggersPendingNoted[unit.UnitID] {
		return
	}
	triggersPendingNoted[unit.UnitID] = true
	name := qualifiedUnitName(unit)
	unitsWithTriggersPending = append(unitsWithTriggersPending, name)
	if !quiet {
		tprintErr("Warning: unit %s was written (revision %d), but its Triggers had not finished after %s; they continue on the server",
			name, unit.HeadRevisionNum, triggersTimeout)
	}
}

// noteUnreadUnit records a Unit the wait could not read, and says so on stderr, as
// notePendingTriggers does: the command wrote it, and only whether its Triggers finished is not
// known.
func noteUnreadUnit(unitID uuid.UUID, name string, err error) {
	if triggersPendingNoted[unitID] {
		return
	}
	triggersPendingNoted[unitID] = true
	unitsUnreadForTriggers = append(unitsUnreadForTriggers, name)
	if !quiet {
		tprintErr("Warning: could not read unit %s to wait for its Triggers, so whether they finished is not known; what the command wrote is saved: %s",
			name, err)
	}
}

// triggersPendingError is how a command that did everything it was asked to ends under
// --fail-on-timeout when the Triggers of some of the Units it wrote had not finished, or the wait
// could not read some of them.
type triggersPendingError struct {
	pending []string
	unread  []string
	timeout time.Duration
}

func (e *triggersPendingError) Error() string {
	var parts []string
	if len(e.pending) > 0 {
		parts = append(parts, fmt.Sprintf("the Triggers of %d unit(s) had not finished after %s: %s",
			len(e.pending), e.timeout, strings.Join(e.pending, ", ")))
	}
	if len(e.unread) > 0 {
		parts = append(parts, fmt.Sprintf("%d unit(s) could not be read to wait for their Triggers: %s",
			len(e.unread), strings.Join(e.unread, ", ")))
	}
	return strings.Join(parts, "; ") + ". The changes are saved"
}

// pendingTriggersError is the error a command that succeeded fails with under --fail-on-timeout,
// or nil.
func pendingTriggersError() error {
	if !failOnTimeout || len(unitsWithTriggersPending)+len(unitsUnreadForTriggers) == 0 {
		return nil
	}
	return &triggersPendingError{pending: unitsWithTriggersPending, unread: unitsUnreadForTriggers, timeout: triggersTimeout}
}

// unitToAwait is a Unit a command wrote, whose Triggers it waits for.
type unitToAwait struct{ unitID, spaceID uuid.UUID }

// maxTriggerAwaitRounds bounds how many times awaitUnitsTriggers waits again for Units written
// again after their Triggers finished.
const maxTriggerAwaitRounds = 10

// awaitUnitsTriggers waits for the Triggers of the Units a command wrote to finish, one Unit at a
// time, and reports the validation errors and warnings they leave, so that what runs next, such as
// a publish, does not find a Unit still awaiting them. It returns each Unit it could read, as it
// last read it. Like awaitTriggersRemoval, it never fails the command.
//
// A Unit can be written again once another's Triggers finish, as when the resolve of a Link from
// it follows a change to the Unit it is to, after the wait for it has passed. So the Units are
// waited for again until one listing of each Space, which reads every Unit at the same moment,
// finds none of them awaiting their Triggers. Those still awaiting them when the wait runs out, or
// whose Triggers keep being re-run, are noted as pending.
func awaitUnitsTriggers(units []unitToAwait) map[uuid.UUID]*goclientnew.Unit {
	latest := map[uuid.UUID]*goclientnew.Unit{}
	if len(units) == 0 {
		return latest
	}
	printAwaitingTriggers()
	awaiting := units
	for rounds := 0; len(awaiting) > 0; rounds++ {
		last := rounds == maxTriggerAwaitRounds || !time.Now().Before(triggersWaitDeadline())
		for _, u := range awaiting {
			unitDetails, err := resolveUnit(u.unitID.String(), u.spaceID.String(), "*")
			if err != nil {
				noteUnreadUnit(u.unitID, prefixedSlug(waitSpaceSlug(u.spaceID), u.unitID.String()), err)
				continue
			}
			unit := unitDetails.Unit
			if last {
				if unitAwaitingTriggers(unit) {
					notePendingTriggers(unit)
				}
			} else {
				unit = awaitTriggersRemoval(unit)
			}
			latest[u.unitID] = unit
		}
		if last {
			break
		}
		var err error
		if awaiting, err = unitsAwaitingTriggers(units); err != nil {
			// Whether a Unit was written again, and its Triggers re-run, cannot be told.
			for _, u := range units {
				name := prefixedSlug(waitSpaceSlug(u.spaceID), u.unitID.String())
				if unit := latest[u.unitID]; unit != nil {
					name = qualifiedUnitName(unit)
				}
				noteUnreadUnit(u.unitID, name, err)
			}
			break
		}
	}
	return latest
}

// unitsAwaitingTriggers lists, in one listing per Space, which of the Units are awaiting their
// Triggers.
func unitsAwaitingTriggers(units []unitToAwait) ([]unitToAwait, error) {
	bySpace := map[uuid.UUID]map[uuid.UUID]bool{}
	var spaces []uuid.UUID
	for _, u := range units {
		if bySpace[u.spaceID] == nil {
			bySpace[u.spaceID] = map[uuid.UUID]bool{}
			spaces = append(spaces, u.spaceID)
		}
		bySpace[u.spaceID][u.unitID] = true
	}
	var awaiting []unitToAwait
	for _, spaceID := range spaces {
		listed, err := apiListUnits(spaceID.String(), "ValidationErrors.awaiting/triggers = true", "UnitID")
		if err != nil {
			return nil, err
		}
		for _, u := range listed {
			if bySpace[spaceID][u.UnitID] {
				awaiting = append(awaiting, unitToAwait{unitID: u.UnitID, spaceID: spaceID})
			}
		}
	}
	return awaiting, nil
}
