// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"strings"

	"github.com/confighub/sdk/configkit/yqkit"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/fatih/color"
	"github.com/google/uuid"
	"github.com/itchyny/gojq"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/olekukonko/tablewriter"
	sigsyaml "sigs.k8s.io/yaml"
)

// Do not call this directly from a command for error responses from API requests.
// Call cubapi.InterpretErrorGeneric and return the result instead.
func failOnError(err error) {
	if err != nil {
		// A session that could not be renewed fails whichever request found it
		// expired, and the request's own wrapping (its URL, the transport's
		// retry) says nothing the user can act on. The renewal error says what
		// to do.
		var renewalErr *sessionRenewalError
		if errors.As(err, &renewalErr) {
			err = renewalErr
		}
		tprintErr("Failed: %s", err.Error())
		os.Exit(exitStatusOf(err))
	}
}

func tableView() *tablewriter.Table {
	return tableViewTo(os.Stdout)
}

// tableViewTo is tableView writing somewhere other than stdout, for callers
// that need the rendered table as text (e.g. to indent it).
func tableViewTo(w io.Writer) *tablewriter.Table {
	table := tablewriter.NewWriter(&trailingSpaceTrimmer{w: w})
	table.SetAutoWrapText(false)
	table.SetAutoFormatHeaders(true)
	table.SetHeaderAlignment(tablewriter.ALIGN_LEFT)
	table.SetAlignment(tablewriter.ALIGN_LEFT)
	table.SetCenterSeparator("")
	table.SetColumnSeparator("")
	table.SetRowSeparator("")
	table.SetHeaderLine(false)
	table.SetBorder(false)
	table.SetTablePadding("    ")
	table.SetNoWhiteSpace(true)
	return table
}

func detailView() *tablewriter.Table {
	table := tablewriter.NewWriter(&trailingSpaceTrimmer{w: os.Stdout})
	table.SetAutoWrapText(false)
	table.SetAutoFormatHeaders(true)
	table.SetHeaderAlignment(tablewriter.ALIGN_LEFT)
	table.SetAlignment(tablewriter.ALIGN_LEFT)
	table.SetCenterSeparator("")
	table.SetColumnSeparator("")
	table.SetRowSeparator("")
	table.SetHeaderLine(true)
	table.SetBorder(false)
	table.SetTablePadding("    ")
	table.SetNoWhiteSpace(true)
	return table
}

// trailingSpaceTrimmer passes writes through to w without the spaces that end
// each line. tablewriter pads every cell to its column's width, the last cell
// of a row included, so without it one long value, such as a Target's Facts,
// pads every other row of the table out to its length.
type trailingSpaceTrimmer struct {
	w io.Writer
	// pending counts the spaces held back until something other than the end
	// of the line follows them.
	pending int
}

