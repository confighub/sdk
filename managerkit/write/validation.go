// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package write

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/confighub/sdk/cliutil"
	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// Validation is what the validating Triggers of a Unit found on its configuration after a
// write changed it. A Trigger in Warn mode does not stop a Release, so a finding a write added
// goes out unless it is read here.
type Validation struct {
	// Errors are the checks that failed and block a Release of the Unit, by gate name
	// (<space>/<trigger>/<function>).
	Errors []Finding `json:"errors,omitempty"`
	// Warnings are the checks that failed and do not block a Release.
	Warnings []Finding `json:"warnings,omitempty"`
	// TriggersPending is set when the Unit's Triggers had not finished when the wait for them ran
	// out. They go on running on the server, so Errors and Warnings may not be all they find.
	TriggersPending bool `json:"triggersPending,omitempty"`
}

// Finding is one failed check of a Unit.
type Finding struct {
	Gate string `json:"gate"`
	// New is true when the Revision before the write did not have the finding, so the write
	// most likely added it: the Unit is new, or the check passed on what the Unit held before.
	// False means it was there before, and the write did not fix it. Null means it is not
	// known, because the Revision before could not be read (see Report.ValidationUnread).
	New *bool `json:"new"`
	// Details are what the check said about what failed.
	Details []string `json:"details,omitempty"`
}

// HasFindings reports whether the Unit has any failed check or Triggers still running.
func (v *Validation) HasFindings() bool {
	return v != nil && (len(v.Errors) > 0 || len(v.Warnings) > 0 || v.TriggersPending)
}

// AwaitValidation waits, up to timeout, for the Triggers of each Unit the report's write changed
// to finish, as cub's own writes do, including for Units written again by the Link resolves the
// write set off. It then records on each outcome what the Triggers found, each finding marked
// new where the Revision before the write did not have it, and what was withheld on the Unit
// after the write, by those resolves. A dry run, and a Unit the write did not change, get none.
// What it could not read is recorded in rep.ValidationUnread rather than returned: the write is
// saved whether or not its validation can be read.
func AwaitValidation(ctx context.Context, c *cubapi.Client, rep *Report, timeout time.Duration) {
	if c == nil || rep.DryRun {
		return
	}
	var written []cubapi.WrittenUnit
	for _, o := range rep.Outcomes {
		if !o.Mutated || !o.succeeded || o.unitID == (goclientnew.UUID{}) {
			continue
		}
		before := int64(0)
		if o.firstRevision > 1 {
			before = o.firstRevision - 1
		}
		written = append(written, cubapi.WrittenUnit{
			UnitID: o.unitID, SpaceID: o.spaceID, RevisionNum: o.lastRevision, BeforeRevisionNum: before,
		})
	}
	if len(written) == 0 {
		return
	}
	res := cubapi.AwaitWrittenUnits(ctx, c, written, cubapi.AwaitOptions{
		Deadline:            time.Now().Add(timeout),
		Rounds:              cubapi.DefaultAwaitRounds,
		Select:              unitValidationFields,
		ConflictsSinceWrite: true,
		CompareValidation:   true,
	})
	labels := map[goclientnew.UUID]string{}
	for _, o := range rep.Outcomes {
		labels[o.unitID] = unitLabel(o)
	}
	// Each read that failed is named, since each leaves a different thing not known.
	if res.RecheckError != nil {
		rep.ValidationUnread = append(rep.ValidationUnread, fmt.Sprintf(
			"could not tell whether the Units were written again after their Triggers finished: %v", res.RecheckError))
	}
	awaited := map[goclientnew.UUID]cubapi.AwaitedUnit{}
	for _, au := range res.Units {
		awaited[au.UnitID] = au
		label := labels[au.UnitID]
		if au.ReadError != nil {
			rep.ValidationUnread = append(rep.ValidationUnread, fmt.Sprintf(
				"could not read %s after the write, so whether its Triggers finished, and what they found, is not known: %v", label, au.ReadError))
		}
		if au.ConflictsSinceWriteError != nil {
			rep.ValidationUnread = append(rep.ValidationUnread, fmt.Sprintf(
				"could not read revision %d of %s, so what was withheld on it after the write is not known: %v", au.RevisionNum, label, au.ConflictsSinceWriteError))
		}
		if au.CompareError != nil {
			rep.ValidationUnread = append(rep.ValidationUnread, fmt.Sprintf(
				"could not read revision %d of %s, so which of its findings are new is not known: %v", au.BeforeRevisionNum, label, au.CompareError))
		}
	}
	for i := range rep.Outcomes {
		o := &rep.Outcomes[i]
		au, ok := awaited[o.unitID]
		if !ok || au.Unit == nil {
			continue
		}
		// NewFindings is nil only when the Revision before could not be read: then whether a
		// finding is new is not known. A Unit the write created has every finding in it.
		isNew := func(gate string) *bool {
			if au.NewFindings == nil {
				return nil
			}
			v := au.NewFindings[gate]
			return &v
		}
		o.Validation = &Validation{
			TriggersPending: au.TriggersPending,
			Errors:          findings(au.Unit.ValidationErrors, au.Unit.ValidationResults, isNew),
			Warnings:        findings(au.Unit.ValidationWarnings, au.Unit.ValidationResults, isNew),
		}
		o.WithheldAfterWrite = au.ConflictsSinceWrite
	}
}

