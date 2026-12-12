// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/confighub/sdk/core/function/api"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
)

// invokeIncludes asks an invocation for the parts of its result the output modes are going to
// display: the configuration it produced, and the Diff of what it changed for -o mutations. The
// response carries the configuration only when the invocation changed it -- right for the
// executor boundary, where re-sending what was just sent is waste -- so displaying an unchanged
// one would otherwise cost a second request. Each is requested only when needed, since most
// invocations want neither.
func invokeIncludes(includeDiff bool) *string {
	var names []string
	if dataOnly || verbose || effectiveShow() == ShowData {
		names = append(names, "ConfigData")
	}
	if includeDiff || shouldDisplayMutations() {
		names = append(names, "Diff")
	}
	if len(names) == 0 {
		return nil
	}
	s := strings.Join(names, ",")
	return &s
}

// responseConfigData returns the configuration a function response describes. It is on the
// response when the invocation changed it, or when the caller asked for it with
// invokeIncludes. The fetch is the fallback for neither: a caller that did not ask
// and an invocation that changed nothing. Returns "" if there is no Unit to fetch from, which
// is the Revision-invocation case.
func responseConfigData(respMsg *goclientnew.FunctionInvocationsResponse) (string, error) {
	if respMsg.ConfigData != "" {
		return respMsg.ConfigData, nil
	}
	if respMsg.UnitID == uuid.Nil || respMsg.SpaceID == uuid.Nil {
		return "", nil
	}
	return fetchUnitData(respMsg.SpaceID, respMsg.UnitID)
}

// unitDisplayName returns the unit slug with ID in parentheses if available, otherwise just the UUID.
func unitDisplayName(respMsg *goclientnew.FunctionInvocationsResponse) string {
	if respMsg.UnitSlug != "" {
		return fmt.Sprintf("%s (%s)", unitDisplaySlug(respMsg), respMsg.UnitID.String())
	}
	return respMsg.UnitID.String()
}

// unitDisplaySlug returns <space>/<unit>, or as much of it as the response has, or the UUID.
func unitDisplaySlug(respMsg *goclientnew.FunctionInvocationsResponse) string {
	switch {
	case respMsg.UnitSlug == "":
		return respMsg.UnitID.String()
	case respMsg.SpaceSlug == "":
		return respMsg.UnitSlug
	}
	return respMsg.SpaceSlug + "/" + respMsg.UnitSlug
}

// functionDisplayName returns the function name if available, otherwise the index.
func functionDisplayName(functionName string, index int) string {
	if functionName != "" {
		return functionName
	}
	return fmt.Sprintf("#%d", index)
}

// displayAttributeValue prints a single attribute value with labeled fields.
func displayAttributeValue(av *api.AttributeValue, indent string) {
	description := ""
	if av.Details != nil && av.Details.Description != "" {
		description = av.Details.Description
	}
	// DataType not shown because it often can be inferred from the value.
	// If needed, it's in the JSON.
	tprint("%s  Value: %v  Path: %s  Resource: %s  Type: %s",
		indent, av.Value, av.Path, av.ResourceName, av.ResourceType)
	if av.Score != "" {
		tprint("%s    Score: %s", indent, av.Score)
	}
	if description != "" {
		tprint("%s    Description: %s", indent, description)
	}
	displayIssues(av.Issues, indent)
}

// displayResourceInfo prints a single resource info entry.
func displayResourceInfo(ri *api.ResourceInfo) {
	tprint("  Resource: %s  Type: %s", ri.ResourceName, ri.ResourceType)
}

// displayResource prints a single resource entry with its body.
func displayResource(r *api.Resource) {
	tprint("  Resource: %s  Type: %s:", r.ResourceName, r.ResourceType)
	tprintRaw(r.ResourceBody)
}

// displayResponseError prints a response error with details on separate indented lines.
func displayResponseError(respErr *goclientnew.ResponseError) {
	detail := detailView()
	detail.Append([]string{strings.ToUpper("Error"), respErr.Message})
	detail.Render()
	for _, d := range respErr.Details {
		tprint("  %s", d)
	}
}

