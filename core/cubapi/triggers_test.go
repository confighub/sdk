// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// fakeRewriteServer holds one Unit whose Triggers finish on its first read, and which a resolve
// then writes again, so the listing of Units awaiting their Triggers names it once.
type fakeRewriteServer struct {
	mu         sync.Mutex
	unit       goclientnew.Unit
	reads      int
	rechecks   int
	rewritten  bool
	failListAt int // the recheck that fails, 0 for none
}

func (f *fakeRewriteServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	where := r.URL.Query().Get("where")
	var body any
	switch {
	case strings.Contains(where, "awaiting/triggers"):
		f.rechecks++
		if f.rechecks == f.failListAt {
			http.Error(w, `{"message":"unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		listed := []goclientnew.ExtendedUnit{}
		if !f.rewritten {
			// The resolve wrote the Unit again after its Triggers finished.
			f.rewritten = true
			f.unit.HeadRevisionNum++
			f.unit.ValidationErrors = map[string]bool{AwaitingTriggersGate: true}
			listed = append(listed, goclientnew.ExtendedUnit{Unit: &goclientnew.Unit{UnitID: f.unit.UnitID, SpaceID: f.unit.SpaceID}})
		}
		body = listed
	default:
		f.reads++
		copied := f.unit
		// Its Triggers finish once it has been read awaiting them.
		f.unit.ValidationErrors = map[string]bool{}
		body = []goclientnew.ExtendedUnit{{Unit: &copied}}
	}
	if err := json.NewEncoder(w).Encode(body); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func rewriteClient(t *testing.T, f *fakeRewriteServer) *Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := NewClient(ClientOptions{ServerURL: srv.URL, Token: "t"})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAwaitWrittenUnitsWaitsAgainForAUnitWrittenAgain(t *testing.T) {
	f := &fakeRewriteServer{unit: goclientnew.Unit{UnitID: uuid.New(), SpaceID: uuid.New(), HeadRevisionNum: 3,
		ValidationErrors: map[string]bool{AwaitingTriggersGate: true}}}
	c := rewriteClient(t, f)

	res := AwaitWrittenUnits(t.Context(), c, []WrittenUnit{{UnitID: f.unit.UnitID, SpaceID: f.unit.SpaceID}, {UnitID: f.unit.UnitID, SpaceID: f.unit.SpaceID}},
		AwaitOptions{Deadline: time.Now().Add(time.Minute), Rounds: DefaultAwaitRounds})
	if res.RecheckError != nil {
		t.Fatal(res.RecheckError)
	}
	if len(res.Units) != 1 {
		t.Fatalf("got %d Units for one Unit given twice", len(res.Units))
	}
	got := res.Units[0]
	if got.TriggersPending || got.Unit == nil || got.Unit.HeadRevisionNum != 4 {
		t.Errorf("want the Unit as written again, at revision 4, settled; got %+v", got)
	}
	// Each wait reads the Unit twice: once awaiting its Triggers, once settled.
	if f.reads != 4 || f.rechecks != 2 {
		t.Errorf("reads %d, rechecks %d: want the Unit waited for again after the first recheck, and a second recheck finding nothing", f.reads, f.rechecks)
	}
}

func TestAwaitWrittenUnitsWithoutRoundsDoesNotRecheck(t *testing.T) {
	f := &fakeRewriteServer{unit: goclientnew.Unit{UnitID: uuid.New(), SpaceID: uuid.New(), HeadRevisionNum: 3,
		ValidationErrors: map[string]bool{AwaitingTriggersGate: true}}}
	c := rewriteClient(t, f)

	res := AwaitWrittenUnits(t.Context(), c, []WrittenUnit{{UnitID: f.unit.UnitID, SpaceID: f.unit.SpaceID}},
		AwaitOptions{Deadline: time.Now().Add(time.Minute)})
	if f.rechecks != 0 || res.Units[0].Unit == nil {
		t.Errorf("rechecks %d, unit %+v: want one wait and no recheck", f.rechecks, res.Units[0].Unit)
	}
}

func TestAwaitWrittenUnitsReportsAFailedRecheck(t *testing.T) {
	f := &fakeRewriteServer{unit: goclientnew.Unit{UnitID: uuid.New(), SpaceID: uuid.New()}, failListAt: 1}
	c := rewriteClient(t, f)

	res := AwaitWrittenUnits(t.Context(), c, []WrittenUnit{{UnitID: f.unit.UnitID, SpaceID: f.unit.SpaceID}},
		AwaitOptions{Deadline: time.Now().Add(time.Minute), Rounds: DefaultAwaitRounds})
	if res.RecheckError == nil {
		t.Error("a recheck that failed is not reported")
	}
	if res.Units[0].Unit == nil || res.Units[0].ReadError != nil {
		t.Errorf("the Unit read before the recheck is lost: %+v", res.Units[0])
	}
}
