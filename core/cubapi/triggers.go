// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// AwaitingTriggersGate is the gate a Unit carries in ValidationErrors while the Triggers a
// change to it started have not finished. Until it is gone, the Unit's other validation is not
// yet that of its new configuration.
const AwaitingTriggersGate = "awaiting/triggers"

// DefaultTriggersTimeout is how long a command waits, by default, for the Triggers of the Units
// it wrote.
const DefaultTriggersTimeout = 2 * time.Minute

// DefaultAwaitRounds bounds how many times a wait starts again for Units written again after
// their Triggers finished (see [AwaitOptions.Rounds]).
const DefaultAwaitRounds = 10

// UnitAwaitingTriggers reports whether the Triggers of a change to the Unit are still running.
func UnitAwaitingTriggers(u *goclientnew.Unit) bool {
	_, awaiting := u.ValidationErrors[AwaitingTriggersGate]
	return awaiting
}

// WrittenUnit is a Unit a command wrote, whose Triggers it waits for.
type WrittenUnit struct {
	UnitID, SpaceID goclientnew.UUID
	// RevisionNum is the Revision the command left the Unit at: the one its write made, or for
	// a Unit it wrote only through a Link from it, the one it was at before. What the Unit holds
	// outstanding after the wait that this Revision did not is what was withheld on it after the
	// command, by the resolves the command set off ([AwaitedUnit.ConflictsSinceWrite]). 0 when
	// not known, which reads none.
	RevisionNum int64
	// BeforeRevisionNum is the Revision before the command's first write of the Unit, which
	// [AwaitOptions.CompareValidation] tells its findings against. 0 for a Unit the command
	// created: every finding on it is new.
	BeforeRevisionNum int64
}

// AwaitOptions says how [AwaitWrittenUnits] waits and what it reads after.
type AwaitOptions struct {
	// Deadline bounds the whole wait. Each Unit is read at least once, even after it.
	Deadline time.Time
	// Rounds bounds how many times the wait starts again for Units written again after their
	// Triggers finished, as when the resolve of a Link from one follows a change to the Unit it
	// is to. 0 waits once, and does not look for Units written again.
	Rounds int
	// Select is the fields of each Unit to read, comma-separated. Empty reads them all, as a
	// command displaying the Unit needs. It has to include what the options read: Conflicts and
	// HeadRevisionNum for ConflictsSinceWrite, ValidationErrors and ValidationWarnings for
	// CompareValidation.
	Select string
	// ConflictsSinceWrite reads, for each Unit written again after RevisionNum, what was
	// withheld on it since.
	ConflictsSinceWrite bool
	// CompareValidation reads the validation of each Unit's BeforeRevisionNum, to tell which of
	// its findings are new.
	CompareValidation bool
}

// AwaitedUnit is what [AwaitWrittenUnits] found of one Unit.
type AwaitedUnit struct {
	WrittenUnit
	// Unit is the Unit as the wait last read it; nil if it never could.
	Unit *goclientnew.Unit
	// ReadError is why the wait could not read the Unit, so whether its Triggers finished is
	// not known. What the command wrote is saved either way.
	ReadError error
	// TriggersPending is set when the Unit's Triggers had not finished when the wait ran out.
	// They go on running on the server.
	TriggersPending bool
	// ConflictsSinceWrite is what the Unit holds outstanding that its RevisionNum did not.
	ConflictsSinceWrite []goclientnew.MutationConflict
	// ConflictsSinceWriteError is why the Revision to tell them against could not be read.
	ConflictsSinceWriteError error
	// NewFindings are the gates of the Unit's ValidationErrors and ValidationWarnings that its
	// BeforeRevisionNum did not have, under CompareValidation; for a Unit the command created,
	// all of them. Nil when that Revision could not be read (CompareError).
	NewFindings map[string]bool
	// CompareError is why BeforeRevisionNum could not be read, under CompareValidation. Then
	// NewFindings is nil: whether each finding is new is not known.
	CompareError error
}

// AwaitResult is what [AwaitWrittenUnits] found.
type AwaitResult struct {
	// Units are the Units waited for, in the order given, each once.
	Units []AwaitedUnit
	// RecheckError is why the wait could not tell whether Units were written again after their
	// Triggers finished.
	RecheckError error
}

// awaitBatch bounds how many Units one read of the wait names, so the IN list of a fleet-wide
// write stays a reasonable request.
const awaitBatch = 100

// pollIntervalMax caps the interval between reads of Units whose Triggers have not finished.
const pollIntervalMax = 500 * time.Millisecond

