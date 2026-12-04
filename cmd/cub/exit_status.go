// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"fmt"
)

// cub's exit statuses. Each says what a script or agent can do next: after exitFailed the
// command failed, usually having written nothing, though one that makes several requests can fail
// after an earlier one was saved; after exitPartial it succeeded on some entities and failed on
// others, so running the whole command again would repeat what succeeded; after
// exitTriggersPending everything was written, so it must not be written again. 2 is left unused
// because shells and many tools report a usage error with it.
const (
	exitFailed          = 1
	exitPartial         = 3
	exitTriggersPending = 4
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

// exitStatusOf is the exit status for a command that failed with err.
func exitStatusOf(err error) int {
	var partial *partialFailureError
	if errors.As(err, &partial) {
		return exitPartial
	}
	var pending *triggersPendingError
	if errors.As(err, &pending) {
		return exitTriggersPending
	}
	return exitFailed
}
