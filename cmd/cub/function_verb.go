// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"strings"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

// FunctionKindMode constrains which kinds of functions a verb-scoped command
// (vet/get/set) will accept. ModeAny is the escape hatch used by
// `cub function do` / `cub function exec`.
type FunctionKindMode int

const (
	ModeAny         FunctionKindMode = iota // do / exec: any kind
	ModeValidating                          // vet: Validating=true only
	ModeNonMutating                         // get: Mutating=false
	ModeMutating                            // set: Mutating=true only
)

func (m FunctionKindMode) verb() string {
	switch m {
	case ModeValidating:
		return "vet"
	case ModeNonMutating:
		return "get"
	case ModeMutating:
		return "set"
	}
	return "do"
}

// resolveFunctionNameForVerb implements the verb-prefix convenience:
//
//	cub function set image      → set-image
//	cub function vet placeholders → vet-placeholders
//	cub function get replicas   → get-replicas
//
// The rewrite happens only when all three conditions hold:
//  1. The verb is vet/get/set (ModeAny returns the name unchanged).
//  2. The name does not already start with the corresponding verb prefix.
//  3. The as-typed name is not a registered function but <prefix><name> is.
//
// Signatures are sourced from the on-disk cache of builtin functions populated by
// listAndMaybeSaveFunctions. If the initial lookup misses, the functions are
// listed once more (for --channel too, when set) before giving up.
// When neither form resolves, the original name is returned so the downstream
// kind-validation error message refers to what the user actually typed.
func resolveFunctionNameForVerb(mode FunctionKindMode, name string) string {
	if mode == ModeAny || name == "" {
		return name
	}
	prefix := mode.verb() + "-"
	if strings.HasPrefix(name, prefix) {
		return name
	}

	cached, _ := loadFunctions()
	sigs := flattenFunctionSignatures(cached)
	lookup := func() (string, bool) {
		if _, ok := sigs[name]; ok {
			return name, true
		}
		if _, ok := sigs[prefix+name]; ok {
			return prefix + name, true
		}
		return "", false
	}

	if resolved, ok := lookup(); ok {
		return resolved
	}
	// Cache miss: best-effort refresh, then retry once. Pass --channel
	// through so the functions they serve participate in the convenience.
	// Such a listing is not cached, so its signatures are merged from the
	// response rather than re-read from the cache.
	if _, funcs, err := listAndMaybeSaveFunctions(currentFunctionHost(), ""); err == nil {
		addFunctionSignatures(sigs, funcs)
		if resolved, ok := lookup(); ok {
			return resolved
		}
	}
	if !currentFunctionHost().isBuiltin() {
		// Also refresh the builtin entity so verb-prefix resolution against
		// builtin functions still works when --channel is set but
		// the short name refers to a builtin.
		if _, funcs, err := listAndMaybeSaveFunctions(functionHost{}, ""); err == nil {
			addFunctionSignatures(sigs, funcs)
			if resolved, ok := lookup(); ok {
				return resolved
			}
		}
	}
	return name
}

// validateFunctionKinds rejects function invocations (direct, via triggers, or
// via invocations) whose kind doesn't match the verb's permitted set.
//
// Function signatures come from the on-disk cache of builtin functions populated
// by listAndMaybeSaveFunctions, topped up from a fresh listing on a miss. Trigger and Invocation function names come from the
// entities that newFunctionInvocationsRequest already resolved while
// constructing the request body (resolvedTriggers / resolvedInvocations).
func validateFunctionKinds(mode FunctionKindMode, body *goclientnew.FunctionInvocationsRequest) error {
	if mode == ModeAny {
		return nil
	}

	names := invokedFunctionNames(body)
	if len(names) == 0 {
		return fmt.Errorf("no functions specified")
	}

	sigs := functionSignaturesFor(names)
	for _, n := range names {
		sig, ok := sigs[n]
		if !ok {
			return fmt.Errorf(
				"function %q not found in cached signatures; run 'cub function list' to refresh",
				n,
			)
		}
		if err := checkFunctionKind(mode, n, sig); err != nil {
			return err
		}
	}
	return nil
}

