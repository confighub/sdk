// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"crypto/sha256"
	"encoding/hex"
)

// LinkSlugMaxLength is the longest slug a Link may have.
const LinkSlugMaxLength = 128

// LinkName is the slug the server gives a Link created without one: the two Unit slugs joined by
// "-to-", shortened to fit, then suffix, which tells a second Link between the same two Units from
// the first, and a hash of both Units and their Spaces.
func LinkName(fromSlug, toSlug, fromSpaceID, toSpaceID, suffix string) string {
	joinString := "-to-"
	hashCharsLength := 5
	var baseName string
	totalSlugLength := len(fromSlug) + len(toSlug)
	maxSlugLength := LinkSlugMaxLength - (2 * hashCharsLength) - 1 - len(joinString) - len(suffix)
	if totalSlugLength > maxSlugLength {
		var newFromLength int
		if len(fromSlug) < 32 {
			newFromLength = len(fromSlug)
		} else if len(toSlug) < 32 {
			newFromLength = maxSlugLength - len(toSlug)
		} else {
			fromRatio := float64(len(fromSlug)) / float64(totalSlugLength)
			newFromLength = int(float64(maxSlugLength) * fromRatio)
		}
		newToLength := maxSlugLength - newFromLength
		baseName = fromSlug[:newFromLength] + joinString + toSlug[:newToLength] + suffix
	} else {
		baseName = fromSlug + joinString + toSlug + suffix
	}

	hasher := sha256.New()
	hasher.Write([]byte(fromSlug + "/" + toSlug + "/" + fromSpaceID + "/" + toSpaceID))
	return baseName + "-" + hex.EncodeToString(hasher.Sum(nil)[:hashCharsLength])
}
