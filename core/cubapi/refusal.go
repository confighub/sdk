// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"errors"
	"net/http"
	"strings"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// Refusal is the kind of refusal an error is: what stopped a request that the server, or a
// client acting for a person, declined to carry out, which says what the caller can do next.
type Refusal int

const (
	// NotRefused is any other error, or a refusal this package does not recognize.
	NotRefused Refusal = iota
	// RefusedByConflict is a request refused because what it names changed, or is in a state
	// that has to pass first: a stale Version, a concurrent change, an entity that already
	// exists, Units awaiting their Triggers. The refused request wrote nothing. Read the
	// current state again before deciding whether to retry: retrying can succeed after a
	// concurrent change or once Triggers finish, and cannot when the entity exists.
	RefusedByConflict
	// RefusedBySafeguard is a request refused by a safeguard: a gate, a prerequisite,
	// validation errors, delete or destroy gates, or a confirmation no one was there to give.
	// The refused request wrote nothing, and retrying it unchanged cannot succeed. Fix what
	// the refusal names, or ask the user or the safeguard's owner; do not bypass it.
	RefusedBySafeguard
)

// reasonRefusals is the kind of refusal each Reason a server names is. A Reason missing here, from
// a newer server, is classified as a server that names none would be.
var reasonRefusals = map[string]Refusal{
	"VersionConflict":        RefusedByConflict,
	"ConcurrentChange":       RefusedByConflict,
	"AlreadyExists":          RefusedByConflict,
	"AwaitingTriggers":       RefusedByConflict,
	"NotSettled":             RefusedByConflict,
	"PlanChanged":            RefusedByConflict,
	"Archived":               RefusedByConflict,
	"CommandRunsInFlight":    RefusedByConflict,
	"DeleteGated":            RefusedBySafeguard,
	"DestroyGated":           RefusedBySafeguard,
	"ValidationErrors":       RefusedBySafeguard,
	"ReleaseTriggersFailed":  RefusedBySafeguard,
	"PrerequisitesUnmet":     RefusedBySafeguard,
	"ChangeSetCloseGated":    RefusedBySafeguard,
	"PriorRevisions":         RefusedBySafeguard,
	"ChangeSetIncomplete":    RefusedBySafeguard,
	"ChangeSetLocked":        RefusedBySafeguard,
	"ChangeTrackingRequired": RefusedBySafeguard,
	"StillReferenced":        RefusedBySafeguard,
	"QuotaExceeded":          RefusedBySafeguard,
}

// awaitingTriggersGate is the validation gate a Unit holds while its Triggers have yet to
// run. It clears by itself, so a refusal by it alone is a conflict rather than a safeguard.
const awaitingTriggersGate = "awaiting/triggers"

// RefusedError marks Err as a refusal of the given kind, for a refusal a client makes itself,
// such as declining to empty Units without a confirmation, or one it recognizes from a
// response that RefusalOf cannot read.
type RefusedError struct {
	Refusal Refusal
	Err     error
}

func (e *RefusedError) Error() string { return e.Err.Error() }
func (e *RefusedError) Unwrap() error { return e.Err }

// Refused marks err as a refusal of the given kind. A nil err, or NotRefused, returns err as
// it is.
func Refused(refusal Refusal, err error) error {
	if err == nil || refusal == NotRefused {
		return err
	}
	return &RefusedError{Refusal: refusal, Err: err}
}

// RefusalOf says what kind of refusal err is: one marked by Refused, a promotion its gates
// refused, or an error response of the API (*APIError) that says what refused it. Anything
// else is NotRefused.
func RefusalOf(err error) Refusal {
	var refused *RefusedError
	if errors.As(err, &refused) {
		return refused.Refusal
	}
	var promote *PromoteRefusedError
	if errors.As(err, &promote) {
		if promote.Result != nil && promote.Result.Error != nil {
			if refusal, ok := reasonRefusals[promote.Result.Error.Reason]; ok {
				return refusal
			}
		}
		if len(promote.FailedGates()) > 0 {
			return RefusedBySafeguard
		}
		if promote.Result != nil {
			return ResponseErrorRefusal(promote.Result.Error, http.StatusConflict)
		}
		return NotRefused
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Refusal()
	}
	return NotRefused
}

// Refusal says what kind of refusal the error response is.
func (e *APIError) Refusal() Refusal {
	// A command run is refused, in its own response type, over what the request names: a command
	// no Channel declares, or one several do and the request names none of. Only a different
	// request gets past it, so neither reading the state again nor a safeguard's owner helps.
	if _, ok := e.Body.(*goclientnew.CommandRunRefusal); ok {
		return NotRefused
	}
	if refusal := ResponseErrorRefusal(e.Response, e.StatusCode); refusal != NotRefused {
		return refusal
	}
	// A Release publish is refused, with the gates it evaluated, only by what must hold before a
	// Release is made: validation errors, Release Triggers, destroy gates, a ChangeOrder's
	// release prerequisites, the PriorRevisions policy, an incomplete ChangeSet.
	if _, ok := e.Body.(*goclientnew.ReleasePublishResponse); ok && e.StatusCode == http.StatusUnprocessableEntity {
		return RefusedBySafeguard
	}
	return NotRefused
}

// ResponseErrorRefusal says what kind of refusal a ResponseError is, as one entity of a bulk
// response carries it, or as an error response does. status is the HTTP status of the
// response, used when the ResponseError does not carry its own.
//
// A server names what refused a request in the error's Reason. One that does not, or names a
// Reason this package does not know, is classified by the rest of the error. It names what refused
// a write in the error's items: "Delete Gates", "Destroy Gates",
// or "Validation Errors", which is a conflict when the only gate it lists is awaiting/triggers.
// Otherwise a 409 Conflict or AlreadyExists with no items is a conflict: a stale Version, a
// concurrent change, an entity that already exists, or an archived entity the write names,
// which reading it again shows and unarchiving gets past. A 409 with other items, such as the
// referrers of a delete refused because other entities still reference what it would remove, is
// not classified: retrying it after a re-read would not help, and its items do not say what
// refused it.
func ResponseErrorRefusal(responseError *goclientnew.ResponseError, status int) Refusal {
	if responseError == nil {
		return NotRefused
	}
	if refusal, ok := reasonRefusals[responseError.Reason]; ok {
		return refusal
	}
	if responseError.ErrorMetadata != nil {
		for _, item := range responseError.ErrorMetadata.Items {
			switch item.Item {
			case "Delete Gates", "Destroy Gates":
				return RefusedBySafeguard
			case "Validation Errors":
				for _, gate := range strings.Split(item.Description, ",") {
					if strings.TrimSpace(gate) != awaitingTriggersGate {
						return RefusedBySafeguard
					}
				}
				return RefusedByConflict
			}
		}
		if len(responseError.ErrorMetadata.Items) > 0 {
			return NotRefused
		}
	}
	if responseError.Status != 0 {
		status = responseError.Status
	}
	if status == http.StatusConflict {
		switch responseError.Type {
		case "", "Conflict", "AlreadyExists":
			return RefusedByConflict
		}
	}
	return NotRefused
}

// ResponseErrorsRefusal is the kind of refusal every one of errs is, as when each entity of a
// bulk operation failed: NotRefused unless they are all refusals of the same kind.
func ResponseErrorsRefusal(errs []*goclientnew.ResponseError, status int) Refusal {
	refusal := NotRefused
	for i, responseError := range errs {
		r := ResponseErrorRefusal(responseError, status)
		if r == NotRefused || (i > 0 && r != refusal) {
			return NotRefused
		}
		refusal = r
	}
	return refusal
}
