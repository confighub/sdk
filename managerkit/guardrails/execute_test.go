// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package guardrails

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"sigs.k8s.io/yaml"

	"github.com/confighub/sdk/core/constants"
	"github.com/confighub/sdk/core/cubapi"
	api "github.com/confighub/sdk/core/function/api"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

const (
	testSpaceID = "11111111-1111-1111-1111-111111111111"
	promotedID  = "22222222-2222-2222-2222-222222222222"
	warnedID    = "33333333-3333-3333-3333-333333333333"
	appID       = "55555555-5555-5555-5555-555555555555"
	brokenAppID = "66666666-6666-6666-6666-666666666666"
	deniedAppID = "77777777-7777-7777-7777-777777777777"
	downAppID   = "88888888-8888-8888-8888-888888888888"
	signedOutID = "99999999-9999-9999-9999-999999999999"
)

// fakeServer answers the reads and writes Execute makes for a plan that wires
// nothing, and records the document of each Trigger the upload wrote, by slug.
//
// The policy Space exists. Of the Triggers, promoted exists with Warn false, priority Medium and
// an enforcement date, warned exists with Warn true, new does not exist, and reading broken fails.
// Of the other Spaces, updating the one with appID succeeds, recorded as
// "space app", and updating the others fails: the one with brokenAppID with a 500, deniedAppID
// with a 403, downAppID with a 503, and signedOutID with a 401.
func fakeServer(t *testing.T) (*cubapi.Client, map[string]map[string]any) {
	t.Helper()
	return fakeServerWith(t, true)
}