// displayIssues prints issues if present.
func displayIssues(issues []api.Issue, indent string) {
	for _, issue := range issues {
		if issue.Identifier != "" {
			tprint("%s  Issue [%s]: %s", indent, issue.Identifier, issue.Message)
		} else {
			tprint("%s  Issue: %s", indent, issue.Message)
		}
	}
}

// displayValidationResult prints a single validation result with its details.
func displayValidationResult(vr *api.ValidationResult) {
	funcDisplay := functionDisplayName(vr.FunctionName, vr.Index)
	tprint("  Passed: %v  Function: %s", vr.Passed, funcDisplay)
	if vr.MaxScore != "" {
		tprint("    MaxScore: %s", vr.MaxScore)
	}
	for _, detail := range vr.Details {
		tprint("  %s", detail)
	}
	displayIssues(vr.Issues, "  ")
	if len(vr.FailedAttributes) > 0 {
		tprintRaw("    Attributes:")
		for j := range vr.FailedAttributes {
			displayAttributeValue(&vr.FailedAttributes[j], "  ")
		}
	}
}

// invocationFailed reports whether an invocation failed on the Unit or Revision one response is
// for. An Error alone is enough: a server could report Success for a Unit whose functions ran
// but whose result was not saved, with the reason in Error.
func invocationFailed(respMsg *goclientnew.FunctionInvocationsResponse) bool {
	return !respMsg.Success || respMsg.Error != nil
}

// invocationChangedData reports whether an invocation changed the configuration data of the Unit
// or Revision one response is for, or on a dry run would. Mutators names the functions that
// proposed a change, but the guards decide what of it lands: a write they withheld entirely
// comes back with its conflicts and no new mutations.
func invocationChangedData(respMsg *goclientnew.FunctionInvocationsResponse) bool {
	if len(respMsg.Mutators) == 0 {
		return false
	}
	withheldEntirely := !respMsg.HasNewMutations && respMsg.Conflicts != nil && len(*respMsg.Conflicts) > 0
	return !withheldEntirely
}

// awaitInvocationTriggers waits for the triggers of the Units an invocation wrote, when the
// command waits, and reports the validation errors and warnings they leave. The command reports
// what it changed, so it waits only on a Unit whose data the write changed: a dry run wrote
// nothing, and neither did an invocation that failed, read or validated without changing
// anything, or had its every change withheld by guards. Those have no triggers running, and
// their validation results are whatever an earlier change left.
func awaitInvocationTriggers(respMsgs *[]goclientnew.FunctionInvocationsResponse) {
	if !wait || dryRun {
		return
	}
	var written []unitToAwait
	for i := range *respMsgs {
		respMsg := &(*respMsgs)[i]
		if !invocationFailed(respMsg) && respMsg.RevisionID == uuid.Nil && invocationChangedData(respMsg) {
			written = append(written, unitToAwait{unitID: respMsg.UnitID, spaceID: respMsg.SpaceID, revisionNum: respMsg.HeadRevisionNum})
		}
	}
	awaitUnitsTriggers(written)
}

// failedInvocationsError is the error a command returns when the invocation failed on some of
// the Units or Revisions it reached, after their responses have been displayed. Nil when none
// failed.
func failedInvocationsError(respMsgs *[]goclientnew.FunctionInvocationsResponse) error {
	failed := 0
	for i := range *respMsgs {
		if invocationFailed(&(*respMsgs)[i]) {
			failed++
		}
	}
	if failed == 0 {
		return nil
	}
	return partialFailure(len(*respMsgs)-failed, failed, "function invocation failed on %d of %d units", failed, len(*respMsgs))
}

