// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
)

// captureStderr returns what fn printed to stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	output := make(chan string)
	go func() {
		var b bytes.Buffer
		_, _ = io.Copy(&b, r)
		output <- b.String()
	}()
	defer func() { os.Stderr = stderr }()
	fn()
	_ = w.Close()
	return <-output
}

// fakeTriggersServer serves the reads a wait for Triggers makes: Units, by resolve or by listing,
// and their Space. A Unit is awaiting its Triggers until settle says otherwise.
type fakeTriggersServer struct {
	mu     sync.Mutex
	space  goclientnew.Space
	units  map[uuid.UUID]*goclientnew.Unit
	settle func(unit *goclientnew.Unit, reads int) bool
	reads  map[uuid.UUID]int
	// failUnitReads makes every read of a Unit fail, as when the server cannot be reached.
	failUnitReads bool
	// revisionConflicts is what was outstanding on each Unit as of each of its Revisions.
	revisionConflicts map[uuid.UUID]map[int64]goclientnew.MutationConflictList
	revisionReads     int
}

func (f *fakeTriggersServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if strings.HasSuffix(r.URL.Path, "/space") {
		f.write(w, []goclientnew.ExtendedSpace{{Space: &f.space}})
		return
	}
	if f.failUnitReads {
		http.Error(w, `{"message":"unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	where := r.URL.Query().Get("where")
	if strings.HasSuffix(r.URL.Path, "/revision") {
		f.revisionReads++
		revisions := []goclientnew.ExtendedRevision{}
		for id, byNum := range f.revisionConflicts {
			if !strings.Contains(r.URL.Path, id.String()) {
				continue
			}
			for num, conflicts := range byNum {
				if where == fmt.Sprintf("RevisionNum = %d", num) {
					revisions = append(revisions, goclientnew.ExtendedRevision{
						Revision: &goclientnew.Revision{RevisionNum: num, Conflicts: &conflicts}})
				}
			}
		}
		f.write(w, revisions)
		return
	}
	listed := []goclientnew.ExtendedUnit{}
	for id, unit := range f.units {
		if strings.Contains(where, "awaiting/triggers") {
			if unitAwaitingTriggers(unit) {
				listed = append(listed, goclientnew.ExtendedUnit{Unit: unit, Space: &f.space})
			}
			continue
		}
		if !strings.Contains(where, id.String()) {
			continue
		}
		f.reads[id]++
		if f.settle(unit, f.reads[id]) {
			delete(unit.ValidationErrors, "awaiting/triggers")
		}
		copied := *unit
		listed = append(listed, goclientnew.ExtendedUnit{Unit: &copied, Space: &f.space})
	}
	f.write(w, listed)
}

func (f *fakeTriggersServer) write(w http.ResponseWriter, body any) {
	if err := json.NewEncoder(w).Encode(body); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// withFakeTriggersServer points cub at a fake server holding the Units, and resets what a wait
// records, so each test starts as a fresh command would.
func withFakeTriggersServer(t *testing.T, settle func(unit *goclientnew.Unit, reads int) bool, units ...*goclientnew.Unit) *fakeTriggersServer {
	t.Helper()
	fake := &fakeTriggersServer{
		space:  goclientnew.Space{SpaceID: units[0].SpaceID, Slug: "docs-prod"},
		units:  map[uuid.UUID]*goclientnew.Unit{},
		settle: settle,
		reads:  map[uuid.UUID]int{},
	}
	for _, u := range units {
		fake.units[u.UnitID] = u
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	client, err := cubapi.NewClient(cubapi.ClientOptions{ServerURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	savedClient, savedClientNew := cubClient, cubClientNew
	savedTimeout, savedFail, savedQuiet := triggersTimeout, failOnTimeout, quiet
	t.Cleanup(func() {
		cubClient, cubClientNew = savedClient, savedClientNew
		triggersTimeout, failOnTimeout, quiet = savedTimeout, savedFail, savedQuiet
		resetTriggersWait()
	})
	cubClient, cubClientNew = client, client.API
	triggersTimeout, failOnTimeout, quiet = 200*time.Millisecond, false, false
	resetTriggersWait()
	return fake
}

func resetTriggersWait() {
	triggersDeadline = time.Time{}
	unitsWithTriggersPending = nil
	unitsUnreadForTriggers = nil
	triggersPendingNoted = map[uuid.UUID]bool{}
	waitSpaceSlugs = map[uuid.UUID]string{}
}

func awaitingUnit(slug string, spaceID uuid.UUID, revision int64) *goclientnew.Unit {
	return &goclientnew.Unit{
		UnitID:           uuid.New(),
		SpaceID:          spaceID,
		Slug:             slug,
		HeadRevisionNum:  revision,
		ValidationErrors: map[string]bool{"awaiting/triggers": true},
	}
}

// A write whose Triggers do not finish in time has still been made: the wait returns the Unit
// without an error, names it as space/unit on stderr, and fails the command only under
// --fail-on-timeout, with the exit status that says the change is saved.
func TestAwaitTriggersRemovalTimesOut(t *testing.T) {
	unit := awaitingUnit("docs-app", uuid.New(), 235)
	withFakeTriggersServer(t, func(*goclientnew.Unit, int) bool { return false }, unit)

	var got *goclientnew.Unit
	stderr := captureStderr(t, func() { got = awaitTriggersRemoval(unit) })
	if got == nil || !unitAwaitingTriggers(got) {
		t.Fatalf("want the Unit still awaiting its Triggers, got %+v", got)
	}
	want := "Warning: unit docs-prod/docs-app was written (revision 235), but its Triggers had not finished after 200ms"
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr %q does not contain %q", stderr, want)
	}
	if pendingTriggersError() != nil {
		t.Error("without --fail-on-timeout, a timed-out wait fails the command")
	}

	failOnTimeout = true
	err := pendingTriggersError()
	if err == nil {
		t.Fatal("under --fail-on-timeout, a timed-out wait does not fail the command")
	}
	if status := exitStatusOf(err); status != exitTriggersPending {
		t.Errorf("exit status %d, want %d", status, exitTriggersPending)
	}
	if !strings.Contains(err.Error(), "docs-prod/docs-app") || !strings.Contains(err.Error(), "The changes are saved") {
		t.Errorf("error %q does not name the unit and say its change is saved", err)
	}
}

// --quiet keeps the warning off stderr, but not the error --fail-on-timeout makes of it.
func TestAwaitTriggersRemovalTimesOutQuietly(t *testing.T) {
	unit := awaitingUnit("docs-app", uuid.New(), 235)
	withFakeTriggersServer(t, func(*goclientnew.Unit, int) bool { return false }, unit)
	quiet, failOnTimeout = true, true

	stderr := captureStderr(t, func() { awaitTriggersRemoval(unit) })
	if stderr != "" {
		t.Errorf("--quiet printed %q", stderr)
	}
	if pendingTriggersError() == nil {
		t.Error("--quiet dropped the --fail-on-timeout error")
	}
}

// The wait returns the Unit as it last read it, so what a command displays says whether its
// Triggers finished, rather than repeating what the write returned.
func TestAwaitTriggersRemovalReturnsTheUnitItRead(t *testing.T) {
	unit := awaitingUnit("docs-app", uuid.New(), 235)
	withFakeTriggersServer(t, func(u *goclientnew.Unit, reads int) bool {
		u.HeadRevisionNum = 236 // a mutating Trigger wrote it again
		return reads >= 2
	}, unit)

	written := *unit
	written.ValidationErrors = map[string]bool{"awaiting/triggers": true}
	var got *goclientnew.Unit
	stderr := captureStderr(t, func() { got = awaitTriggersRemoval(&written) })
	if unitAwaitingTriggers(got) || got.HeadRevisionNum != 236 {
		t.Errorf("want the Unit as last read, at revision 236 and not awaiting, got revision %d, errors %v", got.HeadRevisionNum, got.ValidationErrors)
	}
	if stderr != "" || len(unitsWithTriggersPending) != 0 {
		t.Errorf("a wait that finished noted %v and printed %q", unitsWithTriggersPending, stderr)
	}
}

// Of several Units written together, only those whose Triggers have not finished when the
// command's one wait runs out are noted, each once, and every Unit comes back as last read.
func TestAwaitUnitsTriggersNotesOnlyThePending(t *testing.T) {
	spaceID := uuid.New()
	done := awaitingUnit("docs-app", spaceID, 10)
	stuck := awaitingUnit("docs-api", spaceID, 20)
	withFakeTriggersServer(t, func(u *goclientnew.Unit, _ int) bool { return u.Slug == "docs-app" }, done, stuck)

	var latest map[uuid.UUID]*goclientnew.Unit
	stderr := captureStderr(t, func() {
		latest = awaitUnitsTriggers([]unitToAwait{{unitID: done.UnitID, spaceID: spaceID}, {unitID: stuck.UnitID, spaceID: spaceID}})
	})
	if got := strings.Join(unitsWithTriggersPending, ","); got != "docs-prod/docs-api" {
		t.Errorf("pending %q, want docs-prod/docs-api", got)
	}
	if strings.Count(stderr, "Warning:") != 1 {
		t.Errorf("want one warning, got %q", stderr)
	}
	if latest[done.UnitID] == nil || unitAwaitingTriggers(latest[done.UnitID]) {
		t.Errorf("want docs-app as last read, settled, got %+v", latest[done.UnitID])
	}
	if latest[stuck.UnitID] == nil || !unitAwaitingTriggers(latest[stuck.UnitID]) {
		t.Errorf("want docs-api as last read, awaiting, got %+v", latest[stuck.UnitID])
	}
}

// A Unit the wait cannot read has still been written, so the wait warns rather than failing the
// command, which then exits 0, or 4 under --fail-on-timeout, never 1: a script that reran it on 1
// would repeat a saved write.
func TestAwaitTriggersUnreadableUnit(t *testing.T) {
	written := awaitingUnit("docs-app", uuid.New(), 235)
	unwritten := awaitingUnit("docs-api", written.SpaceID, 7)
	fake := withFakeTriggersServer(t, func(*goclientnew.Unit, int) bool { return false }, written, unwritten)
	fake.failUnitReads = true

	var got *goclientnew.Unit
	stderr := captureStderr(t, func() { got = awaitTriggersRemoval(written) })
	if got != written {
		t.Errorf("want the Unit the write returned, got %+v", got)
	}
	assertWarns(t, stderr, "Warning: could not read unit docs-prod/docs-app to wait for its Triggers, so whether they finished is not known; what the command wrote is saved")

	// A Unit known only by ID is named by its ID.
	stderr = captureStderr(t, func() { awaitUnitsTriggers([]unitToAwait{{unitID: unwritten.UnitID, spaceID: unwritten.SpaceID}}) })
	assertWarns(t, stderr, "Warning: could not read unit docs-prod/"+unwritten.UnitID.String()+" to wait")

	if pendingTriggersError() != nil {
		t.Error("without --fail-on-timeout, an unreadable Unit fails the command")
	}
	failOnTimeout = true
	err := pendingTriggersError()
	if status := exitStatusOf(err); status != exitTriggersPending {
		t.Fatalf("exit status %d, want %d", status, exitTriggersPending)
	}
	want := "2 unit(s) could not be read to wait for their Triggers: docs-prod/docs-app, docs-prod/" + unwritten.UnitID.String() + ". The changes are saved"
	if err.Error() != want {
		t.Errorf("error %q, want %q", err, want)
	}
}

func assertWarns(t *testing.T, stderr, want string) {
	t.Helper()
	if !strings.Contains(stderr, want) {
		t.Errorf("stderr %q does not contain %q", stderr, want)
	}
}

// A command that failed on some entities and not others exits with its own status, through any
// wrapping, so a script can tell it from one that did nothing; one that failed on all does not.
func TestPartialFailureExitStatus(t *testing.T) {
	if got := exitStatusOf(partialFailure(2, 1, "bulk update partially failed")); got != exitPartial {
		t.Errorf("some succeeded: exit %d, want %d", got, exitPartial)
	}
	if got := exitStatusOf(partialFailure(0, 3, "bulk update partially failed")); got != exitFailed {
		t.Errorf("none succeeded: exit %d, want %d", got, exitFailed)
	}
	wrapped := errors.Wrap(partialIf(true, errors.New("failed to promote unit a/b")), "promoted 1 of 2 space(s)")
	if got := exitStatusOf(wrapped); got != exitPartial {
		t.Errorf("wrapped: exit %d, want %d", got, exitPartial)
	}
	if got := exitStatusOf(errors.New("HTTP 409")); got != exitFailed {
		t.Errorf("plain error: exit %d, want %d", got, exitFailed)
	}
}

// After the wait, a Unit's conflicts that the Revision the command left it at did not hold are
// reported: what a resolve withheld after the write. Those already outstanding are not.
func TestAwaitUnitsTriggersReportsConflictsSinceWrite(t *testing.T) {
	spaceID := uuid.New()
	older := goclientnew.MutationConflict{Reason: "Guarded", Path: "metadata.labels.team"}
	newer := goclientnew.MutationConflict{Reason: "Guarded", Path: "spec.replicas"}
	unit := awaitingUnit("docs-app", spaceID, 12)
	unit.Conflicts = &goclientnew.MutationConflictList{older, newer}
	fake := withFakeTriggersServer(t, func(*goclientnew.Unit, int) bool { return true }, unit)
	fake.revisionConflicts = map[uuid.UUID]map[int64]goclientnew.MutationConflictList{
		unit.UnitID: {10: {older}},
	}

	out := captureStdout(t, func() {
		awaitUnitsTriggers([]unitToAwait{{unitID: unit.UnitID, spaceID: spaceID, revisionNum: 10}})
	})
	if !strings.Contains(out, "After the write, 1 change withheld on unit docs-prod/docs-app") {
		t.Errorf("want the change withheld after the write reported, got:\n%s", out)
	}
	if !strings.Contains(out, "spec.replicas") || strings.Contains(out, "metadata.labels.team") {
		t.Errorf("want only the newer conflict, got:\n%s", out)
	}
	if !strings.Contains(out, "cub unit conflicts --space docs-prod docs-app") {
		t.Errorf("want the command that acts on it, got:\n%s", out)
	}
}

// Nothing is reported for a Unit no write followed, or whose Revision the command does not know.
func TestAwaitUnitsTriggersReportsNothingWithoutLaterWrites(t *testing.T) {
	spaceID := uuid.New()
	unit := awaitingUnit("docs-app", spaceID, 12)
	unit.Conflicts = &goclientnew.MutationConflictList{{Reason: "Guarded", Path: "spec.replicas"}}
	fake := withFakeTriggersServer(t, func(*goclientnew.Unit, int) bool { return true }, unit)

	for _, revisionNum := range []int64{12, 0} {
		unit.ValidationErrors = map[string]bool{"awaiting/triggers": true}
		out := captureStdout(t, func() {
			awaitUnitsTriggers([]unitToAwait{{unitID: unit.UnitID, spaceID: spaceID, revisionNum: revisionNum}})
		})
		if strings.Contains(out, "withheld") {
			t.Errorf("revision %d: want nothing reported, got:\n%s", revisionNum, out)
		}
	}
	if fake.revisionReads != 0 {
		t.Errorf("read %d revisions, want none", fake.revisionReads)
	}
}
