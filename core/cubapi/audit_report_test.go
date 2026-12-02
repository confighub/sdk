// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAuditReportCheckParams: a report refuses to run without the parameter it requires, or with
// one it neither requires nor narrows by, which an SDK caller would otherwise get as an empty or
// unnarrowed report and no error.
func TestAuditReportCheckParams(t *testing.T) {
	report := func(name string) *AuditReport {
		t.Helper()
		found, ok := FindAuditReport(name)
		require.True(t, ok, name)
		return found
	}
	user := AuditReportParams{UserID: uuid.New()}
	space := AuditReportParams{SpaceID: uuid.New()}

	require.NoError(t, report("UserActivity").CheckParams(user.Given()))
	assert.ErrorContains(t, report("UserActivity").CheckParams(AuditReportParams{}.Given()), "needs a user")
	assert.ErrorContains(t, report("GrantUsage").CheckParams(AuditReportParams{}.Given()), "needs a group")
	require.NoError(t, report("Denied").CheckParams(AuditReportParams{}.Given()))
	require.NoError(t, report("Denied").CheckParams(user.Given()), "Denied narrows by a user")
	assert.ErrorContains(t, report("Deletions").CheckParams(space.Given()), "does not take a space")

	_, err := RunAuditReport(context.Background(), nil, report("SpaceChanges"), AuditReportParams{}, time.Now(), time.Now())
	assert.ErrorContains(t, err, "needs a space", "refused before anything is asked of the server")
}