// hasFunctionOutput reports whether the functions returned anything for the Unit or Revision one
// response is for: a function can return an empty list, or YAML holding nothing, where it found
// nothing to report, as get-yq does where its expression selects nothing.
func hasFunctionOutput(respMsg *goclientnew.FunctionInvocationsResponse) bool {
	for outputType, outputData := range respMsg.Outputs {
		outputBytes, err := base64.StdEncoding.DecodeString(outputData)
		if err != nil {
			return true
		}
		output := strings.TrimSpace(string(outputBytes))
		if outputType == string(api.OutputTypeYAML) {
			var payload api.YAMLPayload
			if err := json.Unmarshal(outputBytes, &payload); err == nil {
				output = strings.TrimSpace(payload.Payload)
				if output == "null" {
					// The value at a path the resource does not have, which is an answer.
					return true
				}
			}
		}
		if output != "" && output != "null" && output != "[]" {
			return true
		}
	}
	return false
}

// nothingToReport reports whether an invocation succeeded on a Unit and left nothing to say about
// it: no output, no change to its configuration data, and no change withheld. --verbose says it.
func nothingToReport(respMsg *goclientnew.FunctionInvocationsResponse) bool {
	return !verbose && respMsg.RevisionID == uuid.Nil && !invocationFailed(respMsg) &&
		!invocationChangedData(respMsg) && !hasFunctionOutput(respMsg) &&
		(respMsg.Conflicts == nil || len(*respMsg.Conflicts) == 0)
}

// maxUnreportedUnits is how many of the Units with nothing to report are named.
const maxUnreportedUnits = 10

// displayUnreportedUnits says which Units the functions ran on with nothing to report, in one line
// rather than an entry for each.
func displayUnreportedUnits(names []string) {
	if len(names) == 0 {
		return
	}
	units, more := "unit", ""
	if len(names) > 1 {
		units = fmt.Sprintf("%d units:", len(names))
	}
	if len(names) > maxUnreportedUnits {
		more = fmt.Sprintf(", and %d more (--verbose lists each)", len(names)-maxUnreportedUnits)
		names = names[:maxUnreportedUnits]
	}
	tprint("No output or change from %s %s%s", units, strings.Join(names, ", "), more)
}

