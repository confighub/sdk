// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package yamlkit

import (
	"log/slog"
	"strings"

	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
	"sigs.k8s.io/kustomize/kyaml/yaml"
)

// patchComments applies a patch's comments to a document that holds them on its nodes, where the
// parser put them, rather than as comment keys. A comment is named by the same path either way
// (see gaby.YamlDoc.ChildrenWithComments), so a mutation recorded from either form applies to
// either.
//
// A document that holds comment keys -- one converted by gaby.YamlDoc.ExtractCommentsToKeys -- has
// a mapping entry's comments applied as keys, as they always were. A sequence element's own
// comments are never keys, so they are applied on the element in a document of either form.
type patchComments struct {
	doc       *gaby.YamlDoc
	holdsKeys *bool
	deferred  []deferredComment
}

// deferredComment is a comment whose target was not in the document when its path was applied,
// as when the same patch adds the key the comment annotates.
type deferredComment struct {
	path, text string
}

// docCommentPath is the path of a document's own comment.
var docCommentPath = CommentKey(CommentHead, "")

func newPatchComments(doc *gaby.YamlDoc) *patchComments {
	return &patchComments{doc: doc}
}

// keyForm reports whether the document holds its mapping entries' comments as comment keys.
func (c *patchComments) keyForm() bool {
	if c.holdsKeys == nil {
		holds := c.doc.HoldsCommentKeys()
		c.holdsKeys = &holds
	}
	return *c.holdsKeys
}

// apply applies a mutation at a comment path that the document holds, or would hold, on a node,
// and reports whether it did, or deferred it until the rest of the patch has been applied. Any
// other mutation is left to the caller.
func (c *patchComments) apply(path string, mutation *api.MutationInfo) bool {
	segments := gaby.DotPathToSlice(path)
	if len(segments) == 0 {
		return false
	}
	commentKey := segments[len(segments)-1]
	_, target, isComment := ParseCommentKey(commentKey)
	// In a document that holds its comments as keys, the root's foot comment is one too.
	if !isComment || (c.keyForm() && (target != "" || (len(segments) == 1 && path != docCommentPath))) {
		return false
	}
	// A comment held as a key is a key like any other, and so are the root's comments other than
	// the document's own and its foot comment.
	if c.doc.ExistsP(path) || (len(segments) == 1 && target == "" && !c.doc.NodeCommentPath(path)) {
		return false
	}
	if mutation.MutationType == api.MutationTypeDelete {
		if path == docCommentPath {
			c.doc.DeleteDocComment()
		} else {
			c.doc.SetCommentP(path, "")
		}
		return true
	}
	text, ok := c.text(path, mutation)
	if !ok {
		return false
	}
	if !c.doc.SetCommentP(path, text) {
		c.deferred = append(c.deferred, deferredComment{path: path, text: text})
	}
	return true
}

// text returns the comment text a mutation sets, as a comment key holds it: its value, or for an
// update with a line patch, the target's comment with the patch applied.
func (c *patchComments) text(path string, mutation *api.MutationInfo) (string, bool) {
	if mutation.MutationType == api.MutationTypeUpdate && mutation.Patch != "" {
		if current, found := c.doc.CommentP(path); found {
			// A comment has no conflict to report a change left out, so only a patch that
			// applied whole is used.
			if patched, ok, unplaced := applyScalarPatch(current, mutation.Patch); ok && len(unplaced) == 0 {
				return patched, true
			}
		}
	}
	valueDoc, err := gaby.ParseYAML([]byte(mutation.Value))
	if err != nil {
		return "", false
	}
	node := valueDoc.YNode()
	if node == nil {
		return "", true
	}
	if node.Kind != yaml.ScalarNode {
		return "", false
	}
	return node.Value, true
}

// applyDeferred applies the comments whose target was not there when their path was applied, as
// when the patch adds the key a comment annotates. One whose target is still not there annotates
// nothing, and is dropped, as InjectCommentsFromKeys drops a comment key whose target is missing.
func (c *patchComments) applyDeferred() {
	for _, comment := range c.deferred {
		if !c.doc.SetCommentP(comment.path, comment.text) {
			slog.Debug("comment of something that is not there, skipping", "path", comment.path)
		}
	}
}

// convertValue turns the comment keys of a value recorded from a converted document into node
// comments, when the document the value is applied to holds its comments on nodes.
func (c *patchComments) convertValue(valueText string, value *gaby.YamlDoc) {
	if value == nil || !strings.Contains(valueText, CommentKeyPrefix) || c.keyForm() {
		return
	}
	docs := []*gaby.YamlDoc{value}
	if value.IsArray() {
		docs = value.Children()
	}
	for _, doc := range docs {
		_ = doc.InjectCommentsFromKeys()
	}
}
