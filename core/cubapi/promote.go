// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/google/uuid"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// PromoteRefusedError is returned when the entry gates of a Stage the promotion enters do not
// hold. Nothing was written. Result names every gate evaluated and whether it holds, so a caller
// can show all of what is holding the Stage rather than only the first.
type PromoteRefusedError struct {
	Result *goclientnew.PromoteResult
}

// FailedGates returns the messages of the gates that do not hold, in the order they were
// evaluated.
func (e *PromoteRefusedError) FailedGates() []string {
	var failed []string
	if e.Result == nil {
		return nil
	}
	for _, stage := range e.Result.Stages {
		for _, gate := range stage.Gates {
			if !gate.Satisfied {
				failed = append(failed, gate.Message)
			}
		}
	}
	return failed
}

// Error names each Stage refused and, under it, what holds it, one line per reason with the
// Variants that share it listed beneath.
func (e *PromoteRefusedError) Error() string {
	var refusals []string
	if e.Result != nil {
		for i := range e.Result.Stages {
			stage := &e.Result.Stages[i]
			lines := DescribeFailedGates(stage)
			if len(lines) == 0 {
				continue
			}
			refusal := fmt.Sprintf("unable to promote to stage '%s'", stage.Name)
			// A single reason follows the Stage on its line, with any Variants under it.
			reasons := 0
			for _, line := range lines {
				if !strings.HasPrefix(line, "  ") {
					reasons++
				}
			}
			if reasons == 1 {
				refusals = append(refusals, refusal+": "+strings.Join(lines, "\n"))
				continue
			}
			refusals = append(refusals, refusal+":\n  "+strings.Join(lines, "\n  "))
		}
	}
	if len(refusals) == 0 {
		return "the promotion was refused by its gates"
	}
	return strings.Join(refusals, "\n")
}

// gateReasonPhrases are what a Stage's failed gates say of the Variants, singular and plural, for
// the reasons whose message differs between Variants only in the Variant it names. Gates with one
// of these reasons are listed together under one line.
var gateReasonPhrases = map[string][2]string{
	"NotPromoted":     {"has not taken the change order", "have not taken the change order"},
	"NotReleased":     {"has taken the change order but has not released it", "have taken the change order but have not released it"},
	"NoRelease":       {"has not published a release carrying the change order", "have not published a release carrying the change order"},
	"NoReleaseTarget": {"has no ReleaseTargetID, so its health cannot be determined", "have no ReleaseTargetID, so their health cannot be determined"},
}

// DescribeFailedGates describes the gates of a Stage that do not hold, one line per reason. The
// Variants that share a reason are listed on the lines indented under it, those of one Component
// on one line, as <component>/<variant>. A gate whose reason is particular to its Variant is a
// line of its own, its message. A Variant that has not released the change is not also said to
// have published no release carrying it, which is the same thing.
func DescribeFailedGates(stage *goclientnew.PromoteStageResult) []string {
	notReleased := map[string]bool{}
	for _, gate := range stage.Gates {
		if !gate.Satisfied && gate.Reason == "NotReleased" {
			notReleased[gateSpaceKey(gate)] = true
		}
	}

	type group struct {
		reason   string
		variants []string
	}
	// Each line is a group of Variants or, with a nil group, a message.
	type line struct {
		group   *group
		message string
	}
	var lines []line
	groups := map[string]*group{}
	for _, gate := range stage.Gates {
		if gate.Satisfied {
			continue
		}
		if gate.Reason == "NoRelease" && notReleased[gateSpaceKey(gate)] {
			continue
		}
		variant := gate.Variant
		if variant == "" {
			variant = gate.SpaceSlug
		}
		if _, grouped := gateReasonPhrases[gate.Reason]; !grouped || variant == "" {
			message := strings.TrimPrefix(gate.Message, fmt.Sprintf("unable to promote to stage '%s', ", stage.Name))
			lines = append(lines, line{message: message})
			continue
		}
		g := groups[gate.Reason]
		if g == nil {
			g = &group{reason: gate.Reason}
			groups[gate.Reason] = g
			lines = append(lines, line{group: g})
		}
		if !slices.Contains(g.variants, variant) {
			g.variants = append(g.variants, variant)
		}
	}

	in := ""
	if stage.PreviousStage != "" {
		in = " in " + stage.PreviousStage
	}
	var described []string
	for _, l := range lines {
		if l.group == nil {
			described = append(described, l.message)
			continue
		}
		phrases := gateReasonPhrases[l.group.reason]
		if len(l.group.variants) == 1 {
			described = append(described, fmt.Sprintf("Variant '%s'%s %s", l.group.variants[0], in, phrases[0]))
			continue
		}
		described = append(described, fmt.Sprintf("%d variants%s %s:", len(l.group.variants), in, phrases[1]))
		for _, names := range variantsByComponent(l.group.variants) {
			described = append(described, "  "+strings.Join(names, ", "))
		}
	}
	return described
}