// AwaitWrittenUnits waits until the Triggers of each Unit a command wrote have finished, or the
// deadline passes, and returns each Unit as it last read it, with what else opts asks for.
//
// A Unit can be written again once another's Triggers finish, as when the resolve of a Link from
// it follows a change to the Unit it is to, after the wait for it has passed. So, up to
// opts.Rounds times, the Units are waited for again until one listing of each Space, which reads
// every Unit at the same moment, finds none of them awaiting their Triggers.
//
// Nothing it finds is an error of the command: the write is saved, and the Triggers go on
// running on the server. What it could not read is recorded on the result.
func AwaitWrittenUnits(ctx context.Context, c *Client, units []WrittenUnit, opts AwaitOptions) AwaitResult {
	var res AwaitResult
	index := map[goclientnew.UUID]int{}
	for _, u := range units {
		if _, seen := index[u.UnitID]; seen {
			continue
		}
		index[u.UnitID] = len(res.Units)
		res.Units = append(res.Units, AwaitedUnit{WrittenUnit: u})
	}
	awaiting := make([]*AwaitedUnit, len(res.Units))
	for i := range res.Units {
		awaiting[i] = &res.Units[i]
	}
	for round := 0; len(awaiting) > 0; round++ {
		// Past the last round, or the deadline, the Units still awaiting are read once more, so
		// each is judged by its state rather than by an earlier read.
		readOnce := (opts.Rounds > 0 && round == opts.Rounds) || !time.Now().Before(opts.Deadline)
		pollUnits(ctx, c, awaiting, opts, readOnce)
		if readOnce || opts.Rounds == 0 {
			break
		}
		again, err := unitsAwaitingAgain(ctx, c, res.Units)
		if err != nil {
			res.RecheckError = err
			break
		}
		awaiting = awaiting[:0]
		for _, id := range again {
			awaiting = append(awaiting, &res.Units[index[id]])
		}
	}
	for i := range res.Units {
		au := &res.Units[i]
		au.TriggersPending = au.Unit != nil && au.ReadError == nil && UnitAwaitingTriggers(au.Unit)
	}
	if opts.ConflictsSinceWrite {
		for i := range res.Units {
			readConflictsSinceWrite(ctx, c, &res.Units[i])
		}
	}
	if opts.CompareValidation {
		compareValidation(ctx, c, res.Units)
	}
	return res
}

// pollUnits reads the Units until none of them awaits its Triggers or the deadline passes, or,
// on the last round, once. A Unit that cannot be read keeps what was read of it before, and is
// read no more.
func pollUnits(ctx context.Context, c *Client, units []*AwaitedUnit, opts AwaitOptions, once bool) {
	pending := units
	interval := 25 * time.Millisecond
	for len(pending) > 0 {
		var still []*AwaitedUnit
		for start := 0; start < len(pending); start += awaitBatch {
			batch := pending[start:min(start+awaitBatch, len(pending))]
			ids := make([]goclientnew.UUID, len(batch))
			for i, au := range batch {
				ids[i] = au.UnitID
			}
			read, err := ListUnits(ctx, c, Where{}.In("UnitID", ids), ListOpts{Select: opts.Select, IncludeHidden: "*"})
			byID := map[goclientnew.UUID]*goclientnew.Unit{}
			for _, eu := range read {
				if eu != nil && eu.Unit != nil {
					byID[eu.Unit.UnitID] = eu.Unit
				}
			}
			for _, au := range batch {
				u, ok := byID[au.UnitID]
				switch {
				case err != nil:
					au.ReadError = err
				case !ok:
					au.ReadError = fmt.Errorf("unit %s was not found", au.UnitID)
				default:
					au.Unit, au.ReadError = u, nil
					if UnitAwaitingTriggers(u) {
						still = append(still, au)
					}
				}
			}
		}
		pending = still
		if once || len(pending) == 0 || !time.Now().Before(opts.Deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(min(interval, time.Until(opts.Deadline))):
		}
		interval = min(2*interval, pollIntervalMax)
	}
}

// unitsAwaitingAgain lists, in one listing per Space, which of the Units are awaiting their
// Triggers.
func unitsAwaitingAgain(ctx context.Context, c *Client, units []AwaitedUnit) ([]goclientnew.UUID, error) {
	bySpace := map[goclientnew.UUID]map[goclientnew.UUID]bool{}
	var spaces []goclientnew.UUID
	for _, u := range units {
		if bySpace[u.SpaceID] == nil {
			bySpace[u.SpaceID] = map[goclientnew.UUID]bool{}
			spaces = append(spaces, u.SpaceID)
		}
		bySpace[u.SpaceID][u.UnitID] = true
	}
	var awaiting []goclientnew.UUID
	for _, spaceID := range spaces {
		listed, err := ListUnits(ctx, c, Where{}.SpaceID(spaceID).And("ValidationErrors.awaiting/triggers = true"),
			ListOpts{Select: "UnitID,SpaceID", IncludeHidden: "*"})
		if err != nil {
			return nil, err
		}
		for _, eu := range listed {
			if eu != nil && eu.Unit != nil && bySpace[spaceID][eu.Unit.UnitID] {
				awaiting = append(awaiting, eu.Unit.UnitID)
			}
		}
	}
	return awaiting, nil
}

