// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package api

import (
	"fmt"
	"slices"
	"strings"
)

// knownConflictReasons is every reason a merge reports.
var knownConflictReasons = []ConflictReason{
	ConflictReasonSubtracted,
	ConflictReasonDeleteShadowed,
	ConflictReasonProtectedPath,
	ConflictReasonUnresolvedPath,
	ConflictReasonExclusiveWithheld,
	ConflictReasonExclusiveCleared,
	ConflictReasonGuarded,
	ConflictReasonGuardWithheld,
	ConflictReasonReplayFailed,
}

// KnownConflictReasons returns every reason a merge reports.
func KnownConflictReasons() []ConflictReason {
	return append([]ConflictReason(nil), knownConflictReasons...)
}

// ConflictReasonIsKnown reports whether a reason is one a merge reports.
func ConflictReasonIsKnown(reason ConflictReason) bool {
	return slices.Contains(knownConflictReasons, reason)
}

// ConflictReasonHasGuards reports whether conflicts of a reason name the guards that caused them.
func ConflictReasonHasGuards(reason ConflictReason) bool {
	return reason == ConflictReasonGuarded || reason == ConflictReasonGuardWithheld
}

// ConflictGuards returns the guards that withheld a conflict's write: Guards, or for a conflict
// recorded before Guards was, the one Guard it names.
func ConflictGuards(conflict *MutationConflict) []WithheldGuard {
	if len(conflict.Guards) > 0 {
		return conflict.Guards
	}
	if conflict.Guard != nil {
		return []WithheldGuard{*conflict.Guard}
	}
	return nil
}

// GuardSelector names a guard: a key, with any value or with one.
type GuardSelector struct {
	Key   string
	Value string
	// AnyValue is set for a selector written as a key alone.
	AnyValue bool
}

// ParseGuardSelector reads a guard named as "key" or "key=value".
func ParseGuardSelector(text string) (GuardSelector, error) {
	key, value, hasValue := strings.Cut(text, "=")
	key = strings.TrimSpace(key)
	if err := ValidateAnnotationKey(key); err != nil {
		return GuardSelector{}, fmt.Errorf("guard %q: %w", text, err)
	}
	if !hasValue {
		return GuardSelector{Key: key, AnyValue: true}, nil
	}
	if err := ValidateAnnotationValue(key, value); err != nil {
		return GuardSelector{}, fmt.Errorf("guard %q: %w", text, err)
	}
	return GuardSelector{Key: key, Value: value}, nil
}

// ParseGuardSelectors reads a list of guards named as "key" or "key=value".
func ParseGuardSelectors(texts []string) ([]GuardSelector, error) {
	selectors := make([]GuardSelector, 0, len(texts))
	for _, text := range texts {
		selector, err := ParseGuardSelector(text)
		if err != nil {
			return nil, err
		}
		selectors = append(selectors, selector)
	}
	return selectors, nil
}

// Matches reports whether a selector names a guard.
func (g GuardSelector) Matches(guard WithheldGuard) bool {
	return g.Key == guard.Key && (g.AnyValue || g.Value == guard.Value)
}

// GuardsSelected reports whether the selectors name every guard that withheld a conflict. A
// conflict no guard withheld is not selected by naming guards.
func GuardsSelected(selectors []GuardSelector, guards []WithheldGuard) bool {
	if len(guards) == 0 {
		return false
	}
	for _, guard := range guards {
		named := false
		for _, selector := range selectors {
			if selector.Matches(guard) {
				named = true
				break
			}
		}
		if !named {
			return false
		}
	}
	return true
}
