// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"
	"net/http"

	"github.com/cockroachdb/errors"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// UnitData returns a Unit's configuration data.
//
// The data is read through its own endpoint, whose successful response body is
// the configuration itself rather than a JSON envelope, so [IsAPIError] -- which
// treats a missing JSON200 as a failure -- cannot judge it.
func UnitData(ctx context.Context, c *Client, spaceID, unitID goclientnew.UUID) (string, error) {
	res, err := c.API.DownloadUnitDataWithResponse(ctx, spaceID, unitID)
	if err != nil {
		return "", err
	}
	if res.StatusCode() != http.StatusOK {
		if apiErr := InterpretErrorGeneric(nil, res); apiErr != nil {
			return "", apiErr
		}
		return "", errors.Errorf("read unit data: %s", res.Status())
	}
	return string(res.Body), nil
}

// EmptyUnitData replaces a Unit's configuration with nothing, recording description. A Release
// of the emptied Unit removes what it deployed and takes off the Released delete gate an earlier
// Release put on it, after which the Unit can be deleted or archived.
func EmptyUnitData(ctx context.Context, c *Client, spaceID, unitID goclientnew.UUID, description string) (*goclientnew.Unit, error) {
	return uploadUnitData(ctx, c, spaceID, unitID, "", description, false)
}

// RevisionData returns a Unit's configuration data as of one Revision. Its endpoint serves the
// configuration itself, as UnitData's does.
func RevisionData(ctx context.Context, c *Client, spaceID, unitID, revisionID goclientnew.UUID) (string, error) {
	res, err := c.API.DownloadRevisionDataWithResponse(ctx, spaceID, unitID, revisionID)
	if err != nil {
		return "", err
	}
	if res.StatusCode() != http.StatusOK {
		return "", InterpretErrorGeneric(nil, res)
	}
	return string(res.Body), nil
}
