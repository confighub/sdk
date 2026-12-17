// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package guardrails

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// The checks of one rule run at one event, and a rule runs at Release only if its checks say so.
func TestLayoutCarriesEvent(t *testing.T) {
	p := testCatalog()
	p.Checks = slices.Clone(p.Checks)
	for i := range 3 {
		p.Checks[i].Event = EventRelease
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	rules, _, err := p.layout(nil, CheckSelection{All: true, Params: map[string]string{"max-replicas.max": "3"}})
	if err != nil {
		t.Fatalf("layout: %v", err)
	}
	if got := ruleNamed(t, rules, "test-baseline").event(); got != EventRelease {
		t.Errorf("test-baseline event = %q, want %s", got, EventRelease)
	}
	if got := ruleNamed(t, rules, "test-pss").event(); got != EventMutation {
		t.Errorf("test-pss event = %q, want %s", got, EventMutation)
	}

	p.Checks[2].Event = ""
	if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "different events") {
		t.Errorf("Validate of checks of one rule at different events = %v", err)
	}
	p = testCatalog()
	p.Checks = slices.Clone(p.Checks)
	p.Checks[5].Event = "PostClone"
	if err := p.Validate(); err == nil {
		t.Error("Validate passed a check run at PostClone")
	}
	p = testCatalog()
	p.Rules = []Rule{{Slug: "declared", Expression: "true", Event: "Publish"}}
	if err := p.Validate(); err == nil {
		t.Error("Validate passed a rule with an unknown event")
	}
}

// servedOnly fails t when the Releases are listed without leaving out those withdrawn, whose
// Target is served an earlier Release.
func servedOnly(t *testing.T, where string) {
	t.Helper()
	if !strings.Contains(where, "Published = true") {
		t.Errorf("releases listed by %q, which keeps withdrawn ones", where)
	}
}

// routedServer answers GET requests by path, passing each the request's where.
func routedServer(t *testing.T, routes map[string]func(where string) string) *cubapi.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api")
		route, ok := routes[path]
		if r.Method != http.MethodGet || !ok {
			t.Errorf("unexpected request %s %s?%s", r.Method, path, r.URL.RawQuery)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(route(r.URL.Query().Get("where"))))
	}))
	t.Cleanup(srv.Close)
	c, err := cubapi.NewClient(cubapi.ClientOptions{ServerURL: srv.URL, Token: "t"})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	return c
}

const (
	selectingSpaceID = "71111111-1111-1111-1111-111111111111"
	staleSpaceID     = "72222222-2222-2222-2222-222222222222"
	viaTargetSpaceID = "73333333-3333-3333-3333-333333333333"
	unselectedID     = "74444444-4444-4444-4444-444444444444"
	selectingTarget  = "75555555-5555-5555-5555-555555555555"
)

// latestReleases are a latest Release of each of four Spaces: one selecting the rule whose Release
// warns on unitA for it and on unitB for another rule, one selecting it whose Release is from
// before the rule changed, one released to a Target selecting it, and one that does not select it.
func latestReleases(changed time.Time) string {
	release := func(spaceID, target string, published time.Time, units int, warnings string) string {
		targetID := ""
		if target != "" {
			targetID = fmt.Sprintf(`"TargetID":%q,`, target)
		}
		return fmt.Sprintf(`{"Release":{"SpaceID":%q,%s"CreatedAt":%q,"UnitCount":%d%s}}`,
			spaceID, targetID, published.Format(time.RFC3339), units, warnings)
	}
	warned := fmt.Sprintf(`,"ValidationWarnings":{%q:true,%q:true},"ValidationFailedUnitIDs":{%q:[%q],%q:[%q]},`+
		`"ValidationResults":{%q:[{"Passed":false,"Index":0,"FailedAttributes":[{"ResourceType":"apps/v1/Deployment","ResourceName":"shop/web","Path":"spec"},{"ResourceType":"apps/v1/Deployment","ResourceName":"shop/api","Path":"spec"}]}]}`,
		gateOfRule, gateOfOtherOne, gateOfRule, unitA, gateOfOtherOne, unitB, gateOfRule)
	after, before := changed.Add(time.Hour), changed.Add(-time.Hour)
	return "[" + strings.Join([]string{
		release(selectingSpaceID, "", after, 3, warned),
		release(staleSpaceID, "", before, 5, warned),
		release(viaTargetSpaceID, selectingTarget, after, 2, ""),
		release(unselectedID, "", after, 7, warned),
	}, ",") + "]"
}

