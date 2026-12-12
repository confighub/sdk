// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// The cub unit verbs -- restore, upgrade, merge and resolve -- each do one mode of cub unit update.
// Each registers the flags its mode uses, bound to the variables update's flags set, sets the mode
// and --patch, and calls runUnitUpdate, so a verb and the update it stands for cannot differ.

// unitVerbOutput says what a cub unit verb did, for its output: cub unit update reports that it
// updated a unit, and a verb says what it did to it. Nil while cub unit update runs.
type unitVerbOutput struct {
	// name is the verb, as "restore".
	name string
	// object is what follows the unit in a sentence about it, as " to Tag:v1", given the unit's
	// head revision before the write.
	object func(priorHeadRevisionNum int64) string
}

var unitVerb *unitVerbOutput

// result says what the verb did to the unit named unitName, which was at priorHead and is at head.
func (v *unitVerbOutput) result(unitName string, priorHead, head int64) string {
	object := v.object(priorHead)
	switch {
	case dryRun:
		return fmt.Sprintf("Dry run: would %s unit %s%s; nothing was written", v.name, unitName, object)
	case head == priorHead:
		// What it would have written is already there, or is held by a guard, which the conflicts
		// printed next report.
		return fmt.Sprintf("%s unit %s%s left its configuration as it was", capitalize(gerund(v.name)), unitName, object)
	case head == priorHead+1:
		return fmt.Sprintf("%s unit %s%s as revision %d", capitalize(pastTense(v.name)), unitName, object, head)
	default:
		return fmt.Sprintf("%s unit %s%s as revisions %d to %d", capitalize(pastTense(v.name)), unitName, object, priorHead+1, head)
	}
}

// objectText is an object that does not depend on the unit's head.
func objectText(text string) func(int64) string {
	return func(int64) string { return text }
}

func gerund(verb string) string {
	return strings.TrimSuffix(verb, "e") + "ing"
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// addUnitVerbFlags registers the flags every cub unit verb takes: what the write records, which
// units it writes, and how it waits and reports.
func addUnitVerbFlags(cmd *cobra.Command, verb string) {
	cmd.Flags().StringVar(&changeDescription, "change-desc", "", "change description recorded on the new revisions")
	requireForAgents(cmd, "change-desc")
	cmd.Flags().StringVar(&changesetSlug, "changeset", "", "open changeset to record the new revisions in")
	enableDryRunFlag(cmd)
	enableWhereFlag(cmd)
	enableFilterFlag(cmd)
	cmd.Flags().StringSliceVar(&unitIdentifiers, "unit", []string{}, "units to "+verb+", by slug or UUID, instead of naming one (can be repeated or comma-separated)")
	enableWaitFlag(cmd)
	addStandardDisplayFlags(cmd)
}

// unitsSelected says whether --where, --unit or --filter selects the units a verb acts on.
func unitsSelected() bool {
	return where != "" || len(unitIdentifiers) > 0 || filter != ""
}

// splitUnitVerbArgs splits the arguments of a unit verb into the unit, when one is named, and the
// operands that follow it. A verb acts on the unit named first or on the units --where, --unit or
// --filter select, and is given exactly one of the two. operand names the operand that follows
// the unit, for errors, and is empty when there is none.
func splitUnitVerbArgs(verb string, args []string, operands int, operand string) (unitArgs, rest []string, err error) {
	selecting := unitsSelected()
	switch {
	case len(args) > operands && selecting:
		return nil, nil, fmt.Errorf("name the unit to %s, or select units with --where, --unit or --filter, not both", verb)
	case len(args) > operands:
		return args[:1], args[1:], nil
	case !selecting && operands > 0:
		// One argument too few, which is either the unit or the operand, and is more likely the
		// unit with the operand left out.
		return nil, nil, fmt.Errorf("give the unit and the %s, or the %s alone with --where, --unit or --filter selecting the units to %s", operand, operand, verb)
	case !selecting:
		return nil, nil, fmt.Errorf("name the unit to %s, or select units with --where, --unit or --filter", verb)
	}
	return nil, args, nil
}

// revisionText names a revision specification in a sentence: a number, or a delta from priorHead,
// as the revision it is, and anything else as it was given.
func revisionText(spec string, priorHead int64) string {
	n, err := strconv.ParseInt(spec, 10, 64)
	switch {
	case err != nil:
		return spec
	case n < 0:
		return fmt.Sprintf("revision %d", priorHead+n)
	default:
		return fmt.Sprintf("revision %d", n)
	}
}

// checkSourceRangeFlags checks the flags that say what a verb takes from a source -- --to,
// --revisions, --change-order and --prior-revisions on cub unit upgrade and cub unit resolve. It
// refuses here, rather than leaving it to cub unit update's checks, so the errors name these flags.
// bulk says whether the verb acts on the units --where, --unit or --filter select.
func checkSourceRangeFlags(bulk bool) error {
	if mergeEnd != "" && len(mergeRevisions) > 0 {
		return errors.New("--revisions names the revisions to take, so --to cannot be used with it")
	}
	if changeorderSlug != "" {
		switch {
		case mergeEnd != "":
			return errors.New("--to cannot be used with --change-order; the end of the range is the change order's")
		case len(mergeRevisions) > 0:
			return errors.New("--revisions cannot be used with --change-order; the change order's range is what it promotes")
		case tag != "":
			return errors.New("--tag cannot be used with --change-order; the change order tags the revisions it promotes")
		}
	} else if priorRevisions != "" {
		return errors.New("--prior-revisions can only be used with --change-order")
	}
	if bulk {
		// A revision number names a different change on each source.
		if isRevisionNumberSelector(mergeEnd) {
			return fmt.Errorf("--to %s names a revision by number, and each source numbers its own; name a tag, changeset, change order or release, or name one unit", mergeEnd)
		}
		for _, selector := range mergeRevisions {
			from, to, _ := strings.Cut(selector, "..")
			if isRevisionNumberSelector(from) || isRevisionNumberSelector(to) {
				return fmt.Errorf("--revisions %s names a revision by number, and each source numbers its own; name a tag, changeset, change order or release, or name one unit", selector)
			}
		}
	}
	return nil
}
