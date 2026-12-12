// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package yamlkit

import (
	"strings"

	"github.com/confighub/sdk/core/third_party/gaby"
)

// ContextBlockPath is the path of the block a resource provider keeps a document's context values
// in, such as the configHub block of an AppConfig file, which holds ConfigHub's metadata about the
// file rather than the application's configuration. It is empty for a provider whose context
// values are not a block of their own, such as Kubernetes, which keeps them in annotations.
func ContextBlockPath(rp ResourceProvider) string {
	prefix := rp.ContextPath("")
	if !strings.HasSuffix(prefix, ".") {
		return ""
	}
	return strings.TrimSuffix(prefix, ".")
}

// DeleteContextBlock removes the context block from each document, and reports whether any held
// one. It removes nothing for a provider with no context block.
func DeleteContextBlock(docs gaby.Container, rp ResourceProvider) (bool, error) {
	block := ContextBlockPath(rp)
	if block == "" {
		return false, nil
	}
	deleted := false
	for _, doc := range docs {
		if doc == nil || doc.Path(block) == nil {
			continue
		}
		if err := doc.DeleteP(block); err != nil {
			return deleted, err
		}
		deleted = true
	}
	return deleted, nil
}