// unitValidationFields are what AwaitValidation reads of each Unit: whether its Triggers
// finished, what they found, and what is outstanding on it, without its configuration data.
const unitValidationFields = "UnitID,SpaceID,Slug,HeadRevisionNum,ValidationErrors,ValidationWarnings,ValidationResults,Conflicts"

// unitLabel names an outcome's Unit as space/unit.
func unitLabel(o Outcome) string {
	if o.Space != "" {
		return o.Space + "/" + o.Unit
	}
	return o.Unit
}

// findings are the failed gates of one kind, sorted, with what their results say.
func findings(gates map[string]bool, results map[string]goclientnew.ValidationResultList, isNew func(string) *bool) []Finding {
	var out []Finding
	for gate, failed := range gates {
		if !failed || gate == cubapi.AwaitingTriggersGate {
			continue
		}
		out = append(out, Finding{Gate: gate, New: isNew(gate), Details: resultDetails(results[gate])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Gate < out[j].Gate })
	return out
}

// resultDetails are what the failed results of a gate say: each issue, as "<id>: <message>", and
// each detail line.
func resultDetails(results goclientnew.ValidationResultList) []string {
	var details []string
	for _, r := range results {
		if r.Passed {
			continue
		}
		for _, issue := range r.Issues {
			switch {
			case issue.Identifier != "" && issue.Message != "":
				details = append(details, issue.Identifier+": "+issue.Message)
			case issue.Message != "":
				details = append(details, issue.Message)
			case issue.Identifier != "":
				details = append(details, issue.Identifier)
			}
		}
		details = append(details, r.Details...)
	}
	return details
}

// WriteValidation writes, per Unit the write changed, what its Triggers found after it: the new
// findings first, since those are the write's to fix before releasing it.
func WriteValidation(w io.Writer, rep Report) {
	for _, o := range rep.Outcomes {
		if !o.Validation.HasFindings() {
			continue
		}
		cliutil.Fprintln(w, fmt.Sprintf("\nValidation of %s after the change:", unitLabel(o)))
		var lines []string
		add := func(kind string, fs []Finding, state string) {
			for _, f := range fs {
				if findingState(f) != state {
					continue
				}
				line := fmt.Sprintf("  %s (%s): %s", kind, state, f.Gate)
				if len(f.Details) > 0 {
					line += "\n      " + strings.Join(f.Details, "\n      ")
				}
				lines = append(lines, line)
			}
		}
		for _, state := range []string{stateNew, stateUnknown, stateBefore} {
			add("Error", o.Validation.Errors, state)
			add("Warning", o.Validation.Warnings, state)
		}
		for _, line := range lines {
			cliutil.Fprintln(w, line)
		}
		if o.Validation.TriggersPending {
			cliutil.Fprintln(w, "  Triggers still running: what they find is on the Unit when they finish ('cub unit get --space "+
				cliutil.Dash(o.Space)+" "+o.Unit+"').")
		}
	}
	writeWithheldAfterWrite(w, rep)
	if len(rep.ValidationUnread) > 0 {
		cliutil.Fprintln(w, "\nNot everything after the write could be read; the write is saved:")
		for _, why := range rep.ValidationUnread {
			cliutil.Fprintln(w, "  - "+why)
		}
	}
}

// How the report says whether a finding is new.
const (
	stateNew     = "new"
	stateUnknown = "new or there before: not known"
	stateBefore  = "was there before"
)

func findingState(f Finding) string {
	switch {
	case f.New == nil:
		return stateUnknown
	case *f.New:
		return stateNew
	default:
		return stateBefore
	}
}

// writeWithheldAfterWrite writes, per Unit, what was withheld on it after the write, by the
// resolves of its Links the write set off, as cub's own writes report it.
func writeWithheldAfterWrite(w io.Writer, rep Report) {
	for _, o := range rep.Outcomes {
		if len(o.WithheldAfterWrite) == 0 {
			continue
		}
		cliutil.Fprintln(w, fmt.Sprintf("\nAfter the write, %d change(s) withheld on %s:", len(o.WithheldAfterWrite), unitLabel(o)))
		writeConflictTable(w, o.WithheldAfterWrite)
		cliutil.Fprintln(w, fmt.Sprintf("See them with 'cub unit conflicts --space %s %s'.", cliutil.Dash(o.Space), o.Unit))
	}
}
