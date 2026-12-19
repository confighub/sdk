// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// A change can state the reasons it has for what it writes, so that a later operation has to
// know about them before overwriting. This is --guard: it says why the paths the operation wrote
// hold what they hold. --guard Override=Upstream is what keeps a local override against merges.
//
// On the command line each guard is one KEY=VALUE pair, the key naming a class of reason and the
// value the specific one:
//
//	Link=TransformPaths     this field is maintained by a link
//	RunAsRoot=LegacyImage   this value breaks a default policy because the image needs it
//
// --guard records guards that stay with the unit. --inherited-guard records guards that travel:
// a clone of the unit receives them, and a merge carries them to the units downstream.
//
// It names no path, which is the point. The paths are the ones the operation wrote.
// `cub unit set-guard --guard` spells the same flag with a resource and
// a path in front of it, because there it is guarding somewhere the command is not writing.
//
// It only ever adds and overwrites the keys it names. Retiring a guard is
// `cub unit set-guard --remove-guard`, which says so deliberately -- a removal is a decision
// about the Unit's policy rather than a by-product of writing a value.

const guardFlagUsage = "guard to record on the paths this change writes, as KEY=VALUE, which --clearance must then cover (repeatable; cub help guards)"

// parseGuardStampSpecs turns --guard flag values into the key/value map the wire carries.
func parseGuardStampSpecs(specs []string) (goclientnew.GuardStamp, error) {
	return parseGuardStampFlag("guard", specs)
}

// parseGuardStampFlag is parseGuardStampSpecs for a named flag, so an error names the flag that
// was typed.
func parseGuardStampFlag(flag string, specs []string) (goclientnew.GuardStamp, error) {
	stamp := goclientnew.GuardStamp{}
	for _, spec := range specs {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		key, value, found := strings.Cut(spec, "=")
		if !found || key == "" {
			return nil, fmt.Errorf("--%s %q must be KEY=VALUE", flag, spec)
		}
		stamp[key] = value
	}
	if len(stamp) == 0 {
		return nil, nil
	}
	return stamp, nil
}

// guardEdits is what --guard asks of the guards an entity stores: a Link, a Trigger or an
// Invocation. It takes the syntax --label does: KEY=VALUE sets one guard and KEY=- removes one,
// and the guards it does not name stay. A whole value of - clears them all. A nil *guardEdits is
// the flag not given, which changes nothing.
type guardEdits struct {
	clear bool
	// values holds the new value of each guard named, nil to remove it, as a merge patch has it.
	values map[string]any
}

// parseGuardEdits parses the --guard values of a command that writes an entity storing guards. An
// empty value, such as an unset shell variable gives, is refused: clearing the guards takes -, and
// ignoring the flag would report success on an update that did nothing with it.
func parseGuardEdits(specs []string) (*guardEdits, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	if slices.Contains(specs, "-") {
		if len(specs) > 1 {
			return nil, errors.New("--guard - clears every guard, and cannot be given with another --guard; use KEY=- to remove one")
		}
		return &guardEdits{clear: true}, nil
	}
	for _, spec := range specs {
		if strings.TrimSpace(spec) == "" {
			return nil, errors.New("--guard was given an empty value; use --guard KEY=VALUE to set a guard, KEY=- to remove one, or - to remove all")
		}
	}
	stamp, err := parseGuardStampSpecs(specs)
	if err != nil {
		return nil, err
	}
	edits := &guardEdits{values: map[string]any{}}
	for key, value := range stamp {
		if value == "-" {
			edits.values[key] = nil
		} else {
			edits.values[key] = value
		}
	}
	return edits, nil
}

// apply returns the guards of an entity written whole, given those it has.
func (e *guardEdits) apply(stored *goclientnew.GuardStamp) *goclientnew.GuardStamp {
	if e == nil {
		return stored
	}
	stamp := goclientnew.GuardStamp{}
	if stored != nil && !e.clear {
		maps.Copy(stamp, *stored)
	}
	for key, value := range e.values {
		if v, ok := value.(string); ok {
			stamp[key] = v
		} else {
			delete(stamp, key)
		}
	}
	return &stamp
}

// addToPatch adds the edits to the Guards of a merge patch, which merges an object key by key: the
// guards it does not name stay, null removes one, and null for the field clears them, where an
// empty object would change nothing.
func (e *guardEdits) addToPatch(patch map[string]any) {
	if e == nil {
		return
	}
	if e.clear {
		patch["Guards"] = nil
		return
	}
	guards, ok := patch["Guards"].(map[string]any)
	if !ok {
		guards = map[string]any{}
		patch["Guards"] = guards
	}
	maps.Copy(guards, e.values)
}

