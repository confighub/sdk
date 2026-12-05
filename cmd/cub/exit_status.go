// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"fmt"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// cub's exit statuses. Each says what a script or agent can do next: after exitFailed the
// command failed, usually having written nothing, though one that makes several requests can fail
// after an earlier one was saved; after exitPartial it succeeded on some entities and failed on
// others, so running the whole command again would repeat what succeeded; after
// exitTriggersPending everything was written, so it must not be written again; after
// exitConflict the request was refused because what it names changed or is in a state that has
// to pass first, so the state has to be read again before retrying; after exitRefused a safeguard
// refused it, so retrying it unchanged cannot succeed. 2 is left unused because shells and many
// tools report a usage error with it.
const (
	exitFailed          = 1
	exitPartial         = 3
	exitTriggersPending = 4
	exitConflict        = 5
	exitRefused         = 6
)

// partialFailureError is the error of a command that did some of what it was asked to and failed
// at the rest.
type partialFailureError struct{ err error }

func (e *partialFailureError) Error() string { return e.err.Error() }
func (e *partialFailureError) Unwrap() error { return e.err }

// partialFailure is the error of a command that succeeded on succeeded entities and failed on
// failed ones: a partialFailureError when it succeeded on any, so the command exits exitPartial,
// and otherwise an ordinary error, since a command that failed on every entity did nothing.
func partialFailure(succeeded, failed int, format string, args ...any) error {
	return partialIf(succeeded > 0 && failed > 0, fmt.Errorf(format, args...))
}

// partialIf makes err a partialFailureError when some of what the command was asked to do
// succeeded.
func partialIf(someSucceeded bool, err error) error {
	if err == nil || !someSucceeded {
		return err
	}
	return &partialFailureError{err: err}
}

// bulkFailure is the error of a bulk command that failed on the entities whose errors are
// failed: a partialFailureError when it succeeded on any, and otherwise a refusal when every
// entity was refused alike (cubapi.ResponseErrorsRefusal), as when each one has delete gates.
func bulkFailure(succeeded int, failed []*goclientnew.ResponseError, format string, args ...any) error {
	err := partialFailure(succeeded, len(failed), format, args...)
	if succeeded > 0 {
		return err
	}
	return cubapi.Refused(cubapi.ResponseErrorsRefusal(failed, 0), err)
}

// exitStatusOf is the exit status for a command that failed with err. A refusal is read from the
// error the API returned (cubapi.RefusalOf), so a command needs nothing of its own for it, as long
// as it wraps that error with %w.
func exitStatusOf(err error) int {
	var partial *partialFailureError
	if errors.As(err, &partial) {
		return exitPartial
	}
	var pending *triggersPendingError
	if errors.As(err, &pending) {
		return exitTriggersPending
	}
	switch cubapi.RefusalOf(err) {
	case cubapi.RefusedByConflict:
		return exitConflict
	case cubapi.RefusedBySafeguard:
		return exitRefused
	}
	return exitFailed
}
