// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package generic

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/confighub/sdk/core/configkit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/function/handler"
	"github.com/confighub/sdk/core/third_party/gaby"
)

// registerVetNoMergeConflicts registers the validating function that turns a Unit's
// outstanding merge conflicts into an ApplyGate.
//
// A merge reports what it could not do — a path the downstream owns, a path its protection
// protects, a path it could not locate, a downstream change an upstream deletion displaced
// — and those reports stay on the Unit until someone applies or dismisses them. Whether an
// unresolved merge should stop a Unit from being applied is a policy question, not a
// property of the merge, so it belongs in a Trigger a Space opts into rather than in the
// merge itself.
//
// By default it does not fail on the conflicts a guard caused (Guarded, GuardWithheld). A guard
// records why a value is what it is, and withholding the change that would overwrite it is the
// guard doing its job, not a merge that went wrong; a Space that wants to stop on them names
// them.
//
// The conflicts arrive in the FunctionContext, which the server fills only for the functions
// whose signatures include Conflicts.
func registerVetNoMergeConflicts(fh handler.FunctionRegistry, _ configkit.ConfigConverter, resourceProvider yamlkit.ResourceProvider) {
	if err := fh.RegisterFunction("vet-no-merge-conflicts", &handler.FunctionRegistration{
		FunctionSignature: api.FunctionSignature{
			FunctionName: "vet-no-merge-conflicts",
			Parameters: []api.FunctionParameter{
				{
					ParameterName: "reasons",
					Required:      false,
					Description: "Comma-separated conflict reasons to fail on: " + conflictReasonList(", ") + ". " +
						"Empty fails on every reason but " + guardConflictReasonList() + ", which a guard causes " +
						"by withholding a change to the value it guards.",
					DataType:         api.DataTypeCSV,
					Example:          "UnresolvedPath,DeleteShadowed",
					ValueConstraints: api.ValueConstraints{Regexp: conflictReasonsRegexp()},
				},
			},
			OutputInfo: &api.FunctionOutput{
				ResultName:  "passed",
				Description: "True if the unit has no outstanding merge conflicts of the specified reasons",
				OutputType:  api.OutputTypeValidationResult,
				Schema:      &api.ValidationResultListSchema,
			},
			Mutating:              false,
			Validating:            true,
			Include:               []api.FunctionContextPart{api.FunctionContextConflicts},
			Hermetic:              true,
			Idempotent:            true,
			Description:           "Fails a Unit with outstanding merge conflicts: upstream changes that could not be applied over its own. Conflicts a guard caused fail only when named. Fix: resolve or dismiss each conflict.",
			FunctionType:          api.FunctionTypeCustom,
			AffectedResourceTypes: []api.ResourceType{api.ResourceTypeAny},
		},
		Function: func(fArgs handler.FunctionImplementationArguments) (gaby.Container, any, error) {
			return genericFnVetNoMergeConflicts(resourceProvider, fArgs.FunctionContext, fArgs.ParsedData, fArgs.Arguments)
		},
	}); err != nil {
		slog.Error("failed to register function", "error", err)
	}
}

// conflictReasonList is every reason a merge reports, joined by a separator.
func conflictReasonList(separator string) string {
	reasons := api.KnownConflictReasons()
	names := make([]string, len(reasons))
	for i := range reasons {
		names[i] = string(reasons[i])
	}
	return strings.Join(names, separator)
}

// guardConflictReasonList names the reasons a guard causes, which the function does not fail on
// unless they are named.
func guardConflictReasonList() string {
	var names []string
	for _, reason := range api.KnownConflictReasons() {
		if api.ConflictReasonHasGuards(reason) {
			names = append(names, string(reason))
		}
	}
	return strings.Join(names, " and ")
}

// conflictReasonsRegexp matches a comma-separated list of known reasons, spaces allowed around
// each, so that a misspelled reason fails the invocation rather than selecting nothing and
// passing every Unit.
func conflictReasonsRegexp() string {
	reason := " *(" + conflictReasonList("|") + ") *"
	return "^(" + reason + "(," + reason + ")*)?$"
}

// parseConflictReasons turns the comma-separated argument into a set. An empty argument
// means the default: every reason a guard does not cause.
func parseConflictReasons(arg string) map[api.ConflictReason]struct{} {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return nil
	}
	reasons := map[api.ConflictReason]struct{}{}
	for _, reason := range strings.Split(arg, ",") {
		if reason = strings.TrimSpace(reason); reason != "" {
			reasons[api.ConflictReason(reason)] = struct{}{}
		}
	}
	return reasons
}

func genericFnVetNoMergeConflicts(_ yamlkit.ResourceProvider, functionContext *api.FunctionContext,
	parsedData gaby.Container, args []api.FunctionArgument) (gaby.Container, any, error) {
	var reasons map[api.ConflictReason]struct{}
	if len(args) > 0 {
		if arg, ok := args[0].Value.(string); ok {
			reasons = parseConflictReasons(arg)
		}
	}

	result := api.ValidationResult{Passed: true}
	for _, conflict := range functionContext.Conflicts {
		if reasons == nil {
			if api.ConflictReasonHasGuards(conflict.Reason) {
				continue
			}
		} else if _, selected := reasons[conflict.Reason]; !selected {
			continue
		}
		result.Passed = false
		result.Issues = append(result.Issues, api.Issue{
			Identifier: string(conflict.Reason),
			Message:    describeConflict(conflict),
		})
	}
	return parsedData, result, nil
}

// describeConflict says what the merge wanted to do and where, in one line.
func describeConflict(conflict api.MutationConflict) string {
	where := string(conflict.Resource.ResourceName)
	if conflict.Path != "" {
		where += " " + string(conflict.Path)
	}
	if conflict.Source.MutationType == "" {
		return fmt.Sprintf("a merge could not apply a change to %s", where)
	}
	return fmt.Sprintf("a merge could not apply %s to %s",
		strings.ToLower(string(conflict.Source.MutationType)), where)
}
