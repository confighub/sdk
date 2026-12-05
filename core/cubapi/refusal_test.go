// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

func deleteRefusal(status int, responseError *goclientnew.ResponseError) error {
	body := &goclientnew.StandardErrorResponse{Message: responseError.Message, Error: responseError}
	res := &goclientnew.DeleteUnitResponse{HTTPResponse: &http.Response{StatusCode: status}}
	switch status {
	case http.StatusBadRequest:
		res.JSON400 = body
	case http.StatusConflict:
		res.JSON409 = body
	case http.StatusUnprocessableEntity:
		res.JSON422 = body
	}
	return InterpretErrorGeneric(nil, res)
}

func items(pairs ...string) *goclientnew.ErrorMetadata {
	metadata := &goclientnew.ErrorMetadata{}
	for i := 0; i+1 < len(pairs); i += 2 {
		metadata.Items = append(metadata.Items, goclientnew.ErrorItem{Item: pairs[i], Description: pairs[i+1]})
	}
	return metadata
}

// What refused a write is read from the error's items and status, never its message, and the
// message InterpretErrorGeneric returns is the one it always has.
func TestRefusalOfAPIErrors(t *testing.T) {
	tests := []struct {
		name   string
		status int
		err    goclientnew.ResponseError
		want   Refusal
	}{
		{"delete gates", http.StatusConflict, goclientnew.ResponseError{Message: "gated", Type: "Conflict", ErrorMetadata: items("Delete Gates", "Released,keep")}, RefusedBySafeguard},
		{"destroy gates", http.StatusUnprocessableEntity, goclientnew.ResponseError{Message: "gated", Type: "Unprocessable", ErrorMetadata: items("Destroy Gates", "keep")}, RefusedBySafeguard},
		{"validation errors", http.StatusUnprocessableEntity, goclientnew.ResponseError{Message: "invalid", ErrorMetadata: items("Validation Errors", "vet-schemas,awaiting/triggers")}, RefusedBySafeguard},
		{"awaiting triggers only", http.StatusUnprocessableEntity, goclientnew.ResponseError{Message: "awaiting", ErrorMetadata: items("Validation Errors", "awaiting/triggers")}, RefusedByConflict},
		{"stale version", http.StatusConflict, goclientnew.ResponseError{Message: "entity data changed since last read", Type: "Conflict"}, RefusedByConflict},
		{"already exists", http.StatusConflict, goclientnew.ResponseError{Message: "already exists", Type: "AlreadyExists"}, RefusedByConflict},
		{"409 from a server that names no type", http.StatusConflict, goclientnew.ResponseError{Message: "conflict"}, RefusedByConflict},
		{"archived", http.StatusConflict, goclientnew.ResponseError{Message: "Unit web is archived; unarchive it first", Type: "Conflict"}, RefusedByConflict},
		{"still referenced", http.StatusConflict, goclientnew.ResponseError{Message: "Other entities still reference what the delete would remove", Type: "Conflict", ErrorMetadata: items("Link web-space/app-clone-to-app", "references Unit web-space/app")}, NotRefused},
		{"422 without items", http.StatusUnprocessableEntity, goclientnew.ResponseError{Message: "failed to parse", Type: "Unprocessable"}, NotRefused},
		{"400", http.StatusBadRequest, goclientnew.ResponseError{Message: "bad request", Type: "UserInput"}, NotRefused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			responseError := tt.err
			err := deleteRefusal(tt.status, &responseError)
			assert.EqualError(t, err, fmt.Sprintf("HTTP %d for req : %s", tt.status, tt.err.Message))
			var apiErr *APIError
			if assert.ErrorAs(t, err, &apiErr) {
				assert.Equal(t, tt.status, apiErr.StatusCode)
			}
			assert.Equal(t, tt.want, RefusalOf(err))
			assert.Equal(t, tt.want, RefusalOf(fmt.Errorf("deleting unit web: %w", err)), "through a wrap")
		})
	}
}

