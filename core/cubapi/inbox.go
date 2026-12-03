// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// ListInboxItems returns the reviews that wait for the caller, longest wait first. It takes no
// user: the answer is always the caller's own.
func ListInboxItems(ctx context.Context, client *goclientnew.ClientWithResponses) (*goclientnew.InboxResponse, error) {
	res, err := client.ListInboxItemsWithResponse(ctx)
	if IsAPIError(err, res) {
		return nil, InterpretErrorGeneric(err, res)
	}
	return res.JSON200, nil
}