// parseStoredClearance parses the --clearance values of a command that writes an entity storing a
// clearance. The flag states the whole list, and - clears it, as an empty value does.
func parseStoredClearance(specs []string) (goclientnew.Clearance, error) {
	if len(specs) == 1 && specs[0] == "-" {
		return goclientnew.Clearance{}, nil
	}
	return parseClearanceSpecs(specs)
}

// formatGuardStamp renders guards back in the form the --guard flag takes, so what is displayed
// is what would be typed to set it again. Sorted, because a map has no order and a listing that
// reshuffles between runs is a listing nobody can diff.
func formatGuardStamp(stamp *goclientnew.GuardStamp) string {
	if stamp == nil || len(*stamp) == 0 {
		return ""
	}
	specs := make([]string, 0, len(*stamp))
	for key, value := range *stamp {
		specs = append(specs, key+"="+value)
	}
	sort.Strings(specs)
	return strings.Join(specs, " ")
}

// changeGuards holds the --guard flag shared by the commands that change configuration data: a
// function invocation, a run, a unit update, a promotion. Declared once because the flag means
// the same thing on each of them, for the reason changeClearance is.
var changeGuards []string

// addGuardFlag registers --guard on a command that writes configuration data.
func addGuardFlag(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&changeGuards, "guard", nil, guardFlagUsage)
}

const inheritedGuardFlagUsage = "inherited guard to record on the paths this change writes, as KEY=VALUE (repeatable). Unlike --guard, a clone of the unit receives it and a merge carries it to the units downstream. --clearance has to cover it, as it covers --guard, and a key may not be given to both"

// changeInheritedGuards holds --inherited-guard, the --guard of guards that travel downstream.
var changeInheritedGuards []string

// addInheritedGuardFlag registers --inherited-guard on a command that writes configuration data
// through the update or invoke APIs, which are the ones that take it.
func addInheritedGuardFlag(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&changeInheritedGuards, "inherited-guard", nil, inheritedGuardFlagUsage)
}

// inheritedGuardsJSON is guardsJSON for --inherited-guard.
func inheritedGuardsJSON() (string, error) {
	if len(changeInheritedGuards) == 0 {
		return "", nil
	}
	stamp, err := parseGuardStampFlag("inherited-guard", changeInheritedGuards)
	if err != nil || len(stamp) == 0 {
		return "", err
	}
	encoded, err := json.Marshal(stamp)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// guardsJSON renders the --guard flag for the wire, or "" when none was given. The guards travel
// as a JSON query parameter rather than a repeated scalar for the reason the clearance does:
// one grammar, parsed where it is written, rather than two that drift apart.
//
// A malformed flag is an error rather than an empty result. Dropping it would send the change
// with no guards and report success, so the operator would be told the reason was recorded when
// nothing was -- the silent failure the whole design is built to avoid.
func guardsJSON() (string, error) {
	if len(changeGuards) == 0 {
		return "", nil
	}
	stamp, err := parseGuardStampSpecs(changeGuards)
	if err != nil {
		return "", err
	}
	if len(stamp) == 0 {
		return "", nil
	}
	encoded, err := json.Marshal(stamp)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// triggerGuards and linkGuards hold the --guard flag on the entities that carry a standing one.
// Separate from changeGuards because they are stored and apply to every run, where the others
// describe one operation.
var (
	triggerGuards    []string
	linkGuards       []string
	invocationGuards []string
)

// storedGuardFlagUsage ends the description of --guard on a command that writes an entity storing
// guards.
const storedGuardFlagUsage = "Guards not named are kept; KEY=- removes one, and - removes all"

// addInvocationGuardFlag registers --guard on an invocation command.
func addInvocationGuardFlag(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&invocationGuards, "guard", nil,
		"reason to record on the paths this invocation's functions write, as KEY=VALUE (repeatable). A later operation must be cleared for it before overwriting those paths, the invocation's next run included, so --clearance has to cover it. A trigger running the invocation can add its own, which win per key. Part of the invocation's Hash. "+storedGuardFlagUsage)
}

// addTriggerGuardFlag registers --guard on a trigger command.
func addTriggerGuardFlag(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&triggerGuards, "guard", nil,
		"reason to record on the paths this trigger's function writes, as KEY=VALUE (repeatable). A later operation must be cleared for it before overwriting those paths, the trigger's next run included, so --clearance has to cover it. Part of the trigger's Hash: changing it changes what a re-run leaves behind. "+storedGuardFlagUsage)
}