// A Release publish is refused in its own response type, with the gates it evaluated, only by
// what must hold before a Release is made.
func TestRefusalOfPublish(t *testing.T) {
	refused := func(responseError *goclientnew.ResponseError) error {
		return InterpretErrorGeneric(nil, &goclientnew.PublishReleaseResponse{
			HTTPResponse: &http.Response{StatusCode: http.StatusUnprocessableEntity},
			JSON422:      &goclientnew.ReleasePublishResponse{Message: responseError.Message, Error: responseError},
		})
	}
	err := refused(&goclientnew.ResponseError{Message: "unable to publish: the ChangeOrder's prerequisites do not hold"})
	assert.EqualError(t, err, "HTTP 422 for req : unable to publish: the ChangeOrder's prerequisites do not hold")
	assert.Equal(t, RefusedBySafeguard, RefusalOf(err))

	err = refused(&goclientnew.ResponseError{Message: "awaiting", ErrorMetadata: items("Validation Errors", "awaiting/triggers")})
	assert.Equal(t, RefusedByConflict, RefusalOf(err), "a Unit awaiting its Triggers can be published once they finish")

	unavailable := InterpretErrorGeneric(nil, &goclientnew.PublishReleaseResponse{
		HTTPResponse: &http.Response{StatusCode: http.StatusServiceUnavailable},
		JSONDefault:  &goclientnew.StandardErrorResponse{Message: "unavailable"},
	})
	assert.Equal(t, NotRefused, RefusalOf(unavailable))
}

// A command run refused over what the request names is not a refusal a re-read or a safeguard's
// owner gets past, though the server answers several Channels declaring it with a 409 Conflict.
func TestRefusalOfCommandRun(t *testing.T) {
	message := "command \"restart\" is declared by 2 channels in the space (a, b); name one with ChannelID"
	err := InterpretErrorGeneric(nil, &goclientnew.CreateCommandRunResponse{
		HTTPResponse: &http.Response{StatusCode: http.StatusConflict},
		JSON409: &goclientnew.CommandRunRefusal{
			Reason:  "CommandDeclaredByMany",
			Message: message,
			Error:   &goclientnew.ResponseError{Message: message, Type: "Conflict", Status: http.StatusConflict},
		},
	})
	assert.EqualError(t, err, "HTTP 409 for req : command \"restart\" is declared by 2 channels in the space (a, b); name one with ChannelID")
	assert.Equal(t, NotRefused, RefusalOf(err))
}

// Any gate a promotion fails is a safeguard: a gate result names ValidationErrors without saying
// whether awaiting/triggers is the only one holding, as a publish's error items do.
func TestRefusalOfPromote(t *testing.T) {
	gated := &PromoteRefusedError{Result: &goclientnew.PromoteResult{Stages: []goclientnew.PromoteStageResult{{
		Name:  "prod",
		Gates: []goclientnew.PromoteGateResult{{Satisfied: true}, {Satisfied: false, Message: "no approval"}},
	}}}}
	assert.Equal(t, RefusedBySafeguard, RefusalOf(gated))

	// A plain 409 the operation decodes into its own type, as a concurrent change is.
	raced := &PromoteRefusedError{Result: &goclientnew.PromoteResult{Error: &goclientnew.ResponseError{Type: "Conflict"}}}
	assert.Equal(t, RefusedByConflict, RefusalOf(raced))
}

func TestRefused(t *testing.T) {
	err := Refused(RefusedBySafeguard, errors.New("refusing to empty 2 Unit(s); pass --yes"))
	assert.EqualError(t, err, "refusing to empty 2 Unit(s); pass --yes")
	assert.Equal(t, RefusedBySafeguard, RefusalOf(fmt.Errorf("upload: %w", err)))
	assert.NoError(t, Refused(RefusedBySafeguard, nil))
	assert.Equal(t, NotRefused, RefusalOf(errors.New("plain")))
	assert.Equal(t, NotRefused, RefusalOf(nil))
}