// A Release rule's verdicts are counted from the latest Release of each Space selecting it,
// itself or through the Release's Target, published since the rule last changed: the Units its
// warnings name as warnings, the rest of the Release's Units as passed.
func TestCountReleaseVerdicts(t *testing.T) {
	changed := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	c := routedServer(t, map[string]func(string) string{"/release": func(where string) string {
		servedOnly(t, where)
		return latestReleases(changed)
	}})
	trigger := &goclientnew.Trigger{TriggerID: uuid.MustParse(ruleTriggerID), Slug: "rule", Event: EventRelease, UpdatedAt: changed}
	rows := map[goclientnew.UUID]*EnforcementRow{trigger.TriggerID: {Rule: "rule", Event: EventRelease}}
	selects := []goclientnew.UUID{trigger.TriggerID}
	spaces := []*goclientnew.ExtendedSpace{
		{Space: &goclientnew.Space{SpaceID: uuid.MustParse(selectingSpaceID), TriggerIDs: selects}},
		{Space: &goclientnew.Space{SpaceID: uuid.MustParse(staleSpaceID), TriggerIDs: selects}},
		{Space: &goclientnew.Space{SpaceID: uuid.MustParse(viaTargetSpaceID)}},
		{Space: &goclientnew.Space{SpaceID: uuid.MustParse(unselectedID)}},
	}
	targets := []*goclientnew.ExtendedTarget{{Target: &goclientnew.Target{TargetID: uuid.MustParse(selectingTarget), TriggerIDs: selects}}}
	if err := countReleaseVerdicts(context.Background(), c, "policy", rows, map[goclientnew.UUID]*goclientnew.Trigger{trigger.TriggerID: trigger},
		spaces, targets); err != nil {
		t.Fatalf("countReleaseVerdicts: %v", err)
	}
	if got := *rows[trigger.TriggerID]; got.Warnings != 1 || got.Passed != 2+2 || got.Errors != 0 {
		t.Errorf("row = %+v, want 1 warning and 4 passed", got)
	}
}

// Status lists the Units the latest Releases warn about, with how many warnings, beside those
// Triggers marked.
func TestStatusListsReleaseWarnings(t *testing.T) {
	marked := fmt.Sprintf(`[{"Unit":{"UnitID":%q,"Slug":"a","SpaceID":%q,"ValidationWarnings":{"x":true}},"Space":{"Slug":"app"}}]`, unitA, appSpaceID)
	c := routedServer(t, map[string]func(string) string{
		"/unit": func(where string) string {
			switch {
			case strings.Contains(where, "LEN(ValidationWarnings)"):
				return marked
			case strings.Contains(where, "UnitID IN") && strings.Contains(where, unitB) && !strings.Contains(where, unitA):
				return fmt.Sprintf(`[{"Unit":{"UnitID":%q,"Slug":"b","SpaceID":%q},"Space":{"Slug":"app"}}]`, unitB, appSpaceID)
			}
			return `[]`
		},
		// Only the first Release is anyone's latest here.
		"/release": func(where string) string {
			servedOnly(t, where)
			return "[" + strings.SplitN(strings.TrimPrefix(latestReleases(time.Now()), "["), `,{"Release"`, 2)[0] + "]"
		},
	})
	rows, err := Status(context.Background(), c)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	want := []StatusRow{{Space: "app", Unit: "a", Warnings: 1, ReleaseWarnings: 1}, {Space: "app", Unit: "b", ReleaseWarnings: 1}}
	if !slices.Equal(rows, want) {
		t.Errorf("rows = %+v, want %+v", rows, want)
	}
}