// invokedFunctionNames lists the functions a request runs: those it invokes
// directly, and those of the Triggers and Invocations it names, which
// newFunctionInvocationsRequest resolved while building it.
func invokedFunctionNames(body *goclientnew.FunctionInvocationsRequest) []string {
	var names []string
	if body.FunctionInvocations != nil {
		for _, inv := range *body.FunctionInvocations {
			if inv.FunctionName != "" {
				names = append(names, inv.FunctionName)
			}
		}
	}
	for _, t := range resolvedTriggers {
		if t.FunctionName != "" {
			names = append(names, t.FunctionName)
		}
	}
	// An Invocation calls a list of functions, and each of them counts.
	for _, inv := range resolvedInvocations {
		if inv.FunctionInvocations == nil {
			continue
		}
		for _, function := range *inv.FunctionInvocations {
			if function.FunctionName != "" {
				names = append(names, function.FunctionName)
			}
		}
	}
	return names
}

// functionSignaturesFor returns the signatures of functions by name, from the
// on-disk cache of functions populated by listAndMaybeSaveFunctions, topped up
// from a fresh listing when it lacks one of names. A name it cannot find is
// left out.
func functionSignaturesFor(names []string) map[string]goclientnew.FunctionSignature {
	cached, _ := loadFunctions()
	sigs := flattenFunctionSignatures(cached)
	missing := func() bool {
		for _, n := range names {
			if _, ok := sigs[n]; !ok {
				return true
			}
		}
		return false
	}
	if !missing() {
		return sigs
	}
	// Best-effort refresh. Include --channel if set so the
	// functions they serve are validated against their own catalog. Such a
	// listing is not cached, so its signatures are merged from the response.
	if _, funcs, err := listAndMaybeSaveFunctions(currentFunctionHost(), ""); err == nil {
		addFunctionSignatures(sigs, funcs)
	}
	// If that refresh didn't resolve everything, top up with builtin.
	if missing() && !currentFunctionHost().isBuiltin() {
		if _, funcs, err := listAndMaybeSaveFunctions(functionHost{}, ""); err == nil {
			addFunctionSignatures(sigs, funcs)
		}
	}
	return sigs
}

// flattenFunctionSignatures collapses the entity→toolchain→function map into
// a single map keyed by function name. If multiple toolchains define the same
// name, the last one wins; in practice name collisions across toolchains are
// not expected for ConfigHub-managed functions.
func flattenFunctionSignatures(cached functionsByEntity) map[string]goclientnew.FunctionSignature {
	out := map[string]goclientnew.FunctionSignature{}
	for _, byToolchain := range cached {
		addFunctionSignatures(out, byToolchain)
	}
	return out
}

// addFunctionSignatures adds one entity's signatures to sigs, keyed by
// function name, with the same last-one-wins rule as flattenFunctionSignatures.
func addFunctionSignatures(sigs map[string]goclientnew.FunctionSignature, byToolchain functionsByToolchain) {
	for _, byName := range byToolchain {
		for name, sig := range byName {
			sigs[name] = sig
		}
	}
}

// functionKindCommandLabel is the command prefix used in kind-mismatch error
// messages. Defaults to the `cub function` verbs; `cub invocation invoke`
// overrides it so its errors name the command the user actually ran.
var functionKindCommandLabel = "cub function"

func checkFunctionKind(mode FunctionKindMode, name string, sig goclientnew.FunctionSignature) error {
	cmd := fmt.Sprintf("%s %s", functionKindCommandLabel, mode.verb())
	switch mode {
	case ModeValidating:
		if !sig.Validating {
			return fmt.Errorf("'%s' only accepts validating functions; %q is not validating", cmd, name)
		}
	case ModeNonMutating:
		if sig.Mutating {
			return fmt.Errorf("'%s' rejects mutating functions; %q is mutating", cmd, name)
		}
	case ModeMutating:
		if !sig.Mutating {
			return fmt.Errorf("'%s' only accepts mutating functions; %q is not mutating", cmd, name)
		}
	}
	return nil
}