func (t *trailingSpaceTrimmer) Write(p []byte) (int, error) {
	out := make([]byte, 0, len(p))
	for _, b := range p {
		switch b {
		case ' ':
			t.pending++
		case '\n':
			t.pending = 0
			out = append(out, b)
		default:
			for ; t.pending > 0; t.pending-- {
				out = append(out, ' ')
			}
			out = append(out, b)
		}
	}
	if _, err := t.w.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// mapToString renders a map on one line, as comma-separated key=value pairs
// sorted by key, for a cell of a list table.
func mapToString(m map[string]string) string {
	return strings.Join(sortedKeyValues(m), ",")
}

// mapToLines renders a map one key=value pair per line, sorted by key, for a
// row of a get command's table: a value such as a Target's list of CRDs is
// long enough that pairs run together on a single line.
func mapToLines(m map[string]string) string {
	return strings.Join(sortedKeyValues(m), "\n")
}

func sortedKeyValues(m map[string]string) []string {
	pairs := make([]string, 0, len(m))
	for _, key := range sortedMapKeys(m) {
		pairs = append(pairs, key+"="+m[key])
	}
	return pairs
}

func labelsToString(labels map[string]string) string {
	return mapToLines(labels)
}

func deleteGatesToString(deleteGates map[string]bool) string {
	if deleteGates == nil || len(deleteGates) == 0 {
		return ""
	}
	var keys []string
	for key := range deleteGates {
		keys = append(keys, key)
	}
	return strings.Join(keys, ", ")
}

func annotationsToString(annotations map[string]string) string {
	return mapToLines(annotations)
}

// permissionsToString lists the subjects of each action category, naming them by the entities
// include=Permissions expanded: a ServiceAccount by its slug, since it is named by the User it acts
// as, a User by username and a Group by slug, and any subject that was not expanded by its UUID.
func permissionsToString(permissions *goclientnew.Permissions, expanded *goclientnew.ExtendedPermissions) string {
	if permissions == nil || len(*permissions) == 0 {
		return ""
	}
	nameOf := func(names map[string]string, id string) string {
		if name := names[id]; name != "" {
			return name
		}
		return id
	}
	var expandedSubjects goclientnew.ExtendedSubjects
	if expanded != nil && expanded.Subjects != nil {
		expandedSubjects = *expanded.Subjects
	}

	lines := make(map[string]string, len(*permissions))
	for actionCategory, subjects := range *permissions {
		userNames := make(map[string]string, len(expandedSubjects.Users[actionCategory]))
		for _, user := range expandedSubjects.Users[actionCategory] {
			userNames[user.UserID.String()] = user.Username
		}
		for _, serviceAccount := range expandedSubjects.ServiceAccounts[actionCategory] {
			userNames[serviceAccount.UserID.String()] = serviceAccount.Slug + " (service account)"
		}
		groupNames := make(map[string]string, len(expandedSubjects.Groups[actionCategory]))
		for _, group := range expandedSubjects.Groups[actionCategory] {
			groupNames[group.GroupID.String()] = group.Slug + " (group)"
		}

		names := make([]string, 0, len(subjects.UserIDs)+len(subjects.GroupIDs))
		for userID := range subjects.UserIDs {
			names = append(names, nameOf(userNames, userID))
		}
		for groupID := range subjects.GroupIDs {
			names = append(names, nameOf(groupNames, groupID))
		}
		if len(names) == 0 {
			continue
		}
		sort.Strings(names)
		lines[actionCategory] = "[" + strings.Join(names, ", ") + "]"
	}
	return mapToLines(lines)
}

func uuidSliceToString(uuids []openapi_types.UUID) string {
	if len(uuids) == 0 {
		return ""
	}
	strs := make([]string, len(uuids))
	for i, u := range uuids {
		strs[i] = u.String()
	}
	return strings.Join(strs, ", ")
}

func uuidPtrToString(uuidPtr *goclientnew.UUID) string {
	if uuidPtr != nil && *uuidPtr != uuid.Nil {
		return uuidPtr.String()
	}
	return ""
}

// tprint stands for terminal print
// defaultColumnWidth is where the list commands cut free text -- descriptions, where clauses --
// so that one long value does not push every other column off the terminal.
const defaultColumnWidth = 50

// truncateWithEllipsis shortens text to at most maxLen bytes, ending in an ellipsis when it had to
// cut. The ellipsis counts against maxLen, so the result never exceeds it -- which is what lets a
// caller lay a table out against maxLen as a column width.
//
// The cut lands on a rune boundary: slicing a UTF-8 string by bytes can land inside a rune, and a
// cell holding half of one renders as a replacement character.
//
// This is not truncateWithHash, which shortens a name and must stay unique, so it spends its
// budget on a checksum rather than an ellipsis.
func truncateWithEllipsis(text string, maxLen int) string {
	if maxLen <= 0 || len(text) <= maxLen {
		return text
	}
	const ellipsis = "..."
	if maxLen <= len(ellipsis) {
		return strings.ToValidUTF8(text[:maxLen], "")
	}
	// ToValidUTF8 drops a rune the cut landed in the middle of.
	return strings.ToValidUTF8(text[:maxLen-len(ellipsis)], "") + ellipsis
}

func tprint(format string, args ...interface{}) {
	// Ensure there are no leading newlines and exactly one trailing newline.
	format = strings.Trim(format, "\n") + "\n"
	fmt.Printf(format, args...)
}

func tprintErr(format string, args ...interface{}) {
	red := color.New(color.FgRed).Add(color.Bold)
	redf := red.SprintFunc()
	// Ensure there are no leading newlines and exactly one trailing newline.
	format = strings.Trim(format, "\n") + "\n"
	fmt.Fprint(os.Stderr, redf(fmt.Sprintf(format, args...)))
}

func tprintRaw(output string) {
	// Ensure there are no leading newlines and exactly one trailing newline.
	output = strings.Trim(output, "\n") + "\n"
	fmt.Print(output)
}

// tprintBytes writes bytes to stdout exactly as they are. Configuration is served by its own
// endpoints now, and what those return is what the caller stored: `cub unit data u > f` has to
// reproduce the file `cub unit create u f` was given, and its hash has to be the DataHash. Any
// tidying of leading or trailing newlines, which is what tprintRaw is for, would break both --
// and would make stdout disagree with what --output-file writes.
func tprintBytes(output []byte) {
	_, _ = os.Stdout.Write(output)
}

// renderPayload applies the requested alternative output format to payload.
// Returns true if the format was handled (caller should skip default output).
// The default case (OutputDefault, OutputWide, OutputName, OutputCustomColumns,
// OutputMutations) are not rendered here; the caller decides how to surface them.
func renderPayload(payload any) bool {
	spec := effectiveOutput()
	switch spec.Kind {
	case OutputJSON:
		displayJSON(payload)
		return true
	case OutputYAML:
		displayYAML(payload)
		return true
	case OutputJQ:
		outBytes, err := json.Marshal(payload)
		failOnError(err)
		displayJQForBytes(outBytes, spec.Arg)
		return true
	case OutputYQ:
		displayYQWith(payload, spec.Arg)
		return true
	}
	return false
}

// marshalYAML renders entity as YAML by marshaling to JSON first, so that
// custom json.Marshaler implementations are honored. Several generated union
// types (e.g. FunctionArgument_Value) hold their payload in an unexported
// field and implement MarshalJSON but not MarshalYAML; gopkg.in/yaml.v3 would
// ignore MarshalJSON and emit an empty value. sigs.k8s.io/yaml marshals via
// JSON and then converts to YAML, keeping YAML output consistent with JSON.
func marshalYAML(entity any) ([]byte, error) {
	return sigsyaml.Marshal(entity)
}

func displayYQWith(entity any, expr string) {
	outBytes, err := marshalYAML(entity)
	failOnError(err)
	yqBytes, err := yqkit.EvalYQExpression(expr, string(outBytes))
	failOnError(err)
	tprintRaw(string(yqBytes))
}

func displayJSON(entity any) {
	outBytes, err := json.MarshalIndent(entity, "", "  ")
	failOnError(err)
	tprintRaw(string(outBytes))
}

func displayJQForBytes(outBytes []byte, jqExpr string) {
	var tree any
	err := json.Unmarshal(outBytes, &tree)
	failOnError(err)
	jqQuery, err := gojq.Parse(jqExpr)
	failOnError(err)
	iter := jqQuery.Run(tree)
	for {
		value, ok := iter.Next()
		if !ok {
			break
		}
		if err, ok := value.(error); ok {
			if err, ok := err.(*gojq.HaltError); ok && err.Value() == nil {
				break
			}
			failOnError(err)
		}
		switch v := value.(type) {
		case string, int, bool:
			tprint("%v", v)
		default:
			displayJSON(value)
		}
	}
}

func displayJQ(entity any) {
	outBytes, err := json.Marshal(entity)
	failOnError(err)
	displayJQForBytes(outBytes, jq)
}

func displayYAML(entity any) {
	outBytes, err := marshalYAML(entity)
	failOnError(err)
	tprintRaw(string(outBytes))
}

// displayBulkFailure prints why one entity of a bulk operation failed: which entity, the message,
// and the error's items, one to a line.
func displayBulkFailure(operationName, entityName string, respError *goclientnew.ResponseError) {
	for _, line := range bulkFailureLines(operationName, entityName, "", respError) {
		tprintRaw(line)
	}
}

// bulkFailureLines says why one entity of a bulk operation failed, as displayBulkFailure prints
// it. The entity is named by the slug its error gives. responseName, the entity as the response
// names it, is for an error that names none: an entity a bulk create could not create has no ID
// for its error to carry. The error's ID is the last resort.
//
// The error can be about an entity of another type than the operation's, as one built without
// the entity carries the entity of the error it wraps. That entity is not the one that failed,
// so the line names the operation's entity from the response, and the error's with its type.
func bulkFailureLines(operationName, entityName, responseName string, respError *goclientnew.ResponseError) []string {
	metadata := respError.ErrorMetadata
	if metadata == nil {
		metadata = &goclientnew.ErrorMetadata{}
	}
	mentioned := func(s string) bool { return s != "" && strings.Contains(respError.Message, s) }
	errorEntity := metadata.EntitySlug
	if errorEntity == "" {
		errorEntity = metadata.EntityID
	}
	message := respError.Message
	name := responseName
	if metadata.EntityType == "" || sameEntityType(metadata.EntityType, entityName) {
		if metadata.EntitySlug != "" {
			name = metadata.EntitySlug
		}
		if name == "" {
			name = metadata.EntityID
		}
	} else if errorEntity != "" && !mentioned(errorEntity) {
		message = fmt.Sprintf("%s %s: %s", metadata.EntityType, errorEntity, message)
	}

	var lines []string
	switch {
	case mentioned(name):
		// The message already says which entity, as a refused delete's does.
		lines = append(lines, message)
	case name != "":
		lines = append(lines, fmt.Sprintf("Failed to %s %s %s: %s", operationName, entityName, name, message))
	default:
		lines = append(lines, fmt.Sprintf("Failed to %s %s: %s", operationName, entityName, message))
	}
	for _, item := range metadata.Items {
		lines = append(lines, fmt.Sprintf("  %s: %s", item.Item, item.Description))
	}
	if verboseErrors {
		for _, detail := range respError.Details {
			lines = append(lines, "  "+detail)
		}
	}
	return lines
}

// sameEntityType says whether an error's EntityType ("ReviewComment") is the entity a command
// names ("review comment").
func sameEntityType(entityType, entityName string) bool {
	return strings.EqualFold(entityType, strings.ReplaceAll(entityName, " ", ""))
}

var verboseErrors = os.Getenv("CONFIGHUB_DEBUG") == "errors"

type ModelConstraint interface {
	goclientnew.Link |
		goclientnew.ExtendedLink |
		goclientnew.Organization |
		goclientnew.ExtendedOrganization |
		goclientnew.OrganizationMember |
		goclientnew.ExtendedOrganizationMember |
		goclientnew.User |
		goclientnew.ExtendedUser |
		goclientnew.Group |
		goclientnew.ExtendedGroup |
		goclientnew.Revision |
		goclientnew.ExtendedRevision |
		goclientnew.Mutation |
		goclientnew.ExtendedMutation |
		goclientnew.ReviewComment |
		goclientnew.ExtendedReviewComment |
		goclientnew.Resource |
		goclientnew.ExtendedResource |
		goclientnew.Space |
		goclientnew.ExtendedSpace |
		goclientnew.Target |
		goclientnew.ExtendedTarget |
		goclientnew.Trigger |
		goclientnew.ExtendedTrigger |
		goclientnew.Filter |
		goclientnew.ExtendedFilter |
		goclientnew.View |
		goclientnew.ExtendedView |
		goclientnew.Invocation |
		goclientnew.ExtendedInvocation |
		goclientnew.Tag |
		goclientnew.ExtendedTag |
		goclientnew.ChangeSet |
		goclientnew.ExtendedChangeSet |
		goclientnew.ChangeOrder |
		goclientnew.ExtendedChangeOrder |
		goclientnew.ChangeWorkflow |
		goclientnew.ExtendedChangeWorkflow |
		goclientnew.Unit |
		goclientnew.ExtendedUnit |
		goclientnew.Attribute |
		goclientnew.ExtendedAttribute |
		goclientnew.Attestation |
		goclientnew.ExtendedAttestation |
		goclientnew.Release |
		goclientnew.ExtendedRelease |
		goclientnew.OAuthClient |
		goclientnew.UserKey |
		goclientnew.ExtendedUserKey |
		goclientnew.UserToken |
		goclientnew.ExtendedUserToken |
		goclientnew.IssuedUserToken |
		goclientnew.Component |
		goclientnew.ExtendedComponent |
		goclientnew.ServiceAccount |
		goclientnew.ExtendedServiceAccount |
		goclientnew.Channel |
		goclientnew.ExtendedChannel |
		goclientnew.CommandRun |
		goclientnew.ExtendedCommandRun |
		goclientnew.AuditEvent |
		goclientnew.ExtendedAuditEvent |
		goclientnew.DeclaredCommand |
		Component |
		Context
}

type DeleteConstraint interface {
	goclientnew.DeleteResponse |
		goclientnew.DeleteChangeSetResponse |
		goclientnew.DeleteFilterResponse |
		goclientnew.DeleteInvocationResponse |
		goclientnew.DeleteLinkResponse |
		goclientnew.DeleteOrganizationMemberResponse |
		goclientnew.DeleteSpaceResponse |
		goclientnew.DeleteTagResponse |
		goclientnew.DeleteTargetResponse |
		goclientnew.DeleteTriggerResponse |
		goclientnew.DeleteUnitResponse |
		goclientnew.DeleteViewResponse |
		goclientnew.DeleteAttributeResponse
}

func displayCreateResults[Entity ModelConstraint](entity *Entity, entityName, slug, id string, display func(entity *Entity)) {
	alt := isAlternativeOutput()
	if !quiet && !alt {
		if dryRun {
			tprint("Dry run: would create %s %s", entityName, slug)
		} else {
			tprint("Successfully created %s %s (%s)", entityName, slug, id)
		}
	}
	if verbose {
		display(entity)
	}
	renderPayload(entity)
}

func displayUpdateResults[Entity ModelConstraint](entity *Entity, entityName, slug, id string, display func(entity *Entity)) {
	alt := isAlternativeOutput()
	if !quiet && !alt {
		if dryRun {
			tprint("Dry run: would update %s %s (%s)", entityName, slug, id)
		} else {
			tprint("Successfully updated %s %s (%s)", entityName, slug, id)
		}
	}
	if verbose {
		display(entity)
	}
	renderPayload(entity)
}

func displayListResults[Entity ModelConstraint](entities []*Entity, getSlug func(entity *Entity) string, display func(entities []*Entity)) {
	spec := effectiveOutput()
	alt := isAlternativeOutput()

	if (!quiet || verbose) && !alt {
		// The columns --view names replace the list's own, unless columns are requested.
		if listView != nil && len(effectiveColumns()) == 0 {
			displayViewColumns(entities, listView)
		} else {
			display(entities)
		}
	}
	if spec.Kind == OutputName && getSlug != nil {
		// Don't print as table. Extra whitespace makes the output harder to use in scripts.
		for _, entity := range entities {
			tprintRaw(getSlug(entity))
		}
	}
	renderPayload(entities)
}

func displayGetResults[Entity ModelConstraint](entity *Entity, display func(entity *Entity)) {
	alt := isAlternativeOutput()
	if !quiet && !alt {
		display(entity)
	}
	renderPayload(entity)
}

func displayDeleteResults(entityName, slug, id string, response any) {
	alt := isAlternativeOutput()
	if !quiet && !alt {
		if dryRun {
			tprint("Would delete %s %s (%s)", entityName, slug, id)
			printDeletedAlongside(deleteResponseOf(response))
		} else {
			tprint("Successfully deleted %s %s (%s)", entityName, slug, id)
		}
	}
	renderDeleteResponse(response)
}

// renderDeleteResponse renders the body of a delete's response, which is what -o asks for, rather
// than the client's response that holds it.
func renderDeleteResponse(response any) {
	if body := deleteResponseOf(response); body != nil {
		renderPayload(body)
		return
	}
	renderPayload(response)
}

// displayArchiveResults reports an archive, and the Slug the entity has now, made from its ID.
func displayArchiveResults(entityName, slug, id string, response any) {
	if !quiet && !isAlternativeOutput() {
		if dryRun {
			tprint("Would archive %s %s (%s)", entityName, slug, id)
			printDeletedAlongside(deleteResponseOf(response))
		} else {
			tprint("Successfully archived %s %s (now id%s)", entityName, slug, id)
		}
	}
	renderDeleteResponse(response)
}

// deleteResponseOf is the body of a delete's response, from the client's response or the body
// itself, or nil.
func deleteResponseOf(response any) *goclientnew.DeleteResponse {
	switch r := response.(type) {
	case *goclientnew.DeleteResponse:
		return r
	case interface{ GetJSON200() *goclientnew.DeleteResponse }:
		return r.GetJSON200()
	}
	return nil
}

// alongsideListed is how many of the entities of one type and action a dry run's report names;
// -o json has them all.
const alongsideListed = 20

// printDeletedAlongside prints what a dry run of a delete says it would do besides deleting the
// entity: what goes with it, and the references it removes.
func printDeletedAlongside(response *goclientnew.DeleteResponse) {
	if response == nil || len(response.Alongside) == 0 {
		return
	}
	tprint("  and with it:")
	for _, group := range response.Alongside {
		names := make([]string, 0, len(group.Entities))
		for i, entity := range group.Entities {
			if i == alongsideListed {
				names = append(names, fmt.Sprintf("and %d more", len(group.Entities)-alongsideListed))
				break
			}
			name := entity.Slug
			if name == "" {
				name = entity.EntityID.String()
			}
			if entity.SpaceSlug != "" && group.EntityType != "Space" {
				name = entity.SpaceSlug + "/" + name
			}
			names = append(names, name)
		}
		noun := strings.ToLower(group.EntityType)
		if len(group.Entities) != 1 {
			noun += "s"
		}
		tprint("    %s %d %s: %s", strings.ToLower(group.Action), len(group.Entities), noun, strings.Join(names, ", "))
	}
}

// displayDeleteOrArchiveResults reports a single delete, or with --archive, an archive.
func displayDeleteOrArchiveResults(entityName, slug, id string, response any) {
	if deleteArchive {
		displayArchiveResults(entityName, slug, id, response)
		return
	}
	displayDeleteResults(entityName, slug, id, response)
}

// displayBulkDeleteResults handles the display of bulk delete operation results
func displayBulkDeleteResults(responses200 *[]goclientnew.DeleteResponse, responses207 *[]goclientnew.DeleteResponse, statusCode int, entityName, operationName, contextInfo string) error {
	var responses *[]goclientnew.DeleteResponse
	if statusCode == 200 && responses200 != nil {
		responses = responses200
	} else if statusCode == 207 && responses207 != nil {
		responses = responses207
	} else {
		return fmt.Errorf("unexpected status code %d or no response data", statusCode)
	}

	if responses == nil {
		return fmt.Errorf("no response data received")
	}

	successCount := 0
	failureCount := 0
	var failureLines []string
	var successMessages []string
	var failures []*goclientnew.ResponseError

	var dryRunResponses []goclientnew.DeleteResponse
	for _, resp := range *responses {
		if resp.Error == nil {
			successCount++
			if dryRun {
				dryRunResponses = append(dryRunResponses, resp)
			} else if verbose && resp.Message != "" {
				successMessages = append(successMessages, resp.Message)
			}
		} else {
			failureCount++
			failures = append(failures, resp.Error)
			failureLines = append(failureLines, bulkFailureLines(operationName, entityName, "", resp.Error)...)
		}
	}

	alt := isAlternativeOutput()

	renderPayload(responses)

	// Display regular output unless quiet or alternative output is specified
	if !quiet && !alt {
		// Display verbose success messages
		if verbose && len(successMessages) > 0 {
			for _, msg := range successMessages {
				fmt.Printf("Successfully %s %s: %s\n", pastTense(operationName), entityName, msg)
			}
		}

		// Why each failed, which the counts below cannot say: a delete another entity still
		// references names that entity in the error's items.
		for _, line := range failureLines {
			tprintRaw(line)
		}

		// A dry run names each entity it would delete, and what goes with it.
		for i := range dryRunResponses {
			resp := &dryRunResponses[i]
			name := resp.Slug
			if name == "" && resp.EntityID != nil {
				name = resp.EntityID.String()
			}
			tprint("Would %s %s %s", operationName, entityName, name)
			printDeletedAlongside(resp)
		}

		// Display summary
		if dryRun {
			fmt.Printf("\nBulk %s dry run, which changed nothing:\n", operationName)
			fmt.Printf("  Would %s: %d %s(s)\n", operationName, successCount, entityName)
			if failureCount > 0 {
				fmt.Printf("  Would fail: %d %s(s)\n", failureCount, entityName)
			}
		} else {
			fmt.Printf("\nBulk %s operation completed:\n", operationName)
			fmt.Printf("  Success: %d %s(s)\n", successCount, entityName)
			if failureCount > 0 {
				fmt.Printf("  Failed: %d %s(s)\n", failureCount, entityName)
			}
		}
		if contextInfo != "" {
			fmt.Printf("  Context: %s\n", contextInfo)
		}
	}

	// Return error based on status code and failure count
	if dryRun && (statusCode == 207 || failureCount > 0) {
		// A dry run wrote nothing, so it is never partial: it fails as the entities that would fail do.
		return bulkFailure(0, failures, "bulk %s dry run: %d would succeed, %d would fail", operationName, successCount, failureCount)
	}
	if statusCode == 207 || failureCount > 0 {
		return bulkFailure(successCount, failures, "bulk %s partially failed: %d succeeded, %d failed", operationName, successCount, failureCount)
	}

	return nil
}

// pastTense is the past tense of a bulk operation's verb, as its results report it: "updated",
// "refreshed".
func pastTense(operationName string) string {
	if strings.HasSuffix(operationName, "e") {
		return operationName + "d"
	}
	return operationName + "ed"
}

// Generic display function for entity types
func displayBulkGenericCreateOrUpdateResults[T any](
	responses200 *[]T,
	responses207 *[]T,
	statusCode int,
	entityName string,
	operationName string,
	contextInfo string,
	getError func(*T) *goclientnew.ResponseError,
	getName func(*T) string,
) error {
	var responses *[]T
	if statusCode == 200 && responses200 != nil {
		responses = responses200
	} else if statusCode == 207 && responses207 != nil {
		responses = responses207
	} else {
		return fmt.Errorf("unexpected status code %d or no response data", statusCode)
	}

	if responses == nil {
		return fmt.Errorf("no response data received")
	}

	successCount := 0
	failureCount := 0
	var successNames []string
	var failureLines []string
	var failures []*goclientnew.ResponseError

	for i := range *responses {
		resp := &(*responses)[i]
		if err := getError(resp); err != nil {
			failureCount++
			failures = append(failures, err)
			failureLines = append(failureLines, bulkFailureLines(operationName, entityName, getName(resp), err)...)
		} else {
			successCount++
			if verbose {
				if name := getName(resp); name != "" {
					successNames = append(successNames, name)
				}
			}
		}
	}

	alt := isAlternativeOutput()

	renderPayload(responses)

	// Display regular output unless quiet or alternative output is specified
	if !quiet && !alt {
		// Display verbose success messages
		if verbose && len(successNames) > 0 {
			for _, name := range successNames {
				if dryRun {
					fmt.Printf("Would %s %s: %s\n", operationName, entityName, name)
				} else {
					fmt.Printf("Successfully %s %s: %s\n", pastTense(operationName), entityName, name)
				}
			}
		}

		// Why each failed, which the counts below cannot say, with the error's items.
		if len(failureLines) > 0 {
			tprintRaw("")
			for _, line := range failureLines {
				tprintRaw(line)
			}
		}

		// Display summary
		if dryRun {
			fmt.Printf("\nBulk %s dry run completed; nothing was written:\n", operationName)
		} else {
			fmt.Printf("\nBulk %s operation completed:\n", operationName)
		}
		fmt.Printf("  Success: %d %s(s)\n", successCount, entityName)
		if failureCount > 0 {
			fmt.Printf("  Failed: %d %s(s)\n", failureCount, entityName)
		}
		if contextInfo != "" {
			fmt.Printf("  Context: %s\n", contextInfo)
		}
	}

	// Return error based on status code and failure count
	if statusCode == 207 || failureCount > 0 {
		return bulkFailure(successCount, failures, "bulk %s partially failed: %d succeeded, %d failed", operationName, successCount, failureCount)
	}

	return nil
}

// displayJSONSection prints a titled JSON block for a list-valued field, and nothing at all when
// the field is empty. It takes any of the shapes the generated client uses for such a field --
// a slice, or a pointer to one -- so a caller can hand it the field directly.
func displayJSONSection(title string, value any) {
	v := reflect.ValueOf(value)
	for v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if !v.IsValid() || ((v.Kind() == reflect.Slice || v.Kind() == reflect.Map) && v.Len() == 0) {
		return
	}
	tprintRaw("")
	tprintRaw(title + ":")
	tprintRaw(strings.Repeat("-", len(title)+1))
	displayJSON(value)
}

// isSetUUID says whether an optional UUID names anything. A pointer field can arrive non-nil
// and zero -- Go's omitempty does not omit a zero uuid.UUID -- so nil alone is not the test.
func isSetUUID(id *uuid.UUID) bool {
	return id != nil && *id != uuid.Nil
}

// jsonOneLine renders a small structured value for a single table row.
func jsonOneLine(v any) string {
	encoded, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(encoded)
}