// fakeServerWith is fakeServer, where the policy Space holds the Units of the testlib library
// when librariesWritten.
func fakeServerWith(t *testing.T, librariesWritten bool) (*cubapi.Client, map[string]map[string]any) {
	t.Helper()
	var mu sync.Mutex
	sent := map[string]map[string]any{}
	existing := map[string]string{
		"promoted": fmt.Sprintf(`{"TriggerID":%q,"SpaceID":%q,"Slug":"promoted","Warn":false,"Annotations":{%q:"Medium",%q:"2027-01-01T00:00:00Z","Other":"x"}}`,
			promotedID, testSpaceID, constants.TriggerPriorityAnnotation, constants.TriggerEnforcedByAnnotation),
		"warned": fmt.Sprintf(`{"TriggerID":%q,"SpaceID":%q,"Slug":"warned","Warn":true}`, warnedID, testSpaceID),
	}
	record := func(r *http.Request) map[string]any {
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		return m
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		where := r.URL.Query().Get("where")
		path := strings.TrimPrefix(r.URL.Path, "/api")
		switch {
		case r.Method == http.MethodGet && path == "/space":
			fmt.Fprintf(w, `[{"Space":{"SpaceID":%q,"Slug":"common"}}]`, testSpaceID)
		case r.Method == http.MethodPatch && path == "/space/"+testSpaceID:
			fmt.Fprintf(w, `{"SpaceID":%q,"Slug":"common"}`, testSpaceID)
		case r.Method == http.MethodPatch && path == "/space/"+appID:
			sent["space app"] = record(r)
			fmt.Fprintf(w, `{"SpaceID":%q,"Slug":"app"}`, appID)
		case r.Method == http.MethodPatch && path == "/space/"+brokenAppID:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"Code":500,"Message":"UpstreamSpaceID names a Space which does not exist"}`))
		case r.Method == http.MethodPatch && path == "/space/"+deniedAppID:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"Code":403,"Message":"not permitted to update the Space"}`))
		case r.Method == http.MethodPatch && path == "/space/"+downAppID:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"Code":503,"Message":"unavailable"}`))
		case r.Method == http.MethodPatch && path == "/space/"+signedOutID:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"Code":401,"Message":"token expired"}`))
		case r.Method == http.MethodGet && path == "/unit":
			if !librariesWritten {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			fmt.Fprintf(w, `[{"Unit":{"UnitID":%q,"Slug":"guardrails-test-testlib"}},{"Unit":{"UnitID":%q,"Slug":"guardrails-testlib-params"}}]`,
				uuid.NewString(), uuid.NewString())
		case r.Method == http.MethodGet && path == "/trigger":
			for slug, trigger := range existing {
				if strings.Contains(where, "'"+slug+"'") {
					fmt.Fprintf(w, `[{"Trigger":%s}]`, trigger)
					return
				}
			}
			if strings.Contains(where, "'broken'") {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"Code":500,"Message":"database unavailable"}`))
				return
			}
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && path == "/upload":
			var req goclientnew.UploadRequest
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &req); err != nil {
				t.Fatalf("upload request: %v", err)
			}
			if !req.Partial || len(req.Components) != 1 || req.Components[0].Space != "common" ||
				req.Components[0].SourceName != RuleSource("test") || len(req.Files) != 1 {
				t.Errorf("upload request = %s", body)
			}
			var units []string
			for _, doc := range strings.Split(req.Files[0].Content, "---\n") {
				if strings.TrimSpace(doc) == "" {
					continue
				}
				var m map[string]any
				if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
					t.Fatalf("document %q: %v", doc, err)
				}
				slug, _ := m["Slug"].(string)
				sent[slug] = m
				id := map[string]string{"promoted": promotedID, "warned": warnedID}[slug]
				if id == "" {
					id = uuid.NewString()
				}
				units = append(units, fmt.Sprintf(`{"Role":"BackingUnit","Action":"Update","Entity":{"EntityType":"Trigger","Slug":%q,"EntityID":%q,"Action":"Update"}}`, slug, id))
			}
			fmt.Fprintf(w, `{"Components":[{"Spaces":[{"SpaceSlug":"common","Units":[%s]}]}]}`, strings.Join(units, ","))
		default:
			t.Errorf("unexpected request %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := cubapi.NewClient(cubapi.ClientOptions{ServerURL: srv.URL, Token: "t"})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	return c, sent
}

func packOf(slugs ...string) Pack {
	p := Pack{Group: "test"}
	for _, s := range slugs {
		p.Rules = append(p.Rules, Rule{Slug: s, Expression: "true"})
	}
	return p
}

// Re-installing updates a rule's Trigger but leaves one promoted with --unwarn
// blocking; a new rule installs as a warning.
func TestExecuteKeepsAPromotedRuleBlocking(t *testing.T) {
	c, sent := fakeServer(t)
	if _, err := packOf("promoted", "warned", "new").Execute(context.Background(), c, "common", Plan{}, nil); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	for slug, want := range map[string]bool{"promoted": false, "warned": true, "new": true} {
		body, ok := sent[slug]
		if !ok {
			t.Errorf("%s: not written", slug)
			continue
		}
		if got, _ := body["Warn"].(bool); got != want {
			t.Errorf("%s: sent Warn %v, want %v", slug, body["Warn"], want)
		}
	}
}

// A re-install states the priority and enforcement date a Trigger has, since an apply removes what
// its source stated before and leaves out; a rule's default priority goes only on a new Trigger, and
// the flags win over what a Trigger has.
func TestExecuteKeepsPriorityAndEnforcementDates(t *testing.T) {
	pack := packOf("promoted", "new")
	for i := range pack.Rules {
		pack.Rules[i].Priority = "Low"
	}
	annotations := func(sent map[string]map[string]any, slug string) map[string]any {
		a, _ := sent[slug]["Annotations"].(map[string]any)
		return a
	}

	c, sent := fakeServer(t)
	if _, err := pack.Execute(context.Background(), c, "common", Plan{}, nil); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	want := map[string]any{constants.TriggerPriorityAnnotation: "Medium", constants.TriggerEnforcedByAnnotation: "2027-01-01T00:00:00Z"}
	if got := annotations(sent, "promoted"); !reflect.DeepEqual(got, want) {
		t.Errorf("promoted: sent annotations %v, want %v", got, want)
	}
	if got := annotations(sent, "new")[constants.TriggerPriorityAnnotation]; got != "Low" {
		t.Errorf("new: sent priority %v, want the rule's default Low", got)
	}

	c, sent = fakeServer(t)
	if _, err := pack.Execute(context.Background(), c, "common", Plan{Priority: "High"}, nil); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got := annotations(sent, "promoted")[constants.TriggerPriorityAnnotation]; got != "High" {
		t.Errorf("promoted with --priority High: sent priority %v", got)
	}
}

// A Trigger that cannot be read is not assumed new: writing it with Warn true
// would demote it if it had been promoted.
func TestExecuteStopsWhenATriggerCannotBeRead(t *testing.T) {
	c, sent := fakeServer(t)
	_, err := packOf("broken").Execute(context.Background(), c, "common", Plan{}, nil)
	if err == nil || !strings.Contains(err.Error(), "read trigger broken") {
		t.Fatalf("err = %v, want it to name the trigger it could not read", err)
	}
	if _, ok := sent["broken"]; ok {
		t.Errorf("broken was written after its read failed: %v", sent["broken"])
	}
}

// A Space the server refuses to update is skipped, and reported, rather than
// stopping the install before the Spaces after it.
func TestExecuteSkipsASpaceItCannotUpdate(t *testing.T) {
	c, sent := fakeServer(t)
	plan := Plan{AlreadyWired: []Wiring{
		{Space: "broken-app", spaceID: uuid.MustParse(brokenAppID)},
		{Space: "app", spaceID: uuid.MustParse(appID)},
	}}
	var progress []string
	failed, err := packOf("warned").Execute(context.Background(), c, "common", plan,
		func(line string) { progress = append(progress, line) })
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(failed) != 1 || failed[0].Space != "broken-app" ||
		!strings.Contains(failed[0].Reason, "re-listing its Triggers failed") ||
		!strings.Contains(failed[0].Reason, "does not exist") {
		t.Fatalf("failed = %+v, want broken-app with the server's reason", failed)
	}
	if _, ok := sent["space app"]; !ok {
		t.Errorf("app, after broken-app, was not re-listed")
	}
	if got := strings.Join(progress, "\n"); !strings.Contains(got, "skipped broken-app") ||
		!strings.Contains(got, "re-listed the Triggers of 1 already wired") {
		t.Errorf("progress = %q, want the skip and one re-listed", got)
	}
}

// An error about one Space, a 403 included, skips it. One that every other update would meet too
// stops the updates, before the Spaces after it, rather than skipping each of them.
func TestUpdateSelectionsStopsOnAnErrorEveryUpdateWouldMeet(t *testing.T) {
	c, sent := fakeServer(t)
	wiring := func(space, id string) Wiring { return Wiring{Space: space, spaceID: uuid.MustParse(id)} }
	update := func(ctx context.Context, wirings ...Wiring) ([]Skip, error) {
		clear(sent)
		return updateSelections(ctx, c, wirings, "re-listing its Triggers", func(string) {},
			func(Wiring) map[string]any { return map[string]any{} }, func(Wiring) {})
	}

	skipped, err := update(context.Background(), wiring("denied", deniedAppID), wiring("broken", brokenAppID), wiring("app", appID))
	if err != nil {
		t.Fatalf("err = %v, want the refusals skipped", err)
	}
	if len(skipped) != 2 || skipped[0].Space != "denied" || skipped[1].Space != "broken" {
		t.Errorf("skipped = %+v, want denied and broken", skipped)
	}
	if _, ok := sent["space app"]; !ok {
		t.Errorf("app, after the skipped Spaces, was not updated")
	}

	for _, stopper := range []Wiring{wiring("down", downAppID), wiring("signed-out", signedOutID)} {
		skipped, err = update(context.Background(), wiring("broken", brokenAppID), stopper, wiring("app", appID))
		if err == nil || !strings.Contains(err.Error(), stopper.Space) {
			t.Errorf("%s: err = %v, want it to stop there", stopper.Space, err)
		}
		if len(skipped) != 1 || skipped[0].Space != "broken" {
			t.Errorf("%s: skipped = %+v, want only broken, before it", stopper.Space, skipped)
		}
		if _, ok := sent["space app"]; ok {
			t.Errorf("%s: app, after it, was updated", stopper.Space)
		}
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if skipped, err = update(cancelled, wiring("app", appID)); err == nil || len(skipped) != 0 {
		t.Errorf("cancelled: skipped = %+v, err = %v, want it to stop", skipped, err)
	}
}

// A commit that skipped some Spaces fails, once it has reported them, naming them: it meant to
// update them and did not.
func TestFailedErrorNamesWhatWasSkipped(t *testing.T) {
	if err := failedError(nil); err != nil {
		t.Errorf("nothing skipped: err = %v", err)
	}
	err := failedError([]Skip{{Space: "broken"}, {Space: "prod", Target: "oci"}})
	if err == nil || !strings.Contains(err.Error(), "2 Space(s) or Target(s)") || !strings.Contains(err.Error(), "broken, prod/oci") {
		t.Errorf("err = %v", err)
	}
}

const ruleID = "44444444-4444-4444-4444-444444444444"

// enforcementServer answers what ExecuteEnforcementUpdate sends when a rule's Warn changes: the
// Trigger patch, the Units of its toolchain, and the evaluations. Of the Units, failing fail the
// rule and passing do not. It records each evaluation's request. An evaluation naming
// notEvaluated reports that Unit as failed, with a 207.
func enforcementServer(t *testing.T, failing, passing []string, notEvaluated string) (*cubapi.Client, *[]map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var evaluations []map[string]any
	unit := func(id string, gates map[string]string, errors, warnings []string) string {
		encode := func(v any) []byte {
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("encode %v: %v", v, err)
			}
			return b
		}
		ids, e, w := encode(gates), encode(setOf(errors)), encode(setOf(warnings))
		return fmt.Sprintf(`{"Unit":{"UnitID":%q,"Slug":"u-%s","ValidationTriggerIDs":%s,"ValidationErrors":%s,"ValidationWarnings":%s}}`,
			id, id[len(id)-4:], ids, e, w)
	}
	var units []string
	for i, id := range failing {
		switch i % 3 {
		case 0: // warned, as a rule in audit leaves it
			units = append(units, unit(id, map[string]string{"rule": ruleID}, nil, []string{"rule"}))
		case 1: // blocked, as an enforced rule leaves it
			units = append(units, unit(id, map[string]string{"rule": ruleID}, []string{"rule"}, nil))
		default: // failed under the name the Trigger had before a rename, passed under the new one
			units = append(units, unit(id, map[string]string{"old-rule": ruleID, "rule": ruleID}, nil, []string{"old-rule"}))
		}
	}
	other := "55555555-5555-5555-5555-555555555555"
	for i, id := range passing {
		if i%2 == 0 {
			units = append(units, unit(id, map[string]string{"rule": ruleID}, nil, nil))
		} else { // fails another rule only
			units = append(units, unit(id, map[string]string{"rule": ruleID, "other": other}, []string{"other"}, nil))
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api")
		switch {
		case r.Method == http.MethodPatch && path == "/space/"+testSpaceID+"/trigger/"+ruleID:
			fmt.Fprintf(w, `{"TriggerID":%q,"SpaceID":%q,"Slug":"rule"}`, ruleID, testSpaceID)
		case r.Method == http.MethodGet && path == "/unit":
			if where := r.URL.Query().Get("where"); where != "ToolchainType = 'Kubernetes/YAML'" {
				t.Errorf("units listed with where %q, want the rule's toolchain", where)
			}
			_, _ = w.Write([]byte("[" + strings.Join(units, ",") + "]"))
		case r.Method == http.MethodPost && path == "/function/invoke":
			if r.URL.Query().Has("dry_run") {
				t.Errorf("evaluation sent dry_run=%s; it has to record the verdicts", r.URL.Query().Get("dry_run"))
			}
			body, _ := io.ReadAll(r.Body)
			var req map[string]any
			_ = json.Unmarshal(body, &req)
			req["where"] = r.URL.Query().Get("where")
			evaluations = append(evaluations, req)
			if notEvaluated != "" && strings.Contains(req["where"].(string), notEvaluated) {
				w.WriteHeader(http.StatusMultiStatus)
				fmt.Fprintf(w, `[{"UnitID":%q,"SpaceSlug":"prod","UnitSlug":"web","Success":false,"Error":{"Code":500,"Message":"function failed"}}]`, notEvaluated)
				return
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := cubapi.NewClient(cubapi.ClientOptions{ServerURL: srv.URL, Token: "t"})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	return c, &evaluations
}

func setOf(keys []string) map[string]bool {
	m := map[string]bool{}
	for _, k := range keys {
		m[k] = true
	}
	return m
}

func unitIDs(prefix string, n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("%s-0000-0000-0000-%012d", prefix, i)
	}
	return ids
}

func enforceChange() []EnforcementChange {
	enforce := true
	c, _ := planEnforcementChange("rule", &goclientnew.Trigger{
		TriggerID: uuid.MustParse(ruleID), SpaceID: uuid.MustParse(testSpaceID),
		ToolchainType: "Kubernetes/YAML", Warn: true,
	}, EnforcementUpdate{Enforce: &enforce}, time.Now())
	return []EnforcementChange{c}
}

// Enforcing a rule runs it again on exactly the Units it fails -- under any name it had -- and
// on no others, recording the verdicts, in requests that each name at most 100 Units.
func TestEnforcingReevaluatesOnlyTheFailingUnits(t *testing.T) {
	failing := unitIDs("aaaaaaaa", 204)
	passing := unitIDs("bbbbbbbb", 2)
	c, evaluations := enforcementServer(t, failing, passing, "")
	changes := enforceChange()
	if err := ExecuteEnforcementUpdate(context.Background(), c, changes); err != nil {
		t.Fatalf("ExecuteEnforcementUpdate: %v", err)
	}
	if changes[0].Reevaluated != len(failing) {
		t.Errorf("Reevaluated = %d, want %d", changes[0].Reevaluated, len(failing))
	}
	if len(*evaluations) != 3 {
		t.Fatalf("%d evaluations, want 3 for %d Units", len(*evaluations), len(failing))
	}
	named := map[string]int{}
	for _, req := range *evaluations {
		if triggers, _ := req["Triggers"].([]any); len(triggers) != 1 || triggers[0] != ruleID {
			t.Errorf("evaluation ran Triggers %v, want only the rule", req["Triggers"])
		}
		if req["UpdateValidationResults"] != true {
			t.Error("evaluation does not record its verdicts")
		}
		if req["ToolchainType"] != "Kubernetes/YAML" {
			t.Errorf("evaluation toolchain %v", req["ToolchainType"])
		}
		ids := strings.Count(req["where"].(string), "'") / 2
		if ids > 100 {
			t.Errorf("one evaluation names %d Units", ids)
		}
		for _, id := range append(append([]string{}, failing...), passing...) {
			if strings.Contains(req["where"].(string), id) {
				named[id]++
			}
		}
	}
	for _, id := range failing {
		if named[id] != 1 {
			t.Errorf("failing Unit %s evaluated %d times, want once", id, named[id])
		}
	}
	for _, id := range passing {
		if named[id] != 0 {
			t.Errorf("Unit %s, which passes the rule, was evaluated", id)
		}
	}
}

// A Unit the evaluation could not run on makes the update fail, naming it, since its verdict is
// still the one from before the rule changed.
func TestEnforcingReportsAUnitNotEvaluated(t *testing.T) {
	failing := unitIDs("aaaaaaaa", 3)
	c, _ := enforcementServer(t, failing, nil, failing[1])
	err := ExecuteEnforcementUpdate(context.Background(), c, enforceChange())
	if err == nil || !strings.Contains(err.Error(), "prod/web: function failed") {
		t.Fatalf("err = %v, want it to name the Unit not evaluated", err)
	}
}

// A rule's Trigger document names each repeated argument as the Trigger stores it, so that the
// apply's merge, which matches arguments by name, updates each one rather than the first alone.
func TestExecuteSuffixesRepeatedArguments(t *testing.T) {
	c, sent := fakeServer(t)
	pack := Pack{Group: "test", Rules: []Rule{{Slug: "new", Function: ValidatingFunction, Arguments: []api.FunctionArgument{
		{ParameterName: "expression", Value: "true"},
		{ParameterName: "param", Value: "replicas.min=2"},
		{ParameterName: "param", Value: "replicas.environments=prod"},
	}}}}
	if _, err := pack.Execute(context.Background(), c, "common", Plan{}, nil); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	var names []string
	for _, arg := range sent["new"]["Arguments"].([]any) {
		names = append(names, arg.(map[string]any)["ParameterName"].(string))
	}
	if want := []string{"expression", "param", "param#2"}; !reflect.DeepEqual(names, want) {
		t.Errorf("argument names = %v, want %v", names, want)
	}
}