// registerFunctionVerbFlags copies the flag set from `functionDoCmd` onto a
// verb-scoped command. This keeps vet/get/set in sync with do's flag surface
// without duplicating registrations.
func registerFunctionVerbFlags(cmd *cobra.Command) {
	// Reuse functionDoCmd's flag registration pattern. We cannot call
	// functionDoCmd.Flags() directly because flag values are shared globals;
	// registering the same flag twice on different commands is fine since
	// spf13/cobra namespaces per-command by pointer.
	cmd.Flags().StringVar(&functionChannel, "channel", "", channelFlagUsage)
	enableShowFlag(cmd)
	cmd.Flags().StringVar(&changeDescription, "change-desc", "", "change description")
	cmd.Flags().StringVar(&functionChangesetSlug, "changeset", "", "changeset to associate units with")
	cmd.Flags().StringSliceVar(&unitIdentifiers, "unit", []string{}, "target specific units by slug or UUID (can be repeated or comma-separated)")
	cmd.Flags().StringVar(&revisionIdentifier, "revision", "", "target a specific revision (format: unit-slug/revision-number, e.g. mydeployment/3)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "dry run mode: execute functions but skip updating configuration data")
	cmd.Flags().BoolVar(&protectChange, "protect", false, "record each unit's Override guard (Override=Upstream, or Override=External for a unit with no upstream unit) on the paths this change writes, so a later merge does not overwrite them")
	_ = cmd.Flags().MarkDeprecated("protect", "use --guard Override=Upstream, or Override=External for a unit with no upstream unit, with --clearance for it; --protect records that guard on each unit")
	// The other two of the same family. A verb command runs the same invocation path as
	// function do, so leaving these off made a guarded Unit refuse the write with no way to
	// say the reason was understood, and no way to state a new one.
	addClearanceFlag(cmd)
	addGuardFlag(cmd)
	addInheritedGuardFlag(cmd)
	cmd.Flags().StringSliceVar(&functionTriggerIdentifiers, "trigger", []string{}, "execute triggers by UUID, slug, or space/slug (can be repeated or comma-separated)")
	cmd.Flags().StringSliceVar(&functionInvocationIdentifiers, "invocation", []string{}, "execute invocations by UUID, slug, or space/slug (can be repeated or comma-separated)")
	cmd.Flags().BoolVar(&updateValidationResults, "update-validation-results", false, "update ValidationErrors and ValidationWarnings on units based on trigger results, with the ValidationResults behind them (requires --trigger)")
	cmd.Flags().BoolVar(&updateValidationResults, "update-apply-gates", false, "deprecated alias for --update-validation-results")
	_ = cmd.Flags().MarkDeprecated("update-apply-gates", "use --update-validation-results")
	enableWhereFlag(cmd)
	enableFilterFlag(cmd)
	addStandardDisplayFlags(cmd)
	enableWaitFlag(cmd)
	enableDisplayMutationsFlag(cmd)
	cmd.Flags().StringVar(&resourceType, "resource-type", "", invokeResourceTypeFlagUsage)
	cmd.Flags().StringVar(&whereData, "where-data", "", "where data filter")
	cmd.Flags().StringVar(&whereResource, "where-resource", "", "filter which resources the function operates on")
	addResourceFlag(cmd)
	cmd.Flags().StringVar(&functionToolchainType, "toolchain", "Kubernetes/YAML", "Toolchain type for the function invocations")
	addFunctionOtherDataFlags(cmd.Flags())
	addIncludeContextFlags(cmd.Flags())
	enableOutputFileFlag(cmd)
}
