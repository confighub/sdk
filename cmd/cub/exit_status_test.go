// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"net/http"
	"testing"

	"github.com/cockroachdb/errors"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// A refusal exits with the status of its kind through any wrapping, read from the error the API
// returned, and a partial failure still exits 3 whatever refused the entities that failed.
func TestRefusalExitStatus(t *testing.T) {
	refusal := func(responseError goclientnew.ResponseError) error {
		return cubapi.InterpretErrorGeneric(nil, &goclientnew.DeleteUnitResponse{
			HTTPResponse: &http.Response{StatusCode: http.StatusConflict},
			JSON409:      &goclientnew.StandardErrorResponse{Message: responseError.Message, Error: &responseError},
		})
	}
	gates := &goclientnew.ErrorMetadata{Items: []goclientnew.ErrorItem{{Item: "Delete Gates", Description: "Released"}}}
	gated := goclientnew.ResponseError{Message: "delete gates", Type: "Conflict", Status: http.StatusConflict, ErrorMetadata: gates}
	raced := goclientnew.ResponseError{Message: "entity data changed since last read", Type: "Conflict", Status: http.StatusConflict}
	invalid := goclientnew.ResponseError{Message: "bad slug", Type: "UserInput", Status: http.StatusBadRequest}

	tests := []struct {
		name string
		err  error
		want int
	}{
		{"delete gates", errors.Wrap(refusal(gated), "deleting unit web"), exitRefused},
		{"stale version", errors.Wrap(refusal(raced), "updating unit web"), exitConflict},
		{"every entity gated", bulkFailure(0, []*goclientnew.ResponseError{&gated, &gated}, "bulk delete partially failed"), exitRefused},
		{"every entity raced", bulkFailure(0, []*goclientnew.ResponseError{&raced}, "bulk update partially failed"), exitConflict},
		{"entities refused differently", bulkFailure(0, []*goclientnew.ResponseError{&gated, &raced}, "bulk delete partially failed"), exitFailed},
		{"an entity failed otherwise", bulkFailure(0, []*goclientnew.ResponseError{&gated, &invalid}, "bulk delete partially failed"), exitFailed},
		{"some entities deleted", bulkFailure(1, []*goclientnew.ResponseError{&gated}, "bulk delete partially failed"), exitPartial},
		{"refused by cub", cubapi.Refused(cubapi.RefusedBySafeguard, errors.New("refusing to empty 1 Unit(s); pass --yes")), exitRefused},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := exitStatusOf(tt.err); got != tt.want {
				t.Errorf("exit %d, want %d", got, tt.want)
			}
		})
	}
}

// A close that took some Units out of the changeset closed it, and exits 3 for the Units still
// in it; one that took none out exits as its Units were refused.
func TestChangeSetCloseFailure(t *testing.T) {
	gated := goclientnew.ResponseError{Message: "cannot close change set 'fix'", Type: "Unprocessable",
		Status: http.StatusUnprocessableEntity, Reason: "ChangeSetCloseGated"}
	raced := goclientnew.ResponseError{Message: "entity data changed since last read", Type: "Conflict",
		Status: http.StatusConflict, Reason: "VersionConflict"}

	tests := []struct {
		name     string
		detached int
		failed   []*goclientnew.ResponseError
		want     int
		message  string
	}{
		{"some units taken out", 2, []*goclientnew.ResponseError{&raced}, exitPartial,
			"changeset fix was closed, but 1 unit(s) could not be taken out of it"},
		{"every unit refused", 0, []*goclientnew.ResponseError{&gated, &gated}, exitRefused,
			"changeset fix was not closed: 2 unit(s) could not be taken out of it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := changeSetCloseFailure("fix", tt.detached, tt.failed)
			if got := exitStatusOf(err); got != tt.want {
				t.Errorf("exit %d, want %d", got, tt.want)
			}
			if err.Error() != tt.message {
				t.Errorf("message %q, want %q", err.Error(), tt.message)
			}
		})
	}
}