// Every entity of a bulk operation failed: a refusal only if they were all refused alike.
func TestResponseErrorsRefusal(t *testing.T) {
	gated := &goclientnew.ResponseError{Status: http.StatusConflict, Type: "Conflict", ErrorMetadata: items("Delete Gates", "keep")}
	raced := &goclientnew.ResponseError{Status: http.StatusConflict, Type: "Conflict"}
	other := &goclientnew.ResponseError{Status: http.StatusBadRequest, Type: "UserInput"}
	assert.Equal(t, RefusedBySafeguard, ResponseErrorsRefusal([]*goclientnew.ResponseError{gated, gated}, 0))
	assert.Equal(t, RefusedByConflict, ResponseErrorsRefusal([]*goclientnew.ResponseError{raced}, 0))
	assert.Equal(t, NotRefused, ResponseErrorsRefusal([]*goclientnew.ResponseError{gated, raced}, 0))
	assert.Equal(t, NotRefused, ResponseErrorsRefusal([]*goclientnew.ResponseError{gated, other}, 0))
	assert.Equal(t, NotRefused, ResponseErrorsRefusal(nil, 0))
	// An entity's error that does not carry its status takes the response's.
	assert.Equal(t, RefusedByConflict, ResponseErrorsRefusal([]*goclientnew.ResponseError{{Type: "Conflict"}}, http.StatusConflict))
}

// A server that names what refused a request is read for that before anything else, so a refusal
// that only its message described is classified, and one a newer server names with a Reason this
// package does not know is classified as before.
func TestRefusalOfReason(t *testing.T) {
	tests := []struct {
		name   string
		status int
		err    goclientnew.ResponseError
		want   Refusal
	}{
		{"still referenced", http.StatusConflict, goclientnew.ResponseError{Message: "still referenced", Type: "Conflict", Reason: "StillReferenced", ErrorMetadata: items("Link web-space/app-clone-to-app", "references Unit web-space/app")}, RefusedBySafeguard},
		{"locked", http.StatusBadRequest, goclientnew.ResponseError{Message: "unit web is in change set cs", Type: "UserInput", Reason: "ChangeSetLocked"}, RefusedBySafeguard},
		{"quota", http.StatusForbidden, goclientnew.ResponseError{Message: "exceeded maximum quota", Type: "Permission", Reason: "QuotaExceeded"}, RefusedBySafeguard},
		{"close gated", http.StatusUnprocessableEntity, goclientnew.ResponseError{Message: "cannot close change set 'cs'", Type: "Unprocessable", Reason: "ChangeSetCloseGated", ErrorMetadata: items("prod/Approved", "not approved")}, RefusedBySafeguard},
		{"not settled", http.StatusConflict, goclientnew.ResponseError{Message: "cannot close", Type: "Conflict", Reason: "NotSettled", ErrorMetadata: items("web", "web-space/web")}, RefusedByConflict},
		{"plan changed", http.StatusPreconditionFailed, goclientnew.ResponseError{Message: "preview again", Type: "PreconditionFailed", Reason: "PlanChanged"}, RefusedByConflict},
		{"unknown reason", http.StatusConflict, goclientnew.ResponseError{Message: "stale", Type: "Conflict", Reason: "SomethingNew"}, RefusedByConflict},
		{"unknown reason with items", http.StatusConflict, goclientnew.ResponseError{Message: "gated", Type: "Conflict", Reason: "SomethingNew", ErrorMetadata: items("Delete Gates", "keep")}, RefusedBySafeguard},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ResponseErrorRefusal(&tt.err, tt.status))
		})
	}

	awaiting := &PromoteRefusedError{Result: &goclientnew.PromoteResult{
		Error: &goclientnew.ResponseError{Type: "Conflict", Reason: "AwaitingTriggers"},
		Stages: []goclientnew.PromoteStageResult{{Name: "prod", Gates: []goclientnew.PromoteGateResult{
			{Satisfied: false, Reason: "AwaitingTriggers", Message: "awaiting/triggers"}}}},
	}}
	assert.Equal(t, RefusedByConflict, RefusalOf(awaiting), "a promotion refused only until Triggers finish")
}