// gateSpaceKey identifies the Space a gate was evaluated for.
func gateSpaceKey(gate goclientnew.PromoteGateResult) string {
	if gate.SpaceID != uuid.Nil {
		return gate.SpaceID.String()
	}
	return gate.SpaceSlug
}

// variantsByComponent splits <component>/<variant> names by Component, in the order each
// Component is first named. Names without a Component are together.
func variantsByComponent(variants []string) [][]string {
	var order []string
	byComponent := map[string][]string{}
	for _, variant := range variants {
		component, _, found := strings.Cut(variant, "/")
		if !found {
			component = ""
		}
		if _, seen := byComponent[component]; !seen {
			order = append(order, component)
		}
		byComponent[component] = append(byComponent[component], variant)
	}
	split := make([][]string, 0, len(order))
	for _, component := range order {
		split = append(split, byComponent[component])
	}
	return split
}

// Promote asks the server to promote changes into the downstream variants a request selects. The
// server selects the Spaces, evaluates any ChangeWorkflow gates, and decides what each Unit and
// Link needs, so every client promotes the same way.
//
// With dryRun set, or req.DryRun, nothing is written and the result describes what would happen. A partial
// success (some Unit or Link write failed, each carrying its own error) is returned as a result
// rather than an error; check each result's Error. A refusal by the gates is a
// *PromoteRefusedError carrying the result.
func Promote(ctx context.Context, c *Client, req goclientnew.PromoteRequest, dryRun bool,
	with ...func(*goclientnew.PromoteParams)) (*goclientnew.PromoteResult, error) {
	params := &goclientnew.PromoteParams{}
	if dryRun {
		req.DryRun = true
		// Also as the deprecated query parameter, which is all a server that predates DryRun in
		// the body reads: sent only in the body, a dry run would be applied there.
		params.DryRun = &dryRun
	}
	for _, fn := range with {
		fn(params)
	}

	res, err := c.API.PromoteWithResponse(ctx, params, req)
	if err == nil && res != nil && res.JSON409 != nil {
		return nil, &PromoteRefusedError{Result: res.JSON409}
	}
	if IsAPIError(err, res) {
		return nil, InterpretErrorGeneric(err, res)
	}

	// 200 when every write succeeded, 207 when some failed; both carry a result.
	result := res.JSON200
	if result == nil {
		result = res.JSON207
	}
	if result == nil {
		return nil, errors.New("cubapi: promote returned no result")
	}
	return result, nil
}

// WithPromoteMutations asks a promotion for each Unit write's Mutations: what it changed, or on a
// dry run what it would change.
func WithPromoteMutations(params *goclientnew.PromoteParams) {
	params.Include = appendInclude(params.Include, "Mutations")
}

// WithPromoteDiff asks a promotion for each Unit write's Diff: what it changed, or on a dry run
// what it would change, path by path with the values on both sides.
func WithPromoteDiff(params *goclientnew.PromoteParams) {
	params.Include = appendInclude(params.Include, "Diff")
}

// WithPromoteDiffContext adds to each Diff [WithPromoteDiff] asks for the unchanged paths around
// its changes, as ChangeType None. It needs WithPromoteDiff.
func WithPromoteDiffContext(params *goclientnew.PromoteParams) {
	params.Include = appendInclude(params.Include, "Context")
}

// WithPromoteConfigData asks a promotion for the configuration each Unit write produced, or on a
// dry run would produce.
func WithPromoteConfigData(params *goclientnew.PromoteParams) {
	params.Include = appendInclude(params.Include, "ConfigData")
}

// appendInclude adds a name to a comma-separated include parameter, so that the with mutators
// combine rather than each replacing the last.
func appendInclude(include *string, name string) *string {
	if include == nil || *include == "" {
		return &name
	}
	combined := *include + "," + name
	return &combined
}