// readConflictsSinceWrite records the conflicts the Unit holds that the Revision the command
// left it at did not: what was withheld on it since, by the resolves of its Links the command
// set off. A Unit's Conflicts is everything outstanding, so what was already outstanding at the
// command's Revision is earlier work, not the command's.
func readConflictsSinceWrite(ctx context.Context, c *Client, au *AwaitedUnit) {
	u := au.Unit
	if au.RevisionNum == 0 || u == nil || u.HeadRevisionNum <= au.RevisionNum || u.Conflicts == nil || len(*u.Conflicts) == 0 {
		return
	}
	before, err := revisionConflicts(ctx, c, u.SpaceID, u.UnitID, au.RevisionNum)
	if err != nil {
		au.ConflictsSinceWriteError = err
		return
	}
	au.ConflictsSinceWrite = newConflicts(*u.Conflicts, before)
}

// revisionConflicts is what was outstanding on a Unit as of one of its Revisions.
func revisionConflicts(ctx context.Context, c *Client, spaceID, unitID goclientnew.UUID, revisionNum int64) ([]goclientnew.MutationConflict, error) {
	where := fmt.Sprintf("RevisionNum = %d", revisionNum)
	sel := "RevisionNum,Conflicts"
	res, err := c.API.ListExtendedRevisionsWithResponse(ctx, spaceID, unitID, &goclientnew.ListExtendedRevisionsParams{Where: &where, Select: &sel})
	if IsAPIError(err, res) {
		return nil, InterpretErrorGeneric(err, res)
	}
	if res.JSON200 == nil || len(*res.JSON200) == 0 || (*res.JSON200)[0].Revision == nil {
		return nil, fmt.Errorf("no revision %d", revisionNum)
	}
	if conflicts := (*res.JSON200)[0].Revision.Conflicts; conflicts != nil {
		return *conflicts, nil
	}
	return nil, nil
}

// newConflicts is the conflicts in now that were not in before. A conflict that took the place of
// an earlier one about the same path differs from it, and is new.
func newConflicts(now, before []goclientnew.MutationConflict) []goclientnew.MutationConflict {
	seen := make(map[string]bool, len(before))
	for i := range before {
		seen[conflictKey(&before[i])] = true
	}
	var added []goclientnew.MutationConflict
	for i := range now {
		if !seen[conflictKey(&now[i])] {
			added = append(added, now[i])
		}
	}
	return added
}

// conflictKey identifies a conflict by its whole content. One that cannot be encoded is keyed by
// its address, which matches nothing else, so it is reported rather than hidden.
func conflictKey(conflict *goclientnew.MutationConflict) string {
	key, err := json.Marshal(conflict)
	if err != nil {
		return fmt.Sprintf("%p", conflict)
	}
	return string(key)
}

// compareValidation records, for each Unit read, which of its findings its BeforeRevisionNum did
// not have.
func compareValidation(ctx context.Context, c *Client, units []AwaitedUnit) {
	before := map[goclientnew.UUID]int64{}
	for _, au := range units {
		if au.Unit != nil && au.BeforeRevisionNum > 0 {
			before[au.UnitID] = au.BeforeRevisionNum
		}
	}
	revisions, err := revisionValidation(ctx, c, before)
	for i := range units {
		au := &units[i]
		if au.Unit == nil {
			continue
		}
		prev, hadPrev := revisions[au.UnitID]
		if au.BeforeRevisionNum > 0 && !hadPrev {
			au.CompareError = err
			if au.CompareError == nil {
				au.CompareError = fmt.Errorf("no revision %d", au.BeforeRevisionNum)
			}
			continue
		}
		au.NewFindings = map[string]bool{}
		for _, gates := range []map[string]bool{au.Unit.ValidationErrors, au.Unit.ValidationWarnings} {
			for gate, failed := range gates {
				if !failed || gate == AwaitingTriggersGate {
					continue
				}
				if !hadPrev || !(prev.ValidationErrors[gate] || prev.ValidationWarnings[gate]) {
					au.NewFindings[gate] = true
				}
			}
		}
	}
}

// revisionValidation reads the validation of one Revision of each Unit given, by number, and
// returns the Revisions by UnitID. A Revision it cannot find is left out.
func revisionValidation(ctx context.Context, c *Client, revisions map[goclientnew.UUID]int64) (map[goclientnew.UUID]*goclientnew.Revision, error) {
	// The filter language has no OR, so the Units are asked for in one read per Revision number,
	// which a write that made one Revision of each Unit has only a few of.
	byNum := map[int64][]goclientnew.UUID{}
	for unitID, num := range revisions {
		byNum[num] = append(byNum[num], unitID)
	}
	out := map[goclientnew.UUID]*goclientnew.Revision{}
	for num, ids := range byNum {
		for start := 0; start < len(ids); start += awaitBatch {
			batch := ids[start:min(start+awaitBatch, len(ids))]
			where := Where{}.In("UnitID", batch).And(fmt.Sprintf("RevisionNum = %d", num))
			read, err := ListRevisions(ctx, c, where, ListOpts{
				Select: "UnitID,RevisionNum,ValidationErrors,ValidationWarnings",
				Limit:  len(batch),
			})
			if err != nil {
				return out, fmt.Errorf("read the revisions before the change: %w", err)
			}
			for _, er := range read {
				if er != nil && er.Revision != nil {
					out[er.Revision.UnitID] = er.Revision
				}
			}
		}
	}
	return out, nil
}
