// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package yamlkit

import (
	"strconv"

	"github.com/confighub/sdk/core/third_party/gaby"
)

// ElementPathSegment names the element at index of a list, whose merge keys are mergeKeys, as a diff
// names it: by its merge key values, by position when the list has merge keys the element lacks,
// and by its content when the list has none.
func ElementPathSegment(elements []*gaby.YamlDoc, index int, mergeKeys []string) string {
	if len(mergeKeys) == 0 {
		return AnchoredPathSegment(elements, index, true)
	}
	if values, ok := MergeKeyValues(elements[index], mergeKeys); ok {
		return AssociativePathSegment(mergeKeys, values, index)
	}
	return strconv.Itoa(index)
}