func outputFunctionInvocationResponse(respMsgs *[]goclientnew.FunctionInvocationsResponse) {
	if !quiet && effectiveShow() == ShowDefault {
		var unreported []string
		defer func() { displayUnreportedUnits(unreported) }()
		var reported []goclientnew.FunctionInvocationsResponse
		for i := range *respMsgs {
			if respMsg := &(*respMsgs)[i]; nothingToReport(respMsg) {
				unreported = append(unreported, unitDisplaySlug(respMsg))
			} else {
				reported = append(reported, *respMsg)
			}
		}
		respMsgs = &reported
	}
	for i := range *respMsgs {
		respMsg := &(*respMsgs)[i]
		failed := invocationFailed(respMsg)
		if !quiet && !outputOnly && !dataOnly && !outputValuesOnly && !outputRaw {
			statusVerb := "failed"
			if !failed {
				statusVerb = "succeeded"
			}
			unitDisplay := unitDisplayName(respMsg)
			if respMsg.RevisionID != uuid.Nil {
				tprint("Function(s) %s on revision %s of unit %s", statusVerb, respMsg.RevisionID.String(), unitDisplay)
			} else {
				tprint("Function(s) %s on unit %s", statusVerb, unitDisplay)
			}
			if respMsg.Error != nil {
				displayResponseError(respMsg.Error)
			}
		}
		// A failed invocation changed nothing, whatever data its functions proposed.
		if !failed && (dataOnly || (!quiet && !outputOnly && !outputValuesOnly && !outputRaw)) {
			if dataOnly || invocationChangedData(respMsg) {
				// Don't use detailView to print the data because it pads the entire width with spaces.
				if !dataOnly {
					if verbose {
						tprintRaw("CONFIGDATA\n---------\n")
					} else if dryRun {
						tprintRaw("Config data would change")
					} else {
						tprintRaw("Config data changed")
					}
				}
				if dataOnly || verbose {
					data, err := responseConfigData(respMsg)
					failOnError(err)
					if len(data) != 0 {
						tprintRaw(data)
					}
				}
			} else if !dataOnly && len(respMsg.Outputs) == 0 {
				if dryRun {
					tprintRaw("Config data would not change")
				} else {
					tprintRaw("Config data not changed")
				}
			}
		}
		if !failed && !quiet && !outputOnly && !dataOnly && !outputValuesOnly && !outputRaw && respMsg.RevisionID == uuid.Nil {
			space := respMsg.SpaceSlug
			if space == "" {
				space = respMsg.SpaceID.String()
			}
			displayWriteConflicts(space, respMsg.UnitSlug, respMsg.Conflicts, dryRun)
		}
		if (outputOnly || (!quiet && !dataOnly && !outputValuesOnly)) && len(respMsg.Outputs) != 0 {
			// Don't use detailView to print the output because it pads the entire width with spaces.
			if !outputOnly && !outputValuesOnly && !outputRaw {
				tprintRaw("OUTPUT\n------\n")
			}

			// Handle all output types
			for outputType, outputData := range respMsg.Outputs {
				if len(outputData) == 0 {
					continue
				}

				outputBytes, err := base64.StdEncoding.DecodeString(outputData)
				if err != nil {
					tprintRaw(outputData)
					failOnError(fmt.Errorf("%s: Failed to decode output", err.Error()))
				}
				if strings.TrimSpace(string(outputBytes)) == "null" {
					continue
				}

				if len(respMsg.Outputs) > 1 {
					tprintRaw(fmt.Sprintf("%s:\n", outputType))
				}

				switch outputType {
				case string(api.OutputTypeYAML):
					var payload api.YAMLPayload
					err := json.Unmarshal(outputBytes, &payload)
					// If there's an error print the raw output
					if err != nil || outputRaw {
						tprintRaw(string(outputBytes))
					} else {
						tprintRaw(payload.Payload)
					}
				case string(api.OutputTypeAttributeValueList):
					var payload api.AttributeValueList
					err := json.Unmarshal(outputBytes, &payload)
					// If there's an error print the raw output
					if err != nil {
						tprintRaw(string(outputBytes))
					} else if outputRaw {
						displayJSON(payload)
					} else {
						for i := range payload {
							funcDisplay := functionDisplayName(payload[i].FunctionName, payload[i].Index)
							tprint("Function: %s", funcDisplay)
							displayAttributeValue(&payload[i], "")
						}
					}
				case string(api.OutputTypeValidationResultList), string(api.OutputTypeValidationResult):
					var payload api.ValidationResultList
					err := json.Unmarshal(outputBytes, &payload)
					if err != nil {
						// Try parsing as a single result. Shouldn't happen now.
						var single api.ValidationResult
						err := json.Unmarshal(outputBytes, &single)
						// If there's an error print the raw output
						if err != nil {
							tprintRaw(string(outputBytes))
						} else if outputRaw {
							displayJSON(single)
						} else {
							displayValidationResult(&single)
						}
					} else if outputRaw {
						displayJSON(payload)
					} else {
						for i := range payload {
							displayValidationResult(&payload[i])
						}
					}
				case string(api.OutputTypeResourceInfoList):
					var payload api.ResourceInfoList
					err := json.Unmarshal(outputBytes, &payload)
					// If there's an error print the raw output
					if err != nil {
						tprintRaw(string(outputBytes))
					} else if outputRaw {
						displayJSON(payload)
					} else {
						for i := range payload {
							displayResourceInfo(&payload[i])
						}
					}
				case string(api.OutputTypeResourceList):
					var payload api.ResourceList
					err := json.Unmarshal(outputBytes, &payload)
					// If there's an error print the raw output
					if err != nil {
						tprintRaw(string(outputBytes))
					} else if outputRaw {
						displayJSON(payload)
					} else {
						for i := range payload {
							displayResource(&payload[i])
						}
					}
				default:
					// Output should be JSON, but if there's an error print the raw output
					var out bytes.Buffer
					err := json.Indent(&out, outputBytes, "", "  ")
					if err != nil || outputRaw {
						tprintRaw(string(outputBytes))
					} else {
						tprintRaw(out.String())
					}
				}

				if len(respMsg.Outputs) > 1 {
					tprintRaw("\n")
				}
			}
		}
	}
}