// The resources a Release rule fails are those its warnings in the latest Releases name, each
// excepted in the Unit holding it, for the Units the where selects.
func TestTemporaryExceptionsOfAReleaseRule(t *testing.T) {
	resources := map[string][]string{unitA: {"shop/web"}, unitC: {"shop/other"}}
	narrowed := false
	c := routedServer(t, map[string]func(string) string{
		"/trigger": func(string) string {
			return fmt.Sprintf(`[{"Trigger":{"TriggerID":%q,"Slug":"rule","Event":"Release"},"Space":{"Slug":"policy"}}]`, ruleTriggerID)
		},
		"/release": func(where string) string {
			servedOnly(t, where)
			release := strings.SplitN(strings.TrimPrefix(latestReleases(time.Now()), "["), `,{"Release"`, 2)[0]
			// unitC is named too, for resources it does not hold.
			return "[" + strings.Replace(release, fmt.Sprintf(`%q:[%q]`, gateOfRule, unitA), fmt.Sprintf(`%q:[%q,%q]`, gateOfRule, unitA, unitC), 1) + "]"
		},
		"/unit": func(where string) string {
			if strings.Contains(where, "LEN(") {
				return `[]`
			}
			if strings.Contains(where, "Labels.team = 'shop'") {
				narrowed = true
			}
			var out []string
			for _, id := range []string{unitA, unitC} {
				if strings.Contains(where, id) {
					out = append(out, fmt.Sprintf(`{"Unit":{"UnitID":%q,"Slug":%q,"SpaceID":%q},"Space":{"Slug":"app"}}`, id, id[:1], appSpaceID))
				}
			}
			return "[" + strings.Join(out, ",") + "]"
		},
		"/resource": func(where string) string {
			var out []string
			for id, names := range resources {
				if strings.Contains(where, id) {
					for _, name := range names {
						out = append(out, fmt.Sprintf(`{"Resource":{"UnitID":%q,"ResourceType":"apps/v1/Deployment","ResourceName":%q,"Data":{}}}`, id, name))
					}
				}
			}
			return "[" + strings.Join(out, ",") + "]"
		},
	})
	plan, err := PlanTemporaryExceptions(context.Background(), c, "rule", []string{"test"}, "Labels.team = 'shop'")
	if err != nil {
		t.Fatalf("PlanTemporaryExceptions: %v", err)
	}
	if !narrowed {
		t.Error("the Units the Releases name were not narrowed by the where")
	}
	if len(plan.Excepted) != 1 || plan.Excepted[0].Unit != "a" || plan.Excepted[0].Resource() != "apps/v1/Deployment/shop/web" {
		t.Errorf("Excepted = %+v, want a's shop/web alone", plan.Excepted)
	}
	if len(plan.NotExcepted) != 1 || plan.NotExcepted[0].Unit != "c" || plan.NotExcepted[0].Kind != NotExceptedNotHeld {
		t.Errorf("NotExcepted = %+v, want c, holding none of what the Release names", plan.NotExcepted)
	}
}

// The report reads a Release rule's verdicts from Releases alone: a Unit's head Revision checked
// while the rule ran on each change still records its verdict, which is not the rule's now.
func TestEnforcementOfAReleaseRuleIgnoresUnitVerdicts(t *testing.T) {
	changed := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	c := routedServer(t, map[string]func(string) string{
		"/trigger": func(string) string {
			return fmt.Sprintf(`[{"Trigger":{"TriggerID":%q,"SpaceID":%q,"Slug":"rule","Event":"Release","ToolchainType":"Kubernetes/YAML","Warn":true,"UpdatedAt":%q}}]`,
				ruleTriggerID, appSpaceID, changed.Format(time.RFC3339))
		},
		"/space": func(string) string {
			return fmt.Sprintf(`[{"Space":{"SpaceID":%q,"TriggerIDs":[%q]}}]`, selectingSpaceID, ruleTriggerID)
		},
		"/target": func(string) string { return `[]` },
		"/unit": func(string) string {
			return fmt.Sprintf(`[{"Unit":{"UnitID":%q,"SpaceID":%q,"ToolchainType":"Kubernetes/YAML","ValidationTriggerIDs":{%q:%q}}}]`,
				unitD, selectingSpaceID, gateOfRule, ruleTriggerID)
		},
		"/release": func(where string) string {
			servedOnly(t, where)
			return latestReleases(changed)
		},
	})
	rows, err := Enforcement(context.Background(), c, "policy", nil)
	if err != nil {
		t.Fatalf("Enforcement: %v", err)
	}
	if len(rows) != 1 || rows[0].Event != EventRelease || rows[0].Passed != 2 || rows[0].Warnings != 1 {
		t.Errorf("rows = %+v, want the Release rule with the selecting Space's Release counted alone", rows)
	}
}
