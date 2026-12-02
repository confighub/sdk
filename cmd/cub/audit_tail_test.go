// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
)

func auditEventForTailTest(occurredAt time.Time, slug string) *goclientnew.ExtendedAuditEvent {
	return &goclientnew.ExtendedAuditEvent{AuditEvent: &goclientnew.AuditEvent{
		AuditEventID: uuid.New(), OccurredAt: occurredAt, Origin: "API", Action: "Create",
		SubjectEntityType: "Space", SubjectSlug: slug, Outcome: "Succeeded",
	}}
}

// TestAuditTailPrintsEachEventOnce: an event a later poll returns again, because it is within the
// look-back window, is not printed again, and one the first poll returns, recorded before tail
// started, is never printed, whatever its time says on this machine's clock.
func TestAuditTailPrintsEachEventOnce(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tail := newAuditTail(start)
	before := auditEventForTailTest(start.Add(time.Second), "before")
	first := auditEventForTailTest(start.Add(2*time.Second), "first")
	second := auditEventForTailTest(start.Add(3*time.Second), "second")

	var out bytes.Buffer
	tail.print(&out, []*goclientnew.ExtendedAuditEvent{before}, start.Add(time.Second))
	tail.print(&out, []*goclientnew.ExtendedAuditEvent{before, first}, start.Add(3*time.Second))
	tail.print(&out, []*goclientnew.ExtendedAuditEvent{before, first, second}, start.Add(5*time.Second))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("printed %d lines, want 2:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], "\tfirst\t") || !strings.Contains(lines[1], "\tsecond\t") {
		t.Errorf("printed out of order or the wrong events:\n%s", out.String())
	}
	if !strings.Contains(lines[1], second.AuditEvent.AuditEventID.String()) {
		t.Errorf("the line does not name the event's ID: %s", lines[1])
	}
	if strings.Contains(out.String(), "before") {
		t.Errorf("printed an event recorded before tail started:\n%s", out.String())
	}
}

// TestAuditTailLooksBack: each poll asks again for the last minute behind the server's time at the
// last poll, for an event recorded earlier whose write committed later, and forgets what has left
// that window.
func TestAuditTailLooksBack(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tail := newAuditTail(start)
	if got, want := tail.where(cubapi.NewWhere("Outcome = 'Denied'")).String(),
		"Outcome = 'Denied' AND OccurredAt >= '2026-12-01T11:59:00Z'"; got != want {
		t.Errorf("first poll asks for %q, want %q", got, want)
	}

	old := auditEventForTailTest(start.Add(time.Second), "old")
	var out bytes.Buffer
	tail.print(&out, nil, start.Add(time.Second))
	tail.print(&out, []*goclientnew.ExtendedAuditEvent{old}, start.Add(2*time.Second))
	late := auditEventForTailTest(start.Add(2*time.Minute), "late")
	tail.print(&out, []*goclientnew.ExtendedAuditEvent{late}, start.Add(2*time.Minute))
	if _, kept := tail.printed[old.AuditEvent.AuditEventID]; kept {
		t.Error("an event that left the look-back window is still kept")
	}
	if _, kept := tail.printed[late.AuditEvent.AuditEventID]; !kept {
		t.Error("the newest event printed is not kept")
	}
	if got, want := tail.where(cubapi.NewWhere("")).String(), "OccurredAt >= '2026-12-01T12:01:00Z'"; got != want {
		t.Errorf("next poll asks for %q, want %q", got, want)
	}
}

// TestAuditTailWindowMovesWithNothingPrinted: when no event matches for a long time, each poll still
// asks for only the minute behind the server's time at the last poll, not for everything since tail
// started.
func TestAuditTailWindowMovesWithNothingPrinted(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tail := newAuditTail(start)
	var out bytes.Buffer
	tail.print(&out, nil, start)
	tail.print(&out, nil, start.Add(3*time.Hour))
	if got, want := tail.where(cubapi.NewWhere("")).String(), "OccurredAt >= '2026-12-01T14:59:00Z'"; got != want {
		t.Errorf("next poll asks for %q, want %q", got, want)
	}
	if out.Len() != 0 {
		t.Errorf("printed with no events:\n%s", out.String())
	}
}
