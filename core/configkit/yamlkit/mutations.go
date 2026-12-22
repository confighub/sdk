// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package yamlkit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
	"sigs.k8s.io/kustomize/kyaml/yaml"
)

// ComputeMutations and ComputeMutationsForDocs Overview
//
// ComputeMutations performs a structured diff between two YAML configurations (represented
// as gaby.Container, which is a list of parsed YAML documents). It determines what changed
// and records the result as an api.ResourceMutationList: one entry per resource, each
// carrying a resource-level MutationType, a PathMutationMap of leaf-level changes, and
// alias information so renamed resources can still be matched.
//
// The output is the data form of a "patch" that can be:
//
//  1. Replayed onto a different (or earlier) configuration via PatchMutations as part of a
//     three-way merge (e.g., upgrading a downstream Unit from upstream).
//  2. Accumulated across sequential edits via api.OffsetMutations + AddMutations to record
//     a compiled history of who changed what (used as protection for selective patching).
//  3. Diffed against another mutation set via SubtractMutations / PatchMutations'
//     mutationsToSubtract argument so target-side changes survive the patch.
//
// Inputs:
//   - previousParsedData / modifiedParsedData: the "before" / "after" parsed YAML docs.
//   - functionIndex: a sequence number identifying which operation produced this diff.
//   - resourceProvider: toolchain-specific interface for extracting resource metadata
//     and (importantly) for declaring which array paths are merge-keyed associative arrays.
//
// Algorithm at a glance:
//
//  1. Resource matching (this function): for each modified doc, find the corresponding
//     previous doc by ResourceType+Name, then by fuzzy similarity
//     score (path-mutation count / total lines, with a maxMatchScore threshold). Unmatched
//     modified docs are Adds; unmatched previous docs are Deletes. Both old and new names
//     are recorded in Aliases / AliasesWithoutScopes so subsequent operations can match
//     across renames.
//
//  2. Path-level diff (ComputeMutationsForDocs): for matched resources, do a stack-based
//     deep comparison. Maps are compared by key. An empty map or a null is nothing to
//     compare against: a map filled where there was one, or a list filled where there was
//     a null, is recorded as added where there was nothing, and a map or list replaced by a
//     null as removed. Arrays whose path the resource provider
//     declares a merge key for match elements by merge-key value, and their paths use the
//     ?key=value;@index syntax so the per-element mutation can be applied at the target
//     element regardless of its current index. The rest are positional: elements match by
//     index, except that an element removed from or inserted into the array is recognized
//     as such and recorded as a Delete or Add of that one element (alignArrayElements),
//     rather than as an Update of every element after it.
//
//  3. Resource-level MutationType is then Add (modified-only), Delete (previous-only),
//     Update (matched and path map non-empty), or None (matched, no path changes).
//
// Example:
//
//	previous:                                    modified:
//	  apiVersion: apps/v1                          apiVersion: apps/v1
//	  kind: Deployment                             kind: Deployment
//	  metadata:                                    metadata:
//	    name: myapp                                  name: myapp
//	  spec:                                        spec:
//	    replicas: 1                                  replicas: 3
//	    template:                                    template:
//	      spec:                                        spec:
//	        containers:                                  containers:
//	        - name: app                                  - name: app
//	          image: nginx:1.19                            image: nginx:1.20
//
// With the K8s resource provider (merge key "name" on containers) the result is:
//
//	ResourceMutationList{
//	  {
//	    Resource: {ResourceType: "apps/v1/Deployment", ResourceName: "default/myapp", ...},
//	    ResourceMutationInfo: {MutationType: Update, Index: 1},
//	    PathMutationMap: {
//	      "spec.replicas": {MutationType: Update, Value: "3"},
//	      "spec.template.spec.containers.?name=app;@0.image": {MutationType: Update, Value: "nginx:1.20"},
//	    },
//	    Aliases: {"default/myapp": {}},
//	  },
//	}

// MergeKeyLookup is a function that returns the merge key field names for a given
// array path, if any exist. It is used by ComputeMutationsForDocs to match array
// elements by merge key value instead of positional index.
type MergeKeyLookup func(path string) ([]string, bool)

// ListTypeLookup returns the list type declared for an array path, or "" when the array declares
// none. computeMutationsForDocs reads it to diff an atomic or set array as a whole.
type ListTypeLookup func(path string) ListType

// anchorKeyPrefix marks a pair in an associative path segment whose key is not a field of
// the element but something computed from it. Field names never start with it, so a
// segment carrying such a pair is recognizably an anchor rather than a merge key.
const anchorKeyPrefix = "~"

// anchorDigestKey is the anchor pair whose value is a digest of the element's content.
const anchorDigestKey = "~h"

// anchorIdentityKey is the anchor pair whose value is a projection of the element that
// identifies it more stably than its content does — the part of it that says *which*
// element this is, as opposed to what it currently says. A digest stops matching the
// moment the target edits the element; an identity survives that, which is the difference
// between finding the element the patch means and writing over whatever now sits at its
// old index.
const anchorIdentityKey = "~i"

// anchorPreviousKey and anchorNextKey are the anchor pairs carrying digests of the
// elements on either side of this one — the structured analogue of a text patch's context
// lines. They are what lets the resolver refuse a positional fallback: an index alone says
// where the element sat, and the neighbors say whether the element sitting there now is
// plausibly the same one. Without them a patch that cannot find its element writes over
// whatever occupies its old index, which is how replaying a positional removal onto its own
// result used to delete the following element.
const anchorPreviousKey = "~p"
const anchorNextKey = "~n"

// anchorLengthKey carries the length of the array the path was computed against. It is the
// cheapest thing the anchor knows and the one that survives a target that customized every
// element: neighbor digests say nothing when every neighbor has been edited, but an array
// that still has the same number of elements has not had anything inserted or removed under
// the path, so its indices still mean what the patch meant by them.
const anchorLengthKey = "~l"

// arrayEdgeDigest is the neighbor value recorded when there is no neighbor, so that "first
// element of the array" is a fact the resolver can check rather than a gap it has to guess
// about.
const arrayEdgeDigest = "^"

// neighborDigestLength is how much of a neighbor's digest a path segment carries. Neighbors
// only have to be told apart from the other elements of one array, and they are recorded on
// every anchored segment, so they are kept shorter than the element's own digest: a
// collision between two neighbors costs an accepted positional fallback that would otherwise
// have been refused, not a wrong element.
const neighborDigestLength = 4

// neighborDigest returns the digest recorded for an element's neighbor, or arrayEdgeDigest
// when the element is at the edge of the array.
func neighborDigest(elements []*gaby.YamlDoc, index int, digests elementDigests) string {
	if index < 0 || index >= len(elements) {
		return arrayEdgeDigest
	}
	digest := digests.of(elements[index])
	if digest == "" {
		return arrayEdgeDigest
	}
	if len(digest) > neighborDigestLength {
		digest = digest[:neighborDigestLength]
	}
	return digest
}

// commandLineFlagRegexp matches a command-line flag with an inline value: one or two
// leading dashes, a name, then '='. It deliberately does not match a bare flag (there the
// whole value is already the identity) or a value that merely contains '=' without the
// leading dash.
var commandLineFlagRegexp = regexp.MustCompile(`^--?[A-Za-z0-9][^=\s]*=`)

// identityDirective is the structured comment that lets a person say which element of an
// unkeyed array this is. Two forms:
//
//	routes:
//	# confighub:id=api
//	- match: Host(`a.example.com`)
//	- match: Host(`b.example.com`)   # confighub:id=web
//	- name: admin                    # confighub:id
//	  match: Host(`c.example.com`)
//
// `confighub:id=<value>` states the identity outright. A bare `confighub:id` on a field
// says that field's value is the identity, which is how a person nominates a field the
// provider has no merge key for.
const identityDirective = "confighub:id"

// ElementIdentity returns a projection of an array element that identifies it independently
// of its current value, or "" when the element offers none.
//
// Two sources, the person's first:
//
//   - A structured comment, which is the only mechanism here that lets someone *correct* the
//     engine rather than work around it. Where a person has said which element this is, that
//     is what it is. See identityDirective.
//   - A scalar holding a command-line flag with an inline value, whose identity is the flag
//     name. An args list is the most common unkeyed array in a Kubernetes workload, and
//     `--log.level=INFO` and `--log.level=DEBUG` are the same flag.
//
// Either way the point is the same: an element the target has *edited* can still be found,
// which no digest can do, however either side has since reordered the list.
//
// Both sides of a merge have to carry the markup for it to do anything — the source records
// it in the path, and the target is matched against it — so it belongs upstream, where a
// clone inherits it, rather than only on the variant that needed it.
func ElementIdentity(element *gaby.YamlDoc) string {
	if element == nil {
		return ""
	}
	if identity := markedIdentity(element); identity != "" {
		return identity
	}
	// Only a scalar can hold a flag, and converting a mapping or a sequence to find that out
	// costs as much as the element is large.
	if node := element.YNode(); node != nil && (node.Kind == yaml.MappingNode || node.Kind == yaml.SequenceNode) {
		return ""
	}
	value, ok := element.Data().(string)
	if !ok {
		return ""
	}
	if loc := commandLineFlagRegexp.FindStringIndex(value); loc != nil {
		// The name, without the '='.
		return value[:loc[1]-1]
	}
	return ""
}

// markedIdentity reads the identity a person wrote on an element, or "".
//
// The comment can sit on the element itself — a line above it, or an inline comment when the
// element is a scalar — or on any of its fields, which is where an inline comment on the
// first line of a mapping element actually lands. Fields are read in document order, so two
// markings resolve the same way every time.
func markedIdentity(element *gaby.YamlDoc) string {
	if identity, marked, found := identityFromComments(element.GetComments()); found && !marked {
		return identity
	}
	node := element.YNode()
	if node == nil || node.Kind != yaml.MappingNode {
		return ""
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		for _, comments := range []string{nodeComments(key), nodeComments(value)} {
			identity, marked, found := identityFromComments(comments)
			if !found {
				continue
			}
			if marked {
				// The field itself is the identity.
				if value.Kind == yaml.ScalarNode && identityIsUsable(value.Value) {
					return value.Value
				}
				continue
			}
			return identity
		}
	}
	return ""
}

// nodeComments joins whatever comments are attached to a YAML node.
func nodeComments(node *yaml.Node) string {
	if node == nil {
		return ""
	}
	var parts []string
	for _, comment := range []string{node.HeadComment, node.LineComment, node.FootComment} {
		if comment != "" {
			parts = append(parts, comment)
		}
	}
	return strings.Join(parts, "\n")
}

// identityFromComments looks for the identity directive in a comment. marked reports the bare
// form, which names the field it sits on rather than carrying a value of its own.
func identityFromComments(comments string) (identity string, marked, found bool) {
	if comments == "" {
		return "", false, false
	}
	for _, line := range strings.Split(comments, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#"))
		if line == identityDirective {
			return "", true, true
		}
		value, isDirective := strings.CutPrefix(line, identityDirective+"=")
		if !isDirective {
			continue
		}
		if value = strings.TrimSpace(value); identityIsUsable(value) {
			return value, false, true
		}
	}
	return "", false, false
}

// identityIsUsable rejects a value that would not survive being written into a path segment.
// Dots are escaped on the way in, but the characters the segment syntax itself uses have no
// encoding, so an identity containing one is ignored rather than corrupting the path.
func identityIsUsable(value string) bool {
	return value != "" && !strings.ContainsAny(value, ",=;")
}

// anchorDigestLength is how much of the digest the path segment carries. A path is read by
// people as well as by the resolver, and 8 hex characters is enough to tell the elements of
// one array apart while keeping the path legible.
const anchorDigestLength = 8

// ElementDigest returns a short digest of an array element's content, over the parsed
// subtree in canonical form rather than its text: comments, key order, indentation, and
// quoting style do not change it, so an element that was only reformatted still matches.
// Comments held as comment keys are left out, so an element digests alike whether its
// document holds its comments on the nodes or as keys.
func ElementDigest(element *gaby.YamlDoc) string {
	if element == nil {
		return ""
	}
	return digestData(StripCommentKeys(element.Data()))
}

// legacyElementDigest returns the digest an element had when digests included comment keys and
// documents held their comments as keys: the digest of its data with its comments converted to
// keys. Paths recorded then name such an element by it. Foot comments are left out: they were not
// converted then, because the parser puts them on the key node, where that conversion did not
// look.
func legacyElementDigest(element *gaby.YamlDoc) string {
	if element == nil || element.YNode() == nil || element.YNode().Kind != yaml.MappingNode {
		return ElementDigest(element)
	}
	converted := element.DeepCopy()
	if err := converted.ExtractCommentsToKeys(); err != nil {
		return ElementDigest(element)
	}
	footKeyPrefix := CommentKey(CommentFoot, "")
	return digestData(stripKeys(converted.Data(), func(key string) bool {
		return strings.HasPrefix(key, footKeyPrefix)
	}))
}

func digestData(data any) string {
	canonical, err := json.Marshal(data)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])[:anchorDigestLength]
}

// elementDigests holds the ElementDigest of each node digested during a pass that reads a document
// without changing it. Every path into a list with no merge key names its element by digest, and
// the element of a large list -- a version of a CustomResourceDefinition, hundreds of kilobytes --
// is under thousands of a change's paths, so digesting it again for each path costs the paths
// times the element's size. A nil elementDigests digests every time, for a caller that changes the
// document between digests.
//
// It also holds the legacyElementDigest of a node, computed only when a recorded digest does not
// match the current one.
type elementDigests map[digestedNode]string

// digestedNode is a node, and whether its digest is the legacy one.
type digestedNode struct {
	node   *yaml.Node
	legacy bool
}

func newElementDigests() elementDigests {
	return elementDigests{}
}

func (d elementDigests) of(element *gaby.YamlDoc) string {
	return d.digest(element, false)
}

func (d elementDigests) digest(element *gaby.YamlDoc, legacy bool) string {
	digestFn := ElementDigest
	if legacy {
		digestFn = legacyElementDigest
	}
	if d == nil || element == nil || element.YNode() == nil {
		return digestFn(element)
	}
	key := digestedNode{node: element.YNode(), legacy: legacy}
	if digest, found := d[key]; found {
		return digest
	}
	digest := digestFn(element)
	d[key] = digest
	return digest
}

// matches reports whether an element is the one a recorded digest names: its digest, or the
// legacy digest a path recorded when digests included comment keys, cut to length characters.
func (d elementDigests) matches(element *gaby.YamlDoc, recorded string, length int) bool {
	for _, legacy := range []bool{false, true} {
		digest := d.digest(element, legacy)
		if len(digest) > length {
			digest = digest[:length]
		}
		if digest == recorded {
			return true
		}
	}
	return false
}

// AnchoredPathSegment builds the path segment naming an element of an array that has no
// declared merge key: the positional index, as before, plus a digest of the element's
// content.
//
// The index alone says where the element sat in the configuration the patch was computed
// against, which is only where it sits in the target if the target has not drifted. The
// digest says which element it was, so a target that inserted, removed, or reordered
// elements around it can still be patched in the right place. Where the target has edited
// the element itself the digest no longer matches and resolution falls back to the index,
// which is where it was before anchors — the anchor can only improve the outcome.
//
// The digest is taken from the element as it stood on the side the path names it from: the
// previous revision for a matched pair or a removal, the new content for an insertion.
// Both sides of a three-way merge diff against the same base, so their anchors for the same
// element agree and subtraction still recognizes them as the same path.
//
// withContext adds the shape of the array around the element: digests of the elements on
// either side and the array's length. All of it describes the array the patch was computed
// against, so it is recorded for a path that names an element of that array — a matched
// element or a removal — and not for an insertion, whose index names a position in the
// array that only exists once the patch has been applied.
func AnchoredPathSegment(elements []*gaby.YamlDoc, index int, withContext bool) string {
	return anchoredPathSegment(elements, index, withContext, nil)
}

// anchoredPathSegment is AnchoredPathSegment taking the digests of a pass that does not change
// elements.
func anchoredPathSegment(elements []*gaby.YamlDoc, index int, withContext bool, digests elementDigests) string {
	var element *gaby.YamlDoc
	if index >= 0 && index < len(elements) {
		element = elements[index]
	}
	digest := digests.of(element)
	if digest == "" {
		return strconv.Itoa(index)
	}
	keys, values := []string{anchorDigestKey}, []string{digest}
	if identity := ElementIdentity(element); identity != "" {
		keys = append(keys, anchorIdentityKey)
		values = append(values, identity)
	}
	if withContext {
		keys = append(keys, anchorPreviousKey, anchorNextKey, anchorLengthKey)
		values = append(values, neighborDigest(elements, index-1, digests), neighborDigest(elements, index+1, digests),
			strconv.Itoa(len(elements)))
	}
	return AssociativePathSegment(keys, values, index)
}

// arrayContext is what an anchored segment records about the array around its element, as
// opposed to about the element itself.
type arrayContext struct {
	previous, next string
	length         int
	present        bool
}

// splitAnchorContext separates an anchored segment's array-context pairs from the pairs that
// describe the element. The element-matching stages only ever see the latter: a neighbor
// digest is a fact about the array, and an element cannot be asked whether it matches one.
func splitAnchorContext(keys, values []string) (contentKeys, contentValues []string, context arrayContext) {
	context.length = -1
	for i, key := range keys {
		switch key {
		case anchorPreviousKey:
			context.previous, context.present = values[i], true
		case anchorNextKey:
			context.next, context.present = values[i], true
		case anchorLengthKey:
			if length, err := strconv.Atoi(values[i]); err == nil {
				context.length, context.present = length, true
			}
		default:
			contentKeys = append(contentKeys, key)
			contentValues = append(contentValues, values[i])
		}
	}
	return contentKeys, contentValues, context
}

// indexIsTrustworthy reports whether an element's recorded index still means what the patch
// meant by it.
//
// Matching neighbors settle it: the element sits between the elements it sat between, so
// whatever else the target has done to the array, this position is the one the patch meant.
//
// Failing that, the array's length has to be the length the patch was computed against —
// inserting or removing an element is the only thing that renumbers the ones after it — and
// that is usually enough on its own, because a target that customized every element of an
// array (the case the whole positional-array mechanism exists for) has no neighbor left to
// match. But length alone can be a coincidence: an array that gained one element and lost
// another is the length it started at while its indices have all moved. The tell is that the
// element now at the index is one of the ones recorded beside it, which is what the array
// looks like after it has shifted under the path — as it has when a removal is replayed onto
// its own result.
//
// A target that has changed the array's length and edited the neighbors has told the
// resolver nothing it can rely on, and the caller reports an unresolved path rather than
// writing over whatever has moved into place.
func (c arrayContext) indexIsTrustworthy(elements []*gaby.YamlDoc, index int, digests elementDigests) bool {
	if !c.present {
		return true
	}
	if neighborsMatch(elements, index, c.previous, c.next, digests) {
		return true
	}
	return c.length == len(elements) && !c.elementIsANeighbor(elements, index, digests)
}

// elementIsANeighbor reports whether the element at index is one of the two the anchor
// recorded on either side of the element it names — the sign that the array has shifted
// under the path rather than that the element there was edited.
func (c arrayContext) elementIsANeighbor(elements []*gaby.YamlDoc, index int, digests elementDigests) bool {
	digest := neighborDigest(elements, index, digests)
	if digest == arrayEdgeDigest {
		return false
	}
	return digest == c.previous || digest == c.next ||
		neighborMatches(elements, index, c.previous, digests) || neighborMatches(elements, index, c.next, digests)
}

// matchingNeighbors returns how many of the elements on either side of index, counting the
// edges of the array, are the ones the anchor recorded.
func (c arrayContext) matchingNeighbors(elements []*gaby.YamlDoc, index int, digests elementDigests) int {
	count := 0
	if neighborMatches(elements, index-1, c.previous, digests) {
		count++
	}
	if neighborMatches(elements, index+1, c.next, digests) {
		count++
	}
	return count
}

// neighborsMatch reports whether the elements on either side of index are the ones the
// anchor recorded.
func neighborsMatch(elements []*gaby.YamlDoc, index int, previous, next string, digests elementDigests) bool {
	return neighborMatches(elements, index-1, previous, digests) && neighborMatches(elements, index+1, next, digests)
}

// neighborMatches reports whether the element at index, or the edge of the array, is the neighbor
// an anchor recorded.
func neighborMatches(elements []*gaby.YamlDoc, index int, recorded string, digests elementDigests) bool {
	if neighborDigest(elements, index, digests) == recorded {
		return true
	}
	if index < 0 || index >= len(elements) || recorded == arrayEdgeDigest {
		return false
	}
	return digests.matches(elements[index], recorded, neighborDigestLength)
}

// segmentIsAnchor reports whether an associative path segment names its element by content
// rather than by merge key, which is what distinguishes an element of a positional array
// from an element that has an identity of its own.
func segmentIsAnchor(segment string) bool {
	pairs, isAssociative := strings.CutPrefix(segment, "?")
	if !isAssociative {
		return false
	}
	if rest, _, found := strings.Cut(pairs, ";@"); found {
		pairs = rest
	}
	keys, _, ok := associativeSegmentPairs(pairs)
	if !ok {
		return false
	}
	for _, key := range keys {
		if strings.HasPrefix(key, anchorKeyPrefix) {
			return true
		}
	}
	return false
}

// mergeKeySeparator separates the key=value pairs of an associative path segment whose
// array is identified by more than one field. A value containing it (or an '=') has no
// unambiguous encoding, so such an element is matched positionally instead — see
// MergeKeyValues.
const mergeKeySeparator = ","

// MergeKeyValues returns the merge-key values of an array element, in the order of keys.
// It reports false when the element is missing any of them, or when a value contains a
// character the path segment uses as punctuation: either way the element has no usable
// identity and the caller falls back to matching it by position.
func MergeKeyValues(element *gaby.YamlDoc, mergeKeys []string) ([]string, bool) {
	if element == nil || len(mergeKeys) == 0 {
		return nil, false
	}
	values := make([]string, 0, len(mergeKeys))
	for _, key := range mergeKeys {
		node := element.S(key)
		if node == nil {
			return nil, false
		}
		value := fmt.Sprintf("%v", node.Data())
		if len(mergeKeys) > 1 && (strings.Contains(value, mergeKeySeparator) || strings.Contains(value, "=")) {
			return nil, false
		}
		values = append(values, value)
	}
	return values, true
}

// mergeKeyValuesFromNode is MergeKeyValues for a raw mapping node, used by the patch-side
// passes that manipulate the YAML tree directly.
func mergeKeyValuesFromNode(elem *yaml.Node, mergeKeys []string) ([]string, bool) {
	if elem == nil || elem.Kind != yaml.MappingNode || len(mergeKeys) == 0 {
		return nil, false
	}
	values := make([]string, len(mergeKeys))
	found := make([]bool, len(mergeKeys))
	for j := 0; j+1 < len(elem.Content); j += 2 {
		k, v := elem.Content[j], elem.Content[j+1]
		if k.Kind != yaml.ScalarNode || v.Kind != yaml.ScalarNode {
			continue
		}
		for i, key := range mergeKeys {
			if k.Value == key {
				values[i] = v.Value
				found[i] = true
			}
		}
	}
	for _, ok := range found {
		if !ok {
			return nil, false
		}
	}
	return values, true
}

// MergeKeyIdentity joins merge-key values into the single string used to match an element
// between two revisions and to record array ordering.
func MergeKeyIdentity(values []string) string {
	return strings.Join(values, mergeKeySeparator)
}

// splitMergeKeyIdentity is the inverse of MergeKeyIdentity.
func splitMergeKeyIdentity(identity string, mergeKeys []string) []string {
	if len(mergeKeys) <= 1 {
		return []string{identity}
	}
	return strings.SplitN(identity, mergeKeySeparator, len(mergeKeys))
}

// AssociativePathSegment builds a path segment encoding the merge key values and the
// positional index, using the syntax ?key=value;@index — or, for an array whose elements
// are identified by more than one field, ?key1=value1,key2=value2;@index. Keys and values
// are escaped to handle dots.
func AssociativePathSegment(mergeKeys []string, mergeKeyValues []string, index int) string {
	var b strings.Builder
	b.WriteString("?")
	for i, key := range mergeKeys {
		if i > 0 {
			b.WriteString(mergeKeySeparator)
		}
		b.WriteString(EscapeDotsInPathSegment(key))
		b.WriteString("=")
		if i < len(mergeKeyValues) {
			b.WriteString(EscapeDotsInPathSegment(mergeKeyValues[i]))
		}
	}
	b.WriteString(";@")
	b.WriteString(strconv.Itoa(index))
	return b.String()
}

// associativeSegmentPairs parses the key=value pairs of an associative path segment (the
// text after '?' and before ';@'). Returns false if any pair is malformed.
func associativeSegmentPairs(segment string) (keys, values []string, ok bool) {
	for _, pair := range strings.Split(segment, mergeKeySeparator) {
		key, value, found := strings.Cut(pair, "=")
		if !found {
			return nil, nil, false
		}
		keys = append(keys, key)
		values = append(values, value)
	}
	return keys, values, true
}

// matchArrayElement returns the index of the element matching every key=value pair, or -1.
//
// The recorded index is preferred, when the element there also matches. An array may hold
// several elements that match — two identical arguments, two elements sharing a merge key,
// a flag repeated with different values — and the one the path was computed against is the
// one at the index it recorded, unless the array has shifted under it. Scanning from the
// front would send a change meant for the second occurrence to the first.
//
// The neighbors an anchored segment recorded say whether it has: the match with more of them
// beside it is taken, so an element that a shift moved onto the recorded index loses to the
// one that sits where the path's element sat. This chooses only among elements that match on
// their own content, so it cannot pick a bystander, which is why context does not nominate an
// element anywhere else. When the neighbors do not settle it, the element at the recorded
// index is taken, and failing that the first match.
func matchArrayElement(elements []*gaby.YamlDoc, keys, values []string, fallbackIndex string, context arrayContext,
	digests elementDigests) int {
	match, matchNeighbors := -1, -1
	if index, err := strconv.Atoi(fallbackIndex); err == nil && index >= 0 && index < len(elements) &&
		elementMatchesPairs(elements[index], keys, values, digests) {
		if !context.present {
			return index
		}
		match, matchNeighbors = index, context.matchingNeighbors(elements, index, digests)
	}
	// No other element can have more neighbors than both.
	if matchNeighbors == 2 {
		return match
	}
	for index, child := range elements {
		if index == match || !elementMatchesPairs(child, keys, values, digests) {
			continue
		}
		if !context.present {
			return index
		}
		neighbors := context.matchingNeighbors(elements, index, digests)
		// An element away from the recorded index that is identical to one recorded beside the
		// element the path names may be that neighbor rather than the element: in [v, v, q],
		// once the second v has been changed, the first still matches its digest. Only a
		// neighbor where it should be says it is the one.
		if neighbors == 0 && context.elementIsANeighbor(elements, index, digests) {
			continue
		}
		if neighbors > matchNeighbors {
			match, matchNeighbors = index, neighbors
		}
	}
	return match
}

// matchSoleArrayElement returns the index of the only element matching every key=value
// pair, or -1 when none does or more than one does.
//
// This is how an element is matched by identity alone, and identity is only identity where
// it names one element of the array. An application may accept the same flag more than
// once — helm's --set, kubectl's --from-file — so the flag name is a type rather than a
// name there, and a person can write confighub:id on two elements as easily as on one.
//
// The recorded index is deliberately not a tie-breaker here, though it is one for a match
// on every pair. What brings a segment to this stage is its digest no longer matching,
// which says the array has changed underneath the index: taking the occurrence that
// happens to sit there means overwriting an element the patch never named. An ambiguous
// identity is no identity, so the caller falls back to the position, where the array
// context can veto it.
func matchSoleArrayElement(elements []*gaby.YamlDoc, keys, values []string, digests elementDigests) int {
	match := -1
	for index, element := range elements {
		if !elementMatchesPairs(element, keys, values, digests) {
			continue
		}
		if match >= 0 {
			return -1
		}
		match = index
	}
	return match
}

// identifyingPairs returns the pairs of an anchored segment that identify the element
// independently of its current content — everything but the digest. Returns nothing for a
// segment that has only a digest, or for a merge-key segment, whose pairs are all identity
// already and have had their chance.
func identifyingPairs(keys, values []string) ([]string, []string) {
	var identityKeys, identityValues []string
	anchored := false
	for i, key := range keys {
		if key == anchorDigestKey {
			anchored = true
			continue
		}
		if strings.HasPrefix(key, anchorKeyPrefix) {
			anchored = true
		}
		identityKeys = append(identityKeys, key)
		identityValues = append(identityValues, values[i])
	}
	if !anchored {
		return nil, nil
	}
	return identityKeys, identityValues
}

// elementHasAnyKey reports whether an array element carries any of the merge-key fields.
// An element with none of them predates the merge key (or belongs to a toolchain that
// never had one) and is matched by position.
func elementHasAnyKey(element *gaby.YamlDoc, keys []string) bool {
	for _, key := range keys {
		// Anchor pairs do not count. A declared merge key is strong identity: an
		// element carrying a different value for it is a different element, and the
		// caller must not patch it. An anchor is weak identity — a digest that no
		// longer matches usually means the target edited the element, not that this is
		// the wrong element — so a segment that names its element only by content
		// always falls back to the index, which is where it was before anchors.
		if strings.HasPrefix(key, anchorKeyPrefix) {
			continue
		}
		if element.S(key) != nil {
			return true
		}
	}
	return false
}

// elementMatchesPairs reports whether an array element has all of the given key=value
// pairs. A key starting with anchorKeyPrefix names something computed from the element
// rather than one of its fields.
func elementMatchesPairs(element *gaby.YamlDoc, keys, values []string, digests elementDigests) bool {
	for i, key := range keys {
		if strings.HasPrefix(key, anchorKeyPrefix) {
			switch key {
			case anchorDigestKey:
				if !digests.matches(element, values[i], anchorDigestLength) {
					return false
				}
			case anchorIdentityKey:
				if ElementIdentity(element) != values[i] {
					return false
				}
			default:
				// An anchor kind this build does not know about. Refuse to guess.
				return false
			}
			continue
		}
		node := element.S(key)
		if node == nil || fmt.Sprintf("%v", node.Data()) != values[i] {
			return false
		}
	}
	return true
}

// ResolveAssociativeSegments resolves ?key=value;@index segments in a path to numeric
// indices by looking up elements in the document. An array whose elements are identified
// by more than one field carries one pair per key — ?key1=value1,key2=value2;@index — and
// an element matches only when it has all of them. If no element matches, it considers the
// positional index:
//
//   - Out of bounds: the index is used as-is. This preserves Add-as-append semantics
//     (e.g., a new element being appended to an array) and is harmless for Delete since
//     the caller checks existence before deleting.
//   - In bounds, element has no merge-key field: legacy data — fall back positionally.
//   - In bounds, element has a different merge-key value: a different element. The
//     segment is left unresolved so the caller can skip the operation.
//
// Returns the resolved path and a bool that is true only when every associative segment
// was resolved (by merge-key match, by out-of-bounds index, or by legacy fallback).
func ResolveAssociativeSegments(doc *gaby.YamlDoc, path string) (string, bool) {
	return resolveAssociativeSegments(doc, path, false, nil, nil, nil)
}

// ResolveAssociativeSegmentsForInsertion is ResolveAssociativeSegments for the path of an
// element a patch adds to a positional array, whose last segment is an anchor.
//
// The anchor on such a segment digests the element the patch is about to create, not one to
// go looking for. Matching it against the target finds an element that merely has the same
// content — a repeated argument, a duplicated list entry — and puts the new element beside
// that one instead of at the position the patch named. So the last segment keeps its
// recorded index, which is the only thing that says where an insertion goes. Everything
// ahead of it is a path to an element that does exist, and resolves as usual.
func ResolveAssociativeSegmentsForInsertion(doc *gaby.YamlDoc, path string) (string, bool) {
	return resolveAssociativeSegments(doc, path, true, nil, nil, nil)
}

// anchorResolutions holds, for the paths of one patch, the element each path prefix ending in an
// anchored segment resolved to, keyed by the prefix as the patch states it.
//
// An anchor names its element by its content before the patch, and the first of the patch's
// changes to the element changes that content: resolved again for the next path into it, the
// anchor matches nothing, and the element is found only by falling back to its position, after
// every element of the list has been digested. The patch's own changes are no reason to look for
// the element again, so the next path into it reuses it. The node is reused only while it is still
// in the list, which until the patch's insertions and removals are applied at its end
// (applyArrayElementOps) it is, unless something replaced the list.
type anchorResolutions map[string]*yaml.Node

func newAnchorResolutions() anchorResolutions {
	return anchorResolutions{}
}

// anchorResolutionKey joins path segments with a byte no segment holds, so that two different
// prefixes never share a key the way "a.b"+"c" and "a"+"b.c" would.
func anchorResolutionKey(segments []string) string {
	return strings.Join(segments, "\x00")
}

// anchorWrites holds, for the paths of one patch, what the patch writes under each element it
// names by anchor, keyed as anchorResolutions is: the path, relative to the element, and the
// mutation at it. A path that removes or inserts the element itself writes nothing under it and
// is not recorded.
//
// It is the evidence for one question the anchor alone cannot answer. An element whose content
// no longer matches its anchor is found by its index, and when its neighbors have changed too,
// the index is trusted for the array still being the length the patch recorded. That is the case
// of a target that customized every element of a list. It is also the case of a patch that has
// already been applied to an element the target had moved: the change makes the element stop
// matching its anchor, and the index now holds a bystander. What tells the two apart is the
// change itself: if another element already holds everything the patch writes under the anchor,
// the patch has been applied there, and writing it at the index would put it on an element it
// never named.
type anchorWrites struct {
	under map[string][]anchorWrite
	// elements lists, for each array, the keys of the elements the patch writes under.
	elements map[string][]string
}

type anchorWrite struct {
	path     string // relative to the element; empty for the element itself
	mutation *api.MutationInfo
}

// collectAnchorWrites gathers what each of patches writes under the elements its path names by
// anchor.
func collectAnchorWrites(patches []api.MutationMapEntry) *anchorWrites {
	writes := &anchorWrites{under: map[string][]anchorWrite{}, elements: map[string][]string{}}
	for _, entry := range patches {
		path := string(entry.Path)
		if !strings.Contains(path, anchorKeyPrefix) {
			continue
		}
		segments := gaby.DotPathToSlice(path)
		for i, segment := range segments {
			if !segmentIsAnchor(segment) {
				continue
			}
			if i == len(segments)-1 && entry.MutationInfo.MutationType != api.MutationTypeUpdate {
				continue
			}
			key := anchorResolutionKey(segments[:i+1])
			if _, seen := writes.under[key]; !seen {
				arrayKey := anchorResolutionKey(segments[:i])
				writes.elements[arrayKey] = append(writes.elements[arrayKey], key)
			}
			writes.under[key] = append(writes.under[key], anchorWrite{
				path:     JoinPathSegments(slices.Clone(segments[i+1:])),
				mutation: entry.MutationInfo,
			})
		}
	}
	return writes
}

// appliedElsewhere reports whether an element other than the one at index already is the
// element the patch writes under the anchor key names, while the one at index is not, and the
// index is trusted only for the array's length: its neighbors are not the recorded ones.
//
// Only a write of the whole element counts. A write of one field of an object, such as
// `role: admin`, is a value its siblings often hold too, so another element holding it says
// nothing about whether the patch was applied there, and the first merge of an ordinary edit
// would be refused. The anchor's digest of the element's previous content cannot be checked
// against the other element either, since the write has changed it. A whole element written
// elsewhere is itself the patch's result, and writing it at the index would make a duplicate.
func (w *anchorWrites) appliedElsewhere(key string, elements []*gaby.YamlDoc, index int, context arrayContext,
	digests elementDigests) bool {
	if w == nil {
		return false
	}
	writes := w.under[key]
	if len(writes) == 0 || !context.present || neighborsMatch(elements, index, context.previous, context.next, digests) {
		return false
	}
	for _, write := range writes {
		if write.path != "" {
			return false
		}
	}
	if elementHoldsWrites(elements[index], writes) {
		return false
	}
	for other, element := range elements {
		if other != index && elementHoldsWrites(element, writes) {
			return true
		}
	}
	return false
}

// appliedAtIndex reports whether an element an anchor matched by content, away from the index the
// anchor recorded, is better explained as another element the patch has already changed: the
// element at the recorded index already holds everything the patch writes under this anchor, and
// the matched one holds everything it writes under another element of the same array.
//
// A patch that renames along a list -- the second element takes the third's name, the third a
// new one, as a diff records a removal and an insertion it aligned as edits -- leaves, once
// applied, an element with the third's old content in the second's place. Replayed, the third's
// anchor matches it, and its rename would be written there.
func (w *anchorWrites) appliedAtIndex(arrayKey, key string, elements []*gaby.YamlDoc, match, index int) bool {
	if w == nil || match == index || index < 0 || index >= len(elements) {
		return false
	}
	writes := w.under[key]
	if len(writes) == 0 || !elementHoldsWrites(elements[index], writes) {
		return false
	}
	for _, other := range w.elements[arrayKey] {
		if other != key && elementHoldsWrites(elements[match], w.under[other]) {
			return true
		}
	}
	return false
}

// elementHoldsWrites reports whether an element already holds every one of writes.
func elementHoldsWrites(element *gaby.YamlDoc, writes []anchorWrite) bool {
	for _, write := range writes {
		if write.path == "" {
			value, err := gaby.ParseYAML([]byte(write.mutation.Value))
			if err != nil || !reflect.DeepEqual(StripCommentKeys(element.Data()), StripCommentKeys(value.Data())) {
				return false
			}
			continue
		}
		resolve := ResolveAssociativeSegments
		if write.mutation.MutationType == api.MutationTypeAdd {
			resolve = ResolveAssociativeSegmentsForInsertion
		}
		resolved, ok := resolve(element, write.path)
		if !ok || !targetHoldsPathMutation(element, resolved, write.mutation) {
			return false
		}
	}
	return true
}

// find returns the element of list that prefix resolved to before, and its index.
func (r anchorResolutions) find(prefix string, list *gaby.YamlDoc) (int, *gaby.YamlDoc, bool) {
	node, found := r[prefix]
	if !found {
		return -1, nil, false
	}
	for index, element := range list.Children() {
		if element.YNode() == node {
			return index, element, true
		}
	}
	return -1, nil, false
}

// ResolveAnchorSegments rewrites each segment of a stored path that names an element of a
// positional array by its content (?~h=...,~p=...,~n=...,~l=...) as the index of the element it
// names in doc, and leaves every other segment as it is, merge-keyed ones included.
//
// It is for a reader holding a path that addresses a positional array's elements by index, as
// a walk over the data does, who has to find the entries of a record from history -- the record
// of one Mutation, or of a Revision written before stored keys were kept current -- that name
// the same elements by content. Such an entry cannot be compared as text, and exact resolution
// (ResolveStoredAnchors, which is enough for a current record) does not place it: the digest is
// of the element as the change found it, so the entry an edit leaves names the element as it was
// before the edit, and the record keeps no index to fall back to (see CanonicalMutationPath). So
// a segment is resolved in two stages:
//
//   - as ResolveAssociativeSegments resolves it, by the element's content or identity, which
//     places an element nothing has edited since the entry was recorded, wherever it has moved;
//   - failing that, by the neighbors the anchor recorded: the one element sitting between
//     them is the one the entry names. ResolveAssociativeSegments does not nominate an element
//     by its neighbors, because a patch written over the wrong element is damage; a reader
//     that misplaces an entry misreports it, and one that cannot place it misreports every
//     edit to such a list.
//
// The bool is false when a content-identity segment did not resolve to an element of doc; that
// segment is left as it was.
func ResolveAnchorSegments(doc *gaby.YamlDoc, path string) (string, bool) {
	if !strings.Contains(path, "?") || !strings.Contains(path, anchorKeyPrefix) {
		return path, true
	}
	segments := strings.Split(path, ".")
	allResolved := true
	for i, segment := range segments {
		if !segmentIsAnchor(segment) {
			continue
		}
		// Every anchored segment before this one has been rewritten as an index, so the
		// prefix resolves as far as the data lets it.
		if index, ok := resolvedElementIndex(doc, strings.Join(segments[:i+1], ".")); ok {
			segments[i] = index
			continue
		}
		parentPath, ok := ResolveAssociativeSegments(doc, strings.Join(segments[:i], "."))
		if !ok {
			allResolved = false
			continue
		}
		parent, found, err := YamlSafePathGetDoc(doc, api.ResolvedPath(parentPath), true)
		if err != nil || !found || parent == nil {
			allResolved = false
			continue
		}
		index := elementBetweenRecordedNeighbors(parent.Children(), segment, newElementDigests())
		if index < 0 {
			allResolved = false
			continue
		}
		segments[i] = strconv.Itoa(index)
	}
	return strings.Join(segments, "."), allResolved
}

// PlaceChangeAnchors follows the content-identity paths one change recorded into the data the
// change produced: before is the data it was computed against, after the data it made, and change
// is every path it recorded for one resource, with the type of each. It returns, for each path it
// could follow, the same path written against after, each content-identity segment an anchor
// computed there, which the merge engine's rules -- and ResolveAnchorSegments -- can resolve
// against any later data.
//
// A stored entry cannot be placed in later data by its anchor alone when the change edited the
// element: its digest is of the element as the change found it, and so are the neighbors it
// recorded, which the same change may have edited too. Before the change, though, the digest
// matches exactly, and the change's own record of the array says where each element went: a
// whole element it deleted is gone, one it inserted is new, and the rest keep their order. That is
// the order applyArrayElementOps applies them in. An array whose deletions and insertions the
// record does not account for -- some entry has since been overwritten by a later change -- is not
// followed.
func PlaceChangeAnchors(before, after *gaby.YamlDoc, change map[api.ResolvedPath]api.MutationType) map[api.ResolvedPath]string {
	placed := map[api.ResolvedPath]string{}
	arrays := map[string]map[int]int{}
	digests := newElementDigests()
	for path := range change {
		if !strings.Contains(string(path), "?") || !strings.Contains(string(path), anchorKeyPrefix) {
			continue
		}
		segments := strings.Split(string(path), ".")
		beforeSegments := slices.Clone(segments)
		afterSegments := slices.Clone(segments)
		followed := true
		for i, segment := range segments {
			if !segmentIsAnchor(segment) {
				continue
			}
			afterElements := arrayElementsAt(after, strings.Join(afterSegments[:i], "."))
			arrayKey := strings.Join(segments[:i], ".")
			newIndex := -1
			if oldIndex, ok := resolvedElementIndex(before, strings.Join(append(slices.Clone(beforeSegments[:i]), segment), ".")); ok {
				mapping, computed := arrays[arrayKey]
				if !computed {
					mapping = changeArrayMapping(before, after, beforeSegments[:i], afterSegments[:i], segments[:i], change)
					arrays[arrayKey] = mapping
				}
				index, _ := strconv.Atoi(oldIndex)
				beforeSegments[i] = oldIndex
				if mapped, ok := mapping[index]; ok {
					newIndex = mapped
				}
			} else if index, ok := resolvedElementIndex(after, strings.Join(append(slices.Clone(afterSegments[:i]), segment), ".")); ok {
				// An element the change inserted is digested as it made it.
				newIndex, _ = strconv.Atoi(index)
			}
			if newIndex < 0 || newIndex >= len(afterElements) {
				followed = false
				break
			}
			afterSegments[i] = anchoredPathSegment(afterElements, newIndex, true, digests)
		}
		if followed {
			placed[path] = strings.Join(afterSegments, ".")
		}
	}
	return placed
}

// changeArrayMapping maps the index of each element of an array before a change that survived it
// to its index after, from the whole elements the change recorded deleting and inserting there.
// It is nil when the two do not account for the difference in the array's length.
func changeArrayMapping(before, after *gaby.YamlDoc, beforeParent, afterParent, recordedParent []string,
	change map[api.ResolvedPath]api.MutationType) map[int]int {
	beforeElements := arrayElementsAt(before, strings.Join(beforeParent, "."))
	afterElements := arrayElementsAt(after, strings.Join(afterParent, "."))
	deleted := map[int]bool{}
	inserted := map[int]bool{}
	for path, mutationType := range change {
		segments := strings.Split(string(path), ".")
		if len(segments) != len(recordedParent)+1 || !slices.Equal(segments[:len(recordedParent)], recordedParent) ||
			!segmentIsAnchor(segments[len(recordedParent)]) {
			continue
		}
		last := segments[len(recordedParent)]
		switch mutationType {
		case api.MutationTypeDelete:
			if index, ok := resolvedElementIndex(before, strings.Join(append(slices.Clone(beforeParent), last), ".")); ok {
				i, _ := strconv.Atoi(index)
				deleted[i] = true
			}
		case api.MutationTypeAdd:
			if index, ok := resolvedElementIndex(after, strings.Join(append(slices.Clone(afterParent), last), ".")); ok {
				i, _ := strconv.Atoi(index)
				inserted[i] = true
			}
		case api.MutationTypeNone, api.MutationTypeUpdate, api.MutationTypeReplace:
			// An element changed in place keeps its position.
		}
	}
	var survivors, positions []int
	for i := range beforeElements {
		if !deleted[i] {
			survivors = append(survivors, i)
		}
	}
	for i := range afterElements {
		if !inserted[i] {
			positions = append(positions, i)
		}
	}
	if len(survivors) != len(positions) {
		return nil
	}
	mapping := make(map[int]int, len(survivors))
	for j, i := range survivors {
		mapping[i] = positions[j]
	}
	return mapping
}

// arrayElementsAt returns the elements of the array at a path of doc, which may have associative
// segments, or nil.
func arrayElementsAt(doc *gaby.YamlDoc, path string) []*gaby.YamlDoc {
	resolved, ok := ResolveAssociativeSegments(doc, path)
	if !ok {
		return nil
	}
	array := doc
	if resolved != "" {
		found := false
		var err error
		array, found, err = YamlSafePathGetDoc(doc, api.ResolvedPath(resolved), true)
		if err != nil || !found || array == nil {
			return nil
		}
	}
	return array.Children()
}

// resolvedElementIndex resolves a path whose last segment names an array element and returns
// that element's index, when the element is there. An index the resolver fell back to that is
// past the end of the array names no element, and the reader is asking about one that exists.
func resolvedElementIndex(doc *gaby.YamlDoc, path string) (string, bool) {
	resolved, ok := ResolveAssociativeSegments(doc, path)
	if !ok {
		return "", false
	}
	index := resolved
	if dot := strings.LastIndex(resolved, "."); dot >= 0 {
		index = resolved[dot+1:]
	}
	if _, err := strconv.Atoi(index); err != nil {
		return "", false
	}
	element, found, err := YamlSafePathGetDoc(doc, api.ResolvedPath(resolved), true)
	if err != nil || !found || element == nil {
		return "", false
	}
	return index, true
}

// elementBetweenRecordedNeighbors returns the index of the one element whose neighbors are the
// ones an anchored segment recorded on both sides, or -1 when the segment recorded no
// neighbors or not exactly one element sits between them.
func elementBetweenRecordedNeighbors(elements []*gaby.YamlDoc, segment string, digests elementDigests) int {
	pairs := strings.TrimPrefix(segment, "?")
	if rest, _, found := strings.Cut(pairs, ";@"); found {
		pairs = rest
	}
	keys, values, ok := associativeSegmentPairs(pairs)
	if !ok {
		return -1
	}
	_, _, context := splitAnchorContext(keys, values)
	if context.previous == "" || context.next == "" {
		return -1
	}
	match := -1
	for index := range elements {
		if !neighborsMatch(elements, index, context.previous, context.next, digests) {
			continue
		}
		if match >= 0 {
			return -1
		}
		match = index
	}
	return match
}

// resolveAssociativeSegments is ResolveAssociativeSegments, or ResolveAssociativeSegmentsForInsertion,
// reusing the elements resolutions holds and adding to them, and taking the digests of a pass that
// resolves many paths against a document it does not change. Without digests, the path is resolved
// with digests of its own.
//
// writes, if non-nil, holds what the patch being applied writes under each anchored element, so
// that an index trusted only for its array's length is refused when another element already holds
// those writes (see anchorWrites).
func resolveAssociativeSegments(doc *gaby.YamlDoc, path string, lastSegmentIsInsertion bool,
	resolutions anchorResolutions, digests elementDigests, writes *anchorWrites) (string, bool) {
	if !strings.Contains(path, "?") {
		return path, true
	}
	// The document does not change while one path is resolved, and an element of a list with no
	// merge key is digested by more than one stage below, its neighbors too.
	if digests == nil {
		digests = newElementDigests()
	}
	segments := gaby.DotPathToSlice(path)
	var resolvedSegments []string
	currentNode := doc
	allResolved := true
	for segmentIndex, segment := range segments {
		kv, isAssociative := strings.CutPrefix(segment, "?")
		if !isAssociative {
			resolvedSegments = append(resolvedSegments, EscapeDotsInPathSegment(segment))
			if currentNode != nil {
				currentNode = currentNode.S(segment)
			}
			continue
		}
		// Parse ?key=value[,key=value...] with an optional ;@index suffix.
		pairs := kv
		fallbackIndex := ""
		if rest, idx, found := strings.Cut(kv, ";@"); found {
			pairs = rest
			fallbackIndex = idx
		}
		keys, values, ok := associativeSegmentPairs(pairs)
		if !ok {
			// Invalid, keep as-is
			resolvedSegments = append(resolvedSegments, EscapeDotsInPathSegment(segment))
			currentNode = nil
			allResolved = false
			continue
		}

		// Neighbor context describes the array rather than the element, so it is held
		// aside: the element-matching stages below see only the pairs that describe the
		// element itself.
		keys, values, context := splitAnchorContext(keys, values)

		if lastSegmentIsInsertion && segmentIndex == len(segments)-1 && segmentIsAnchor(segment) &&
			fallbackIndex != "" {
			resolvedSegments = append(resolvedSegments, fallbackIndex)
			currentNode = nil
			continue
		}

		// A segment ahead of the last leads into its element; the last one is what the path
		// changes, and an insertion's names an element that does not exist yet.
		resolutionKey := ""
		if resolutions != nil && currentNode != nil && segmentIndex < len(segments)-1 && segmentIsAnchor(segment) {
			resolutionKey = anchorResolutionKey(segments[:segmentIndex+1])
			if index, element, found := resolutions.find(resolutionKey, currentNode); found {
				resolvedSegments = append(resolvedSegments, strconv.Itoa(index))
				currentNode = element
				continue
			}
		}

		resolved := false
		if currentNode != nil {
			elements := currentNode.Children()
			// Match in stages, weakest claim last. First on every pair; then, for an
			// anchored segment, on the identifying pairs alone, which is what finds an
			// element the target has edited — the digest stops matching the moment it
			// does, and the identity is the part that says which element it is.
			//
			// Array context deliberately does not get a stage of its own. Searching for
			// the element whose neighbors are the recorded ones finds a bystander as
			// readily as the element that moved: in an array whose first element was
			// removed, the element that took its place sits between the same neighbors
			// the removed one did. Context is evidence about a position, so it is used to
			// judge the recorded position below, and to choose among elements that match
			// on their own (matchArrayElement), but not to nominate a different one.
			matchIndex := matchArrayElement(elements, keys, values, fallbackIndex, context, digests)
			if index, err := strconv.Atoi(fallbackIndex); err == nil && matchIndex >= 0 &&
				writes.appliedAtIndex(anchorResolutionKey(segments[:segmentIndex]),
					anchorResolutionKey(segments[:segmentIndex+1]), elements, matchIndex, index) {
				matchIndex = index
			}
			if matchIndex < 0 {
				if identityKeys, identityValues := identifyingPairs(keys, values); len(identityKeys) > 0 {
					matchIndex = matchSoleArrayElement(elements, identityKeys, identityValues, digests)
				}
			}
			if matchIndex >= 0 {
				resolvedSegments = append(resolvedSegments, strconv.Itoa(matchIndex))
				currentNode = elements[matchIndex]
				resolved = true
			}
			// Fall back to the positional index when there is no key match. If the index
			// is out of bounds (appending), use it as-is. If the element at the index
			// has none of the merge keys, treat it as legacy data and fall back
			// positionally. Otherwise the in-bounds element has different merge-key
			// values — it's a different element, so leave the segment unresolved.
			//
			// An anchored segment carrying neighbor context has one more condition: the
			// element at the index is only accepted when it sits between the elements the
			// anchor recorded. That is what stops a patch whose element is gone from
			// writing over whatever moved into its place.
			if !resolved && fallbackIndex != "" {
				idx, err := strconv.Atoi(fallbackIndex)
				if err == nil && idx >= 0 {
					if idx >= len(elements) {
						resolvedSegments = append(resolvedSegments, fallbackIndex)
						currentNode = nil
						resolved = true
					} else if !elementHasAnyKey(elements[idx], keys) && context.indexIsTrustworthy(elements, idx, digests) &&
						!writes.appliedElsewhere(anchorResolutionKey(segments[:segmentIndex+1]), elements, idx, context, digests) {
						resolvedSegments = append(resolvedSegments, fallbackIndex)
						currentNode = elements[idx]
						resolved = true
					}
				}
			}
		}
		if resolved && resolutionKey != "" && currentNode != nil {
			resolutions[resolutionKey] = currentNode.YNode()
		}
		if !resolved {
			// Couldn't resolve. Keep the segment as-is so callers can detect the
			// unresolved state and skip the operation.
			resolvedSegments = append(resolvedSegments, EscapeDotsInPathSegment(segment))
			currentNode = nil
			allResolved = false
		}
	}
	return strings.Join(resolvedSegments, "."), allResolved
}

// mergeArrayOrderMaps merges source-side and target-side ArrayOrderMap entries,
// for each path that source has, by weaving the two desired sequences together.
// Paths only in target are dropped (target's reorder for an array source didn't
// touch is already in place; no patch reorder is needed). See mergeArrayOrders
// for the per-array merge semantics.
//
// sourceArrayElementAliases (a sourceParentPath -> {oldKey -> newKey} map)
// translates target-side keys to source-side keys before merging when source
// renamed an element: target's diff (computed against the merge base) uses
// the previous merge-key value for that element, while source's ArrayOrders
// entry uses the new key. Translating target's order brings them into the
// same key namespace so common elements line up correctly during the merge.
func mergeArrayOrderMaps(sourceArrayOrders, targetArrayOrders api.ArrayOrderMap, sourceArrayElementAliases api.ArrayElementAliasMap) api.ArrayOrderMap {
	if len(sourceArrayOrders) == 0 {
		return nil
	}
	if len(targetArrayOrders) == 0 && len(sourceArrayElementAliases) == 0 {
		return sourceArrayOrders
	}
	result := make(api.ArrayOrderMap, len(sourceArrayOrders))
	for path, sourceOrder := range sourceArrayOrders {
		targetOrder := targetArrayOrders[path]
		if pathAliases, ok := sourceArrayElementAliases[path]; ok && len(pathAliases) > 0 && len(targetOrder) > 0 {
			translated := make([]string, len(targetOrder))
			for i, k := range targetOrder {
				if newKey, ok := pathAliases[k]; ok {
					translated[i] = newKey
				} else {
					translated[i] = k
				}
			}
			targetOrder = translated
		}
		if len(targetOrder) == 0 {
			result[path] = sourceOrder
			continue
		}
		result[path] = mergeArrayOrders(sourceOrder, targetOrder)
	}
	return result
}

// mergeArrayOrders combines source's and target's desired sequences for a single
// merge-keyed array path. The result threads the two so:
//
//   - Common elements (present in both sequences by merge-key value) form a
//     spine in source's order. If source and target disagree about the relative
//     order of common elements, source wins (it's the patch's intent).
//   - Source-only elements (added by source's diff, not in target) keep their
//     position relative to source's spine: each is emitted right after its
//     preceding common element from source's view.
//   - Target-only elements (added by target's diff, not in source) keep their
//     position relative to source's spine using their preceding common element
//     from target's view: each is emitted right after that common.
//   - At each common anchor, source-only elements emit before target-only
//     elements (source has explicit intent to add at that position; target's
//     element predates the patch).
//   - Front-of-array (no preceding common): source-only first, then target-only.
//
// This is the LCS-style merge described in the positional-arrays plan: the
// common subsequence is the LCS picked in source's order; insertions on either
// side are attached to their preceding LCS anchor.
func mergeArrayOrders(sourceOrder, targetOrder []string) []string {
	if len(sourceOrder) == 0 {
		return targetOrder
	}
	if len(targetOrder) == 0 {
		return sourceOrder
	}
	sourceSet := make(map[string]bool, len(sourceOrder))
	for _, k := range sourceOrder {
		sourceSet[k] = true
	}
	targetSet := make(map[string]bool, len(targetOrder))
	for _, k := range targetOrder {
		targetSet[k] = true
	}

	// Bucket source-only keys by their preceding common in source's order.
	// Empty key = "before the first common".
	sourceOnlyAfter := make(map[string][]string)
	var lastCommon string
	for _, s := range sourceOrder {
		if sourceSet[s] && targetSet[s] {
			lastCommon = s
		} else {
			sourceOnlyAfter[lastCommon] = append(sourceOnlyAfter[lastCommon], s)
		}
	}
	// Bucket target-only keys by their preceding common in target's order.
	targetOnlyAfter := make(map[string][]string)
	lastCommon = ""
	for _, t := range targetOrder {
		if sourceSet[t] && targetSet[t] {
			lastCommon = t
		} else if !sourceSet[t] {
			targetOnlyAfter[lastCommon] = append(targetOnlyAfter[lastCommon], t)
		}
	}

	// Emit. Front first, then walk source over commons.
	result := make([]string, 0, len(sourceOrder)+len(targetOrder))
	result = append(result, sourceOnlyAfter[""]...)
	result = append(result, targetOnlyAfter[""]...)
	for _, s := range sourceOrder {
		if !(sourceSet[s] && targetSet[s]) {
			continue // source-only, already emitted via the bucket
		}
		result = append(result, s)
		result = append(result, sourceOnlyAfter[s]...)
		result = append(result, targetOnlyAfter[s]...)
	}
	return result
}

// reorderArrayByMergeKey rearranges the elements of a SequenceNode at the given
// path inside doc so they match desiredOrder by merge-key value. Elements whose
// merge-key value is in desiredOrder are emitted in that order, followed by
// elements not in desiredOrder (in their original relative order). Elements
// without a merge-key value are also kept in their original relative order
// after the keyed ones.
//
// path may contain associative segments — they're resolved against doc first.
// If the path doesn't resolve to a SequenceNode, this is a no-op.
func reorderArrayByMergeKey(doc *gaby.YamlDoc, path string, mergeKeys []string, desiredOrder []string) {
	if doc == nil || len(mergeKeys) == 0 || len(desiredOrder) == 0 {
		return
	}
	resolvedPath, ok := ResolveAssociativeSegments(doc, path)
	if !ok {
		return
	}
	arrayDoc := doc.Path(resolvedPath)
	if arrayDoc == nil {
		return
	}
	node := arrayDoc.YNode()
	if node == nil || node.Kind != yaml.SequenceNode {
		return
	}
	content := node.Content
	if len(content) <= 1 {
		return
	}

	// Build merge-key value -> index for current elements. Elements without a
	// merge-key field map to the empty string, but we don't include those in
	// the lookup map (they're always treated as not-in-desired).
	keyToIndex := make(map[string]int, len(content))
	for i, elem := range content {
		if values, ok := mergeKeyValuesFromNode(elem, mergeKeys); ok {
			keyToIndex[MergeKeyIdentity(values)] = i
		}
	}

	used := make([]bool, len(content))
	reordered := make([]*yaml.Node, 0, len(content))
	for _, key := range desiredOrder {
		if idx, found := keyToIndex[key]; found && !used[idx] {
			reordered = append(reordered, content[idx])
			used[idx] = true
		}
	}
	for i, elem := range content {
		if !used[i] {
			reordered = append(reordered, elem)
		}
	}
	node.Content = reordered
}

// mutationCost returns the cost (in leaf-value units) of a single mutation.
// A path mutation with no Value or with a scalar Value contributes 1; one
// whose Value is a YAML mapping or sequence contributes the number of leaf
// scalars inside the subtree, since deleting/adding a whole container or
// a whole resources block represents many field-level changes even though
// it shows up as a single entry in PathMutationMap.
func mutationCost(info api.MutationInfo) int {
	if info.Value == "" {
		return 1
	}
	parsed, err := gaby.ParseYAML([]byte(info.Value))
	if err != nil || parsed == nil {
		return 1
	}
	n := countLeafNodes(parsed.YNode())
	if n < 1 {
		return 1
	}
	return n
}

// mutationMapCost sums mutationCost over every entry in the map.
func mutationMapCost(m api.MutationMap) int {
	total := 0
	for _, info := range m {
		total += mutationCost(info)
	}
	return total
}

// isMappingDoc reports whether the document holds a mapping (a YAML object), unwrapping a
// document node. A nil doc is not a mapping.
func isMappingDoc(doc *gaby.YamlDoc) bool {
	if doc == nil {
		return false
	}
	node := doc.YNode()
	if node == nil {
		return false
	}
	if node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		node = node.Content[0]
	}
	return node.Kind == yaml.MappingNode
}

// countLeafNodes returns the number of scalar leaves reachable from node by
// recursively descending into mappings and sequences. A scalar contributes 1.
func countLeafNodes(node *yaml.Node) int {
	if node == nil {
		return 0
	}
	switch node.Kind {
	case yaml.DocumentNode:
		total := 0
		for _, c := range node.Content {
			total += countLeafNodes(c)
		}
		return total
	case yaml.MappingNode:
		total := 0
		// Mapping content alternates key, value; count value subtrees only.
		for i := 1; i < len(node.Content); i += 2 {
			total += countLeafNodes(node.Content[i])
		}
		return total
	case yaml.SequenceNode:
		total := 0
		for _, c := range node.Content {
			total += countLeafNodes(c)
		}
		return total
	case yaml.ScalarNode, yaml.AliasNode:
		return 1
	}
	return 0
}

// arrayAlignment records how the elements of a non-associative (positional) array in the
// previous configuration correspond to those in the modified configuration.
type arrayAlignment struct {
	// pairs holds (previousIndex, modifiedIndex) for elements that correspond to each
	// other, in ascending order of both indices.
	pairs [][2]int
	// deleted holds the previous indices with no counterpart, ascending.
	deleted []int
	// added holds the modified indices with no counterpart, ascending.
	added []int
}

// maxAlignmentPairs bounds the cost-minimizing alignment. Beyond it the arrays are aligned
// purely positionally (index i to index i, with a tail of deletions or additions), which is
// what every non-associative array got before alignment was introduced. The bound keeps the
// quadratic sub-diff cost in check for pathologically large arrays; real configuration
// arrays are far smaller.
const maxAlignmentPairs = 2500

// alignArrayElements pairs up the elements of a non-associative array across a diff so that
// an element removed from — or inserted into — the middle of the array is recorded as a
// single Delete or Add of that element, rather than as a cascade of Updates over every
// element that follows it. The cascade is what a positional diff produces, and it destroys
// every downstream customization after the point of change when the diff is replayed as a
// merge patch.
//
// The alignment is the minimum-cost order-preserving matching, computed with the usual
// edit-distance recurrence over the two element sequences:
//
//   - pairing element i with element j costs the leaf-value count of the sub-diff between
//     them (zero when they are identical), so near-identical elements pair up;
//   - dropping a previous element or introducing a modified one costs that element's own
//     leaf-value count.
//
// Costs are doubled and a pairing of two elements that differ carries an extra unit, which
// decides the case where editing one element into another costs exactly what dropping it
// and introducing the other does. That happens when the two share nothing, and the elements
// are then paired only because they sit at the same index — reading it as a removal and an
// insertion instead leaves the surrounding elements alone. Editing still wins whenever it is
// genuinely cheaper, so an array whose elements were edited in place aligns index to index
// exactly as the old positional diff did.
// Elements a person has named are matched by that name first, before any of this. An
// identity says which element this is regardless of where it sits, which the alignment
// cannot work out for itself: the recurrence is order-preserving, so two elements that swap
// places can never both be paired, and the one that loses is recorded as a removal and an
// insertion — which makes the whole element the target's, and the next merge's change to a
// field of it is filtered out as an override. Matching by name first is what stops that, and
// it is the same treatment a declared merge key gets.
func alignArrayElements(previous, modified []*gaby.YamlDoc, path string, mergeKeyLookup MergeKeyLookup) arrayAlignment {
	identityPairs, previousRest, modifiedRest := matchByIdentity(previous, modified)
	if len(identityPairs) > 0 {
		// Align what is left over among themselves, then translate its indices back.
		rest := alignRemainingElements(previous, modified, previousRest, modifiedRest, path, mergeKeyLookup)
		return mergeAlignments(identityPairs, rest, previousRest, modifiedRest)
	}
	return alignByCost(previous, modified, path, mergeKeyLookup)
}

// matchByIdentity pairs elements that carry the same identity, and returns the indices of
// those left over on each side.
//
// An identity is only usable here when it names exactly one element on each side: two
// elements sharing one identity say nothing about which is which, so both are left to the
// cost-based alignment rather than paired arbitrarily.
func matchByIdentity(previous, modified []*gaby.YamlDoc) (pairs [][2]int, previousRest, modifiedRest []int) {
	previousByIdentity := uniqueIdentities(previous)
	modifiedByIdentity := uniqueIdentities(modified)
	pairedPrevious := make([]bool, len(previous))
	pairedModified := make([]bool, len(modified))
	for identity, i := range previousByIdentity {
		j, ok := modifiedByIdentity[identity]
		if !ok {
			continue
		}
		pairs = append(pairs, [2]int{i, j})
		pairedPrevious[i], pairedModified[j] = true, true
	}
	slices.SortFunc(pairs, func(a, b [2]int) int { return a[0] - b[0] })
	for i, paired := range pairedPrevious {
		if !paired {
			previousRest = append(previousRest, i)
		}
	}
	for j, paired := range pairedModified {
		if !paired {
			modifiedRest = append(modifiedRest, j)
		}
	}
	return pairs, previousRest, modifiedRest
}

// uniqueIdentities maps each identity that names exactly one element to that element's index.
func uniqueIdentities(elements []*gaby.YamlDoc) map[string]int {
	seen := map[string]int{}
	duplicated := map[string]struct{}{}
	for i, element := range elements {
		identity := ElementIdentity(element)
		if identity == "" {
			continue
		}
		if _, exists := seen[identity]; exists {
			duplicated[identity] = struct{}{}
			continue
		}
		seen[identity] = i
	}
	for identity := range duplicated {
		delete(seen, identity)
	}
	return seen
}

// alignRemainingElements runs the cost-based alignment over the elements identity did not
// claim, in their original order.
func alignRemainingElements(previous, modified []*gaby.YamlDoc, previousRest, modifiedRest []int,
	path string, mergeKeyLookup MergeKeyLookup) arrayAlignment {
	if len(previousRest) == 0 && len(modifiedRest) == 0 {
		return arrayAlignment{}
	}
	previousSubset := make([]*gaby.YamlDoc, len(previousRest))
	for k, i := range previousRest {
		previousSubset[k] = previous[i]
	}
	modifiedSubset := make([]*gaby.YamlDoc, len(modifiedRest))
	for k, j := range modifiedRest {
		modifiedSubset[k] = modified[j]
	}
	return alignByCost(previousSubset, modifiedSubset, path, mergeKeyLookup)
}

// mergeAlignments translates a leftover alignment's indices back into the original arrays and
// combines it with the identity-matched pairs.
func mergeAlignments(identityPairs [][2]int, rest arrayAlignment, previousRest, modifiedRest []int) arrayAlignment {
	alignment := arrayAlignment{pairs: identityPairs}
	for _, pair := range rest.pairs {
		alignment.pairs = append(alignment.pairs, [2]int{previousRest[pair[0]], modifiedRest[pair[1]]})
	}
	for _, i := range rest.deleted {
		alignment.deleted = append(alignment.deleted, previousRest[i])
	}
	for _, j := range rest.added {
		alignment.added = append(alignment.added, modifiedRest[j])
	}
	slices.SortFunc(alignment.pairs, func(a, b [2]int) int { return a[0] - b[0] })
	slices.Sort(alignment.deleted)
	slices.Sort(alignment.added)
	return alignment
}

func alignByCost(previous, modified []*gaby.YamlDoc, path string, mergeKeyLookup MergeKeyLookup) arrayAlignment {
	if unchangedElements(previous, modified) {
		// Pairing each element with itself costs nothing, and any other alignment costs more.
		return positionalAlignment(len(previous), len(modified))
	}
	if len(previous)*len(modified) > maxAlignmentPairs {
		return positionalAlignment(len(previous), len(modified))
	}

	elementCost := func(doc *gaby.YamlDoc) int {
		return 2 * max(countLeafNodes(doc.YNode()), 1)
	}
	previousCost := make([]int, len(previous))
	for i, doc := range previous {
		previousCost[i] = elementCost(doc)
	}
	modifiedCost := make([]int, len(modified))
	for j, doc := range modified {
		modifiedCost[j] = elementCost(doc)
	}
	// Elements are rendered only when a pair of them is weighed and they differ in some field
	// rendering reads, since they can still render alike.
	previousText := make([]*string, len(previous))
	modifiedText := make([]*string, len(modified))
	text := func(texts []*string, docs []*gaby.YamlDoc, k int) string {
		if texts[k] == nil {
			rendered := docs[k].String()
			texts[k] = &rendered
		}
		return *texts[k]
	}
	identical := func(i, j int) bool {
		return previous[i].Same(modified[j]) ||
			text(previousText, previous, i) == text(modifiedText, modified, j)
	}

	// pairCost is the cost of turning previous[i] into modified[j], or of some amount over
	// budget when it is sure to exceed budget. Identical elements cost zero; any other pair
	// costs at least one, and at least what leastMutations finds, without a sub-diff.
	pairCost := func(i, j, budget int) int {
		if identical(i, j) {
			return 0
		}
		if lowerBound := 2*leastMutations(previous[i].YNode(), modified[j].YNode()) + 1; lowerBound > budget {
			return lowerBound
		}
		// Two elements a person named differently are different elements, whatever they
		// have in common — the same rule a declared merge key follows.
		previousIdentity, modifiedIdentity := ElementIdentity(previous[i]), ElementIdentity(modified[j])
		if previousIdentity != "" && modifiedIdentity != "" && previousIdentity != modifiedIdentity {
			return math.MaxInt32
		}
		subPathMap := api.MutationMap{}
		ComputeMutationsForDocs(path+"."+strconv.Itoa(i), previous[i], modified[j], 0,
			subPathMap, mergeKeyLookup, nil, nil)
		return 2*mutationMapCost(subPathMap) + 1
	}

	// cost[i][j] is the cheapest alignment of previous[:i] with modified[:j]. move records
	// the choice that produced it, for the backtrack below.
	const (
		movePair = iota
		moveDelete
		moveAdd
	)
	cost := make([][]int, len(previous)+1)
	move := make([][]int, len(previous)+1)
	for i := range cost {
		cost[i] = make([]int, len(modified)+1)
		move[i] = make([]int, len(modified)+1)
	}
	for i := 1; i <= len(previous); i++ {
		cost[i][0] = cost[i-1][0] + previousCost[i-1]
		move[i][0] = moveDelete
	}
	for j := 1; j <= len(modified); j++ {
		cost[0][j] = cost[0][j-1] + modifiedCost[j-1]
		move[0][j] = moveAdd
	}
	for i := 1; i <= len(previous); i++ {
		for j := 1; j <= len(modified); j++ {
			deleteCost := cost[i-1][j] + previousCost[i-1]
			addCost := cost[i][j-1] + modifiedCost[j-1]
			best, bestMove := deleteCost, moveDelete
			if addCost < best {
				best, bestMove = addCost, moveAdd
			}
			// Pairing wins ties. A pair is weighed only when it could still win, which spares
			// most pairs of an array that changed little: they lie too far from the cheapest
			// alignment.
			switch before := cost[i-1][j-1]; {
			case before < best:
				if c := before + pairCost(i-1, j-1, best-before); c <= best {
					best, bestMove = c, movePair
				}
			case before == best && identical(i-1, j-1):
				bestMove = movePair
			}
			cost[i][j] = best
			move[i][j] = bestMove
		}
	}

	var alignment arrayAlignment
	for i, j := len(previous), len(modified); i > 0 || j > 0; {
		switch {
		case i > 0 && j > 0 && move[i][j] == movePair:
			alignment.pairs = append(alignment.pairs, [2]int{i - 1, j - 1})
			i, j = i-1, j-1
		case i > 0 && (j == 0 || move[i][j] == moveDelete):
			alignment.deleted = append(alignment.deleted, i-1)
			i--
		default:
			alignment.added = append(alignment.added, j-1)
			j--
		}
	}
	slices.Reverse(alignment.pairs)
	slices.Reverse(alignment.deleted)
	slices.Reverse(alignment.added)
	return alignment
}

// leastMutations returns a number of mutations a diff of previous into modified is sure to
// record, without diffing them: one for each field of a mapping that only one of them has, and
// for each scalar whose value changed, found through the fields both have. Each of those is
// recorded at a path of its own. What sits in an array is not counted, since how its elements
// align is not known without diffing them.
func leastMutations(previous, modified *yaml.Node) int {
	if previous == nil || modified == nil {
		return 0
	}
	switch {
	case previous.Kind == yaml.ScalarNode && modified.Kind == yaml.ScalarNode:
		if previous.Value != modified.Value {
			return 1
		}
	case previous.Kind == yaml.MappingNode && modified.Kind == yaml.MappingNode:
		// A diff compares the fields of two mappings only when both have some.
		if len(previous.Content) == 0 || len(modified.Content) == 0 {
			return 0
		}
		previousFields, ok := mappingFields(previous)
		if !ok {
			return 0
		}
		modifiedFields, ok := mappingFields(modified)
		if !ok {
			return 0
		}
		count := 0
		for key, modifiedValue := range modifiedFields {
			previousValue, found := previousFields[key]
			if !found {
				count++
				continue
			}
			count += leastMutations(previousValue, modifiedValue)
		}
		for key := range previousFields {
			if _, found := modifiedFields[key]; !found {
				count++
			}
		}
		return count
	}
	return 0
}

// mappingFields returns a mapping's values by key, leaving out comment keys, which are
// compared as comments. It reports false when a key repeats, since which of its values a diff
// compares is then not worth working out.
func mappingFields(node *yaml.Node) (map[string]*yaml.Node, bool) {
	fields := make(map[string]*yaml.Node, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind != yaml.ScalarNode || gaby.IsCommentKey(key.Value) {
			continue
		}
		if _, repeated := fields[key.Value]; repeated {
			return nil, false
		}
		fields[key.Value] = node.Content[i+1]
	}
	return fields, true
}

// unchangedElements reports whether two arrays hold the same elements in the same order.
func unchangedElements(previous, modified []*gaby.YamlDoc) bool {
	if len(previous) != len(modified) {
		return false
	}
	for i := range previous {
		if !previous[i].Same(modified[i]) {
			return false
		}
	}
	return true
}

// positionalAlignment pairs index i with index i and treats the tail of the longer sequence
// as deletions or additions — the alignment a purely positional diff produces.
func positionalAlignment(previousLen, modifiedLen int) arrayAlignment {
	alignment := arrayAlignment{}
	for i := 0; i < min(previousLen, modifiedLen); i++ {
		alignment.pairs = append(alignment.pairs, [2]int{i, i})
	}
	for i := modifiedLen; i < previousLen; i++ {
		alignment.deleted = append(alignment.deleted, i)
	}
	for j := previousLen; j < modifiedLen; j++ {
		alignment.added = append(alignment.added, j)
	}
	return alignment
}

// appendPathForAdd returns a numeric path that appends to the parent array of an
// associative path whose trailing segment couldn't be matched by merge-key value.
// Used by applyPathMutations when an Add's merge-key path doesn't match any
// existing element and the element at the fallback index has a different
// merge-key value: rather than overwriting that unrelated element, the new
// element is appended to the array (index = len(elements)).
//
// Returns the rewritten path and true on success. Returns false if the path's
// last segment is not associative or the parent path can't be resolved to an
// array in the current doc. Where nothing is at the parent path, the element is
// the first of an array not yet there, and the array's path is returned too: the
// caller creates it, once the element is known to be written, since an empty array
// left behind by an element protection or a guard withholds would still change the
// target.
func appendPathForAdd(doc *gaby.YamlDoc, path string) (string, string, bool) {
	segments := gaby.DotPathToSlice(path)
	if len(segments) == 0 {
		return "", "", false
	}
	last := segments[len(segments)-1]
	if !strings.HasPrefix(last, "?") {
		return "", "", false
	}
	parentSegments := segments[:len(segments)-1]
	parentPath := JoinPathSegments(slices.Clone(parentSegments))
	parentNode := doc.Path(parentPath)
	if parentNode == nil || isNullNode(parentNode.YNode()) {
		// No array there yet: the element is its first, so the array is to be created empty
		// and the element appended to it. Setting the element's path alone would create a
		// map keyed "0", since a missing node is created as a map. The way there has to have
		// resolved, or the array would be created somewhere the patch did not name. A null
		// is no array either, and is replaced by the one created.
		for _, segment := range parentSegments {
			if strings.HasPrefix(segment, "?") {
				return "", "", false
			}
		}
		return JoinPathSegments(append(parentSegments, "0")), parentPath, true
	}
	children := parentNode.Children()
	if children == nil {
		return "", "", false
	}
	parentSegments = append(parentSegments, strconv.Itoa(len(children)))
	return JoinPathSegments(parentSegments), "", true
}

// missingPositionalArray returns the path of the array an Add of an element of a list with no
// merge key is to create, when the target has none there, or a null: the first element of a list
// the target removed, or never had. As in appendPathForAdd, setting the element's path alone would
// create a map keyed by its index.
func missingPositionalArray(doc *gaby.YamlDoc, resolvedPath string, unresolvedPath api.ResolvedPath) (string, bool) {
	unresolvedSegments := gaby.DotPathToSlice(string(unresolvedPath))
	if len(unresolvedSegments) < 2 {
		return "", false
	}
	if last := unresolvedSegments[len(unresolvedSegments)-1]; strings.HasPrefix(last, "?") && !segmentIsAnchor(last) {
		return "", false
	}
	segments := gaby.DotPathToSlice(resolvedPath)
	if len(segments) < 2 {
		return "", false
	}
	if _, err := strconv.Atoi(segments[len(segments)-1]); err != nil {
		return "", false
	}
	parentSegments := segments[:len(segments)-1]
	for _, segment := range parentSegments {
		if strings.HasPrefix(segment, "?") {
			return "", false
		}
	}
	arrayPath := JoinPathSegments(slices.Clone(parentSegments))
	if parent := doc.Path(arrayPath); parent != nil && !isNullNode(parent.YNode()) {
		return "", false
	}
	return arrayPath, true
}

// CanonicalMutationPath drops the positional fallback from every associative segment of a
// path, turning ?key=value;@index into ?key=value.
//
// The index in an associative segment is a fallback for resolution, not part of the
// element's identity: it records where the element sat in the configuration the path was
// computed against. Two paths that name the same element by merge key are the same path
// even when the element sits at different positions on either side — which it will
// whenever one side has added or removed an earlier element. Comparing paths between two
// independently computed diffs has to be done on this form; applying a path does not,
// since the fallback is useful there.
//
// Splitting on "." is safe: dots within a segment are escaped as ~1.
func CanonicalMutationPath(path api.ResolvedPath) api.ResolvedPath {
	if !strings.Contains(string(path), ";@") {
		return path
	}
	segments := strings.Split(string(path), ".")
	for i, segment := range segments {
		if !strings.HasPrefix(segment, "?") {
			continue
		}
		if index := strings.Index(segment, ";@"); index >= 0 {
			segments[i] = segment[:index]
		}
	}
	return api.ResolvedPath(strings.Join(segments, "."))
}

// canonicalMutationMap re-keys a MutationMap by CanonicalMutationPath, and returns a map
// from each canonical path back to the path it came from.
//
// Two raw paths can canonicalize to the same key: the same element recorded at two
// positions, which is what a map accumulated before AddMutations keyed canonically holds
// for an element something was inserted ahead of. Entries are folded in sorted-path order
// so which one lands is not a function of map iteration, and Protected is kept if either
// carried it. Every other field describes a change that can be re-derived from the data;
// a lost Protected silently reopens a path its owner had closed, which is the failure this
// whole canonicalization exists to stop.
func canonicalMutationMap(m api.MutationMap) (api.MutationMap, map[api.ResolvedPath]api.ResolvedPath) {
	canonical := make(api.MutationMap, len(m))
	originals := make(map[api.ResolvedPath]api.ResolvedPath, len(m))
	for _, entry := range api.SortedMutationMapEntries(m) {
		canonicalPath := CanonicalMutationPath(entry.Path)
		info := *entry.MutationInfo
		if existing, collides := canonical[canonicalPath]; collides {
			info.Protected = info.Protected || existing.Protected
		}
		canonical[canonicalPath] = info
		originals[canonicalPath] = entry.Path
	}
	return canonical, originals
}

// NameArrayElementsByMergeKey rewrites the bare numeric segments of a path into associative
// segments naming each element by its merge keys, resolved against doc. It is the inverse of
// what ResolveAssociativeSegments does, and reports whether anything changed.
//
// It exists for the records written before the associative encoding did. An entry that says
// containers.0.image names whatever is first in line rather than the container, so it drifts
// with every insertion ahead of it, and no string rewrite can repair that: recovering the
// element's identity needs the document the entry was computed against, which only the caller
// can supply.
//
// A segment is left numeric when the array declares no merge keys, when the element does not
// carry them, or when the document has nothing at that position. Positional resolution still
// works for such a path, which is what makes leaving it alone the safe answer rather than a
// failure. Segments are resolved against the path as it arrived, so a rewrite that could not be
// made never costs the ones after it.
func NameArrayElementsByMergeKey(doc *gaby.YamlDoc, path api.ResolvedPath,
	mergeKeyLookup MergeKeyLookup) (api.ResolvedPath, bool) {
	if doc == nil || mergeKeyLookup == nil {
		return path, false
	}
	original := gaby.DotPathToSlice(string(path))
	rewritten := slices.Clone(original)
	changed := false
	for i, segment := range original {
		index, err := strconv.Atoi(segment)
		if err != nil || index < 0 {
			continue
		}
		arrayPath := JoinPathSegments(original[:i])
		mergeKeys, declared := mergeKeyLookup(arrayPath)
		if !declared {
			continue
		}
		arrayNode := doc
		if i > 0 {
			resolvedArrayPath, resolved := ResolveAssociativeSegments(doc, arrayPath)
			if !resolved {
				continue
			}
			if arrayNode = doc.Path(resolvedArrayPath); arrayNode == nil {
				continue
			}
		}
		children := arrayNode.Children()
		if index >= len(children) {
			continue
		}
		values, identified := MergeKeyValues(children[index], mergeKeys)
		if !identified {
			continue
		}
		rewritten[i] = string(CanonicalMutationPath(
			api.ResolvedPath(AssociativePathSegment(mergeKeys, values, index))))
		changed = true
	}
	if !changed {
		return path, false
	}
	return api.ResolvedPath(JoinPathSegments(rewritten)), true
}

// AnchorMutationPath re-attaches the positional fallback to every associative segment of a
// path, resolved against doc, and reports whether anything changed. It is CanonicalMutationPath
// undone against a particular document, for the one caller that needs the stored form back: a
// migration rolling the canonical keying of MutationSources backwards.
//
// The index it writes is where the element sits in doc, which is what a diff computed against
// doc would have recorded, not necessarily what the path carried before it was canonicalized.
// Nothing is written when the path does not fully resolve, since a fallback pointing at the
// wrong element is worse than none.
func AnchorMutationPath(doc *gaby.YamlDoc, path api.ResolvedPath) (api.ResolvedPath, bool) {
	if doc == nil || !strings.Contains(string(path), "?") {
		return path, false
	}
	resolvedPath, resolved := ResolveAssociativeSegments(doc, string(path))
	if !resolved {
		return path, false
	}
	segments := gaby.DotPathToSlice(string(path))
	resolvedSegments := gaby.DotPathToSlice(resolvedPath)
	if len(segments) != len(resolvedSegments) {
		return path, false
	}
	changed := false
	for i, segment := range segments {
		if !strings.HasPrefix(segment, "?") || strings.Contains(segment, ";@") {
			continue
		}
		if _, err := strconv.Atoi(resolvedSegments[i]); err != nil {
			continue
		}
		segments[i] = segment + ";@" + resolvedSegments[i]
		changed = true
	}
	if !changed {
		return path, false
	}
	return api.ResolvedPath(JoinPathSegments(segments)), true
}

// canonicalPathKeys returns rm with its PathMutationMap re-keyed by CanonicalMutationPath.
// The map is replaced rather than edited in place, so a list the caller still holds is not
// disturbed by the rewrite.
func canonicalPathKeys(rm api.ResourceMutation) api.ResourceMutation {
	if len(rm.PathMutationMap) > 0 {
		rm.PathMutationMap, _ = canonicalMutationMap(rm.PathMutationMap)
	}
	return rm
}

// arrayIndexBeyondEnd reports whether a resolved path addresses an element more than one
// position past the end of its parent array, and if so returns the path of the first free
// slot — the append position.
//
// ResolveAssociativeSegments deliberately keeps an out-of-bounds fallback index so that an
// Add of a merge-keyed element lands as an append. That is right when the index is exactly
// the array's length. When the target array is shorter still — the patch adds the third
// element of an array the target has trimmed to one — the index asks for a gap, which the
// setter cannot express: it replaces the value at the path's root with a null instead of
// growing the array, silently emptying the document. Appending is what the patch meant.
// It returns the append path only when the offending index is the path's last segment,
// which is the only case that can be repaired by appending: an index in the middle of a
// path addresses an element that has to already exist for the rest of the path to mean
// anything.
func arrayIndexBeyondEnd(doc *gaby.YamlDoc, resolvedPath string, allowAppend bool) (appendPath string, atEnd, beyondEnd bool) {
	segments := gaby.DotPathToSlice(resolvedPath)
	for i, segment := range segments {
		index, err := strconv.Atoi(segment)
		if err != nil {
			continue
		}
		// The append position — index == length — is a real position only for the last
		// segment of an Add, which is asking for a new element at the end. Anywhere
		// else the path is addressing an element that has to already be there.
		canAppendHere := allowAppend && i == len(segments)-1
		parentSegments := slices.Clone(segments[:i])
		var parentNode *gaby.YamlDoc
		if len(parentSegments) == 0 {
			parentNode = doc
		} else {
			parentNode = doc.Path(JoinPathSegments(parentSegments))
		}
		if parentNode == nil {
			return "", false, false
		}
		node := parentNode.YNode()
		// A null holds no elements, as an empty list holds none: a target that emptied a list
		// by nulling it has nothing at any index, as one that removed it has not.
		length := 0
		switch {
		case isNullNode(node):
		case node == nil || node.Kind != yaml.SequenceNode:
			continue
		default:
			length = len(node.Content)
		}
		if index < length || (canAppendHere && index == length) {
			continue
		}
		if !canAppendHere {
			return "", false, true
		}
		return JoinPathSegments(append(slices.Clone(segments[:i]), strconv.Itoa(length))), true, true
	}
	return "", false, false
}

// StripAssociativeSegments converts ?key=value;@index segments to just the numeric index.
// For ?key=@index (direct index), extracts just the index.
// Non-associative segments are passed through as-is.
func StripAssociativeSegments(path string) string {
	if !strings.Contains(path, "?") {
		return path
	}
	segments := gaby.DotPathToSlice(path)
	for i, segment := range segments {
		kv, isAssociative := strings.CutPrefix(segment, "?")
		if !isAssociative {
			continue
		}
		_, value, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if idx, isDirect := strings.CutPrefix(value, "@"); isDirect {
			// ?key=@index -> index
			segments[i] = idx
		} else if _, idx, ok := strings.Cut(value, ";@"); ok {
			// ?key=value;@index -> index
			segments[i] = idx
		}
	}
	return JoinPathSegments(segments)
}

// MergeKeyEntry represents a merge key/value pair extracted from an associative path segment.
type MergeKeyEntry struct {
	Key   string // merge key field name (e.g., "name")
	Value string // merge key value (e.g., "config")
}

// ExtractMergeKeysFromPath extracts merge key/value pairs from associative path segments.
// Path segments of the form ?key=value;@index yield {Key: key, Value: value}.
func ExtractMergeKeysFromPath(path string) []MergeKeyEntry {
	if !strings.Contains(path, "?") {
		return nil
	}
	segments := gaby.DotPathToSlice(path)
	var entries []MergeKeyEntry
	for _, segment := range segments {
		kv, isAssociative := strings.CutPrefix(segment, "?")
		if !isAssociative {
			continue
		}
		key, value, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if strings.HasPrefix(value, "@") {
			// ?key=@index — direct index, no merge key value
			continue
		}
		if v, _, ok := strings.Cut(value, ";@"); ok {
			value = v
		}
		entries = append(entries, MergeKeyEntry{
			Key:   strings.ReplaceAll(key, "~1", "."),
			Value: strings.ReplaceAll(value, "~1", "."),
		})
	}
	return entries
}

// ComputeMutationsForDocs determines the edits that have been performed to transform the
// previousDoc into modifiedDoc and records them in pathMutationMap (modified in place),
// associated with the provided functionIndex.
//
// mergeKeyLookup, if non-nil, is called with array paths to determine whether the array is
// merge-keyed associative. If so, elements are matched by merge-key value (not positional
// index) and paths use the ?key=value;@index syntax. The positional index is retained as a
// fallback hint, but PatchMutations only uses it when the element at that index has no
// merge-key field (legacy data) or the index is out of bounds (append).
//
// Design notes:
//
//   - Elements of an array with no merge key are matched by position, but an element
//     removed from or inserted into the middle of one is recorded as a Delete or Add of
//     that element (see alignArrayElements) rather than as a positional shift of every
//     element after it. PatchMutations applies those last, so the indices the rest of the
//     patch carries stay valid while it is being applied.
//   - Removed paths are not tombstoned. If an element in the downstream is then modified
//     by upstream, the corresponding path will be present in mutationsPatch and absent
//     from the target's data; the upstream path's child will not be re-added because
//     PatchMutations honors the target's removal via mutationsToSubtract.
//   - The reciprocal case — a field modified downstream while the surrounding block is
//     removed upstream — is reconciled in PatchMutations / SubtractMutations.
//
// TODO: Decide what to do about embedded accessors
//
// arrayOrders, if non-nil, is populated with the desired merge-key sequence for
// every merge-keyed array we descend into whose modified-side order or element
// set differs from the previous side. PatchMutations consumes these to reorder
// the target array after path mutations are applied, so positional associative
// arrays preserve source-side ordering.
//
// recordAddedSubtree records what a newly present subtree adds, one entry per path the
// addition actually introduces.
//
// A map's keys are its identity, so a map that did not exist before is an addition of each
// of its keys rather than of one opaque value. Recording the whole map made it a single
// owned path, and ownership of a path covers everything under it: a downstream that added
// its own annotation to a resource that had none owned `metadata.annotations` entire, and
// the next upgrade's unrelated annotation was filtered out against it — two sides adding
// different keys to the same map is the case a data merge should handle best, and it was
// handling it worst.
//
// An array whose elements have a merge key is the same: its elements are its identity, so a new
// one is an addition of each element, by merge key, rather than of the whole list. Recorded
// whole, it would replace the list a target has at the same path -- a volume and its mount
// added to a base Deployment that has none would overwrite a variant's own volumes and mounts
// -- and a target that added its own list would own the whole path, so subtraction would
// withhold the addition entire.
//
// Recursion stops at anything else. A scalar has nothing below it. An array with no merge key
// has no identity to merge its elements on, and is added whole. An empty map or array is
// recorded as itself, because there is no key to record it under and something has to create
// it.
//
// The elements' order is recorded in arrayOrders, if non-nil, as for any merge-keyed array the
// diff descends into, so that the reorder pass puts them in the source's order however their
// paths sort, followed by the elements a target already had.
func recordAddedSubtree(path string, doc *gaby.YamlDoc, functionIndex int64, pathMutationMap api.MutationMap,
	mergeKeyLookup MergeKeyLookup, arrayOrders api.ArrayOrderMap) {
	if elements := addedKeyedElements(path, doc, mergeKeyLookup); elements != nil {
		if arrayOrders != nil {
			order := make([]string, 0, len(elements.values))
			for _, values := range elements.values {
				order = append(order, MergeKeyIdentity(values))
			}
			arrayOrders[api.ResolvedPath(path)] = order
		}
		for i, element := range elements.docs {
			elementPath := path + "." + AssociativePathSegment(elements.keys, elements.values[i], i)
			pathMutationMap[api.ResolvedPath(elementPath)] = api.MutationInfo{
				MutationType: api.MutationTypeAdd,
				Index:        functionIndex,
				Value:        element.String(),
			}
		}
		return
	}
	_, children := doc.ChildrenWithComments()
	if len(children) == 0 || !isMappingDoc(doc) {
		pathMutationMap[api.ResolvedPath(path)] = api.MutationInfo{
			MutationType: api.MutationTypeAdd,
			Index:        functionIndex,
			Value:        doc.WithoutComments(false).String(), // new data
		}
		return
	}
	for key, child := range children {
		recordAddedSubtree(path+"."+EscapeDotsInPathSegment(key), child, functionIndex, pathMutationMap, mergeKeyLookup,
			arrayOrders)
	}
}

// keyedElements are the elements of an array whose provider declares merge keys for it, with
// each element's merge-key values.
type keyedElements struct {
	keys   []string
	docs   []*gaby.YamlDoc
	values [][]string
}

// addedKeyedElements returns the elements of a non-empty array at path whose merge keys are
// declared and which every element carries, with distinct values: an array whose elements can
// each be named by merge key. It returns nil for anything else, which is added whole.
func addedKeyedElements(path string, doc *gaby.YamlDoc, mergeKeyLookup MergeKeyLookup) *keyedElements {
	if mergeKeyLookup == nil || !doc.IsArray() {
		return nil
	}
	mergeKeys, _ := mergeKeyLookup(path)
	if len(mergeKeys) == 0 {
		return nil
	}
	elements := doc.Children()
	if len(elements) == 0 {
		return nil
	}
	out := &keyedElements{keys: mergeKeys}
	seen := map[string]bool{}
	for _, element := range elements {
		values, ok := MergeKeyValues(element, mergeKeys)
		if !ok {
			return nil
		}
		identity := MergeKeyIdentity(values)
		if seen[identity] {
			return nil
		}
		seen[identity] = true
		out.docs = append(out.docs, element)
		out.values = append(out.values, values)
	}
	return out
}

// arrayElementAliases, if non-nil, is populated with element-level renames
// detected inside merge-keyed arrays. When an unmatched modified element and
// an unmatched previous element are similar enough, the pair is treated as a
// rename: child paths are emitted under the previous merge-key value (so they
// align with target-side paths in SubtractMutations) and the alias is
// recorded so PatchMutations rewrites the merge-key field at apply time.
func ComputeMutationsForDocs(rootPath string, previousDoc *gaby.YamlDoc, modifiedDoc *gaby.YamlDoc, functionIndex int64, pathMutationMap api.MutationMap, mergeKeyLookup MergeKeyLookup, arrayOrders api.ArrayOrderMap, arrayElementAliases api.ArrayElementAliasMap) {
	computeMutationsForDocs(rootPath, diffLocation{}, previousDoc, modifiedDoc, functionIndex, pathMutationMap,
		mergeKeyLookup, nil, arrayOrders, arrayElementAliases, nil, false)
}

// computeMutationsForDocs is ComputeMutationsForDocs that also records, when recorder is
// non-nil, what a display diff needs at each site it records a mutation. rootLocation is
// where rootPath sits; locations are only tracked when recording.
//
// listTypeLookup, if non-nil, names the arrays that are diffed as a whole rather than element by
// element: see ListType.
func computeMutationsForDocs(rootPath string, rootLocation diffLocation, previousDoc *gaby.YamlDoc, modifiedDoc *gaby.YamlDoc, functionIndex int64, pathMutationMap api.MutationMap, mergeKeyLookup MergeKeyLookup, listTypeLookup ListTypeLookup, arrayOrders api.ArrayOrderMap, arrayElementAliases api.ArrayElementAliasMap, recorder *diffRecorder, rootIsElement bool) {
	recording := recorder != nil

	// Define a traversal item for our stack
	type traversalItem struct {
		path        string
		location    diffLocation
		previousDoc *gaby.YamlDoc
		modifiedDoc *gaby.YamlDoc
		// element says the two nodes are a matched element of a sequence, which has comments
		// of its own, named after its path (see gaby.YamlDoc.OwnComments).
		element bool
	}

	// Initialize the stack with the root traversal item
	stack := []traversalItem{{
		path:        rootPath,
		location:    rootLocation,
		previousDoc: previousDoc,
		modifiedDoc: modifiedDoc,
		element:     rootIsElement,
	}}

	// Process items until the stack is empty
	for len(stack) > 0 {
		// Pop the top item from the stack
		last := len(stack) - 1
		item := stack[last]
		stack = stack[:last]

		path := item.path
		location := item.location
		previousDoc := item.previousDoc
		modifiedDoc := item.modifiedDoc
		recorder.enter(path)

		// A matched element's own comments are compared as values at their own paths, so
		// that a change to one is a change to the comment and not to the element.
		if item.element {
			previousComments, modifiedComments := previousDoc.OwnComments(), modifiedDoc.OwnComments()
			for _, commentKey := range ownCommentKeys(previousComments, modifiedComments) {
				commentPath := path + "." + commentKey
				var commentLocation diffLocation
				if recording {
					commentLocation = location.field(commentKey, diffOrder{pos: -1})
				}
				previousComment, wasThere := previousComments[commentKey]
				modifiedComment, isThere := modifiedComments[commentKey]
				switch {
				case !wasThere:
					recordAddedSubtree(commentPath, modifiedComment, functionIndex, pathMutationMap, nil, nil)
					recorder.record(commentPath, commentLocation, api.DiffChangeTypeAdd, nil, modifiedComment, "")
				case !isThere:
					pathMutationMap[api.ResolvedPath(commentPath)] = api.MutationInfo{
						MutationType: api.MutationTypeDelete,
						Index:        functionIndex,
						Value:        previousComment.String(), // deleted data
					}
					recorder.record(commentPath, commentLocation, api.DiffChangeTypeDelete, previousComment, nil, "")
				default:
					recorder.visit(commentPath, commentLocation, modifiedComment)
					stack = append(stack, traversalItem{
						path:        commentPath,
						location:    commentLocation,
						previousDoc: previousComment,
						modifiedDoc: modifiedComment,
					})
				}
			}
		}

		// Now process this item (similar logic to the recursive function). A comment the
		// document holds on a node is a child too, named as the comment key that would hold
		// it, so documents with comments in either form are compared alike.
		_, modifiedChildren := modifiedDoc.ChildrenWithComments()
		_, previousChildren := previousDoc.ChildrenWithComments()

		if len(modifiedChildren) > 0 {
			if len(previousChildren) == 0 {
				// A map filled where there was an empty map or a null is recorded as one
				// added where there was nothing, a key at a time (see recordAddedSubtree),
				// so each side owns only the keys it added, and a target without the map
				// gets it created. Recorded whole, the side that filled it owned every key,
				// and the change had nowhere to land in a target that had removed it.
				if path != "" && holdsNothing(previousDoc) {
					recordAddedSubtree(path, modifiedDoc, functionIndex, pathMutationMap, mergeKeyLookup, arrayOrders)
					recorder.record(path, location, api.DiffChangeTypeUpdate, previousDoc, modifiedDoc, "")
					continue // process next stack element
				}
				// modifiedDoc is a map, but previousDoc is not a map, though it exists.
				// The path's contents have completely changed in this case.
				pathMutationMap[api.ResolvedPath(path)] = api.MutationInfo{
					MutationType: api.MutationTypeUpdate,
					Index:        functionIndex,
					Value:        modifiedDoc.WithoutComments(item.element).String(), // new data
				}
				recorder.record(path, location, api.DiffChangeTypeUpdate, previousDoc, modifiedDoc, "")
				continue // process next stack element
			}

			var keyOrders map[string]diffOrder
			if recording {
				keyOrders = mapKeyOrders(previousDoc, modifiedDoc)
			}

			// Process all modified children
			for key, modifiedChild := range modifiedChildren {
				var currentPath string
				if path != "" {
					currentPath = path + "." + EscapeDotsInPathSegment(key)
				} else {
					currentPath = EscapeDotsInPathSegment(key)
				}

				var childLocation diffLocation
				if recording {
					childLocation = location.field(key, keyOrders[key])
				}

				previousChild, present := previousChildren[key]
				if !present {
					recordAddedSubtree(currentPath, modifiedChild, functionIndex, pathMutationMap, mergeKeyLookup, arrayOrders)
					// A diff shows the added subtree as one value, where the mutations
					// record each of its leaves (see recordAddedSubtree).
					recorder.record(currentPath, childLocation, api.DiffChangeTypeAdd, nil, modifiedChild, "")
					continue // process next stack element
				}

				// Instead of recursion, push this item to the stack
				recorder.visit(currentPath, childLocation, modifiedChild)
				stack = append(stack, traversalItem{
					path:        currentPath,
					location:    childLocation,
					previousDoc: previousChild,
					modifiedDoc: modifiedChild,
				})

				delete(previousChildren, key)
			}

			// Remaining previousChildren must have been deleted
			for key, previousChild := range previousChildren {
				var currentPath string
				if path != "" {
					currentPath = path + "." + EscapeDotsInPathSegment(key)
				} else {
					currentPath = EscapeDotsInPathSegment(key)
				}
				pathMutationMap[api.ResolvedPath(currentPath)] = api.MutationInfo{
					MutationType: api.MutationTypeDelete,
					Index:        functionIndex,
					Value:        previousChild.WithoutComments(false).String(), // deleted data
				}
				if recording {
					recorder.record(currentPath, location.field(key, keyOrders[key]),
						api.DiffChangeTypeDelete, previousChild, nil, "")
				}
			}
		} else if modifiedArrayChildren := modifiedDoc.Children(); modifiedArrayChildren != nil {
			// Compare arrays, treating differences in length as additions and deletions.
			// If a merge key is defined for this array path, match elements by merge key
			// value instead of positional index.
			// We'll also land here in the case of an empty map. Or empty arrays.
			previousArrayChildren := previousDoc.Children()
			if len(modifiedArrayChildren) == 0 && len(previousArrayChildren) == 0 {
				// Both are empty. No changes.
				continue // process next stack element
			}

			if !modifiedDoc.IsArray() {
				// modifiedDoc is an empty map.
				if len(previousChildren) != 0 {
					// The map children were deleted.
					for key, previousChild := range previousChildren {
						var currentPath string
						if path != "" {
							currentPath = path + "." + EscapeDotsInPathSegment(key)
						} else {
							currentPath = EscapeDotsInPathSegment(key)
						}
						pathMutationMap[api.ResolvedPath(currentPath)] = api.MutationInfo{
							MutationType: api.MutationTypeDelete,
							Index:        functionIndex,
							Value:        previousChild.WithoutComments(false).String(), // deleted data
						}
						if recording {
							recorder.record(currentPath, location.field(key, mapKeyOrders(previousDoc, modifiedDoc)[key]),
								api.DiffChangeTypeDelete, previousChild, nil, "")
						}
					}
				} else {
					// The whole path was changed.
					pathMutationMap[api.ResolvedPath(path)] = api.MutationInfo{
						MutationType: api.MutationTypeUpdate,
						Index:        functionIndex,
						Value:        modifiedDoc.WithoutComments(item.element).String(), // new data
					}
					recorder.record(path, location, api.DiffChangeTypeUpdate, previousDoc, modifiedDoc, "")
				}
				continue // process next stack element
			}

			if modifiedDoc.IsArray() && !previousDoc.IsArray() {
				// A list filled where there was a null is recorded as one added where there
				// was nothing, as a map is above.
				if path != "" && isNullNode(previousDoc.YNode()) {
					recordAddedSubtree(path, modifiedDoc, functionIndex, pathMutationMap, mergeKeyLookup, arrayOrders)
					recorder.record(path, location, api.DiffChangeTypeUpdate, previousDoc, modifiedDoc, "")
					continue // process next stack element
				}
				// modifiedDoc is an array, but previousDoc is not an array, though it exists.
				// The path's contents have completely changed in this case.
				pathMutationMap[api.ResolvedPath(path)] = api.MutationInfo{
					MutationType: api.MutationTypeUpdate,
					Index:        functionIndex,
					Value:        modifiedDoc.WithoutComments(item.element).String(), // new data
				}
				recorder.record(path, location, api.DiffChangeTypeUpdate, previousDoc, modifiedDoc, "")
				continue // process next stack element
			}

			// An atomic or set array is compared whole, and any change to it is a Replace: a patch
			// sets it wholesale rather than merging into the target's elements, and accumulating it
			// into a Unit's MutationSources drops whatever was recorded inside it.
			if listTypeLookup != nil {
				if listType := listTypeLookup(path); listType != "" {
					if !arraysEquivalent(listType, previousDoc, modifiedDoc) {
						pathMutationMap[api.ResolvedPath(path)] = api.MutationInfo{
							MutationType: api.MutationTypeReplace,
							Index:        functionIndex,
							Value:        modifiedDoc.WithoutComments(item.element).String(), // new data
						}
						recorder.record(path, location, api.DiffChangeTypeUpdate, previousDoc, modifiedDoc, "")
					}
					continue // process next stack element
				}
			}

			// Check if this array has merge keys for associative matching.
			var mergeKeys []string
			if mergeKeyLookup != nil {
				mergeKeys, _ = mergeKeyLookup(path)
			}

			if len(mergeKeys) != 0 {
				// Associative array matching: match elements by merge key value.
				// Build a map from merge key value -> index for previous elements.
				type previousEntry struct {
					index int
					doc   *gaby.YamlDoc
				}
				type pendingAddEntry struct {
					modifiedIndex int
					modifiedChild *gaby.YamlDoc
					keyValue      string
				}
				var pendingAdds []pendingAddEntry
				previousByKey := make(map[string]previousEntry, len(previousArrayChildren))
				previousKeySeq := make([]string, 0, len(previousArrayChildren))
				for i, child := range previousArrayChildren {
					if values, ok := MergeKeyValues(child, mergeKeys); ok {
						keyValue := MergeKeyIdentity(values)
						previousByKey[keyValue] = previousEntry{index: i, doc: child}
						previousKeySeq = append(previousKeySeq, keyValue)
					}
				}
				// Build the modified-side merge-key sequence for arrayOrders.
				modifiedKeySeq := make([]string, 0, len(modifiedArrayChildren))
				for _, modifiedChild := range modifiedArrayChildren {
					if values, ok := MergeKeyValues(modifiedChild, mergeKeys); ok {
						modifiedKeySeq = append(modifiedKeySeq, MergeKeyIdentity(values))
					}
				}

				// Track which previous elements were matched, and to which modified element.
				previousMatched := make([]bool, len(previousArrayChildren))
				previousToModified := make([]int, len(previousArrayChildren))
				for i := range previousToModified {
					previousToModified[i] = -1
				}

				for modifiedIndex, modifiedChild := range modifiedArrayChildren {
					modifiedKeyValues, hasKeyValues := MergeKeyValues(modifiedChild, mergeKeys)
					if !hasKeyValues {
						// No merge key value on this element; fall back to positional.
						currentPath := path + "." + strconv.Itoa(modifiedIndex)
						if modifiedIndex >= len(previousArrayChildren) {
							pathMutationMap[api.ResolvedPath(currentPath)] = api.MutationInfo{
								MutationType: api.MutationTypeAdd,
								Index:        functionIndex,
								Value:        modifiedChild.String(),
							}
							if recording {
								recorder.record(currentPath, location.element(nil, nil, -1, modifiedIndex,
									diffOrder{pos: float64(modifiedIndex)}), api.DiffChangeTypeAdd, nil, modifiedChild, "")
							}
						} else if !previousMatched[modifiedIndex] {
							previousMatched[modifiedIndex] = true
							previousToModified[modifiedIndex] = modifiedIndex
							var childLocation diffLocation
							if recording {
								childLocation = location.element(nil, nil, modifiedIndex, modifiedIndex,
									diffOrder{pos: float64(modifiedIndex)})
							}
							recorder.visit(currentPath, childLocation, modifiedChild)
							stack = append(stack, traversalItem{
								path:        currentPath,
								location:    childLocation,
								previousDoc: previousArrayChildren[modifiedIndex],
								modifiedDoc: modifiedChild,
								element:     true,
							})
						}
						continue
					}

					keyValue := MergeKeyIdentity(modifiedKeyValues)
					prev, found := previousByKey[keyValue]
					if found {
						// Matched by merge key. Use ?key=value;@index syntax with the
						// modified index for positional context.
						currentPath := path + "." + AssociativePathSegment(mergeKeys, modifiedKeyValues, modifiedIndex)
						previousMatched[prev.index] = true
						previousToModified[prev.index] = modifiedIndex
						var childLocation diffLocation
						if recording {
							childLocation = location.element(mergeKeys, modifiedKeyValues, prev.index, modifiedIndex,
								diffOrder{pos: float64(modifiedIndex)})
						}
						recorder.visit(currentPath, childLocation, modifiedChild)
						stack = append(stack, traversalItem{
							path:        currentPath,
							location:    childLocation,
							previousDoc: prev.doc,
							modifiedDoc: modifiedChild,
							element:     true,
						})
					} else {
						// Defer: might be a rename. The rename-detection pass below
						// pairs each unmatched modified element against unmatched
						// previous elements via similarity; truly-unmatched ones
						// fall through to Add emission afterward.
						pendingAdds = append(pendingAdds, pendingAddEntry{
							modifiedIndex: modifiedIndex,
							modifiedChild: modifiedChild,
							keyValue:      keyValue,
						})
					}
				}

				// Rename-detection pass. For each pending Add, find the unmatched
				// previous element that yields the smallest sub-diff. If the
				// similarity score (sub-diff path count / modified element line
				// count) is below the threshold, treat the pair as a rename:
				//   - emit child path mutations under the PREVIOUS merge-key value
				//     (so SubtractMutations aligns source's paths with target's
				//     paths, which still use the previous key);
				//   - record the rename in arrayElementAliases so PatchMutations
				//     can rewrite the element's merge-key field at apply time;
				//   - mark the previous element as matched so it won't emit a
				//     Delete in the unmatched-previous loop below.
				//
				// A pair can also be taken whatever its score when the two elements are the same
				// apart from their merge-key fields, and neither is that to any other element: the
				// score is relative to the element's size, so a two-field element such as an env
				// var, renamed with its value kept, scores 0.5 and would never pair. See
				// keyOnlyRenames.
				pendingDocs := make([]*gaby.YamlDoc, len(pendingAdds))
				for i, pa := range pendingAdds {
					pendingDocs[i] = pa.modifiedChild
				}
				keyOnlyPartners := keyOnlyRenames(pendingDocs, previousArrayChildren, previousMatched, mergeKeys)
				for pendingIndex, pa := range pendingAdds {
					bestPrevIdx := -1
					bestPrevDiff := math.MaxInt
					var bestPrevPathMap api.MutationMap
					var bestPrevArrayOrders api.ArrayOrderMap
					var bestPrevAliases api.ArrayElementAliasMap
					var bestPrevKeyValue string
					var bestPrevRecorder *diffRecorder
					var modifiedElementLocation diffLocation
					if recording {
						// The element's changes are shown under its new merge-key value, which
						// is how the To side names it.
						modifiedElementLocation = location.element(mergeKeys, splitMergeKeyIdentity(pa.keyValue, mergeKeys),
							-1, pa.modifiedIndex, diffOrder{pos: float64(pa.modifiedIndex)})
					}
					for prevIdx := range previousArrayChildren {
						if previousMatched[prevIdx] {
							continue
						}
						prevChild := previousArrayChildren[prevIdx]
						prevKeyValues, hasPrevKeyValues := MergeKeyValues(prevChild, mergeKeys)
						if !hasPrevKeyValues {
							continue
						}
						prevKeyValue := MergeKeyIdentity(prevKeyValues)
						tmpPathMap := api.MutationMap{}
						tmpArrayOrders := api.ArrayOrderMap{}
						tmpAliases := api.ArrayElementAliasMap{}
						subPath := path + "." + AssociativePathSegment(mergeKeys, prevKeyValues, pa.modifiedIndex)
						var tmpRecorder *diffRecorder
						var subLocation diffLocation
						if recording {
							tmpRecorder = recorder.sub()
							subLocation = location.element(mergeKeys, splitMergeKeyIdentity(pa.keyValue, mergeKeys),
								prevIdx, pa.modifiedIndex, diffOrder{pos: float64(pa.modifiedIndex)})
						}
						computeMutationsForDocs(subPath, subLocation, prevChild, pa.modifiedChild, functionIndex, tmpPathMap,
							mergeKeyLookup, listTypeLookup, tmpArrayOrders, tmpAliases, tmpRecorder, true)
						// Cost is the leaf-value count of the sub-diff so a
						// mutation whose Value is a whole subtree (e.g., an
						// Add/Delete of a container or env-var block) is
						// counted at full weight rather than as one entry.
						cost := mutationMapCost(tmpPathMap)
						if cost < bestPrevDiff {
							bestPrevIdx = prevIdx
							bestPrevDiff = cost
							bestPrevPathMap = tmpPathMap
							bestPrevArrayOrders = tmpArrayOrders
							bestPrevAliases = tmpAliases
							bestPrevKeyValue = prevKeyValue
							bestPrevRecorder = tmpRecorder
						}
					}

					accepted := false
					var mergeKeyFieldPath api.ResolvedPath
					if bestPrevIdx >= 0 {
						modLines := strings.Count(pa.modifiedChild.String(), "\n")
						score := float64(bestPrevDiff)
						if modLines > 0 {
							score = float64(bestPrevDiff) / float64(modLines)
						}
						// Tighter than the resource-level threshold (1.0): a
						// rename is "the merge key changed and most everything
						// else is the same". 0.3 lets a pure rename plus a
						// handful of correlated field changes (e.g., args on
						// an init container) pair, but rejects a similar-
						// shaped new element coincidentally landing alongside
						// an unrelated removal.
						const renameScoreThreshold = 0.3
						// Sanity check: the sub-diff must include the merge-
						// key field change itself. If it doesn't, this isn't
						// a rename at all (the merge keys differ but the diff
						// somehow elided the .name field) and we shouldn't
						// pair.
						// With more than one merge key, a rename is a change to any of
						// them, so look for the first key field the sub-diff touched.
						elementPath := path + "." + AssociativePathSegment(
							mergeKeys, splitMergeKeyIdentity(bestPrevKeyValue, mergeKeys), pa.modifiedIndex)
						hasMergeKeyChange := false
						for _, key := range mergeKeys {
							candidate := api.ResolvedPath(elementPath + "." + EscapeDotsInPathSegment(key))
							if _, found := bestPrevPathMap[candidate]; found {
								mergeKeyFieldPath = candidate
								hasMergeKeyChange = true
								break
							}
						}
						if hasMergeKeyChange && score < renameScoreThreshold {
							accepted = true
						}
						if partner, found := keyOnlyPartners[pendingIndex]; hasMergeKeyChange && found && partner == bestPrevIdx {
							accepted = true
						}
					}

					if !accepted {
						currentPath := path + "." + AssociativePathSegment(
							mergeKeys, splitMergeKeyIdentity(pa.keyValue, mergeKeys), pa.modifiedIndex)
						pathMutationMap[api.ResolvedPath(currentPath)] = api.MutationInfo{
							MutationType: api.MutationTypeAdd,
							Index:        functionIndex,
							Value:        pa.modifiedChild.String(),
						}
						recorder.record(currentPath, modifiedElementLocation, api.DiffChangeTypeAdd, nil, pa.modifiedChild, "")
						continue
					}

					previousMatched[bestPrevIdx] = true
					previousToModified[bestPrevIdx] = pa.modifiedIndex
					// Drop the merge-key field's path Update from the sub-diff:
					// the rename is applied via the ArrayElementAliases rename
					// pass at the end of applyPathMutations. Leaving an
					// explicit ?name=db-init;@N.name -> "db-init-v2" path
					// mutation in place would change the element's merge-key
					// value mid-loop and break subsequent child-path
					// resolution that still uses the previous key. (The path
					// was computed above as part of the rename guard.)
					delete(bestPrevPathMap, mergeKeyFieldPath)
					for p, m := range bestPrevPathMap {
						pathMutationMap[p] = m
					}
					if recording {
						// The merge-key field's change is shown as the element's Rename, and
						// is not context either.
						delete(bestPrevRecorder.changes, mergeKeyFieldPath)
						delete(bestPrevRecorder.visited, string(mergeKeyFieldPath))
						recorder.merge(bestPrevRecorder)
						renameLocation := location.element(mergeKeys, splitMergeKeyIdentity(pa.keyValue, mergeKeys),
							bestPrevIdx, pa.modifiedIndex, diffOrder{pos: float64(pa.modifiedIndex)})
						renamePath := path + "." + AssociativePathSegment(
							mergeKeys, splitMergeKeyIdentity(bestPrevKeyValue, mergeKeys), pa.modifiedIndex)
						recorder.visit(renamePath, renameLocation, pa.modifiedChild)
						recorder.recordText(renamePath, renameLocation, api.DiffChangeTypeRename, bestPrevKeyValue, pa.keyValue,
							api.DataTypeString)
					}
					if arrayOrders != nil {
						for p, o := range bestPrevArrayOrders {
							arrayOrders[p] = o
						}
					}
					if arrayElementAliases != nil {
						for p, a := range bestPrevAliases {
							if arrayElementAliases[p] == nil {
								arrayElementAliases[p] = make(map[string]string)
							}
							for k, v := range a {
								arrayElementAliases[p][k] = v
							}
						}
						ap := api.ResolvedPath(path)
						if arrayElementAliases[ap] == nil {
							arrayElementAliases[ap] = make(map[string]string)
						}
						arrayElementAliases[ap][bestPrevKeyValue] = pa.keyValue
					}
				}

				// Any unmatched previous elements were deleted.
				for i, child := range previousArrayChildren {
					if previousMatched[i] {
						continue
					}
					var currentPath string
					keyValues, hasKeyValues := MergeKeyValues(child, mergeKeys)
					if hasKeyValues {
						currentPath = path + "." + AssociativePathSegment(mergeKeys, keyValues, i)
					} else {
						currentPath = path + "." + strconv.Itoa(i)
					}
					pathMutationMap[api.ResolvedPath(currentPath)] = api.MutationInfo{
						MutationType: api.MutationTypeDelete,
						Index:        functionIndex,
						Value:        child.String(),
					}
					if recording {
						var elementKeys []string
						if hasKeyValues {
							elementKeys = mergeKeys
						}
						recorder.record(currentPath, location.element(elementKeys, keyValues, i, -1,
							removedElementOrder(i, previousToModified)), api.DiffChangeTypeDelete, child, nil, "")
					}
				}

				// Record the modified-side merge-key sequence so PatchMutations
				// can reorder the target array after path mutations are applied.
				// Skip when the sequence matches previous: nothing to reorder
				// against the merge base.
				if arrayOrders != nil && len(modifiedKeySeq) > 0 && !slices.Equal(modifiedKeySeq, previousKeySeq) {
					arrayOrders[api.ResolvedPath(path)] = modifiedKeySeq
				}
				// A diff reports a reorder only when elements on both sides changed their
				// relative order: an added or removed element changes the sequence above
				// without moving anything, and is reported as itself.
				if recording {
					if reordered, previousCommon, modifiedCommon := reorderedCommonKeys(previousKeySeq, modifiedKeySeq); reordered {
						recorder.recordText(path, location, api.DiffChangeTypeReorder,
							keySequenceText(previousCommon), keySequenceText(modifiedCommon), api.DataTypeYAML)
					}
				}
			} else {
				// Non-associative array: match elements by position, but recognize
				// elements that were removed or inserted rather than diffing index
				// against index blindly. See alignArrayElements.
				alignment := alignArrayElements(previousArrayChildren, modifiedArrayChildren, path, mergeKeyLookup)
				var previousToModified []int
				if recording {
					previousToModified = make([]int, len(previousArrayChildren))
					for i := range previousToModified {
						previousToModified[i] = -1
					}
					for _, pair := range alignment.pairs {
						previousToModified[pair[0]] = pair[1]
					}
				}

				// Matched elements are addressed by their PREVIOUS index. The patch is
				// replayed onto a target that shares the previous configuration's shape,
				// so previous indices are the ones that resolve there, and they line up
				// with the target's own diff against the same base.
				for _, pair := range alignment.pairs {
					var childLocation diffLocation
					if recording {
						childLocation = location.element(nil, nil, pair[0], pair[1], diffOrder{pos: float64(pair[1])})
					}
					childPath := path + "." + AnchoredPathSegment(previousArrayChildren, pair[0], true)
					recorder.visit(childPath, childLocation, modifiedArrayChildren[pair[1]])
					stack = append(stack, traversalItem{
						path:        childPath,
						location:    childLocation,
						previousDoc: previousArrayChildren[pair[0]],
						modifiedDoc: modifiedArrayChildren[pair[1]],
						element:     true,
					})
				}

				// Removed elements are likewise addressed by their previous index.
				for _, index := range alignment.deleted {
					currentPath := path + "." + AnchoredPathSegment(previousArrayChildren, index, true)
					pathMutationMap[api.ResolvedPath(currentPath)] = api.MutationInfo{
						MutationType: api.MutationTypeDelete,
						Index:        functionIndex,
						Value:        previousArrayChildren[index].String(), // previous data
					}
					if recording {
						recorder.record(currentPath, location.element(nil, nil, index, -1,
							removedElementOrder(index, previousToModified)), api.DiffChangeTypeDelete,
							previousArrayChildren[index], nil, "")
					}
				}

				// Inserted elements are addressed by their MODIFIED index: the position
				// the element occupies once the patch has been applied. PatchMutations
				// applies array insertions after the removals, in ascending index order,
				// so each lands where it belongs. An index past the end of the array is
				// an append, which is what a purely positional diff produced for every
				// addition.
				for _, index := range alignment.added {
					currentPath := path + "." + AnchoredPathSegment(modifiedArrayChildren, index, false)
					pathMutationMap[api.ResolvedPath(currentPath)] = api.MutationInfo{
						MutationType: api.MutationTypeAdd,
						Index:        functionIndex,
						Value:        modifiedArrayChildren[index].String(), // new data
					}
					if recording {
						recorder.record(currentPath, location.element(nil, nil, -1, index,
							diffOrder{pos: float64(index)}), api.DiffChangeTypeAdd, nil, modifiedArrayChildren[index], "")
					}
				}
			}
		} else {
			// A map or list replaced by a null is recorded as removed, the mirror of one filled
			// where there was a null: a Delete holding what it held, so what only the target
			// has stays, as it does when the field is taken out (see removeRecordedEntries).
			// Recorded as a change of the whole value to null, it took the target's with it.
			if path != "" && isNullNode(modifiedDoc.YNode()) && isContainerNode(previousDoc.YNode()) {
				pathMutationMap[api.ResolvedPath(path)] = api.MutationInfo{
					MutationType: api.MutationTypeDelete,
					Index:        functionIndex,
					Value:        previousDoc.WithoutComments(item.element).String(), // deleted data
				}
				recorder.record(path, location, api.DiffChangeTypeUpdate, previousDoc, modifiedDoc, "")
				continue
			}
			// modifiedDoc must be a value. Compare the contents, without the comments that are
			// compared at paths of their own.
			if sameScalarNode(previousDoc, modifiedDoc, item.element) {
				continue
			}
			if modifiedText := modifiedDoc.WithoutComments(item.element).String(); modifiedText != previousDoc.WithoutComments(item.element).String() {
				mutation := api.MutationInfo{
					MutationType: api.MutationTypeUpdate,
					Index:        functionIndex,
					Value:        modifiedText, // new data
				}
				// For string values that may contain structured data or multiple
				// lines, compute a patch so that PatchMutations can apply the
				// change to a modified target (three-way merge) rather than
				// wholesale replacement. Tries JSON and YAML structural diff
				// first (for embedded structured data), then falls back to
				// line-level text diff for multi-line strings.
				// Use Data() to get the actual string values (with real newlines),
				// not String() which returns the YAML serialization (escaped newlines).
				if prevStr, ok := previousDoc.Data().(string); ok {
					if modStr, ok := modifiedDoc.Data().(string); ok {
						if IsPatchableString(prevStr) || IsPatchableString(modStr) {
							mutation.Patch = ComputeScalarPatch(prevStr, modStr)
						}
					}
				}
				pathMutationMap[api.ResolvedPath(path)] = mutation
				recorder.record(path, location, api.DiffChangeTypeUpdate, previousDoc, modifiedDoc, mutation.Patch)
			}
		}
	}
}

// keyOnlyRenames pairs added elements of a merge-keyed array with unmatched previous elements
// that are the same apart from their merge-key fields, returning each paired added element's index
// in added mapped to its partner's index in previous. A pair is made only when it is the only such
// pair either element is in.
//
// An element renamed with the rest of it kept is the commonest rename -- an env var, a port or a
// volume mount given a new name -- and the similarity score cannot see it in a small element. The
// risk of taking it is a coincidence: one element removed and an unrelated one with the same body
// added, such as DEBUG=true removed and VERBOSE=true added. That does harm only to a target that
// changed the removed element, whose change then follows to the added one; not pairing does harm
// to every target that changed the renamed one, whose change is lost. Two candidates for either
// side say nothing about which is meant, so neither is paired.
func keyOnlyRenames(added, previous []*gaby.YamlDoc, previousMatched []bool, mergeKeys []string) map[int]int {
	partners := map[int]int{}
	previousCount := make([]int, len(previous))
	addedPartner := make([]int, len(added))
	addedCount := make([]int, len(added))
	bodies := make([]map[string]any, len(previous))
	for i, element := range previous {
		if !previousMatched[i] {
			bodies[i] = bodyWithoutKeys(element, mergeKeys)
		}
	}
	for a, element := range added {
		body := bodyWithoutKeys(element, mergeKeys)
		if body == nil {
			continue
		}
		for p := range previous {
			if previousMatched[p] || bodies[p] == nil || !reflect.DeepEqual(body, bodies[p]) {
				continue
			}
			addedCount[a]++
			addedPartner[a] = p
			previousCount[p]++
		}
	}
	for a := range added {
		if addedCount[a] == 1 && previousCount[addedPartner[a]] == 1 {
			partners[a] = addedPartner[a]
		}
	}
	return partners
}

// bodyWithoutKeys returns an element's data without its merge-key fields and comments, or nil
// for an element that is not a map or holds nothing but its merge keys. Such an element, an
// imagePullSecrets entry or an env var with no value, has nothing a target could have changed,
// so replacing one with another is a swap of references rather than a rename: a target that
// removed the old one is given the new one.
func bodyWithoutKeys(element *gaby.YamlDoc, mergeKeys []string) map[string]any {
	data, ok := StripCommentKeys(element.Data()).(map[string]any)
	if !ok {
		return nil
	}
	body := make(map[string]any, len(data))
	for key, value := range data {
		if !slices.Contains(mergeKeys, key) {
			body[key] = value
		}
	}
	if len(body) == 0 {
		return nil
	}
	return body
}

// sameScalarNode reports whether two scalar nodes have every field that is rendered equal, so their
// text is equal without rendering either. Most scalars of a document are unchanged by a function,
// and rendering each of them to compare was about 40% of what a mutating invocation allocated.
// Nodes that differ in any field are still compared by their text, since a tag or style that differs
// can render alike. The comments compared at paths of their own are left out: all of an element's,
// and the line and foot comments of a mapping's value (see gaby.YamlDoc.WithoutComments).
func sameScalarNode(a, b *gaby.YamlDoc, element bool) bool {
	x, y := a.YNode(), b.YNode()
	return x != nil && y != nil && x.Kind == yaml.ScalarNode && y.Kind == yaml.ScalarNode &&
		x.Tag == y.Tag && x.Value == y.Value && x.Style == y.Style && x.Anchor == y.Anchor &&
		(element || x.HeadComment == y.HeadComment)
}

// ownCommentKeys returns the comment keys of an element's own comments on either side, in the
// order of their types.
func ownCommentKeys(previous, modified map[string]*gaby.YamlDoc) []string {
	var keys []string
	for _, commentKey := range []string{CommentKey(CommentHead, ""), CommentKey(CommentLine, ""), CommentKey(CommentFoot, "")} {
		_, wasThere := previous[commentKey]
		_, isThere := modified[commentKey]
		if wasThere || isThere {
			keys = append(keys, commentKey)
		}
	}
	return keys
}

const (
	// maxRenameMatchScore is the renameMatchScore at or above which two resources with
	// different names are no longer considered the same resource. renameMatchScore is the
	// fraction of the maximum possible difference between the two, so 0.5 means a rename
	// candidate has to have more in common with its counterpart than not. Above that,
	// recording the change as a Delete plus an Add says the same thing more honestly.
	maxRenameMatchScore = 0.5

	// maxRenameCandidatePairs bounds the rename search in ComputeMutations. Scoring a
	// candidate pairing costs a full path-level diff, so the search is quadratic in the
	// number of resources left unmatched by name. Past this many pairs we stop looking
	// for renames rather than let the search dominate.
	maxRenameCandidatePairs = 2500
)

// resourcePairDiff is the path-level diff of one pairing of a previous resource with a
// modified resource.
type resourcePairDiff struct {
	pathMutationMap     api.MutationMap
	arrayOrders         api.ArrayOrderMap
	arrayElementAliases api.ArrayElementAliasMap
}

// renameCandidate is a scored pairing of an unmatched modified resource with an unmatched
// previous resource, considered as a rename of the same resource.
type renameCandidate struct {
	modifiedDocIndex int
	previousDocIndex int
	score            float64
}

// diffResourcePair computes the path-level diff between a previous and a modified document
// of the same resource, using the merge keys declared for the modified resource's type.
func diffResourcePair(previousDoc, modifiedDoc *gaby.YamlDoc, modifiedResourceType api.ResourceType,
	functionIndex int64, resourceProvider ResourceProvider) resourcePairDiff {
	diff := resourcePairDiff{
		pathMutationMap:     api.MutationMap{},
		arrayOrders:         api.ArrayOrderMap{},
		arrayElementAliases: api.ArrayElementAliasMap{},
	}
	mergeKeyLookup := MergeKeyLookup(func(path string) ([]string, bool) {
		return resourceProvider.MergeKeysForPath(modifiedResourceType, path)
	})
	computeMutationsForDocs("", diffLocation{}, previousDoc, modifiedDoc, functionIndex,
		diff.pathMutationMap, mergeKeyLookup, listTypeLookupFor(modifiedResourceType, resourceProvider),
		diff.arrayOrders, diff.arrayElementAliases, nil, false)
	return diff
}

// listTypeLookupFor is the list-type lookup for diffing one resource type.
func listTypeLookupFor(resourceType api.ResourceType, resourceProvider ResourceProvider) ListTypeLookup {
	return func(path string) ListType {
		return resourceProvider.ListTypeForPath(resourceType, path)
	}
}

// arraysEquivalent reports whether two arrays of the given list type are the same: element for
// element for an atomic one, and as a multiset of elements for a set, whose order means nothing.
func arraysEquivalent(listType ListType, previous, modified *gaby.YamlDoc) bool {
	previousElements, modifiedElements := elementTexts(previous), elementTexts(modified)
	if listType == ListTypeSet {
		slices.Sort(previousElements)
		slices.Sort(modifiedElements)
	}
	return slices.Equal(previousElements, modifiedElements)
}

// elementTexts renders an array's elements for comparison: their values as JSON, which sorts
// object keys and carries no comments, so only a change of value is a difference.
func elementTexts(array *gaby.YamlDoc) []string {
	children := array.Children()
	texts := make([]string, len(children))
	for i, child := range children {
		data, err := json.Marshal(child.Data())
		if err != nil {
			data = []byte(child.String())
		}
		texts[i] = string(data)
	}
	return texts
}

// diffResourcePairRecorded is diffResourcePair that also records the pair's changes for a
// display diff.
func diffResourcePairRecorded(previousDoc, modifiedDoc *gaby.YamlDoc, modifiedResourceType api.ResourceType,
	functionIndex int64, resourceProvider ResourceProvider, recorder *diffRecorder) resourcePairDiff {
	diff := resourcePairDiff{
		pathMutationMap:     api.MutationMap{},
		arrayOrders:         api.ArrayOrderMap{},
		arrayElementAliases: api.ArrayElementAliasMap{},
	}
	mergeKeyLookup := MergeKeyLookup(func(path string) ([]string, bool) {
		return resourceProvider.MergeKeysForPath(modifiedResourceType, path)
	})
	computeMutationsForDocs("", diffLocation{}, previousDoc, modifiedDoc, functionIndex,
		diff.pathMutationMap, mergeKeyLookup, listTypeLookupFor(modifiedResourceType, resourceProvider),
		diff.arrayOrders, diff.arrayElementAliases, recorder, false)
	return diff
}

// renameMatchScore normalizes the cost of pairing two resources by the largest cost that
// pairing could have had — every leaf value on the previous side removed and every leaf
// value on the modified side added. Both the numerator (mutationMapCost) and the
// denominator count leaf values, so the result is the fraction of the two resources that
// differs: 0 for identical content, and 1 for two resources with nothing whatsoever in
// common. Normalizing per pair rather than per unit is what keeps the threshold meaningful
// as a unit grows; the cost of a pairing says nothing on its own, since a large resource
// with a small edit and a small resource replaced outright can cost the same.
func renameMatchScore(cost int, previousDoc, modifiedDoc *gaby.YamlDoc) float64 {
	maxCost := countLeafNodes(previousDoc.YNode()) + countLeafNodes(modifiedDoc.YNode())
	if maxCost <= 0 {
		maxCost = 1
	}
	return float64(cost) / float64(maxCost)
}

// resourceMatching pairs the resources of a previous configuration with those of a modified
// one. matchedPrevious[modifiedDocIndex] is the previous doc it was paired with, or -1.
type resourceMatching struct {
	previousInfos   []*api.ResourceInfo
	modifiedInfos   []*api.ResourceInfo
	matchedPrevious []int
	previousMatched []bool
}

// matchResources pairs resources as ComputeMutations describes: exact names first, then
// renames, best pair first.
func matchResources(previousParsedData, modifiedParsedData gaby.Container, functionIndex int64, resourceProvider ResourceProvider) (resourceMatching, error) {
	previousInfos := make([]*api.ResourceInfo, len(previousParsedData))
	for previousDocIndex := range previousParsedData {
		info, err := GetResourceInfo(previousParsedData[previousDocIndex], resourceProvider)
		if err != nil {
			return resourceMatching{}, errors.Wrap(err, fmt.Sprintf("error in previous resource/element %d", previousDocIndex))
		}
		previousInfos[previousDocIndex] = info
	}
	modifiedInfos := make([]*api.ResourceInfo, len(modifiedParsedData))
	for modifiedDocIndex := range modifiedParsedData {
		info, err := GetResourceInfo(modifiedParsedData[modifiedDocIndex], resourceProvider)
		if err != nil {
			return resourceMatching{}, errors.Wrap(err, fmt.Sprintf("error in modified resource/element %d", modifiedDocIndex))
		}
		modifiedInfos[modifiedDocIndex] = info
	}

	// matchedPrevious[modifiedDocIndex] is the previous doc it was paired with, or -1.
	matchedPrevious := make([]int, len(modifiedParsedData))
	for modifiedDocIndex := range matchedPrevious {
		matchedPrevious[modifiedDocIndex] = -1
	}
	previousMatched := make([]bool, len(previousParsedData))

	// Category must be identical and type must be similar for any pairing.
	pairIsCompatible := func(previousDocIndex, modifiedDocIndex int) bool {
		if previousInfos[previousDocIndex].ResourceCategory != modifiedInfos[modifiedDocIndex].ResourceCategory {
			return false
		}
		return resourceProvider.ResourceTypesAreSimilar(
			previousInfos[previousDocIndex].ResourceType, modifiedInfos[modifiedDocIndex].ResourceType)
	}

	// Pass 1: name matches. Names with their scopes first, so that two resources of one type and
	// name in different namespaces each pair with their own.
	for modifiedDocIndex := range modifiedParsedData {
		for previousDocIndex := range previousParsedData {
			if previousMatched[previousDocIndex] || !pairIsCompatible(previousDocIndex, modifiedDocIndex) ||
				previousInfos[previousDocIndex].ResourceName != modifiedInfos[modifiedDocIndex].ResourceName {
				continue
			}
			matchedPrevious[modifiedDocIndex] = previousDocIndex
			previousMatched[previousDocIndex] = true
			break
		}
	}
	// Then names without their scopes, which is a namespace change, when the pairing is one to
	// one. Several resources of one name changing namespace at once are left to the rename
	// matching below, which pairs them by content. Unscoped names are compared only when
	// populated: an empty unscoped name on both sides says nothing about whether they are the
	// same resource.
	unscopedCandidates := func(modifiedDocIndex int) []int {
		var candidates []int
		name := modifiedInfos[modifiedDocIndex].ResourceNameWithoutScope
		for previousDocIndex := range previousParsedData {
			if !previousMatched[previousDocIndex] && name != "" &&
				previousInfos[previousDocIndex].ResourceNameWithoutScope == name &&
				pairIsCompatible(previousDocIndex, modifiedDocIndex) {
				candidates = append(candidates, previousDocIndex)
			}
		}
		return candidates
	}
	for modifiedDocIndex := range modifiedParsedData {
		if matchedPrevious[modifiedDocIndex] >= 0 {
			continue
		}
		candidates := unscopedCandidates(modifiedDocIndex)
		if len(candidates) != 1 {
			continue
		}
		competing := 0
		for otherDocIndex := range modifiedParsedData {
			if matchedPrevious[otherDocIndex] < 0 && slices.Contains(unscopedCandidates(otherDocIndex), candidates[0]) {
				competing++
			}
		}
		if competing != 1 {
			continue
		}
		matchedPrevious[modifiedDocIndex] = candidates[0]
		previousMatched[candidates[0]] = true
	}

	// Pass 2: rename matching over the leftovers, best pair first.
	var unmatchedModified, unmatchedPrevious []int
	for modifiedDocIndex := range modifiedParsedData {
		if matchedPrevious[modifiedDocIndex] < 0 {
			unmatchedModified = append(unmatchedModified, modifiedDocIndex)
		}
	}
	for previousDocIndex := range previousParsedData {
		if !previousMatched[previousDocIndex] {
			unmatchedPrevious = append(unmatchedPrevious, previousDocIndex)
		}
	}
	if len(unmatchedModified) > 0 && len(unmatchedPrevious) > 0 {
		if len(unmatchedModified)*len(unmatchedPrevious) > maxRenameCandidatePairs {
			// Pathological input. Diffing every pairing would dominate the cost of the whole
			// operation, so treat the leftovers as Adds and Deletes rather than renames.
			slog.Debug("skipping resource rename matching: too many candidate pairs",
				"modified", len(unmatchedModified), "previous", len(unmatchedPrevious))
		} else {
			var candidates []renameCandidate
			for _, modifiedDocIndex := range unmatchedModified {
				for _, previousDocIndex := range unmatchedPrevious {
					if !pairIsCompatible(previousDocIndex, modifiedDocIndex) {
						continue
					}
					diff := diffResourcePair(previousParsedData[previousDocIndex], modifiedParsedData[modifiedDocIndex],
						modifiedInfos[modifiedDocIndex].ResourceType, functionIndex, resourceProvider)
					score := renameMatchScore(mutationMapCost(diff.pathMutationMap),
						previousParsedData[previousDocIndex], modifiedParsedData[modifiedDocIndex])
					if score >= maxRenameMatchScore {
						continue
					}
					candidates = append(candidates, renameCandidate{
						modifiedDocIndex: modifiedDocIndex,
						previousDocIndex: previousDocIndex,
						score:            score,
					})
				}
			}
			slices.SortFunc(candidates, func(a, b renameCandidate) int {
				if a.score != b.score {
					if a.score < b.score {
						return -1
					}
					return 1
				}
				if a.modifiedDocIndex != b.modifiedDocIndex {
					return a.modifiedDocIndex - b.modifiedDocIndex
				}
				return a.previousDocIndex - b.previousDocIndex
			})
			for _, candidate := range candidates {
				if matchedPrevious[candidate.modifiedDocIndex] >= 0 || previousMatched[candidate.previousDocIndex] {
					continue
				}
				matchedPrevious[candidate.modifiedDocIndex] = candidate.previousDocIndex
				previousMatched[candidate.previousDocIndex] = true
			}
		}
	}

	return resourceMatching{
		previousInfos:   previousInfos,
		modifiedInfos:   modifiedInfos,
		matchedPrevious: matchedPrevious,
		previousMatched: previousMatched,
	}, nil
}

// ComputeMutations performs a kind of diff between two configuration Units where it determines what
// modifications were made at the resource/element level and at the path level. They are recorded in a
// way that can be accumulated and updated over subsequent edits and transformations.
func ComputeMutations(previousParsedData, modifiedParsedData gaby.Container, functionIndex int64, resourceProvider ResourceProvider) (api.ResourceMutationList, error) {
	// There are limits in how accurately we can determine the correspondence between resources/elements
	// across revisions. Once resources/elements change too significantly, they will be determined to be
	// distinct. Some properties, such as the ResourceCategory, ResourceType, and ResourceName, carry more
	// significance than other attributes. Also, presence of paths (keys) should carry more weight than values.
	// Line diffs use surrounding lines for context to identify matches, which sometimes works well,
	// but also can be fragile, such as in the case of insertions of partially similar blocks, or minor
	// changes in syntax, such as presence or absence of trailing commas.
	// Since we don't expect a vast number of resources/elements per unit, an algorithm that is quadratic in
	// numbers of resources/elements, such as using Jaccard Similarity or Levenshtein Distance, is acceptable.
	// As opposed to some kind of higher-dimensional vector distance using embeddings.
	// https://www.geeksforgeeks.org/jaccard-similarity/ -- intersection size divided by union size
	// https://www.geeksforgeeks.org/introduction-to-levenshtein-distance/ -- number of edits
	// We use ComputeMutationsForDocs to measure the distance between a candidate pair, normalized by the
	// size of the larger of the two resources (renameMatchScore).
	// Of course, we should optimize for the common case that resources are modified in their same positions
	// and are not renamed nor have types changed.
	// I decided not to impose a canonical order based on resource name because it would cause resources to
	// move when they are renamed, such as during cloning.
	//
	// Matching runs in two passes over the whole resource lists, rather than picking a match for each
	// modified resource in isolation:
	//
	//  1. Exact matches, by full name or by name without scope. Doing all of these first means a fuzzy
	//     match can never claim a resource that some other modified resource matches by name.
	//  2. Rename matching over whatever is left, best pair first: every remaining candidate pairing is
	//     scored, the scores are sorted, and pairs are accepted in that order, each resource being
	//     claimed at most once. This is the same shape as git's rename detection, and it is why the
	//     search is not a first-fit scan: with first-fit, the first modified resource to be considered
	//     takes the best previous resource it can find even when a later one is a far better match for
	//     it.
	//
	// A resource that ends up unmatched on the modified side is an Add; on the previous side, a Delete.

	matching, err := matchResources(previousParsedData, modifiedParsedData, functionIndex, resourceProvider)
	if err != nil {
		return nil, err
	}
	previousInfos, modifiedInfos := matching.previousInfos, matching.modifiedInfos
	matchedPrevious, previousMatched := matching.matchedPrevious, matching.previousMatched

	// Emit one mutation per modified resource, in modified order.
	mutations := api.ResourceMutationList{}
	for modifiedDocIndex := range modifiedParsedData {
		modifiedInfo := modifiedInfos[modifiedDocIndex]
		previousDocIndex := matchedPrevious[modifiedDocIndex]

		// Unmatched resources are Adds. During Create, including cloning, the previous
		// data should be empty.
		if previousDocIndex < 0 {
			mutations = append(mutations, api.ResourceMutation{
				Resource: api.ResourceInfo{
					ResourceType:             modifiedInfo.ResourceType,
					ResourceName:             modifiedInfo.ResourceName,
					ResourceNameWithoutScope: modifiedInfo.ResourceNameWithoutScope,
					ResourceCategory:         modifiedInfo.ResourceCategory,
				},
				ResourceMutationInfo: api.MutationInfo{
					MutationType: api.MutationTypeAdd,
					Index:        functionIndex,
					Value:        modifiedParsedData[modifiedDocIndex].String(), // new data
				},
				PathMutationMap: make(api.MutationMap),
				Aliases: map[api.ResourceName]struct{}{
					modifiedInfo.ResourceName: {},
				},
				AliasesWithoutScopes: map[api.ResourceName]struct{}{
					modifiedInfo.ResourceNameWithoutScope: {},
				},
			})
			continue
		}

		// Matched resource - record Update or None mutation. The pair's diff is recomputed
		// here rather than carried out of the matching passes, so that only the accepted
		// pairings are held rather than every candidate pairing.
		previousInfo := previousInfos[previousDocIndex]
		diff := diffResourcePair(previousParsedData[previousDocIndex], modifiedParsedData[modifiedDocIndex],
			modifiedInfo.ResourceType, functionIndex, resourceProvider)

		// Alias Tracking - record both old and new names
		mutation := api.ResourceMutation{
			Resource: api.ResourceInfo{
				ResourceType:             modifiedInfo.ResourceType,
				ResourceName:             modifiedInfo.ResourceName,
				ResourceNameWithoutScope: modifiedInfo.ResourceNameWithoutScope,
				ResourceCategory:         modifiedInfo.ResourceCategory,
			},
			ResourceMutationInfo: api.MutationInfo{
				MutationType: api.MutationTypeUpdate, // assume changed
				Index:        functionIndex,
				// no Value at this level
			},
			PathMutationMap:     diff.pathMutationMap,
			ArrayOrders:         diff.arrayOrders,
			ArrayElementAliases: diff.arrayElementAliases,
			Aliases: map[api.ResourceName]struct{}{
				previousInfo.ResourceName: {},
				modifiedInfo.ResourceName: {},
			},
			AliasesWithoutScopes: map[api.ResourceName]struct{}{
				previousInfo.ResourceNameWithoutScope: {},
				modifiedInfo.ResourceNameWithoutScope: {},
			},
		}
		if len(diff.arrayOrders) == 0 {
			mutation.ArrayOrders = nil
		}
		if len(diff.arrayElementAliases) == 0 {
			mutation.ArrayElementAliases = nil
		}
		if len(diff.pathMutationMap) == 0 && len(diff.arrayOrders) == 0 && len(diff.arrayElementAliases) == 0 {
			mutation.ResourceMutationInfo.MutationType = api.MutationTypeNone
		}
		mutations = append(mutations, mutation)
	}

	// Unmatched previous resources are Deletes.
	for previousDocIndex := range previousParsedData {
		if previousMatched[previousDocIndex] {
			continue
		}
		previousInfo := previousInfos[previousDocIndex]
		mutations = append(mutations, api.ResourceMutation{
			Resource: api.ResourceInfo{
				ResourceType:             previousInfo.ResourceType,
				ResourceName:             previousInfo.ResourceName,
				ResourceNameWithoutScope: previousInfo.ResourceNameWithoutScope,
				ResourceCategory:         previousInfo.ResourceCategory,
			},
			ResourceMutationInfo: api.MutationInfo{
				MutationType: api.MutationTypeDelete,
				Index:        functionIndex,
				Value:        previousParsedData[previousDocIndex].String(), // previous data
			},
			PathMutationMap: make(api.MutationMap),
			Aliases: map[api.ResourceName]struct{}{
				previousInfo.ResourceName: {},
			},
			AliasesWithoutScopes: map[api.ResourceName]struct{}{
				previousInfo.ResourceNameWithoutScope: {},
			},
		})
	}

	return mutations, nil
}

// PatchMutations applies a set of mutations to configuration data, effectively "replaying"
// recorded changes onto a YAML document. It's the inverse of ComputeMutations: whereas
// ComputeMutations determines what changed, PatchMutations applies the recorded changes.
//
// In typical usage mutationsPatch is the diff produced by ComputeMutations against a
// different (or earlier) version of the same configuration — e.g., the diff between an
// upstream Unit's old and new revisions, applied to a downstream Unit. Because of that,
// mutationsPatch may reference resource names, alias names, or paths that don't match
// parsedData verbatim; PatchMutations does its own resource lookup (with alias fallback)
// and path resolution.
//
// Three-way merge: pass mutationsToSubtract to subtract another mutation set (typically
// the diff between the merge base and the current target) from mutationsPatch first.
// This is how target-side changes are preserved against the upstream patch (see
// SubtractMutations). Pass nil (or an empty list) to skip subtraction.
//
// Protection: mutationsProtection is the accumulated MutationSources of the data being
// patched (see AddMutations). When Protected is true at the resource or any ancestor path,
// that part of mutationsPatch is filtered out -- the target chose that value locally. The
// default, Protected=false, means the value came from elsewhere and every change is eligible.
// mutationsProtection may be nil.
//
// Algorithm:
//
//  1. Resource matching (per document in parsedData): look up the corresponding patch
//     entry by ResourceTypeAndName, then by the protection entry's aliases (so
//     a renamed resource is still matched to its upstream patch entry).
//
//  2. Resource-level mutation:
//
//     | MutationType     | Action                                           |
//     |------------------|--------------------------------------------------|
//     | Add / Replace    | Replace entire document with the mutation's Value|
//     | Delete           | Set document to nil (filtered on serialization)  |
//     | None             | Skip (no changes)                                |
//     | Update           | Process path-level mutations                     |
//
//  3. Path-level mutation (for Update): sorted by api.SortedMutationMapEntries (numeric
//     segments compared as integers, parents before children), then partitioned so all
//     Deletes run before all non-Deletes. Deletes-first prevents a Delete with positional
//     fallback from clobbering an Add at the same array parent.
//
//     Each path is resolved through ResolveAssociativeSegments, which honors merge keys
//     and only falls back to a positional index when the element at that index has no
//     merge-key field (legacy data) or the index is out of bounds. If the path can't be
//     fully resolved, the operation is skipped — except for Add/Replace, which appends
//     to the parent array (so a new merge-keyed element can be introduced even when its
//     desired index is occupied by a different element). The append-on-clash rule
//     trades position fidelity for data preservation; positional associative arrays
//     such as initContainers will require an additional reorder pass to fully restore
//     source-side ordering.
//
//     Protection filtering: a path or any ancestor with Protected=true in
//     mutationsProtection causes the path to be skipped.
//
//     Apply by type:
//
//     | MutationType     | Action                                                |
//     |------------------|-------------------------------------------------------|
//     | Add / Replace    | Set value at the resolved path (overwrites)           |
//     | Update (scalar)  | If MutationInfo.Patch is set, three-way text merge.   |
//     |                  | Otherwise replace (preserving YAML comments).         |
//     | Update (complex) | Recursive merge with the existing value (preserves    |
//     |                  | nested comments and unset fields).                    |
//     | Delete           | Remove the path from document (no-op if missing)      |
//
//  4. After visiting all existing documents, any unmatched Add/Replace patch entries are
//     parsed and appended as new documents to parsedData. Their per-path mutations are
//     applied to the new document (no subtraction, no protection filtering).
//
// Errors are accumulated and joined; PatchMutations does its best to apply every patch
// it can rather than aborting on the first problem.
//
// PatchMutations also returns a MutationConflictList recording every part of the patch
// that was not applied: SubtractMutations conflicts (forwarded from the subtract step),
// ProtectedPath (resource-level and path-level), and UnresolvedPath (when an
// associative segment couldn't be matched against the target). The conflicts are
// advisory — the returned data already reflects the drops.
// guardResourceMutations projects an annotation table into the shape ResourceMutationIndex
// takes, so resource matching -- including across a rename -- is the same code for both.
// Only the identity fields are carried; the index reads nothing else.
func guardResourceMutations(annotations api.PathAnnotationList) api.ResourceMutationList {
	mutations := make(api.ResourceMutationList, 0, len(annotations))
	for i := range annotations {
		mutations = append(mutations, api.ResourceMutation{
			Resource:             annotations[i].Resource,
			Aliases:              annotations[i].Aliases,
			AliasesWithoutScopes: annotations[i].AliasesWithoutScopes,
		})
	}
	return mutations
}

// GuardFilter is what an operation brings to a patch about guards: the target's annotation
// table, and the clearance the operation carries. Both are needed together -- a table with no
// clearance withholds every guarded write, and a clearance with no table has nothing to clear.
//
// A nil filter, or one whose table holds no annotations, costs nothing: the guard check is
// skipped entirely, which is the state every Unit is in until someone guards something.
type GuardFilter struct {
	Annotations api.PathAnnotationList
	Clearance   api.Clearance
}

// active reports whether there is any guard to consult.
func (g *GuardFilter) active() bool {
	return g != nil && api.HasGuards(g.Annotations)
}

// PatchMutations applies a patch with no guard filtering. Equivalent to PatchMutationsGuarded
// with no filter, and the form every caller that predates guards uses.
func PatchMutations(parsedData gaby.Container, mutationsProtection, mutationsPatch, mutationsToSubtract api.ResourceMutationList, resourceProvider ResourceProvider, options *api.FunctionOptions) (gaby.Container, api.MutationConflictList, error) {
	return PatchMutationsGuarded(parsedData, mutationsProtection, mutationsPatch, mutationsToSubtract, nil, resourceProvider, options)
}

// PatchMutationsGuarded is PatchMutations with the guard filter applied: a path whose guards the
// operation's clearance does not cover is not written, and the withheld change is reported as a
// ConflictReasonGuarded carrying the guard that stopped it.
//
// The guard check sits beside the protection check rather than replacing it. The two say
// different things -- protection says the target claimed a path and gives no reason, a guard
// names the reason and can be cleared by an operation that knows it -- and Protected does not
// migrate onto a guard key until guards carry the traffic.
func PatchMutationsGuarded(parsedData gaby.Container, mutationsProtection, mutationsPatch, mutationsToSubtract api.ResourceMutationList, guards *GuardFilter, resourceProvider ResourceProvider, options *api.FunctionOptions) (gaby.Container, api.MutationConflictList, error) {
	// The protection record is stored, so its keys may name array elements by a position that
	// had no merge key when they were written. The patch is a freshly computed diff and needs
	// no such treatment; the subtrahend is the target's own diff and is freshly computed too.
	mutationsProtection, _ = CanonicalizeStoredMutationPaths(mutationsProtection, parsedData, resourceProvider)

	var conflicts api.MutationConflictList
	if len(mutationsToSubtract) > 0 {
		var subtractConflicts api.MutationConflictList
		mutationsPatch, subtractConflicts = SubtractMutations(resourceProvider, mutationsPatch, mutationsToSubtract)
		conflicts = append(conflicts, subtractConflicts...)
	}
	// Build the protection index with prefer-unprotected dedup: when multiple mutation
	// sources exist for the same resource (e.g., one from clone and one from triggers),
	// prefer the unprotected one so the resource is not incorrectly filtered out.
	// Every index is matched against the resources of this configuration, so that a name that
	// identifies one of them only with its namespace is not matched by another's record.
	documents := ConfigurationResources(parsedData, resourceProvider)
	protectionIdx := api.NewResourceMutationIndex(resourceProvider, mutationsProtection)
	protectionIdx.Counterparts(documents)
	protectionIdx.Choose(func(positions []int) int {
		chosen := positions[0]
		for _, i := range positions[1:] {
			if !mutationsProtection[chosen].ResourceMutationInfo.Protected &&
				mutationsProtection[i].ResourceMutationInfo.Protected {
				continue
			}
			chosen = i
		}
		return chosen
	})

	patchIdx := api.NewResourceMutationIndex(resourceProvider, mutationsPatch)
	patchIdx.Counterparts(documents)
	// The subtrahend is the target's own diff. Subtraction has already removed the patch
	// entries it overlaps; what is still wanted from it is the record of which paths the
	// target claimed, which is how a merge with subtraction on expresses the ownership a
	// merge without it expresses as stored protection.
	subtractIdx := api.NewResourceMutationIndex(resourceProvider, mutationsToSubtract)
	subtractIdx.Counterparts(documents)

	// The annotation table is keyed by resource the same way the mutation lists are, which is
	// what ResourcePathAnnotations was shaped for: one index implementation, one set of rename
	// semantics.
	var guardIdx *api.ResourceMutationIndex
	var guardClearance api.Clearance
	if guards.active() {
		guardIdx = api.NewResourceMutationIndex(resourceProvider, guardResourceMutations(guards.Annotations))
		guardIdx.Counterparts(documents)
		guardClearance = guards.Clearance
	}

	// Track which patch mutations were matched to existing documents.
	// Unmatched Add/Replace mutations need to be appended as new documents.
	matchedPatchIndices := make(map[int]bool)

	var errs []error

	visitor := func(doc *gaby.YamlDoc, _ any, docIndex int, docResourceInfo *api.ResourceInfo) (any, []error) {
		var visitorErrs []error

		// Find the protection entry for this document
		protectionIndex, hasProtection := protectionIdx.Find(*docResourceInfo, nil)

		// Find patch for this document, using the protection entry's aliases as additional aliases
		var protectionAliases map[api.ResourceName]struct{}
		if hasProtection {
			protectionAliases = mutationsProtection[protectionIndex].AliasesWithoutScopes
		}
		mutationPatchIndex, ok := patchIdx.Find(*docResourceInfo, protectionAliases)
		if !ok {
			return nil, nil
		}

		// Filter the patch at the resource level.
		if hasProtection && mutationsProtection[protectionIndex].ResourceMutationInfo.Protected {
			matchedPatchIndices[mutationPatchIndex] = true
			if targetHoldsResourceMutation(doc, &mutationsPatch[mutationPatchIndex]) {
				return nil, nil
			}
			slog.Info("patch filtered", "resource", api.ResourceTypeAndNameFromResourceInfo(resourceProvider, *docResourceInfo))
			protectedMutInfo := mutationsProtection[protectionIndex].ResourceMutationInfo
			conflicts = append(conflicts, api.MutationConflict{
				Reason:   api.ConflictReasonProtectedPath,
				Resource: mutationsPatch[mutationPatchIndex].Resource,
				Source:   mutationsPatch[mutationPatchIndex].ResourceMutationInfo,
				Target:   &protectedMutInfo,
			})
			return nil, nil
		}

		matchedPatchIndices[mutationPatchIndex] = true
		// The guards on this resource, matched the way every resource lookup matches so a
		// rename does not lose them.
		var resourceGuards *api.ResourcePathAnnotations
		if guards.active() {
			if annotationIndex, ok := guardIdx.Find(*docResourceInfo, protectionAliases); ok {
				resourceGuards = &guards.Annotations[annotationIndex]
			}
		}
		pathMutationMap := mutationsPatch[mutationPatchIndex].PathMutationMap
		arrayOrders := mutationsPatch[mutationPatchIndex].ArrayOrders
		arrayElementAliases := mutationsPatch[mutationPatchIndex].ArrayElementAliases
		resourcePatchMutation := &mutationsPatch[mutationPatchIndex].ResourceMutationInfo
		// A guard on the resource as a whole holds the resource: its deletion and its
		// replacement are withheld whole, as every path in it is. A replacement with what the
		// resource already is writes nothing, so there is nothing to withhold.
		if resourcePatchMutation.MutationType == api.MutationTypeDelete ||
			resourcePatchMutation.MutationType == api.MutationTypeReplace {
			if resourceGuards != nil && targetHoldsResourceMutation(doc, &mutationsPatch[mutationPatchIndex]) {
				return nil, nil
			}
			if conflict := resourceGuardConflict(resourceGuards, guardClearance, &mutationsPatch[mutationPatchIndex]); conflict != nil {
				conflicts = append(conflicts, *conflict)
				return nil, nil
			}
		}
		switch resourcePatchMutation.MutationType {
		case api.MutationTypeAdd, api.MutationTypeReplace:
			// Replace at the resource level means there was a delete then an add, so
			// treat it like add.
			valueString := resourcePatchMutation.Value
			valueDoc, err := gaby.ParseYAML([]byte(valueString))
			if err != nil {
				visitorErrs = append(visitorErrs, fmt.Errorf("error parsing value for resource %s: %w",
					api.ResourceTypeAndNameFromResourceInfo(resourceProvider, *docResourceInfo), err))
				parsedData[docIndex] = valueDoc
				break
			}
			// The target already has the resource. Replacing it whole would overwrite what
			// it holds -- a protected path, a guarded one -- without asking, and the merge
			// would record the overwritten paths as its own content, unprotecting them. So
			// where anything is held, the Add becomes what it amounts to here, the diff from
			// the target's document to the patch's, and lands path by path like an Update.
			// That is the case of a range starting before the source had content, where
			// every resource arrives as an Add.
			if resourceHoldsPaths(hasProtection, mutationsProtection, protectionIndex, resourceGuards) {
				diff := diffResourcePair(doc, valueDoc, docResourceInfo.ResourceType, resourcePatchMutation.Index, resourceProvider)
				pathMutationMap, arrayOrders, arrayElementAliases = diff.pathMutationMap, diff.arrayOrders, diff.arrayElementAliases
				break
			}
			parsedData[docIndex] = valueDoc
			// Some paths also could have been modified
		case api.MutationTypeDelete:
			// Mark the document as deleted by setting it to nil
			// The document will be filtered out when serializing the result
			parsedData[docIndex] = nil
			// Shouldn't be any modified paths
			return nil, visitorErrs
		case api.MutationTypeNone:
			// None at the resource level means the resource wasn't modified.
			return nil, nil
		case api.MutationTypeUpdate:
			// Update at the resource level means some paths were modified.
		}

		var pathConflicts api.MutationConflictList
		mergeKeyLookup := MergeKeyLookup(func(path string) ([]string, bool) {
			return resourceProvider.MergeKeysForPath(docResourceInfo.ResourceType, path)
		})
		exclusiveLookup := ExclusiveFieldsLookup(func(path string) (ExclusiveFields, bool) {
			return resourceProvider.ExclusiveFieldsForPath(docResourceInfo.ResourceType, path)
		})
		var subtractedPaths api.MutationMap
		if subtractIndex, ok := subtractIdx.Find(*docResourceInfo, protectionAliases); ok {
			subtractedPaths = mutationsToSubtract[subtractIndex].PathMutationMap
		}
		visitorErrs, pathConflicts = applyPathMutations(doc, pathMutationMap,
			hasProtection, mutationsProtection, protectionIndex, mutationsPatch[mutationPatchIndex].Resource,
			arrayOrders, arrayElementAliases,
			mergeKeyLookup, exclusiveLookup, subtractedPaths,
			resourceGuards, guardClearance,
			visitorErrs)
		conflicts = append(conflicts, pathConflicts...)
		return nil, visitorErrs
	}

	_, visitErr := VisitResourcesFiltered(parsedData, nil, resourceProvider, options, visitor)
	if visitErr != nil {
		errs = append(errs, visitErr)
	}

	// Resources of the patch that matched no document in the target. An Add or a Replace
	// introduces one; anything else has nowhere to land.
	for i := range mutationsPatch {
		if matchedPatchIndices[i] {
			continue
		}
		resourcePatchMutation := &mutationsPatch[i].ResourceMutationInfo

		// A resource the target deleted is a local override like any other: the deletion
		// is recorded in the accumulated mutations with its protection, and Protected=true
		// means the target removed it on purpose. Consult that here as the matched branch
		// does, or an upgrade re-adds what the target deliberately deleted.
		protectionReason := api.ConflictReasonUnresolvedPath
		var protectedMutInfo *api.MutationInfo
		if len(mutationsProtection) > 0 {
			if protectionEntryIndex, found := protectionIdx.Find(mutationsPatch[i].Resource,
				mutationsPatch[i].AliasesWithoutScopes); found &&
				mutationsProtection[protectionEntryIndex].ResourceMutationInfo.Protected {
				info := mutationsProtection[protectionEntryIndex].ResourceMutationInfo
				protectedMutInfo = &info
				protectionReason = api.ConflictReasonProtectedPath
			}
		}

		switch resourcePatchMutation.MutationType {
		case api.MutationTypeNone:
			continue
		case api.MutationTypeDelete:
			// The target does not have the resource the patch removes. Nothing to do,
			// and nothing withheld: both sides agree it is gone.
			continue
		case api.MutationTypeUpdate:
			// The patch changes a resource the target does not have — deleted
			// downstream, or never cloned. The changes have nowhere to land, and
			// dropping them silently loses a whole resource's worth of upstream work.
			// Report the resource and each path it carried.
			conflicts = append(conflicts, api.MutationConflict{
				Reason:   protectionReason,
				Resource: mutationsPatch[i].Resource,
				Source:   *resourcePatchMutation,
				Target:   protectedMutInfo,
			})
			for _, entry := range api.SortedMutationMapEntries(mutationsPatch[i].PathMutationMap) {
				conflicts = append(conflicts, api.MutationConflict{
					Reason:   protectionReason,
					Resource: mutationsPatch[i].Resource,
					Path:     entry.Path,
					Source:   *entry.MutationInfo,
					Target:   protectedMutInfo,
				})
			}
			continue
		case api.MutationTypeAdd, api.MutationTypeReplace:
			// A resource the target does not have can still be guarded: a guard may be
			// written before the thing it is about exists, which is the same rule that lets
			// one cover a path added later. One on the resource as a whole keeps it out, which
			// is how a resource the target deleted stays deleted.
			var resourceGuards *api.ResourcePathAnnotations
			if guardIdx != nil {
				if annotationIndex, ok := guardIdx.Find(mutationsPatch[i].Resource, mutationsPatch[i].AliasesWithoutScopes); ok {
					resourceGuards = &guards.Annotations[annotationIndex]
				}
			}
			if conflict := resourceGuardConflict(resourceGuards, guardClearance, &mutationsPatch[i]); conflict != nil {
				conflicts = append(conflicts, *conflict)
				continue
			}
			if protectedMutInfo != nil {
				// The target deleted this resource and marked the deletion protected.
				slog.Info("patch filtered", "resource",
					api.ResourceTypeAndNameFromResourceInfo(resourceProvider, mutationsPatch[i].Resource))
				conflicts = append(conflicts, api.MutationConflict{
					Reason:   api.ConflictReasonProtectedPath,
					Resource: mutationsPatch[i].Resource,
					Source:   *resourcePatchMutation,
					Target:   protectedMutInfo,
				})
				continue
			}
			valueString := resourcePatchMutation.Value
			valueDoc, err := gaby.ParseYAML([]byte(valueString))
			if err != nil {
				errs = append(errs, fmt.Errorf("error parsing value for unmatched resource %s: %w",
					api.ResourceTypeAndNameFromResourceInfo(resourceProvider, mutationsPatch[i].Resource), err))
				continue
			}
			// A resource recorded from documents that held their comments as keys is added to
			// documents that hold theirs on the nodes with its comments on the nodes too.
			if strings.Contains(valueString, CommentKeyPrefix) && !containerHoldsCommentKeys(parsedData) {
				_ = valueDoc.InjectCommentsFromKeys()
			}
			var pathConflicts api.MutationConflictList
			mergeKeyLookup := MergeKeyLookup(func(path string) ([]string, bool) {
				return resourceProvider.MergeKeysForPath(mutationsPatch[i].Resource.ResourceType, path)
			})
			exclusiveLookup := ExclusiveFieldsLookup(func(path string) (ExclusiveFields, bool) {
				return resourceProvider.ExclusiveFieldsForPath(mutationsPatch[i].Resource.ResourceType, path)
			})
			errs, pathConflicts = applyPathMutations(valueDoc, mutationsPatch[i].PathMutationMap,
				false, nil, 0, mutationsPatch[i].Resource,
				mutationsPatch[i].ArrayOrders, mutationsPatch[i].ArrayElementAliases,
				mergeKeyLookup, exclusiveLookup, nil,
				resourceGuards, guardClearance,
				errs)
			conflicts = append(conflicts, pathConflicts...)
			parsedData = append(parsedData, valueDoc)
		}
	}

	// Drop documents deleted above. A resource-level Delete marks the slot
	// nil (see the visitor) rather than removing it, relying on
	// Container.String() to omit nils on serialization. But PatchMutations
	// also hands this container to callers that iterate it directly without
	// re-serializing — notably the compute-mutations pass the function
	// handler runs after every mutating function. ComputeMutations calls
	// GetResourceInfo on each element, which fails on a nil doc
	// ("apiVersion not found"), so a patch that deletes a resource (e.g.
	// emptying a single-resource Unit via merge) would otherwise blow up the
	// whole update. Compact the nils away so the returned container matches
	// what String() would produce.
	compacted := parsedData[:0]
	for _, doc := range parsedData {
		if doc == nil {
			continue
		}
		compacted = append(compacted, doc)
	}
	parsedData = compacted

	return parsedData, conflicts, errors.Join(errs...)
}

// arrayElementOp is a removal or insertion of a whole element of a positional array,
// deferred by applyPathMutations until the rest of the patch has been applied. remove
// distinguishes the two; value carries the element to insert.
type arrayElementOp struct {
	arrayPath string // resolved path of the array itself
	index     int    // element index within that array
	remove    bool
	value     *gaby.YamlDoc    // insertions only
	path      api.ResolvedPath // insertions only: the original element path, for the fallback
	// recordedLength is, for a removal, the length of the array the patch was computed against,
	// as the removal's anchor recorded it, or -1 when it recorded none.
	recordedLength int
	// found is, for a removal, whether the element at index is the one the anchor names by its
	// content, rather than one its index or context was trusted for.
	found bool
}

// removalAnchor returns what the anchor on a removal's last segment records: the length of the
// array, or -1 when it recorded none, and whether the element at index in the array at arrayPath
// is the one its content pairs name.
func removalAnchor(doc *gaby.YamlDoc, arrayPath string, index int, path api.ResolvedPath) (int, bool) {
	segments := gaby.DotPathToSlice(string(path))
	last := segments[len(segments)-1]
	if !segmentIsAnchor(last) {
		return -1, false
	}
	pairs := strings.TrimPrefix(last, "?")
	if rest, _, found := strings.Cut(pairs, ";@"); found {
		pairs = rest
	}
	keys, values, ok := associativeSegmentPairs(pairs)
	if !ok {
		return -1, false
	}
	contentKeys, contentValues, context := splitAnchorContext(keys, values)
	element := doc.Path(arrayPath + "." + strconv.Itoa(index))
	found := element != nil && len(contentKeys) > 0 && elementMatchesPairs(element, contentKeys, contentValues, nil)
	return context.length, found
}

// arrayElementTarget reports whether resolvedPath addresses a whole element of a positional
// array that already exists in doc — a trailing numeric segment whose parent resolves to a
// sequence. It returns the array's path and the element index. Paths that create a new
// array, or that address a map key, are not array element targets: they are applied in
// place.
//
// unresolvedPath is the path as the patch recorded it. A trailing merge-key segment is not
// an element of a positional array however it resolves: those elements are addressed by
// identity, so their indices don't have to be kept straight, and deferring them would break
// the append fallback in applyPathMutations, which counts on preceding deletes having
// already been applied. A trailing anchor segment is a positional element — the anchor
// names which element it is, but the array still renumbers around it.
func arrayElementTarget(doc *gaby.YamlDoc, resolvedPath string, unresolvedPath api.ResolvedPath) (string, int, bool) {
	unresolvedSegments := gaby.DotPathToSlice(string(unresolvedPath))
	if len(unresolvedSegments) == 0 {
		return "", 0, false
	}
	if last := unresolvedSegments[len(unresolvedSegments)-1]; strings.HasPrefix(last, "?") && !segmentIsAnchor(last) {
		return "", 0, false
	}
	segments := gaby.DotPathToSlice(resolvedPath)
	if len(segments) < 2 {
		return "", 0, false
	}
	index, err := strconv.Atoi(segments[len(segments)-1])
	if err != nil || index < 0 {
		return "", 0, false
	}
	arrayPath := JoinPathSegments(segments[:len(segments)-1])
	arrayDoc := doc.Path(arrayPath)
	if arrayDoc == nil || !arrayDoc.IsArray() {
		return "", 0, false
	}
	return arrayPath, index, true
}

// applyArrayElementOps applies the deferred removals and insertions of whole array
// elements, in the one order in which every recorded index is still valid when it is used:
//
//   - Deeper arrays first. Reshaping an outer array renumbers the elements that contain the
//     inner ones, so the inner arrays have to be done while the outer indices still hold.
//   - Within one array, removals before insertions, removals in descending index order and
//     insertions in ascending index order. Removals carry indices into the array as the
//     patch found it, and removing from the back leaves the lower indices undisturbed;
//     insertions carry indices into the array as it will end up, and by the time each one
//     runs every element before it is already in place.
//
// This is the same order a textual patch applies its hunks in, and it is what lets an
// element removed or inserted upstream land in a downstream copy without disturbing the
// customizations in the elements around it.
func applyArrayElementOps(doc *gaby.YamlDoc, ops []arrayElementOp, errs []error) []error {
	if len(ops) == 0 {
		return errs
	}
	depth := func(op arrayElementOp) int {
		return len(gaby.DotPathToSlice(op.arrayPath))
	}
	slices.SortStableFunc(ops, func(a, b arrayElementOp) int {
		if d := depth(b) - depth(a); d != 0 {
			return d
		}
		if a.arrayPath != b.arrayPath {
			return strings.Compare(a.arrayPath, b.arrayPath)
		}
		if a.remove != b.remove {
			if a.remove {
				return -1
			}
			return 1
		}
		if a.remove {
			return b.index - a.index
		}
		return a.index - b.index
	})
	alreadyApplied := map[string]bool{}
	reshaped := arraysAlreadyReshaped(doc, ops)
	for i, op := range ops {
		if reshaped[op.arrayPath] {
			continue
		}
		elementPath := op.arrayPath + "." + strconv.Itoa(op.index)
		if op.remove {
			if !doc.ExistsP(elementPath) {
				continue
			}
			if err := doc.DeleteP(elementPath); err != nil {
				errs = append(errs, fmt.Errorf("error deleting path %s: %w", elementPath, err))
			}
			continue
		}
		// Skip an array's insertions when the patch has already been applied to it — a
		// re-run of the same merge, a retried resolve, an upgrade whose cursor didn't
		// advance — since an insertion carries no identity beyond its position and would
		// otherwise add its element a second time.
		//
		// The question is asked of the array as a whole, before any of its insertions
		// run, rather than of one element at a time. Content at the index is the only
		// evidence available, and one element of it is weak: the patch's own updates
		// write into the same array, so a change that rewrites a list into repeated
		// tokens — args ["--set=a=1", "--set=b=2"] becoming ["--set", "a=1", "--set",
		// "b=2"] — leaves an update's result sitting where an insertion of the same
		// token is about to go, and the insertion reads as already applied. A patch
		// that has run leaves every one of its insertions in place, so requiring all of
		// them is what tells the two apart.
		if _, decided := alreadyApplied[op.arrayPath]; !decided {
			alreadyApplied[op.arrayPath] = arrayInsertionsAreInPlace(doc, ops[i:], op.arrayPath)
		}
		if alreadyApplied[op.arrayPath] {
			continue
		}
		if err := doc.ArrayInsertP(op.value.YNode(), op.index, op.arrayPath); err != nil {
			// The index is past the end of the array — the target is shorter than the
			// configuration the patch was computed against. Append instead. Appending
			// rather than writing at the recorded index keeps several insertions in
			// their source-side order, since they are applied front to back, and avoids
			// asking the setter for a gap in the array, which it cannot express.
			appended := false
			if arrayNode := doc.Path(op.arrayPath); arrayNode != nil {
				appended = doc.ArrayInsertP(op.value.YNode(), len(arrayNode.Children()), op.arrayPath) == nil
			}
			if !appended {
				// No array to append to: set the element at the recorded path, which
				// creates the array around it.
				if _, setErr := doc.SetDocExpandP(op.value, string(op.path)); setErr != nil {
					errs = append(errs, fmt.Errorf("error inserting value at path %s: %w", op.path, setErr))
				}
			}
		}
	}
	return errs
}

// resourceGuardConflict returns the Guarded conflict for a change to a resource as a whole -- its
// addition, deletion or replacement -- that a guard on the resource as a whole withholds, or nil
// when the clearance covers the resource's own guards.
func resourceGuardConflict(resourceGuards *api.ResourcePathAnnotations, clearance api.Clearance,
	patch *api.ResourceMutation) *api.MutationConflict {
	if resourceGuards == nil {
		return nil
	}
	withheld := clearance.Withheld(resourceGuards.ResourceAnnotations[api.AnnotationKindGuard])
	if len(withheld) == 0 {
		return nil
	}
	first := withheld[0]
	return &api.MutationConflict{
		Reason:   api.ConflictReasonGuarded,
		Resource: patch.Resource,
		Source:   patch.ResourceMutationInfo,
		Guard:    &first,
		Guards:   withheld,
		Details:  api.WithheldGuardDetails(first),
	}
}

// resourceHoldsPaths reports whether anything holds a path of a resource the target has: a
// protected path in its stored record, or a guard on it.
func resourceHoldsPaths(hasProtection bool, mutationsProtection api.ResourceMutationList, protectionIndex int,
	resourceGuards *api.ResourcePathAnnotations) bool {
	if resourceGuards != nil {
		return true
	}
	if !hasProtection {
		return false
	}
	for _, info := range mutationsProtection[protectionIndex].PathMutationMap {
		if info.Protected {
			return true
		}
	}
	return false
}

// SameRecordedValue reports whether two values recorded in mutations are the same value: the same
// text, or text that parses to the same data, comment keys aside. A value is recorded as text
// rendered from the documents it was found in, so its quotes, and whether it is written in flow or
// block style, follow how those documents were written: a plain nginx:2 and a quoted 'nginx:2'
// are the same value.
func SameRecordedValue(a, b string) bool {
	if a == b {
		return true
	}
	docA, err := gaby.ParseYAML([]byte(a))
	if err != nil {
		return false
	}
	docB, err := gaby.ParseYAML([]byte(b))
	if err != nil {
		return false
	}
	return reflect.DeepEqual(StripCommentKeys(docA.Data()), StripCommentKeys(docB.Data()))
}

// targetHoldsPathMutation reports whether a document already holds what one patch entry would
// write at a resolved path: nothing there for a Delete, and otherwise the same value, compared
// the way the diff compares values. A conflict says the source wanted a change it did not get,
// so a write the target already holds is not one, however it would have been withheld.
func targetHoldsPathMutation(doc *gaby.YamlDoc, path string, mutation *api.MutationInfo) bool {
	if doc.NodeCommentPath(path) {
		current, found := doc.CommentP(path)
		if mutation.MutationType == api.MutationTypeDelete {
			// The document's own comment is there, even when empty, while it records a separator.
			return current == "" && !(found && path == docCommentPath)
		}
		text, ok := newPatchComments(doc).text(path, mutation)
		return ok && current == text
	}
	switch mutation.MutationType {
	case api.MutationTypeDelete:
		return !doc.ExistsP(path)
	case api.MutationTypeAdd, api.MutationTypeReplace, api.MutationTypeUpdate:
		current := doc.Path(path)
		if current == nil {
			return false
		}
		value, err := gaby.ParseYAML([]byte(mutation.Value))
		if err != nil {
			return false
		}
		// By value, not by text: a string written with quotes and one written without are the
		// same value, and a guard holding a path should not report a change that writes what
		// the path already has.
		return reflect.DeepEqual(current.Data(), value.Data())
	case api.MutationTypeNone:
		// Writes nothing, which any target already holds.
		return true
	}
	return false
}

// containerHoldsCommentKeys reports whether any of the documents holds its comments as comment
// keys.
func containerHoldsCommentKeys(docs gaby.Container) bool {
	for _, doc := range docs {
		if doc != nil && doc.HoldsCommentKeys() {
			return true
		}
	}
	return false
}

// targetHoldsResourceMutation is targetHoldsPathMutation for a resource's whole patch: the
// document already is what an Add or Replace would make it, or already holds every path an
// Update writes.
func targetHoldsResourceMutation(doc *gaby.YamlDoc, resourceMutation *api.ResourceMutation) bool {
	switch resourceMutation.ResourceMutationInfo.MutationType {
	case api.MutationTypeAdd, api.MutationTypeReplace:
		value, err := gaby.ParseYAML([]byte(resourceMutation.ResourceMutationInfo.Value))
		return err == nil && doc.String() == value.String()
	case api.MutationTypeUpdate, api.MutationTypeNone:
		for path, mutation := range resourceMutation.PathMutationMap {
			resolve := ResolveAssociativeSegments
			if mutation.MutationType == api.MutationTypeAdd {
				resolve = ResolveAssociativeSegmentsForInsertion
			}
			resolvedPath, resolved := resolve(doc, string(path))
			if !resolved || !targetHoldsPathMutation(doc, resolvedPath, &mutation) {
				return false
			}
		}
		return true
	case api.MutationTypeDelete:
		// The document is there, so the target does not hold a deletion of it.
	}
	return false
}

// sameChange reports whether two diffs from the same base made the same change at a path:
// both removed it, or both left it holding the same value.
func sameChange(a, b *api.MutationInfo) bool {
	if a.MutationType == api.MutationTypeDelete || b.MutationType == api.MutationTypeDelete {
		return a.MutationType == b.MutationType
	}
	if a.MutationType == api.MutationTypeNone || b.MutationType == api.MutationTypeNone {
		return false
	}
	return a.Value == b.Value
}

// arraysAlreadyReshaped returns the arrays the patch both removes elements from and inserts
// elements into that already have the shape the patch gives them, before any of its removals
// run: every insertion is at the index it names, and the array is the length the removals
// recorded, less the removals, plus the insertions.
//
// A removal is resolved on its own, before the shape of the array as a whole is known. When the
// patch also inserts an element, an array it has already been applied to is back at the length
// the removal recorded, and when the target edited the element beside the one removed, nothing
// around the removal's index says it has moved: replayed, the removal takes that edited element.
// The insertions in place, at the length the patch leaves, are what say the patch has been
// applied. An array the target shaped differently, by adding or removing elements of its own, is
// not that length, and its operations run. Nor is an array where a removal found the element it
// names by its content: a target that made the same insertion and removed another element has the
// patch's shape by coincidence, and still holds the element the patch removes.
func arraysAlreadyReshaped(doc *gaby.YamlDoc, ops []arrayElementOp) map[string]bool {
	type shape struct {
		removals, insertions int
		recordedLength       int
		inPlace              bool
	}
	shapes := map[string]*shape{}
	for _, op := range ops {
		sh := shapes[op.arrayPath]
		if sh == nil {
			sh = &shape{recordedLength: -2, inPlace: true}
			shapes[op.arrayPath] = sh
		}
		if op.remove {
			sh.removals++
			switch {
			case op.found:
				// The element the removal names is still there, so the patch has not been
				// applied, whatever the array's shape.
				sh.inPlace = false
			case op.recordedLength < 0:
				sh.inPlace = false
			case sh.recordedLength == -2:
				sh.recordedLength = op.recordedLength
			case sh.recordedLength != op.recordedLength:
				sh.inPlace = false
			}
			continue
		}
		sh.insertions++
		existing := doc.Path(op.arrayPath + "." + strconv.Itoa(op.index))
		if existing == nil || !SameRecordedValue(existing.String(), op.value.String()) {
			sh.inPlace = false
		}
	}
	reshaped := map[string]bool{}
	for arrayPath, sh := range shapes {
		if !sh.inPlace || sh.removals == 0 || sh.insertions == 0 {
			continue
		}
		arrayNode := doc.Path(arrayPath)
		if arrayNode != nil && len(arrayNode.Children()) == sh.recordedLength-sh.removals+sh.insertions {
			reshaped[arrayPath] = true
		}
	}
	return reshaped
}

// arrayInsertionsAreInPlace reports whether every element one patch inserts into one array
// already sits where applying the patch puts it. ops must start at that array's first insertion;
// the array's own ops are contiguous, so the scan stops at the first op belonging to another.
// Elements are compared by value: the patch's value is rendered on its own, and the target's is
// written as its document writes it, which for JSON held in a string quotes every string.
//
// An insertion lands at the index it names, or at the end of the array when the array is shorter
// than that, as applyArrayElementOps appends it. So the place to look is where the j-th of k
// insertions landed in an array that now holds them all: its index, or the end of the array as
// it stood before them plus the j insertions ahead of it. Looking only at the recorded index
// misses an element appended to an array the target had shortened, and adds it again.
func arrayInsertionsAreInPlace(doc *gaby.YamlDoc, ops []arrayElementOp, arrayPath string) bool {
	arrayNode := doc.Path(arrayPath)
	if arrayNode == nil {
		return false
	}
	var insertions []arrayElementOp
	for _, op := range ops {
		if op.arrayPath != arrayPath {
			break
		}
		if !op.remove {
			insertions = append(insertions, op)
		}
	}
	lengthBefore := len(arrayNode.Children()) - len(insertions)
	if lengthBefore < 0 {
		return false
	}
	for j, op := range insertions {
		landed := min(op.index, lengthBefore+j)
		existing := doc.Path(arrayPath + "." + strconv.Itoa(landed))
		if existing == nil || !SameRecordedValue(existing.String(), op.value.String()) {
			return false
		}
	}
	return true
}

// exclusiveTouch records that a patch set something inside a union: the path of the object
// holding it, and which member (or the discriminator) it wrote.
//
// The path is kept in both forms. groupPath is resolved against this document, which is what
// reads and edits it; patchGroupPath is the form the patch named it in, which is what the
// target's own mutation records are keyed by and what a conflict has to quote back — the same
// two forms the protection lookup needs, for the same reason.
type exclusiveTouch struct {
	groupPath      string
	patchGroupPath string
	// member is the union member the patch wrote, or "" when it wrote the discriminator.
	member string
	// patchPath and source are the mutation that wrote it, for the conflict that reports
	// the write as withheld.
	patchPath api.ResolvedPath
	source    api.MutationInfo
}

// exclusiveRemovals records what a patch removed inside union members: each Delete, and each
// member as the document held it before the first of them, keyed by the member's resolved path.
// A target that keeps a member against the patch's switch to another keeps it whole: the
// removals are part of the switch, so they are undone with the patch's writes into the other
// member, and reported the same way.
type exclusiveRemovals struct {
	touches []exclusiveTouch
	before  map[string]*gaby.YamlDoc
}

// note records a Delete the patch is about to apply inside a member.
func (r *exclusiveRemovals) note(doc *gaby.YamlDoc, touch exclusiveTouch) {
	r.touches = append(r.touches, touch)
	memberPath := touch.groupPath + "." + touch.member
	if _, seen := r.before[memberPath]; seen {
		return
	}
	if r.before == nil {
		r.before = map[string]*gaby.YamlDoc{}
	}
	if current := doc.Path(memberPath); current != nil {
		r.before[memberPath] = current.DeepCopy()
	}
}

// restore puts back a member the target keeps as it was before the patch removed anything from
// it, and reports each removal as withheld.
func (r *exclusiveRemovals) restore(group *gaby.YamlDoc, groupPath, member string,
	resource api.ResourceInfo) api.MutationConflictList {
	before := r.before[groupPath+"."+member]
	if before == nil {
		return nil
	}
	if _, err := group.SetDocP(before, member); err != nil {
		slog.Info("error restoring exclusive field", "path", groupPath, "member", member, "error", err)
		return nil
	}
	return withheldWriteConflicts(r.touches, groupPath, member, resource)
}

// findExclusiveTouch reports whether a path writes into a union, and which part of it. Every
// prefix of the path is a candidate for the object holding the union, so a write anywhere
// under a member — `volumes.0.configMap.name`, not just `volumes.0.configMap` — counts as
// setting that member.
//
// patchPath is the path as the patch named it and resolvedPath is the same path resolved
// against this document; resolution maps segment to segment, so a prefix of one is the same
// prefix of the other.
func findExclusiveTouch(patchPath api.ResolvedPath, resolvedPath string, lookup ExclusiveFieldsLookup) (exclusiveTouch, bool) {
	if lookup == nil {
		return exclusiveTouch{}, false
	}
	segments := gaby.DotPathToSlice(resolvedPath)
	patchSegments := gaby.DotPathToSlice(string(patchPath))
	if len(patchSegments) != len(segments) {
		// Resolution changed the shape of the path, so the two forms cannot be lined up.
		// Fall back to the resolved form for both; the ownership lookup below has a
		// resolved-form fallback of its own.
		patchSegments = segments
	}
	// The last segment cannot be the object holding the union: something has to be written
	// inside it for there to be a member.
	for i := 0; i < len(segments)-1; i++ {
		groupPath := strings.Join(segments[:i+1], ".")
		fields, ok := lookup(groupPath)
		if !ok {
			continue
		}
		touch := exclusiveTouch{
			groupPath:      groupPath,
			patchGroupPath: strings.Join(patchSegments[:i+1], "."),
		}
		next := segments[i+1]
		if fields.IsMember(next) {
			touch.member = next
			return touch, true
		}
		if fields.Discriminator != "" && next == fields.Discriminator {
			return touch, true
		}
	}
	return exclusiveTouch{}, false
}

// pathOwnership answers whether the target has claimed a path as its own — a stored
// Protected=true on it or an ancestor, or, when subtraction is in play, a mutation of its
// own at it or an ancestor. Every form of the path is consulted for the same reason the
// protection filter consults them: the target's records name a path the way the diff produced
// it, while the path in hand has been resolved against this document, and an element of a list
// with no merge key is named by two different contents on the two sides (see positionalForm).
type pathOwnership func(canonicalPath, resolvedPath string) bool

// clearExclusiveSiblings settles a union the patch wrote into, so that at most one member is
// left standing.
//
// Setting one member of a union has to clear the others; Kubernetes spells this
// patchStrategy:"retainKeys". A field-level merge does not do it on its own — the addition of
// the new member applies, the removal of the old one is withheld against the target's
// ownership of it or subtracted as one of the target's own differences, and the result is a
// volume with two sources or a Recreate strategy that still carries rollingUpdate. Neither
// will apply.
//
// Which member survives follows the ownership rules the rest of the engine runs on rather
// than overriding them:
//
//   - If the target owns another member — it chose that volume source, and the choice is
//     recorded at the member itself, or a guard holds something under it (see ownedMember) —
//     the patch's member is withheld and reported as ExclusiveWithheld, and so is anything the
//     patch removed from the member the target keeps, which is put back as it was. That is an
//     ordinary conflict: the source wanted a change and did not get it, and applying it later
//     performs the switch, because replayed on its own there is no ownership left to withhold it.
//   - Otherwise the patch's member stands and the others are cleared, reported as
//     ExclusiveCleared with the removed value.
//
// Where the union has a discriminator the *document* decides: whatever `type` reads after the
// merge, only the member it permits may remain. Ownership does not enter into it, because
// there is no arrangement that keeps both — and ownership of the discriminator itself has
// already had its say through the ordinary protection filter, which is what decides whether
// the patch's `type` change applied at all.
func clearExclusiveSiblings(doc *gaby.YamlDoc, touches []exclusiveTouch, removals *exclusiveRemovals,
	resource api.ResourceInfo, lookup ExclusiveFieldsLookup, targetOwns pathOwnership) api.MutationConflictList {
	if len(touches) == 0 || lookup == nil {
		return nil
	}
	var conflicts api.MutationConflictList
	// One decision per union, however many paths the patch wrote inside it.
	seen := map[string]struct{}{}
	for _, touch := range touches {
		if _, done := seen[touch.groupPath]; done {
			continue
		}
		seen[touch.groupPath] = struct{}{}

		fields, ok := lookup(touch.groupPath)
		if !ok {
			continue
		}
		group := doc.Path(touch.groupPath)
		if group == nil {
			continue
		}

		// Which member the document is left saying it is.
		keep := touch.member
		withheld := ""
		if fields.Discriminator != "" {
			discriminator := group.S(fields.Discriminator)
			if discriminator == nil {
				// Nothing says which member is valid, so nothing can be ruled out.
				continue
			}
			keep = fields.AllowedMember[fmt.Sprintf("%v", discriminator.Data())]
		} else if owned := ownedMember(group, fields, touch, targetOwns); owned != "" && owned != touch.member {
			// The target chose a different member. Its choice stands, and what the
			// patch wrote is what goes.
			keep, withheld = owned, touch.member
			conflicts = append(conflicts, removals.restore(group, touch.groupPath, keep, resource)...)
		}

		for _, member := range fields.Members {
			if member == keep {
				continue
			}
			present := group.S(member)
			if present == nil {
				continue
			}
			removed := api.MutationInfo{
				MutationType: api.MutationTypeDelete,
				Index:        touch.source.Index,
				Value:        present.String(),
			}
			if err := group.Delete(member); err != nil {
				slog.Info("error clearing exclusive field", "path", touch.groupPath,
					"member", member, "error", err)
				continue
			}
			if member == withheld {
				// The patch's own writes were undone, so each of them is reported as
				// the change it is: one the source wanted and did not get. Applying
				// them later performs the switch.
				conflicts = append(conflicts, withheldWriteConflicts(touches, touch.groupPath, member, resource)...)
				continue
			}
			conflicts = append(conflicts, api.MutationConflict{
				Reason:   api.ConflictReasonExclusiveCleared,
				Resource: resource,
				Path:     api.ResolvedPath(touch.patchGroupPath + "." + member),
				Source:   touch.source,
				Target:   &removed,
			})
		}
	}
	return conflicts
}

// withheldWriteConflicts reports every path the patch wrote into a member that was then
// withheld, one conflict per write, so the report says which changes did not land rather
// than only which member did not.
func withheldWriteConflicts(touches []exclusiveTouch, groupPath, member string,
	resource api.ResourceInfo) api.MutationConflictList {
	var conflicts api.MutationConflictList
	for _, touch := range touches {
		if touch.groupPath != groupPath || touch.member != member {
			continue
		}
		conflicts = append(conflicts, api.MutationConflict{
			Reason:   api.ConflictReasonExclusiveWithheld,
			Resource: resource,
			Path:     touch.patchPath,
			Source:   touch.source,
		})
	}
	return conflicts
}

// ownedMember returns the member of a union that the target claimed as its own, or "".
//
// The claim has to be on the member itself, not on something under it. A target that switched
// its volume from a configMap to an emptyDir has a record at the emptyDir; a target that only
// tuned a field inside the member it inherited has one further down, and tuning a knob is not
// choosing the source. A guard is the exception: one under the member holds it, because clearing
// the member would remove the guarded value (see targetOwns in applyPathMutations).
func ownedMember(group *gaby.YamlDoc, fields ExclusiveFields, touch exclusiveTouch,
	targetOwns pathOwnership) string {
	if targetOwns == nil {
		return ""
	}
	for _, member := range fields.Members {
		if member == touch.member || group.S(member) == nil {
			continue
		}
		memberPath := touch.patchGroupPath + "." + member
		if targetOwns(string(CanonicalMutationPath(api.ResolvedPath(memberPath))),
			touch.groupPath+"."+member) {
			return member
		}
	}
	return ""
}

// expandCoarsePatchEntries breaks a patch entry that covers a whole subtree into the leaves
// it actually changes, when the target protects something inside that subtree.
//
// Protection is found by walking up from the patch's path to the closest ancestor that has
// an entry, so a coarse entry is matched by a coarse one and the finer ones underneath never
// get a say: protecting `spec.tls.secretName` does nothing when the source recorded a single
// Update of `spec.tls`, because the filter stops at `spec.tls` and writes the whole block.
// Splitting the entry first is what gives each leaf its own decision.
//
// The split is a sub-diff of the entry's value against what the target has at that path, not
// a walk of the value alone, because a coarse Update *replaces* a subtree while a set of leaf
// Updates merges into it. Diffing recovers the removals the coarse form would have performed,
// so splitting changes which paths are filtered and nothing else.
//
// A Delete splits the same way, against nothing: the leaves are what the target currently holds
// under the path, each a Delete of its own. Left whole, a coarse Delete writes straight past
// every protected path beneath it -- protection is matched by walking up to the closest entry,
// and the entry it finds is the mapping, which nothing claimed. For a mapping, the
// DeleteShadowed that SubtractMutations emits does not cover this: subtraction is off on the
// path where stored protection is doing the preserving. A leaf that is itself a mapping with
// something held under it splits again, so a protected key survives however deep below the
// Delete it sits.
//
// The Delete of a list, or of an element of one, is the exception, and never splits: see
// deleteListWhole.
//
// It only runs where it can matter: the target has a protected path strictly below the entry
// and holds a mapping there.
//
// The order of each merge-keyed list in what it splits is recorded in splitOrders, since the
// leaves are applied in path order, which sorts a list's elements by merge key.
func expandCoarsePatchEntries(doc *gaby.YamlDoc, entries []api.MutationMapEntry,
	canonicalProtection, storedProtection api.MutationMap,
	resourceGuards *api.ResourcePathAnnotations, clearance api.Clearance,
	mergeKeyLookup MergeKeyLookup, resource api.ResourceInfo, digests elementDigests,
	splitOrders api.ArrayOrderMap) ([]api.MutationMapEntry, api.MutationConflictList) {
	expanded := make([]api.MutationMapEntry, 0, len(entries))
	var conflicts api.MutationConflictList
	for _, entry := range entries {
		if keep, listConflicts, isList := deleteListWhole(doc, entry, canonicalProtection,
			storedProtection, resourceGuards, clearance, resource, digests); isList {
			if keep {
				expanded = append(expanded, entry)
			}
			conflicts = append(conflicts, listConflicts...)
			continue
		}
		if conflict := guardedElementAdd(doc, entry, resourceGuards, clearance, resource, digests); conflict != nil {
			conflicts = append(conflicts, *conflict)
			continue
		}
		leaves := coarseEntryLeaves(doc, entry, canonicalProtection, storedProtection,
			resourceGuards, clearance, mergeKeyLookup, digests, splitOrders)
		if leaves == nil {
			expanded = append(expanded, entry)
			continue
		}
		for _, leaf := range leaves {
			// Every leaf of a sub-diff of two mappings is strictly below the entry, which is
			// what bounds the recursion; anything else is kept as it is rather than trusted.
			if !strings.HasPrefix(string(leaf.Path), string(entry.Path)+".") {
				expanded = append(expanded, leaf)
				continue
			}
			// A Delete's leaves are what the target holds, and what only the target added is
			// not the source's to remove.
			if entry.MutationInfo.MutationType == api.MutationTypeDelete && !recordedRemoves(entry.MutationInfo.Value,
				string(entry.Path), gaby.DotPathToSlice(strings.TrimPrefix(string(CanonicalMutationPath(leaf.Path)),
					string(CanonicalMutationPath(entry.Path))+"."))) {
				continue
			}
			deeper, deeperConflicts := expandCoarsePatchEntries(doc, []api.MutationMapEntry{leaf},
				canonicalProtection, storedProtection, resourceGuards, clearance, mergeKeyLookup, resource, digests,
				splitOrders)
			expanded = append(expanded, deeper...)
			conflicts = append(conflicts, deeperConflicts...)
		}
	}
	return expanded, conflicts
}

// deleteListWhole decides the Delete of a list, or of an element of one, that the target holds
// something under, which a mapping's Delete would split into leaves. An element without its
// unclaimed fields is not a smaller element but a malformed one -- an env var with no name, a
// container with no image, an ExternalSecret data entry with nothing in it, which the
// controller rejects and stops syncing the whole secret over -- and it is what the list's
// consumer reads, and a list cut down to the elements holding something is made of them. So
// the list or element goes or stays whole:
//
//   - A protected path under it does not keep it. The source removed it, and a target's
//     override of one of its fields has nowhere to live once it is gone; each one is
//     reported as DeleteShadowed, as SubtractMutations reports the target edits a Delete
//     displaces. Protecting the element itself is how a target keeps one the source removes,
//     and that is decided by the patch loop, which finds it walking up from the Delete's path.
//   - A guard under it that the operation is not cleared for does keep it: the guard says the
//     value may not be changed without clearance, and taking it away changes it. The Delete is
//     withheld whole and reported as Guarded.
//
// isList is false for anything but the Delete of a list or a list element; keep says whether
// the Delete is to be applied.
func deleteListWhole(doc *gaby.YamlDoc, entry api.MutationMapEntry,
	canonicalProtection, storedProtection api.MutationMap,
	resourceGuards *api.ResourcePathAnnotations, clearance api.Clearance,
	resource api.ResourceInfo, digests elementDigests) (keep bool, conflicts api.MutationConflictList, isList bool) {
	if entry.MutationInfo.MutationType != api.MutationTypeDelete {
		return false, nil, false
	}
	resolvedPath, resolved := resolveAssociativeSegments(doc, string(entry.Path), false, nil, digests, nil)
	if !resolved {
		return false, nil, false
	}
	if target := doc.Path(resolvedPath); !(target != nil && target.IsArray()) && !isListElement(doc, resolvedPath) {
		return false, nil, false
	}
	canonicalPath := CanonicalMutationPath(entry.Path)
	positionalPath := api.ResolvedPath(positionalForm(string(canonicalPath), resolvedPath))

	// Held at the element or above it: the patch loop withholds the Delete and says why, and
	// nothing under it is displaced.
	for _, path := range []api.ResolvedPath{canonicalPath, positionalPath} {
		if _, info, found := api.FindAncestorPath(canonicalProtection, path); found && info.Protected {
			return true, nil, true
		}
	}
	if _, info, found := api.FindAncestorPath(storedProtection, api.ResolvedPath(resolvedPath)); found && info.Protected {
		return true, nil, true
	}
	if resourceGuards != nil {
		if admitted, _ := clearance.Admits(guardsAt(resourceGuards, canonicalPath, positionalPath)); !admitted {
			return true, nil, true
		}
	}

	// A guard on an element only the target has does not hold the Delete, which keeps it.
	removed := func(guarded api.ResolvedPath) bool {
		return recordedRemoves(entry.MutationInfo.Value, string(entry.Path),
			gaby.DotPathToSlice(strings.TrimPrefix(string(CanonicalMutationPath(guarded)), string(canonicalPath)+".")))
	}
	guardedPath, withheld, found := withheldGuardBelow(resourceGuards, clearance, canonicalPath, removed)
	if !found {
		guardedPath, withheld, found = withheldGuardBelow(resourceGuards, clearance, positionalPath, nil)
	}
	if found {
		slog.Debug("list delete guarded", "path", string(entry.Path),
			"guardedPath", string(guardedPath), "guard", withheld.Key)
		withheldCopy := withheld
		return false, api.MutationConflictList{{
			Reason:   api.ConflictReasonGuarded,
			Resource: resource,
			Path:     entry.Path,
			Source:   *entry.MutationInfo,
			Guard:    &withheldCopy,
			Guards:   clearance.Withheld(resourceGuards.GuardsForPath(guardedPath)),
			Details:  api.WithheldGuardDetails(withheld),
		}}, true
	}

	// The stored record keys a path by merge key, by content, or by position, so walking the
	// stored entries and matching each in every form finds every one exactly once.
	canonicalPrefix := string(canonicalPath) + "."
	positionalPrefix := string(positionalPath) + "."
	resolvedPrefix := resolvedPath + "."
	for _, protected := range api.SortedMutationMapEntries(storedProtection) {
		// A field the target removed and protected is not displaced by removing what held it.
		if !protected.MutationInfo.Protected || protected.MutationInfo.MutationType == api.MutationTypeDelete {
			continue
		}
		storedCanonical := string(CanonicalMutationPath(protected.Path))
		storedPositional, _ := resolveStoredAnchors(doc, storedCanonical, digests)
		if !strings.HasPrefix(storedCanonical, canonicalPrefix) &&
			!strings.HasPrefix(storedPositional, positionalPrefix) &&
			!strings.HasPrefix(string(protected.Path), resolvedPrefix) {
			continue
		}
		// An element only the target has is kept by the Delete, and so is what it protects there.
		if strings.HasPrefix(storedCanonical, canonicalPrefix) && !recordedRemoves(entry.MutationInfo.Value,
			string(entry.Path), gaby.DotPathToSlice(strings.TrimPrefix(storedCanonical, canonicalPrefix))) {
			continue
		}
		displaced := *protected.MutationInfo
		conflicts = append(conflicts, api.MutationConflict{
			Reason:   api.ConflictReasonDeleteShadowed,
			Resource: resource,
			Path:     protected.Path,
			Source:   *entry.MutationInfo,
			Target:   &displaced,
		})
	}
	return true, conflicts, true
}

// guardedElementAdd returns the conflict for a write that cannot be split into leaves, when it
// would change what a guarded path under it holds and the operation is not cleared for the guard:
// the Add of a list element the target does not have, or a write of a whole list. It is withheld
// whole, as deleteListWhole keeps a list whole, since an element without the guarded field would
// be malformed. It returns nil for one guarded at its own path or above, which the patch loop
// withholds.
//
// An element of a list with no merge key is named by position, so a guard on one that does not
// exist yet holds an element added at that position past the end of the target's list. One
// inserted ahead of an existing element is not what a guard at its position is about.
func guardedElementAdd(doc *gaby.YamlDoc, entry api.MutationMapEntry,
	resourceGuards *api.ResourcePathAnnotations, clearance api.Clearance,
	resource api.ResourceInfo, digests elementDigests) *api.MutationConflict {
	mutationType := entry.MutationInfo.MutationType
	if resourceGuards == nil || mutationType == api.MutationTypeDelete || mutationType == api.MutationTypeNone {
		return nil
	}
	isAdd := mutationType == api.MutationTypeAdd
	resolvedPath, resolved := resolveAssociativeSegments(doc, string(entry.Path), isAdd, nil, digests, nil)
	canonicalPath := CanonicalMutationPath(entry.Path)
	positionalPath := api.ResolvedPath(positionalForm(string(canonicalPath), resolvedPath))
	if !guardsBelow(resourceGuards, clearance, positionalPath) {
		return nil
	}
	if admitted, _ := clearance.Admits(guardsAt(resourceGuards, canonicalPath, positionalPath)); !admitted {
		return nil
	}
	value, err := gaby.ParseYAML([]byte(entry.MutationInfo.Value))
	if err != nil {
		return nil
	}
	var target *gaby.YamlDoc
	if resolved {
		target = doc.Path(resolvedPath)
	}
	if isAdd && pathNamesListElement(string(entry.Path)) {
		// An element the target has splits into its leaves, or is one this goes in ahead of.
		if target != nil {
			return nil
		}
	} else if !value.IsArray() {
		return nil
	}

	at := func(node *gaby.YamlDoc, relative string) *gaby.YamlDoc {
		if node == nil {
			return nil
		}
		path, found := ResolveAssociativeSegments(node, relative)
		if !found {
			return nil
		}
		return node.Path(path)
	}
	changes := func(guarded api.ResolvedPath) bool {
		relative := strings.TrimPrefix(string(guarded), string(positionalPath)+".")
		// The table holds a key that names an element by content in its positional form too.
		if hasAnchorSegment(relative) {
			return false
		}
		before, after := at(target, relative), at(value, relative)
		if before == nil || after == nil {
			return before != after
		}
		return !reflect.DeepEqual(before.Data(), after.Data())
	}
	guardedPath, withheld, found := withheldGuardBelow(resourceGuards, clearance, positionalPath, changes)
	if !found {
		return nil
	}
	return &api.MutationConflict{
		Reason:   api.ConflictReasonGuarded,
		Resource: resource,
		Path:     entry.Path,
		Source:   *entry.MutationInfo,
		Guard:    &withheld,
		Guards:   clearance.Withheld(resourceGuards.GuardsForPath(guardedPath)),
		Details:  api.WithheldGuardDetails(withheld),
	}
}

// removeRecordedEntries removes from target, a map or a list a patch deletes, the entries the
// Delete recorded: the keys of a map, recursively, and the elements of a list with a merge key,
// by merge key. An empty map or list removes nothing, since what is in it now is the target's own.
// It reports whether it could, so that the caller removes the rest whole: a scalar, a list with no
// merge key, or a value whose shape the target has changed.
//
// A Delete of a whole map or keyed list is the mirror of an addition of one, which is recorded
// one key or element at a time (see recordAddedSubtree) so that it merges into what a target
// already has there. Removed whole, it would take what the target added with it: a base removing
// its only volume, or a revert of the change that added it, would delete a variant's own volumes
// too. The Delete records what it removed, so the removal is made entry by entry when it is
// applied, which keeps patches already stored working the same way. A key or element the target
// changed is still removed, as a Delete of it alone would remove it.
//
// lookupPath is the path the merge keys of an array at target are looked up by.
func removeRecordedEntries(target, recorded *yaml.Node, lookupPath string, mergeKeyLookup MergeKeyLookup) bool {
	target, recorded = unwrapDocumentNode(target), unwrapDocumentNode(recorded)
	if target == nil || recorded == nil || target.Kind != recorded.Kind {
		return false
	}
	switch recorded.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(recorded.Content); i += 2 {
			key := recorded.Content[i].Value
			for j := 0; j+1 < len(target.Content); j += 2 {
				if target.Content[j].Value != key {
					continue
				}
				value := target.Content[j+1]
				if !removeRecordedEntries(value, recorded.Content[i+1], lookupPath+"."+EscapeDotsInPathSegment(key),
					mergeKeyLookup) || isEmptyContainerNode(value) {
					target.Content = slices.Delete(target.Content, j, j+2)
				}
				break
			}
		}
		return true
	case yaml.SequenceNode:
		if len(recorded.Content) == 0 {
			// Every element is the target's own.
			return true
		}
		if mergeKeyLookup == nil {
			return false
		}
		mergeKeys, _ := mergeKeyLookup(lookupPath)
		if len(mergeKeys) == 0 {
			return false
		}
		removed := map[string]bool{}
		for _, element := range recorded.Content {
			values, ok := mergeKeyValuesFromNode(element, mergeKeys)
			if !ok {
				return false
			}
			removed[MergeKeyIdentity(values)] = true
		}
		target.Content = slices.DeleteFunc(target.Content, func(element *yaml.Node) bool {
			values, ok := mergeKeyValuesFromNode(element, mergeKeys)
			return ok && removed[MergeKeyIdentity(values)]
		})
		return true
	}
	return false
}

// recordedRemoves reports whether a Delete that recorded deleted as the value it removed takes
// the path below it, given by its segments relative to the Delete's path, in canonical form. It
// is removeRecordedEntries's rule read for one path: a key the record has, an element of a keyed
// list the record has, or anything below what the record removes whole. A key or element only the
// target has is kept. The Delete of a list element, at deletePath, takes everything in it.
func recordedRemoves(deleted string, deletePath string, relative []string) bool {
	if deleted == "" || len(relative) == 0 || pathNamesListElement(deletePath) {
		return true
	}
	recorded, err := gaby.ParseYAML([]byte(deleted))
	if err != nil {
		return true
	}
	return recordedNodeRemoves(recorded.YNode(), relative)
}

// pathNamesListElement reports whether a mutation path ends in a segment naming a list element: an
// associative segment, an anchor or an index. A map key that looks like an index is taken for one,
// which only means its Delete removes it whole.
func pathNamesListElement(path string) bool {
	segments := gaby.DotPathToSlice(path)
	if len(segments) == 0 {
		return false
	}
	last := segments[len(segments)-1]
	if strings.HasPrefix(last, "?") {
		return true
	}
	_, err := strconv.Atoi(last)
	return err == nil
}

func recordedNodeRemoves(recorded *yaml.Node, relative []string) bool {
	recorded = unwrapDocumentNode(recorded)
	if len(relative) == 0 || recorded == nil {
		return true
	}
	segment := relative[0]
	switch recorded.Kind {
	case yaml.MappingNode:
		key := strings.ReplaceAll(segment, "~1", ".")
		for i := 0; i+1 < len(recorded.Content); i += 2 {
			if recorded.Content[i].Value == key {
				return recordedNodeRemoves(recorded.Content[i+1], relative[1:])
			}
		}
		return false
	case yaml.SequenceNode:
		if len(recorded.Content) == 0 {
			return false
		}
		if !strings.HasPrefix(segment, "?") || segmentIsAnchor(segment) {
			return true
		}
		pairs, _, _ := strings.Cut(strings.TrimPrefix(segment, "?"), ";@")
		keys, values, ok := associativeSegmentPairs(pairs)
		if !ok {
			return true
		}
		for _, element := range recorded.Content {
			elementValues, keyed := mergeKeyValuesFromNode(element, keys)
			if !keyed || slices.Equal(elementValues, values) {
				return true
			}
		}
		return false
	}
	return true
}

// unwrapDocumentNode returns the content of a document node, or the node itself.
func unwrapDocumentNode(node *yaml.Node) *yaml.Node {
	if node != nil && node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
		return node.Content[0]
	}
	return node
}

// isEmptyContainerNode reports whether a node is a map or a list with nothing in it.
func isEmptyContainerNode(node *yaml.Node) bool {
	node = unwrapDocumentNode(node)
	return node != nil && (node.Kind == yaml.MappingNode || node.Kind == yaml.SequenceNode) && len(node.Content) == 0
}

// isNullNode reports whether a node is a null, written or empty.
func isNullNode(node *yaml.Node) bool {
	node = unwrapDocumentNode(node)
	return node != nil && node.Kind == yaml.ScalarNode && node.Tag == yaml.NodeTagNull
}

// holdsNothing reports whether a document is an empty map or a null: a value something can be
// added to as if it were absent. A Helm chart renders "annotations: {}" or "tolerations: null"
// whether or not it sets anything.
func holdsNothing(doc *gaby.YamlDoc) bool {
	if doc == nil {
		return true
	}
	node := unwrapDocumentNode(doc.YNode())
	return isNullNode(node) || (node != nil && node.Kind == yaml.MappingNode && len(node.Content) == 0)
}

// isContainerNode reports whether a node is a map or a list.
func isContainerNode(node *yaml.Node) bool {
	node = unwrapDocumentNode(node)
	return node != nil && (node.Kind == yaml.MappingNode || node.Kind == yaml.SequenceNode)
}

// sameContainerKind reports whether two nodes are both maps or both lists, so one can be merged
// into the other.
func sameContainerKind(a, b *yaml.Node) bool {
	return isContainerNode(a) && isContainerNode(b) && unwrapDocumentNode(a).Kind == unwrapDocumentNode(b).Kind
}

// valueHoldsChildren reports whether a recorded value is a map or a list, which paths beneath it
// can be in.
func valueHoldsChildren(value string) bool {
	doc, err := gaby.ParseYAML([]byte(value))
	return err == nil && doc != nil && isContainerNode(doc.YNode())
}

// isListElement reports whether a resolved path names an element of a list in the document.
func isListElement(doc *gaby.YamlDoc, resolvedPath string) bool {
	segments := gaby.DotPathToSlice(resolvedPath)
	if len(segments) < 2 {
		return false
	}
	if index, err := strconv.Atoi(segments[len(segments)-1]); err != nil || index < 0 {
		return false
	}
	list := doc.Path(JoinPathSegments(segments[:len(segments)-1]))
	return list != nil && list.IsArray()
}

// coarseEntryLeaves returns the per-leaf entries an entry breaks into, or nil to leave it
// whole, and records the order of the merge-keyed lists in it in splitOrders.
func coarseEntryLeaves(doc *gaby.YamlDoc, entry api.MutationMapEntry,
	canonicalProtection, storedProtection api.MutationMap,
	resourceGuards *api.ResourcePathAnnotations, clearance api.Clearance,
	mergeKeyLookup MergeKeyLookup, digests elementDigests, splitOrders api.ArrayOrderMap) []api.MutationMapEntry {
	resolvedPath, resolved := resolveAssociativeSegments(doc, string(entry.Path), false, nil, digests, nil)
	if !resolved {
		return nil
	}
	// The Add of an element named by position goes in ahead of the element there, which is not
	// the one it writes, so there is nothing to split it against.
	if segments := gaby.DotPathToSlice(string(entry.Path)); entry.MutationInfo.MutationType == api.MutationTypeAdd &&
		isListElement(doc, resolvedPath) {
		if last := segments[len(segments)-1]; !strings.HasPrefix(last, "?") || segmentIsAnchor(last) {
			return nil
		}
	}
	canonicalPath := CanonicalMutationPath(entry.Path)
	positionalPath := api.ResolvedPath(positionalForm(string(canonicalPath), resolvedPath))
	if !protectsBelow(canonicalProtection, canonicalPath) &&
		!protectsBelow(canonicalProtection, positionalPath) &&
		!protectsBelow(storedProtection, api.ResolvedPath(resolvedPath)) &&
		!guardsBelow(resourceGuards, clearance, canonicalPath) &&
		!guardsBelow(resourceGuards, clearance, positionalPath) {
		return nil
	}
	// A null holds nothing, as an empty map does, and splits the same way: the diff against it
	// records each key of the value as an addition.
	target := doc.Path(resolvedPath)
	if !isMappingDoc(target) && (target == nil || !isNullNode(target.YNode())) {
		return nil
	}

	// What the entry wants left at the path. An Update or Add carries the subtree it means to
	// put there; a Delete means an empty one, so its leaves come from diffing the target
	// against nothing.
	var value *gaby.YamlDoc
	if entry.MutationInfo.MutationType == api.MutationTypeDelete {
		value = emptyMapping()
	} else {
		var err error
		value, err = gaby.ParseYAML([]byte(entry.MutationInfo.Value))
		if err != nil || !isMappingDoc(value) {
			return nil
		}
	}

	subMap := api.MutationMap{}
	ComputeMutationsForDocs(string(entry.Path), target, value, entry.MutationInfo.Index,
		subMap, mergeKeyLookup, splitOrders, nil)
	if len(subMap) == 0 {
		return nil
	}
	leaves := make([]api.MutationMapEntry, 0, len(subMap))
	for _, leaf := range api.SortedMutationMapEntries(subMap) {
		// The sub-diff describes what changes; the provenance stays the original entry's,
		// so a leaf is attributed to the mutation that produced the subtree.
		leaf.MutationInfo.Index = entry.MutationInfo.Index
		leaf.MutationInfo.Protected = entry.MutationInfo.Protected
		leaves = append(leaves, leaf)
	}
	return leaves
}

// guardsBelow reports whether a path strictly below the given one holds a guard this
// operation's clearance does not cover. Only a withheld guard counts: one the operation is
// cleared for stops nothing, and splitting for it would replace a mapping's removal with the
// removal of each of its keys, which is not the same edit.
//
// It exists because GuardsForPath walks upward -- a guard is inherited by what sits under it --
// so the guards on a coarse entry's own path say nothing about the descendants it would erase.
func guardsBelow(resourceGuards *api.ResourcePathAnnotations, clearance api.Clearance,
	path api.ResolvedPath) bool {
	_, _, found := withheldGuardBelow(resourceGuards, clearance, path, nil)
	return found
}

// withheldGuardBelow is guardsBelow, also saying which path and guard it found, the first in
// path order so the one reported does not vary from run to run. consider, if non-nil, says which
// guarded paths count.
func withheldGuardBelow(resourceGuards *api.ResourcePathAnnotations, clearance api.Clearance,
	path api.ResolvedPath, consider func(api.ResolvedPath) bool) (api.ResolvedPath, api.WithheldGuard, bool) {
	if resourceGuards == nil {
		return "", api.WithheldGuard{}, false
	}
	prefix := string(path) + "."
	candidates := make([]string, 0, len(resourceGuards.PathAnnotationMap))
	for candidate := range resourceGuards.PathAnnotationMap {
		if strings.HasPrefix(string(candidate), prefix) {
			candidates = append(candidates, string(candidate))
		}
	}
	slices.Sort(candidates)
	for _, candidate := range candidates {
		guarded := api.ResolvedPath(candidate)
		if consider != nil && !consider(guarded) {
			continue
		}
		if admitted, withheld := clearance.Admits(resourceGuards.GuardsForPath(guarded)); !admitted {
			return guarded, withheld, true
		}
	}
	return "", api.WithheldGuard{}, false
}

// emptyMapping is the document a Delete is diffed against: the subtree the entry wants to
// leave behind, which for a Delete is an empty mapping.
func emptyMapping() *gaby.YamlDoc {
	doc, err := gaby.ParseYAML([]byte("{}"))
	if err != nil {
		return nil
	}
	return doc
}

// protectsBelow reports whether the target protects a path strictly below the given one. An
// overwritable descendant changes nothing, so only Protected=true counts.
func protectsBelow(protection api.MutationMap, path api.ResolvedPath) bool {
	if len(protection) == 0 {
		return false
	}
	prefix := string(path) + "."
	for candidate, info := range protection {
		if info.Protected && strings.HasPrefix(string(candidate), prefix) {
			return true
		}
	}
	return false
}

// applyPathMutations applies path-level mutations from a PathMutationMap to a document.
// If hasProtection is true, paths whose path or any ancestor has Protected=true in the
// caller's protection map are skipped.
//
// Path resolution uses ResolveAssociativeSegments. If a path can't be fully resolved
// (typically because a merge-keyed element no longer exists in the target with the
// recorded merge-key value), Update and Delete operations are skipped. Add/Replace
// instead falls back to appending to the parent array (see appendPathForAdd) so a new
// merge-keyed element from the patch can still be introduced even when its source-side
// index in the target is occupied by an unrelated element.
//
// Within a single PathMutationMap, Deletes run before Adds/Updates/Replaces. This
// matters for "rename" pairs (Delete old + Add new at the same array parent): with
// Deletes-first the old element is gone before the new element's path is resolved, so
// the Add doesn't have to fight the Delete for the same fallback index. ComputeMutations
// produces Deletes and Adds for disjoint elements, so reordering them within a resource
// is safe.
//
// Removals and insertions of whole elements of a positional (non-merge-keyed) array are
// the exception: they change the indices of every element after them, so applying one
// mid-pass would invalidate the paths of the mutations that follow. They are collected
// instead and applied last, by applyArrayElementOps.
//
// Returns the (possibly extended) errs slice and a list of MutationConflicts for any
// path mutations that were dropped (protected or unresolved). Conflicts for
// paths skipped via the Add append-fallback are NOT recorded (the Add was applied,
// just at a different index).
//
// If arrayOrders is non-empty, after path mutations are applied each merge-keyed
// array is reordered to match the recorded source-side merge-key sequence. This
// is what gives positional associative arrays (initContainers, env, ports) their
// correct ordering when a rename, insertion, or reorder is part of the patch.
func applyPathMutations(doc *gaby.YamlDoc, pathMutationMap api.MutationMap,
	hasProtection bool, mutationsProtection api.ResourceMutationList, protectionIndex int,
	resource api.ResourceInfo, arrayOrders api.ArrayOrderMap,
	arrayElementAliases api.ArrayElementAliasMap,
	mergeKeyLookup MergeKeyLookup,
	exclusiveLookup ExclusiveFieldsLookup,
	mutationsSubtracted api.MutationMap,
	resourceGuards *api.ResourcePathAnnotations, clearance api.Clearance,
	errs []error) ([]error, api.MutationConflictList) {

	var conflicts api.MutationConflictList
	var arrayElementOps []arrayElementOp
	var exclusiveTouches []exclusiveTouch
	var exclusiveDeletes exclusiveRemovals
	comments := newPatchComments(doc)

	// Protection is looked up on canonical paths. The stored MutationSources record a
	// path the way ComputeMutations produced it — with associative segments naming the
	// element by merge key — while the path being applied has been resolved against this
	// document into numeric indices. Comparing the two forms directly never matches, so
	// a Protected=true inside a merge-keyed array (a hand-edited container image, an
	// env value, a resource limit — the things variants customize most) protected
	// nothing. The resolved form is still consulted as a fallback, since protection set
	// through the /protection API and protection from toolchains with no merge keys are
	// recorded numerically.
	//
	// An element of a list with no merge key is named by content on both sides, and the two
	// contents are not the same content: the stored key names the element as the target holds
	// it, the patch's as the source held it before its change. Compared as text they agree only
	// until the first change either side makes to the element, its neighbors, or the list's
	// length. So each such key is also entered in its positional form -- resolved against this
	// document, which it describes (see ResolveStoredAnchors) -- and the patch path is looked up
	// in the same form.
	var canonicalProtection api.MutationMap
	if hasProtection {
		canonicalProtection, _ = canonicalMutationMap(mutationsProtection[protectionIndex].PathMutationMap)
		addPositionalKeys(doc, canonicalProtection)
	}
	// The guard table names elements the same way, and is read the same way.
	resourceGuards = withPositionalGuardKeys(doc, resourceGuards)

	// What the target has claimed as its own, in whichever way this merge expresses it: a
	// guard the merge is not cleared for, a path the protection argument holds, or -- when
	// subtraction is in play -- a mutation of the target's own at the path. Only the
	// exclusive-field rules consult it; every other filter is already expressed as protection
	// or as the guard filter. A guarded member counts because the merge cannot clear it: the
	// guard filter would withhold its removal, and the union would end with two members. A
	// guard anywhere under the member counts too, as it holds an ordinary Delete of the member:
	// clearing the member removes the guarded value with it. `cub unit update --guard` records
	// a switch of source that way, on the fields the edit set rather than on the member.
	var canonicalSubtracted api.MutationMap
	if len(mutationsSubtracted) > 0 {
		canonicalSubtracted, _ = canonicalMutationMap(mutationsSubtracted)
	}
	targetOwns := pathOwnership(func(canonicalPath, resolvedPath string) bool {
		if resourceGuards != nil {
			guardsHere := guardsAt(resourceGuards, api.ResolvedPath(canonicalPath),
				api.ResolvedPath(positionalForm(canonicalPath, resolvedPath)))
			if admitted, _ := clearance.Admits(guardsHere); !admitted {
				return true
			}
			if guardsBelow(resourceGuards, clearance, api.ResolvedPath(canonicalPath)) ||
				guardsBelow(resourceGuards, clearance, api.ResolvedPath(positionalForm(canonicalPath, resolvedPath))) {
				return true
			}
		}
		if hasProtection {
			if _, mutation, found := api.FindAncestorPath(canonicalProtection,
				api.ResolvedPath(positionalForm(canonicalPath, resolvedPath))); found && mutation.Protected {
				return true
			}
			for _, candidate := range []api.MutationMap{canonicalProtection,
				mutationsProtection[protectionIndex].PathMutationMap} {
				if _, mutation, found := api.FindAncestorPath(candidate,
					api.ResolvedPath(canonicalPath)); found && mutation.Protected {
					return true
				}
				if _, mutation, found := api.FindAncestorPath(candidate,
					api.ResolvedPath(resolvedPath)); found && mutation.Protected {
					return true
				}
			}
		}
		for _, candidate := range []api.MutationMap{canonicalSubtracted, mutationsSubtracted} {
			if len(candidate) == 0 {
				continue
			}
			if _, _, found := api.FindAncestorPath(candidate, api.ResolvedPath(canonicalPath)); found {
				return true
			}
			if _, _, found := api.FindAncestorPath(candidate, api.ResolvedPath(resolvedPath)); found {
				return true
			}
		}
		return false
	})

	// Sort paths so parents are processed before children, then partition so all Deletes
	// run before all non-Deletes. Path order is preserved within each partition.
	sorted := api.SortedMutationMapEntries(pathMutationMap)
	var storedProtection api.MutationMap
	if hasProtection {
		storedProtection = mutationsProtection[protectionIndex].PathMutationMap
	}
	if hasProtection || resourceGuards != nil {
		var expansionConflicts api.MutationConflictList
		splitOrders := api.ArrayOrderMap{}
		// The expansion only reads the target, which the patch has not yet changed.
		sorted, expansionConflicts = expandCoarsePatchEntries(doc, sorted, canonicalProtection,
			storedProtection, resourceGuards, clearance, mergeKeyLookup, resource, newElementDigests(), splitOrders)
		conflicts = append(conflicts, expansionConflicts...)
		if len(splitOrders) > 0 {
			// The patch's own order for a list wins over one the split recorded.
			maps.Copy(splitOrders, arrayOrders)
			arrayOrders = splitOrders
		}
	}
	patches := make([]api.MutationMapEntry, 0, len(sorted))
	for _, entry := range sorted {
		if entry.MutationInfo.MutationType == api.MutationTypeDelete {
			patches = append(patches, entry)
		}
	}
	for _, entry := range sorted {
		if entry.MutationInfo.MutationType != api.MutationTypeDelete {
			patches = append(patches, entry)
		}
	}

	resolutions := newAnchorResolutions()
	writes := collectAnchorWrites(patches)
	for i := range patches {
		patchMutation := patches[i].MutationInfo
		// An Add names a place in the target rather than an element of it, so its path
		// resolves by position where it ends in an anchor. See
		// ResolveAssociativeSegmentsForInsertion.
		resolvedPath, resolved := resolveAssociativeSegments(doc, string(patches[i].Path),
			patchMutation.MutationType == api.MutationTypeAdd, resolutions, nil, writes)
		patchPath := api.ResolvedPath(resolvedPath)
		// The array an element's Add creates, when the target has none at its path.
		var missingArray string
		if !resolved {
			// The path contains an associative segment whose merge-key value didn't
			// match any element in the current doc, and the element at the fallback
			// index has a different merge-key value (i.e., is not the same element).
			// For Add/Replace, fall back to appending the new element to the parent
			// array — this preserves the upstream's intent to add a new element with
			// a unique merge-key value while avoiding clobbering the unrelated
			// element that happens to occupy the source-side index. For Update and
			// Delete, the element being addressed simply isn't there, so skip.
			if patchMutation.MutationType == api.MutationTypeAdd ||
				patchMutation.MutationType == api.MutationTypeReplace {
				if appendPath, arrayPath, ok := appendPathForAdd(doc, resolvedPath); ok {
					patchPath = api.ResolvedPath(appendPath)
					missingArray = arrayPath
				} else {
					slog.Debug("patch path unresolved (Add), skipping",
						"path", string(patches[i].Path), "resolved", resolvedPath)
					conflicts = append(conflicts, api.MutationConflict{
						Reason:   api.ConflictReasonUnresolvedPath,
						Resource: resource,
						Path:     patches[i].Path,
						Source:   *patchMutation,
					})
					continue
				}
			} else {
				slog.Debug("patch path unresolved, skipping",
					"path", string(patches[i].Path), "resolved", resolvedPath,
					"mutationType", string(patchMutation.MutationType))
				conflicts = append(conflicts, api.MutationConflict{
					Reason:   api.ConflictReasonUnresolvedPath,
					Resource: resource,
					Path:     patches[i].Path,
					Source:   *patchMutation,
				})
				continue
			}
		} else if patchMutation.MutationType == api.MutationTypeAdd {
			if arrayPath, ok := missingPositionalArray(doc, resolvedPath, patches[i].Path); ok {
				missingArray = arrayPath
			}
		}
		// Check for patches that conflict with the target's protection. A coarse entry covering a
		// path the target protects part of has already been broken into its leaves, so
		// this decides one leaf at a time -- see expandCoarsePatchEntries.
		// The target's record of the path, or of the closest ancestor it has one for: what holds
		// the path, if it is protected, and what a conflict reports the target keeps there.
		var targetRecord *api.MutationInfo
		if hasProtection {
			_, protectionMutation, hasFilter := api.FindAncestorPath(
				canonicalProtection, CanonicalMutationPath(patches[i].Path))
			if !hasFilter {
				_, protectionMutation, hasFilter = api.FindAncestorPath(canonicalProtection,
					api.ResolvedPath(positionalForm(string(CanonicalMutationPath(patches[i].Path)), string(patchPath))))
			}
			if !hasFilter {
				_, protectionMutation, hasFilter = api.FindAncestorPath(
					mutationsProtection[protectionIndex].PathMutationMap, patchPath)
			}
			if hasFilter {
				recordCopy := protectionMutation
				targetRecord = &recordCopy
			}
			if hasFilter && protectionMutation.Protected {
				if targetHoldsPathMutation(doc, string(patchPath), patchMutation) {
					continue
				}
				slog.Debug("path filtered", "path", string(patchPath))
				protectedMutCopy := protectionMutation
				conflicts = append(conflicts, api.MutationConflict{
					Reason:   api.ConflictReasonProtectedPath,
					Resource: resource,
					Path:     patches[i].Path,
					Source:   *patchMutation,
					Target:   &protectedMutCopy,
				})
				continue
			}
		}
		// Then the guards in force at this path. Resolved on the canonical form, as the
		// table is keyed: the annotation names the element, and the patch path says where
		// the element sat on the side the patch came from. An element of a list with no merge
		// key is found by position, as protection is.
		if resourceGuards != nil {
			canonicalPatchPath := CanonicalMutationPath(patches[i].Path)
			pathGuards := guardsAt(resourceGuards, canonicalPatchPath,
				api.ResolvedPath(positionalForm(string(canonicalPatchPath), string(patchPath))))
			if admitted, withheld := clearance.Admits(pathGuards); !admitted {
				if targetHoldsPathMutation(doc, string(patchPath), patchMutation) {
					continue
				}
				slog.Debug("path guarded", "path", string(patchPath), "guard", withheld.Key)
				withheldCopy := withheld
				conflicts = append(conflicts, api.MutationConflict{
					Reason:   api.ConflictReasonGuarded,
					Resource: resource,
					Path:     patches[i].Path,
					Source:   *patchMutation,
					Target:   targetRecord,
					Guard:    &withheldCopy,
					Guards:   clearance.Withheld(pathGuards),
					Details:  api.WithheldGuardDetails(withheld),
				})
				continue
			}
		}
		// Note what the patch writes into a union, so its siblings can be cleared once
		// the whole patch has been applied. A Delete removes a member rather than
		// choosing one, so it is not a touch; it is noted as a removal, which a target
		// that keeps the member against the patch's switch keeps it from.
		if touch, ok := findExclusiveTouch(patches[i].Path, string(patchPath), exclusiveLookup); ok {
			touch.patchPath = patches[i].Path
			touch.source = *patchMutation
			if patchMutation.MutationType != api.MutationTypeDelete {
				exclusiveTouches = append(exclusiveTouches, touch)
			} else if touch.member != "" {
				exclusiveDeletes.note(doc, touch)
			}
		}

		// Protection and guards have admitted the element, so the array it is the first of can
		// be created.
		if missingArray != "" {
			if _, err := doc.ArrayP(missingArray); err != nil {
				errs = append(errs, fmt.Errorf("error creating array at path %s: %w", missingArray, err))
				continue
			}
		}

		// Removing or inserting a whole element of a positional array renumbers every
		// element after it. Defer those so the rest of the patch, whose paths are all
		// indices into the array as it stands now, is applied against the shape it was
		// computed against. applyArrayElementOps runs them at the end.
		if arrayPath, index, isElement := arrayElementTarget(doc, string(patchPath), patches[i].Path); isElement {
			switch patchMutation.MutationType {
			case api.MutationTypeDelete:
				recordedLength, found := removalAnchor(doc, arrayPath, index, patches[i].Path)
				arrayElementOps = append(arrayElementOps, arrayElementOp{
					arrayPath:      arrayPath,
					index:          index,
					remove:         true,
					recordedLength: recordedLength,
					found:          found,
				})
				continue
			case api.MutationTypeAdd:
				valueDoc, err := gaby.ParseYAML([]byte(patchMutation.Value))
				if err != nil {
					errs = append(errs, fmt.Errorf("error parsing value at path %s: %w", patchPath, err))
					continue
				}
				comments.convertValue(patchMutation.Value, valueDoc)
				arrayElementOps = append(arrayElementOps, arrayElementOp{
					arrayPath: arrayPath,
					index:     index,
					value:     valueDoc,
					path:      patchPath,
				})
				continue
			}
		}

		// A path can resolve and still address an element past the end of its parent
		// array in the target, because ResolveAssociativeSegments keeps an out-of-bounds
		// fallback index so that an Add of a merge-keyed element lands as an append.
		// Writing to such a path asks the setter for a gap in the array, which it cannot
		// express: it nulls out the value at the root of the path instead of growing the
		// array, silently emptying the document. Append for an Add whose own index is
		// the one past the end; for anything else the element the path addresses simply
		// is not there. Positional element ops are exempt: they were deferred above and
		// keep their recorded indices, which applyArrayElementOps needs in order to
		// apply several insertions in their source-side order.
		isAdd := patchMutation.MutationType == api.MutationTypeAdd ||
			patchMutation.MutationType == api.MutationTypeReplace
		if appendPath, atEnd, beyondEnd := arrayIndexBeyondEnd(doc, string(patchPath), isAdd); beyondEnd {
			if atEnd && isAdd {
				patchPath = api.ResolvedPath(appendPath)
			} else {
				slog.Debug("patch path is past the end of its array, skipping",
					"path", string(patches[i].Path), "resolved", string(patchPath),
					"mutationType", string(patchMutation.MutationType))
				conflicts = append(conflicts, api.MutationConflict{
					Reason:   api.ConflictReasonUnresolvedPath,
					Resource: resource,
					Path:     patches[i].Path,
					Source:   *patchMutation,
				})
				continue
			}
		}

		if comments.apply(string(patchPath), patchMutation) {
			continue
		}

		switch patchMutation.MutationType {
		case api.MutationTypeAdd, api.MutationTypeReplace:
			valueString := patchMutation.Value
			valueDoc, err := gaby.ParseYAML([]byte(valueString))
			if err != nil {
				errs = append(errs, fmt.Errorf("error parsing value at path %s: %w", patchPath, err))
			}
			comments.convertValue(valueString, valueDoc)
			// A null added where the target has grown a map or list of its own adds nothing
			// to it, as an empty map would add nothing.
			if current := doc.Path(string(patchPath)); patchMutation.MutationType == api.MutationTypeAdd &&
				valueDoc != nil && isNullNode(valueDoc.YNode()) && current != nil &&
				isContainerNode(current.YNode()) {
				continue
			}
			// An Add says the path did not exist in the configuration the patch was
			// computed against. It says nothing about the target, which may have grown
			// a map of its own at the same path — both sides adding annotations, or
			// nodeSelector entries, or labels, is an ordinary thing for two variants to
			// do. Merge the two in that case, so each side's keys survive and the
			// patch's win where both set the same key; replacing would discard target
			// content the patch never meant to touch. Replace keeps its wholesale
			// meaning (it is a Delete followed by an Add), and a value that isn't a
			// mapping has nothing to merge into.
			if patchMutation.MutationType == api.MutationTypeAdd && isMappingDoc(valueDoc) &&
				isMappingDoc(doc.Path(string(patchPath))) {
				if mergeErr := doc.MergeDocP(valueDoc, string(patchPath)); mergeErr != nil {
					errs = append(errs, fmt.Errorf("error merging value at path %s: %w", patchPath, mergeErr))
				}
				continue
			}
			// Note: This doesn't preserve indentation nor field ordering.
			_, err = doc.SetDocExpandP(valueDoc, string(patchPath))
			if err != nil {
				errs = append(errs, fmt.Errorf("error setting value at path %s: %w", patchPath, err))
			}
		case api.MutationTypeUpdate:
			// For updates, try to preserve comments when possible
			valueString := patchMutation.Value
			valueDoc, err := gaby.ParseYAML([]byte(valueString))
			if err != nil {
				errs = append(errs, fmt.Errorf("error parsing value at path %s: %w", patchPath, err))
				continue
			}
			comments.convertValue(valueString, valueDoc)

			// Check if the value is a complex object (map or list) vs a scalar
			ynode := valueDoc.YNode()
			isScalarValue := ynode.Kind == yaml.ScalarNode

			if isScalarValue {
				// For multi-line string updates with a line-level patch, apply the
				// patch to the target's current value (three-way merge) rather than
				// replacing it wholesale. This correctly handles the case where the
				// target has been independently modified.
				if patchMutation.Patch != "" {
					currentField := doc.Path(string(patchPath))
					if currentField != nil {
						if currentStr, ok := currentField.Data().(string); ok {
							patched, ok, unplaced := applyScalarPatch(currentStr, patchMutation.Patch)
							if ok {
								// Set the patched string directly as a scalar value
								// rather than parsing it as YAML, which would lose
								// multi-line string formatting.
								_, setErr := doc.SetExpandP(patched, string(patchPath))
								if setErr != nil {
									errs = append(errs, fmt.Errorf("error setting patched value at path %s: %w", patchPath, setErr))
								}
								// A change inside an embedded document whose element the target
								// no longer has is withheld, the way one inside a resource is,
								// rather than taking the whole value over the target's own
								// edits. Applying the conflict takes the whole value.
								if len(unplaced) > 0 {
									wholeValue := *patchMutation
									wholeValue.Patch = ""
									conflicts = append(conflicts, api.MutationConflict{
										Reason:   api.ConflictReasonUnresolvedPath,
										Resource: resource,
										Path:     patches[i].Path,
										Source:   wholeValue,
										Details: "no place in the target for the change at " +
											strings.Join(unplaced, ", ") + " in the embedded document",
									})
								}
								continue
							}
							slog.Info("scalar patch failed, falling back to full value",
								"path", string(patchPath))
							// Fall through to use valueDoc (the full Value) as wholesale replacement.
						}
					}
				}

				// The comments on the value's node are not part of the value: they are
				// recorded at paths of their own, so the node keeps them.
				var existing *yaml.Node
				if currentField := doc.Path(string(patchPath)); currentField != nil {
					existingCopy := *currentField.YNode()
					existing = &existingCopy
				}

				// Set the new value
				_, err = doc.SetDocExpandP(valueDoc, string(patchPath))
				if err != nil {
					errs = append(errs, fmt.Errorf("error setting value at path %s: %w", patchPath, err))
				} else if updatedField := doc.Path(string(patchPath)); updatedField != nil {
					updatedField.KeepComments(existing)
				}
			} else if current := doc.Path(string(patchPath)); current != nil &&
				sameContainerKind(current.YNode(), ynode) {
				// For complex objects (maps/lists), use merge to preserve nested comments
				err = doc.MergeDocP(valueDoc, string(patchPath))
				if err != nil {
					errs = append(errs, fmt.Errorf("error merging value at path %s: %w", patchPath, err))
				}
			} else {
				// The target has no map or list there to merge into: it removed the field,
				// or holds a null or a value of another kind. The value is set, as a
				// scalar's is, keeping the comments on the node it replaces.
				var existing *yaml.Node
				if current != nil {
					existingCopy := *current.YNode()
					existing = &existingCopy
				}
				_, err = doc.SetDocExpandP(valueDoc, string(patchPath))
				if err != nil {
					errs = append(errs, fmt.Errorf("error setting value at path %s: %w", patchPath, err))
				} else if updatedField := doc.Path(string(patchPath)); updatedField != nil && existing != nil {
					updatedField.KeepComments(existing)
				}
			}
		case api.MutationTypeDelete:
			if !doc.ExistsP(string(patchPath)) {
				continue
			}
			// A map or keyed list the source removed entirely is removed entry by entry, so
			// what the target added to it stays; it goes only if nothing is left. See
			// removeRecordedEntries. An element of a list goes whole: without the fields the
			// source had, its merge key among them, what is left is not an element.
			if node := doc.Path(string(patchPath)); node != nil && patchMutation.Value != "" &&
				!isListElement(doc, string(patchPath)) {
				if recorded, err := gaby.ParseYAML([]byte(patchMutation.Value)); err == nil &&
					removeRecordedEntries(node.YNode(), recorded.YNode(), string(patches[i].Path), mergeKeyLookup) {
					if !isEmptyContainerNode(node.YNode()) {
						continue
					}
				}
			}
			err := doc.DeleteP(string(patchPath))
			if err != nil {
				errs = append(errs, fmt.Errorf("error deleting path %s: %w", patchPath, err))
			}
		case api.MutationTypeNone:
			// Shouldn't happen for paths, but also shouldn't be anything to do
		}
	}

	// Comments whose target the patch added, after their own path was applied, now have it.
	comments.applyDeferred()

	errs = applyArrayElementOps(doc, arrayElementOps, errs)

	// Clear the siblings of any union member the patch set. This runs after the element
	// ops so the paths it works with are the ones the merged document actually has.
	conflicts = append(conflicts,
		clearExclusiveSiblings(doc, exclusiveTouches, &exclusiveDeletes, resource, exclusiveLookup, targetOwns)...)

	// Rename pass: for each (arrayPath, oldKey -> newKey) in arrayElementAliases,
	// find the array element whose merge-key value is oldKey at arrayPath in the
	// current doc and rewrite its merge-key field to newKey. Runs after path
	// mutations (which used oldKey-encoded paths to align with target's diff)
	// and before the reorder pass (which uses newKey to look up elements via
	// ArrayOrders).
	if len(arrayElementAliases) > 0 && mergeKeyLookup != nil {
		for arrayPath, aliases := range arrayElementAliases {
			mergeKeys, _ := mergeKeyLookup(string(arrayPath))
			if len(mergeKeys) == 0 {
				continue
			}
			resolvedArrayPath, ok := ResolveAssociativeSegments(doc, string(arrayPath))
			if !ok {
				continue
			}
			arrayDoc := doc.Path(resolvedArrayPath)
			if arrayDoc == nil {
				continue
			}
			node := arrayDoc.YNode()
			if node == nil || node.Kind != yaml.SequenceNode {
				continue
			}
			for _, elem := range node.Content {
				if elem.Kind != yaml.MappingNode {
					continue
				}
				// Read the element's current identity, look it up among the renames,
				// and write back each key field that the new identity changes. With a
				// single merge key this is the one field it always was.
				currentValues, ok := mergeKeyValuesFromNode(elem, mergeKeys)
				if !ok {
					continue
				}
				newKey, renamed := aliases[MergeKeyIdentity(currentValues)]
				if !renamed {
					continue
				}
				newValues := splitMergeKeyIdentity(newKey, mergeKeys)
				for i, key := range mergeKeys {
					if i >= len(newValues) || newValues[i] == currentValues[i] {
						continue
					}
					for j := 0; j < len(elem.Content)-1; j += 2 {
						k, v := elem.Content[j], elem.Content[j+1]
						if k.Kind == yaml.ScalarNode && k.Value == key && v.Kind == yaml.ScalarNode {
							v.Value = newValues[i]
							break
						}
					}
				}
			}
		}
	}

	// Reorder pass: for each merge-keyed array path with a recorded desired
	// order, rearrange the target array's elements so they match. This runs
	// after path mutations (so newly-added or appended elements are present)
	// and uses the resource provider's merge-key lookup to identify each
	// element by its key field.
	if len(arrayOrders) > 0 && mergeKeyLookup != nil {
		// Process longer paths first so an inner array (e.g. an env array
		// nested in a container) is reordered before its outer container is
		// reordered around it.
		paths := make([]api.ResolvedPath, 0, len(arrayOrders))
		for p := range arrayOrders {
			paths = append(paths, p)
		}
		slices.SortFunc(paths, func(a, b api.ResolvedPath) int {
			return len(b) - len(a) // longer paths first
		})
		for _, path := range paths {
			mergeKeys, _ := mergeKeyLookup(string(path))
			if len(mergeKeys) == 0 {
				continue
			}
			reorderArrayByMergeKey(doc, string(path), mergeKeys, arrayOrders[path])
		}
	}

	return errs, conflicts
}

// Reset walks each path in mutationsProtection and, where Protected is false and the value
// at the corresponding location in parsedData is a string or int, sets the value back to
// the toolchain's placeholder marker (PlaceHolderBlockApplyString / PlaceHolderBlockApplyInt).
// Used by the "reset" function to revert the leaves last touched by a chosen subset of
// historical mutations to their unset state, leaving everything else alone.
func Reset(parsedData gaby.Container, mutationsProtection api.ResourceMutationList, resourceProvider ResourceProvider, options *api.FunctionOptions) error {
	mutationsProtection, _ = CanonicalizeStoredMutationPaths(mutationsProtection, parsedData, resourceProvider)

	protectionIdx := api.NewResourceMutationIndex(resourceProvider, mutationsProtection)
	protectionIdx.Counterparts(ConfigurationResources(parsedData, resourceProvider))

	visitor := func(doc *gaby.YamlDoc, _ any, _ int, docResourceInfo *api.ResourceInfo) (any, []error) {
		protectionIndex, hasProtection := protectionIdx.Find(*docResourceInfo, nil)
		if !hasProtection {
			// Nothing to reset
			return nil, nil
		}

		// TODO: The resource-level protection could set the default, but would require traversing
		// all the paths, like FindYAMLPathsByValue.
		// shouldBeReset := hasProtection && !mutationsProtection[protectionIndex].ResourceMutationInfo.Protected
		// PathMutationMap is a map, which could be in arbitrary order.
		// We're only going to reset leaves, so that should be ok.

		var errs []error
		for path, mutation := range mutationsProtection[protectionIndex].PathMutationMap {
			if mutation.Protected {
				// Shouldn't be reset
				continue
			}
			resolvedPathStr, pathResolved := ResolveAssociativeSegments(doc, string(path))
			if !pathResolved {
				continue
			}
			resolvedPath := api.ResolvedPath(resolvedPathStr)
			value, found, err := YamlSafePathGetValueAnyType(doc, resolvedPath, true)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if !found {
				continue
			}
			switch value.(type) {
			case string:
				_, err = doc.SetP(PlaceHolderBlockApplyString, string(resolvedPath))
				if err != nil {
					slog.Info("error setting string value at path", "path", string(resolvedPath), "error", err)
				}
			case int:
				_, err = doc.SetP(PlaceHolderBlockApplyInt, string(resolvedPath))
				if err != nil {
					slog.Info("error setting int value at path", "path", string(resolvedPath), "error", err)
				}
			default:
				// Not a leaf or no placeholder value. Skip.
			}
		}
		return nil, errs
	}

	_, err := VisitResourcesFiltered(parsedData, nil, resourceProvider, options, visitor)
	return err
}

// AddMutations merges newMutations into mutations and returns the result, accumulating
// changes over sequential edits to produce a compiled history of all modifications. The
// accumulated form is what's stored as a Unit's MutationSources and what feeds the
// protection map passed into PatchMutations.
//
// Algorithm:
//
//  1. Resource matching: by current ResourceTypeAndName, then by
//     AliasesWithoutScopes (handling renames). Unmatched new mutations are appended as
//     new resource entries.
//
//  2. Resource-level merge:
//
//     | Existing Type    | New Type              | Result              |
//     |------------------|-----------------------|---------------------|
//     | Any              | None                  | Keep existing       |
//     | Any              | Delete or Replace     | Replace with new    |
//     | None             | Any (non-None)        | Replace with new    |
//     | Delete           | Any (non-Delete)      | Change to Replace   |
//     | Add/Update       | Add/Update            | Merge path mutations|
//
//  3. Path-level merge: process newMutations' paths sorted least-specific to most-specific
//     so parent paths land before children. Paths are keyed canonically -- see
//     canonicalPathKeys. For each new path:
//
//     - Exact match in existing: replace the existing entry, taking the new MutationType
//     (so a later edit's intent — e.g., an Update on a previously-Added field — is
//     reflected). Exception: Delete → non-Delete becomes Replace, since the field was
//     previously erased and is now being re-set.
//     - Existing path is a child of the new path AND new path is Delete or Replace: drop
//     the now-superseded child paths.
//     - Otherwise: insert the new path verbatim, dropping any existing children it
//     supersedes.
//
//     Because the new MutationType replaces the existing one on exact match, when this
//     accumulated record is later used as a patch, PatchMutations sees the latest intent
//     (e.g., Update to merge with the target's value rather than wholesale Replace). Both
//     branches take the whole incoming MutationInfo, Patch included: an accumulated entry
//     should describe the change the same way whether or not the path had been written
//     before, and a line-level patch that survives on a fresh path and is dropped on a
//     repeated one is a difference nothing means.
//
//  4. Alias tracking: union of both sides' Aliases / AliasesWithoutScopes so a resource
//     can still be matched after another rename.
//
// Key behaviors:
//   - Accumulative: designed to be called repeatedly as changes occur.
//   - Last-write-wins for values and types on exact-path matches.
//   - Alias awareness: handles resources renamed between mutation sets.
//   - Content keys are not kept here: a key naming an element of a list with no merge key names
//     it by its content, which the change being added may have altered, and following it needs
//     the data on both sides of the change. A Unit's write re-anchors the result against the data
//     it stores (ReanchorStoredPaths), which is also what makes a fresh diff's key for such an
//     element match the one the accumulated record already holds for it.
func AddMutations(identifier api.ResourceIdentifier, mutations, newMutations api.ResourceMutationList) (api.ResourceMutationList, bool) {
	hasMutations := false
	idx := api.NewResourceMutationIndex(identifier, mutations)
	idx.Counterparts(newMutations.Resources())
	for i := range newMutations {
		if newMutations[i].ResourceMutationInfo.MutationType == api.MutationTypeNone {
			continue
		}
		hasMutations = true
		mi, present := idx.Find(newMutations[i].Resource, newMutations[i].AliasesWithoutScopes)
		if !present {
			mutations = append(mutations, canonicalPathKeys(newMutations[i]))
			continue
		}
		if newMutations[i].ResourceMutationInfo.MutationType == api.MutationTypeDelete ||
			newMutations[i].ResourceMutationInfo.MutationType == api.MutationTypeReplace ||
			mutations[mi].ResourceMutationInfo.MutationType == api.MutationTypeNone {
			mutations[mi] = canonicalPathKeys(newMutations[i])
			continue
		}
		if mutations[mi].ResourceMutationInfo.MutationType == api.MutationTypeDelete {
			mutations[mi] = canonicalPathKeys(newMutations[i])
			mutations[mi].ResourceMutationInfo.MutationType = api.MutationTypeReplace
			continue
		}

		// Update the resource name, which may have changed, and the type, whose API version
		// may have: the entry is matched without either, and records the resource as it is now.
		mutations[mi].Resource.ResourceName = newMutations[i].Resource.ResourceName
		mutations[mi].Resource.ResourceNameWithoutScope = newMutations[i].Resource.ResourceNameWithoutScope
		mutations[mi].Resource.ResourceType = newMutations[i].Resource.ResourceType
		if mutations[mi].Aliases == nil {
			mutations[mi].Aliases = make(map[api.ResourceName]struct{})
		}
		for alias := range newMutations[i].Aliases {
			mutations[mi].Aliases[alias] = struct{}{}
		}
		if mutations[mi].AliasesWithoutScopes == nil {
			mutations[mi].AliasesWithoutScopes = make(map[api.ResourceName]struct{})
		}
		for alias := range newMutations[i].AliasesWithoutScopes {
			mutations[mi].AliasesWithoutScopes[alias] = struct{}{}
		}

		// Merge ArrayOrders: last-writer-wins per array path. The newer
		// mutation set's view of the desired array order supersedes the
		// older one's. (Both are computed against the same target — newer
		// reflects the latest source-side intent.)
		if len(newMutations[i].ArrayOrders) > 0 {
			if mutations[mi].ArrayOrders == nil {
				mutations[mi].ArrayOrders = make(api.ArrayOrderMap, len(newMutations[i].ArrayOrders))
			}
			for path, order := range newMutations[i].ArrayOrders {
				mutations[mi].ArrayOrders[path] = order
			}
		}

		// Merge ArrayElementAliases: last-writer-wins per (arrayPath, oldKey).
		if len(newMutations[i].ArrayElementAliases) > 0 {
			if mutations[mi].ArrayElementAliases == nil {
				mutations[mi].ArrayElementAliases = make(api.ArrayElementAliasMap, len(newMutations[i].ArrayElementAliases))
			}
			for path, aliases := range newMutations[i].ArrayElementAliases {
				if mutations[mi].ArrayElementAliases[path] == nil {
					mutations[mi].ArrayElementAliases[path] = make(map[string]string, len(aliases))
				}
				for oldKey, newKey := range aliases {
					mutations[mi].ArrayElementAliases[path][oldKey] = newKey
				}
			}
		}

		// Merge the path mutations. The overall MutationType, Add or Update or Replace, should remain the same.
		// If newMutations contains a path that's a prefix of paths in mutations, we need to remove them.
		// If the path matches, then we need to look at the existing MutationType.
		// Otherwise we add the path.
		// Process new paths sorted from least to most specific so that parent paths are
		// processed before children, ensuring child cleanup is correct.
		//
		// Both sides are keyed canonically before they meet. An associative segment's
		// ;@index says where the element sat in the document the diff was computed
		// against, not which element it is, so keyed raw the same container would
		// acquire a second entry the moment anything was inserted ahead of it -- and
		// the two entries disagree about Protected, which is how a hand-edited image
		// came out overwritable after an unrelated insertion. The positional fallback
		// is kept where a patch is applied, the only place it resolves anything.
		mutations[mi] = canonicalPathKeys(mutations[mi])
		existingIdx := api.NewPathPrefixIndex(mutations[mi].PathMutationMap)
		for _, entry := range api.SortedMutationMapEntries(newMutations[i].PathMutationMap) {
			path := CanonicalMutationPath(entry.Path)
			mutation := *entry.MutationInfo
			// Exact match: update in place.
			// We originally preserved the original mutation type (either Add or Replace),
			// unless it's Delete. The idea was that the change is relative to less-specific
			// changes in the same set of mutations rather than relative to other configuration data.
			// However, it was unclear the type shouldn't be changed to Update, which would more
			// accurately represent the latest change, so now we update the mutation type, which
			// will cause PatchMutations to attempt to merge if used as a patch.
			if existing, ok := mutations[mi].PathMutationMap[path]; ok {
				accumulated := mutation
				if existing.MutationType == api.MutationTypeDelete &&
					mutation.MutationType != api.MutationTypeDelete {
					accumulated.MutationType = api.MutationTypeReplace
				}
				mutations[mi].PathMutationMap[path] = accumulated
				if mutation.MutationType == api.MutationTypeDelete || mutation.MutationType == api.MutationTypeReplace {
					// Remove any existing child paths it supersedes.
					for _, childPath := range existingIdx.ChildPaths(path) {
						delete(mutations[mi].PathMutationMap, childPath)
					}
				}
			} else {
				// New path: add it and remove any existing child paths it supersedes.
				mutations[mi].PathMutationMap[path] = mutation
				for _, childPath := range existingIdx.ChildPaths(path) {
					delete(mutations[mi].PathMutationMap, childPath)
				}
			}
		}
	}
	return mutations, hasMutations
}

// SubtractMutations removes from mutations any changes that overlap with subtractMutations,
// implementing the "preserve target-side changes" half of three-way merging. Typically
// invoked from PatchMutations via its mutationsToSubtract argument.
//
// Use case:
//
//	source : ComputeMutations(base, sourceEnd)  // upstream changes
//	target : ComputeMutations(base, target)     // local customizations
//	patch  : SubtractMutations(source, target)  // source changes that don't conflict
//
// When PatchMutations applies patch to target, target-side customizations remain because
// the source paths that would have overwritten them have been removed.
//
// Both operands are expected to be diffs produced by ComputeMutations: Add, Delete,
// Update, or None at the resource level. (Replace, which AddMutations may produce when
// accumulating, is handled here defensively but not expected.) Update at the resource
// level has an empty Value — all changes live in PathMutationMap.
//
// Algorithm:
//
//  1. Resource matching: by ResourceTypeAndName, then AliasesWithoutScopes
//     from either side (so renamed resources subtract correctly).
//
//  2. Resource-level subtraction:
//
//     | Subtract Type | Mutation Type | Result                                          |
//     |---------------|---------------|-------------------------------------------------|
//     | Delete        | Any           | Drop (target removed the resource)              |
//     | Replace       | Any           | Drop (target redefined the resource)            |
//     | None          | Any           | Keep (target didn't change it)                  |
//     | Any           | None          | Keep (source didn't change it)                  |
//     | Update/Add    | Delete        | Keep source Delete; emit DeleteShadowed for     |
//     |               |               | each target mutation under it (the target's     |
//     |               |               | edits have nowhere to live once the resource    |
//     |               |               | is gone)                                        |
//     | Update/Add    | Update/Add    | Path-level subtraction                          |
//
//  3. Path-level subtraction: paths are walked using a NewPathPrefixIndex (binary search
//     over a sorted path list) so prefix relationships are O(log n + k):
//
//     - Case 1 (exact match): subtract has the same path → drop the source path.
//     - Case 2 (subtract is ancestor): subtract has spec.containers.0 and source has
//     spec.containers.0.image → drop the source path (parent was changed in target).
//     - Case 3 (subtract is descendant): subtract has spec.containers.0.image and source
//     has spec.containers.0 (whole block). If the source path is a Delete, keep it
//     and emit a DeleteShadowed conflict for each target child path that's being
//     erased — once the parent is gone the child changes can't apply. Otherwise
//     keep the source path and splice in subtract's more-specific paths so
//     PatchMutations' parent-before-child processing lets target's change win.
//
//  4. If subtraction empties an Update's PathMutationMap, the resource-level type
//     downgrades to None.
//
// Returns the patch with subtractions applied, plus a MutationConflictList
// recording every drop (resource-level and path-level) so callers can surface
// them as merge conflicts. The conflicts are advisory — the returned
// ResourceMutationList already reflects the drops.
//
// Key behaviors:
//   - Target precedence: subtractMutations always wins where it overlaps.
//   - Alias awareness: matches resources across renames.
//   - Partial expansion: only splits a parent path when subtract has finer-grained
//     conflicts under it; unaffected branches stay whole.
func SubtractMutations(identifier api.ResourceIdentifier, mutations, subtractMutations api.ResourceMutationList) (api.ResourceMutationList, api.MutationConflictList) {
	subtractIdx := api.NewResourceMutationIndex(identifier, subtractMutations)
	subtractIdx.Counterparts(mutations.Resources())

	result := make(api.ResourceMutationList, 0, len(mutations))
	var conflicts api.MutationConflictList

	for i := range mutations {
		mutation := mutations[i]

		si, found := subtractIdx.Find(mutation.Resource, mutation.AliasesWithoutScopes)
		if !found {
			// No matching subtraction, keep the mutation as is
			result = append(result, mutation)
			continue
		}

		subtractMutation := subtractMutations[si]
		targetResMutInfo := subtractMutation.ResourceMutationInfo

		// Handle resource-level subtraction

		// We expect both operands to be mutations diffs produced by ComputeMutations.
		// ComputeMutations just generates Add, Delete, Update, and None mutations.
		// None means that the resource was present, but not changed.
		// It's AddMutations that converts Delete followed by Add to Replace and
		// Add followed by Update to just Add. We handle Replace here just in case, but
		// don't really expect to see it.
		// Update at the resource level will have an empty Value -- all of the values will be
		// associated with paths.

		// Both sides made the same change to the whole resource -- both deleted it, or both
		// replaced it with the same content. The target already has what the source wants.
		if (subtractMutation.ResourceMutationInfo.MutationType == api.MutationTypeDelete ||
			subtractMutation.ResourceMutationInfo.MutationType == api.MutationTypeReplace) &&
			mutation.ResourceMutationInfo.MutationType == subtractMutation.ResourceMutationInfo.MutationType &&
			sameChange(&mutation.ResourceMutationInfo, &subtractMutation.ResourceMutationInfo) {
			continue
		}

		// If the resource was deleted in subtractMutations, don't include any changes to it
		if subtractMutation.ResourceMutationInfo.MutationType == api.MutationTypeDelete {
			conflicts = append(conflicts, api.MutationConflict{
				Reason:   api.ConflictReasonSubtracted,
				Resource: mutation.Resource,
				Source:   mutation.ResourceMutationInfo,
				Target:   &targetResMutInfo,
			})
			continue
		}

		// If the resource was replaced in subtractMutations, remove it entirely
		// (the target has completely redefined this resource)
		if subtractMutation.ResourceMutationInfo.MutationType == api.MutationTypeReplace {
			conflicts = append(conflicts, api.MutationConflict{
				Reason:   api.ConflictReasonSubtracted,
				Resource: mutation.Resource,
				Source:   mutation.ResourceMutationInfo,
				Target:   &targetResMutInfo,
			})
			continue
		}

		// Otherwise the resource was not deleted in the target

		// Handle MutationType None
		// in mutation - changes nothing, so it's safe to keep
		// in subtractMutation - the target didn't override anything, so keep it
		if mutation.ResourceMutationInfo.MutationType == api.MutationTypeNone ||
			subtractMutation.ResourceMutationInfo.MutationType == api.MutationTypeNone {
			result = append(result, mutation)
			continue
		}

		// If the source is a Delete at resource level and the target made changes,
		// the source's intent to remove the resource still wins — the target's
		// customizations have nowhere to live once the resource is gone. Let
		// the Delete through and emit DeleteShadowed for the target's
		// resource-level mutation and each path mutation it had, so the caller
		// can surface the lost work.
		if mutation.ResourceMutationInfo.MutationType == api.MutationTypeDelete {
			conflicts = append(conflicts, api.MutationConflict{
				Reason:   api.ConflictReasonDeleteShadowed,
				Resource: mutation.Resource,
				Source:   mutation.ResourceMutationInfo,
				Target:   &targetResMutInfo,
			})
			for _, entry := range api.SortedMutationMapEntries(subtractMutation.PathMutationMap) {
				targetMutCopy := *entry.MutationInfo
				conflicts = append(conflicts, api.MutationConflict{
					Reason:   api.ConflictReasonDeleteShadowed,
					Resource: mutation.Resource,
					Path:     entry.Path,
					Source:   mutation.ResourceMutationInfo,
					Target:   &targetMutCopy,
				})
			}
			result = append(result, mutation)
			continue
		}

		// If the resource was added or updated in subtractMutations and independently added,
		// replaced, or updated in mutations, then merge the two.

		// For Update at resource level, we need to filter out path mutations
		// that were changed in the target. ArrayOrders is merged: each
		// merge-keyed array's source-side desired order is woven with the
		// target-side desired order so target-side inserts keep their
		// relative position in the final merged sequence.
		newMutation := api.ResourceMutation{
			Resource:             mutation.Resource,
			ResourceMutationInfo: mutation.ResourceMutationInfo,
			PathMutationMap:      make(api.MutationMap),
			ArrayOrders:          mergeArrayOrderMaps(mutation.ArrayOrders, subtractMutation.ArrayOrders, mutation.ArrayElementAliases),
			ArrayElementAliases:  mutation.ArrayElementAliases,
			Aliases:              mutation.Aliases,
			AliasesWithoutScopes: mutation.AliasesWithoutScopes,
		}

		// Process each path mutation using sorted iteration and efficient prefix lookups.
		// The comparison is done on canonical paths, so an element that both sides
		// changed is recognized as the same element even when it sits at a different
		// index on either side — which it does as soon as one side adds or removes an
		// earlier element of the same array. subtractOriginalPaths recovers the target's
		// own path when one of its mutations is carried into the result, so what gets
		// applied is still the path the target's diff recorded.
		subtractCanonicalMap, subtractOriginalPaths := canonicalMutationMap(subtractMutation.PathMutationMap)
		subtractPrefixIdx := api.NewPathPrefixIndex(subtractCanonicalMap)
		for _, entry := range api.SortedMutationMapEntries(mutation.PathMutationMap) {
			path := entry.Path
			canonicalPath := CanonicalMutationPath(path)
			pathMutation := *entry.MutationInfo

			// Case 1: Exact match - subtract this path. Where both sides made the same
			// change, the target already holds it and nothing was withheld.
			if targetMut, found := subtractCanonicalMap[canonicalPath]; found {
				if sameChange(&pathMutation, &targetMut) {
					continue
				}
				targetMutCopy := targetMut
				conflicts = append(conflicts, api.MutationConflict{
					Reason:   api.ConflictReasonSubtracted,
					Resource: mutation.Resource,
					Path:     path,
					Source:   pathMutation,
					Target:   &targetMutCopy,
				})
				continue
			}

			// Case 2: Check if a subtract path is an ancestor of the mutation path.
			// e.g., subtract has spec.containers.0 and we have spec.containers.0.image
			// In this case, the target changed a parent, so don't apply child changes.
			// Walk up path segments doing map lookups: O(depth) instead of O(n).
			if ancestorPath, ancestorMut, hasAncestor := api.FindAncestorPath(subtractCanonicalMap, canonicalPath); hasAncestor {
				_ = ancestorPath
				ancestorMutCopy := ancestorMut
				conflicts = append(conflicts, api.MutationConflict{
					Reason:   api.ConflictReasonSubtracted,
					Resource: mutation.Resource,
					Path:     path,
					Source:   pathMutation,
					Target:   &ancestorMutCopy,
				})
				continue
			}

			// Case 3: Check if the mutation path is an ancestor of any subtract path.
			// e.g., we have spec.containers.0 (a large block) and subtract has spec.containers.0.image
			// Use the prefix index for O(log n) lookup.
			childPaths := subtractPrefixIdx.ChildPaths(canonicalPath)
			if len(childPaths) > 0 {
				// If the source mutation is a Delete, the target's child changes
				// have nowhere to live once the parent is removed. Let the Delete
				// through and emit DeleteShadowed for each lost child so the
				// caller can surface the dropped target work.
				if pathMutation.MutationType == api.MutationTypeDelete {
					for _, childPath := range childPaths {
						// A key or element only the target added is kept by the Delete.
						if !recordedRemoves(pathMutation.Value, string(path),
							gaby.DotPathToSlice(strings.TrimPrefix(string(childPath), string(canonicalPath)+"."))) {
							continue
						}
						childMutCopy := subtractCanonicalMap[childPath]
						conflicts = append(conflicts, api.MutationConflict{
							Reason:   api.ConflictReasonDeleteShadowed,
							Resource: mutation.Resource,
							Path:     subtractOriginalPaths[childPath],
							Source:   pathMutation,
							Target:   &childMutCopy,
						})
					}
					newMutation.PathMutationMap[path] = pathMutation
					continue
				}
				// Keep the mutation path and add the subtractMutation paths that override it.
				// Since PatchMutations processes paths from least specific to most specific,
				// the subtractMutation's more specific paths will override the mutation's value.
				//
				// A value with nowhere to hold them, such as a scalar or a null where the target
				// changed something inside a map, is left out: the target's changes keep the map
				// or list, and the source's change is reported, as one the target overrode.
				// Written first, it replaced the map, and the target's changes had no map to go in.
				if valueHoldsChildren(pathMutation.Value) {
					newMutation.PathMutationMap[path] = pathMutation
				} else {
					childMutCopy := subtractCanonicalMap[childPaths[0]]
					conflicts = append(conflicts, api.MutationConflict{
						Reason:   api.ConflictReasonSubtracted,
						Resource: mutation.Resource,
						Path:     path,
						Source:   pathMutation,
						Target:   &childMutCopy,
					})
				}
				for _, childPath := range childPaths {
					newMutation.PathMutationMap[subtractOriginalPaths[childPath]] = subtractCanonicalMap[childPath]
				}
			} else {
				// No child subtract paths, keep the mutation as-is
				newMutation.PathMutationMap[path] = pathMutation
			}
		}

		// If we removed all path mutations and there are no array reorders or
		// element-rename rewrites to apply either, downgrade an Update to None.
		if len(newMutation.PathMutationMap) == 0 && len(newMutation.ArrayOrders) == 0 &&
			len(newMutation.ArrayElementAliases) == 0 &&
			newMutation.ResourceMutationInfo.MutationType == api.MutationTypeUpdate {
			newMutation.ResourceMutationInfo.MutationType = api.MutationTypeNone
		}

		// Only add if there's something left
		if newMutation.ResourceMutationInfo.MutationType != api.MutationTypeNone || len(result) > 0 {
			result = append(result, newMutation)
		}
	}

	return result, conflicts
}

// FindMutationIndex looks up the mutation index for a specific resource and path
// in a ResourceMutationList. It matches the resource by ResourceTypeAndName,
// handling aliases and scope changes (same pattern as AddMutations).
// For the path, it walks up parent paths to find the most specific mutation index,
// falling back to the resource-level index if no path-level match is found.
// Returns the mutation index and true if found.
//
// parsedData and resourceProvider locate the resource's document, which is what relates a stored
// key to the path a caller looks up by. The two may name one element differently: the record
// names an element of a list with no merge key by its content, and a caller -- NeededPaths -- by
// its index, while either may name a merge-keyed element by its key or by its index. So both are
// compared as written, with only the record's anchors resolved, and wholly positional. Both may be
// nil; the lookup then covers only the paths that match textually.
//
// The record has to describe parsedData (see ReanchorStoredPaths): an anchor written against the
// data before a write names the element as it was, and does not resolve once the write edits it.
func FindMutationIndex(parsedData gaby.Container, mutationSources api.ResourceMutationList,
	resource api.ResourceInfo, path api.ResolvedPath, resourceProvider ResourceProvider) (int64, bool) {
	mutationSources, _ = CanonicalizeStoredMutationPaths(mutationSources, parsedData, resourceProvider)

	idx := api.NewResourceMutationIndex(resourceProvider, mutationSources)
	if parsedData != nil && resourceProvider != nil {
		idx.Counterparts(ConfigurationResources(parsedData, resourceProvider))
	}
	mi, found := idx.Find(resource, nil)
	if !found {
		return 0, false
	}

	rm := mutationSources[mi]

	var doc *gaby.YamlDoc
	if parsedData != nil && resourceProvider != nil {
		doc, _ = FindResourceDoc(parsedData, resourceProvider, &resource)
	}

	// Build a reverse lookup from other forms of the stored keys to mutation info, so that an
	// incoming path matches a stored entry that names an element another way. A stored
	// ?key=value;@index carries its position; an anchor resolves to its element's index, merge
	// keys left as they are; and every associative segment resolves to an index against the
	// document.
	otherForms := make(map[api.ResolvedPath]*api.MutationInfo, len(rm.PathMutationMap))
	digests := newElementDigests()
	for p, info := range rm.PathMutationMap {
		infoCopy := info
		if stripped := api.ResolvedPath(StripAssociativeSegments(string(p))); stripped != p {
			otherForms[stripped] = &infoCopy
		}
		if doc == nil {
			continue
		}
		key := string(p)
		if anchorsResolved, ok := resolveStoredAnchors(doc, key, digests); ok {
			if api.ResolvedPath(anchorsResolved) != p {
				otherForms[api.ResolvedPath(anchorsResolved)] = &infoCopy
			}
			key = anchorsResolved
		}
		if resolved, ok := ResolveAssociativeSegments(doc, key); ok && api.ResolvedPath(resolved) != p {
			otherForms[api.ResolvedPath(resolved)] = &infoCopy
		}
	}

	// Walk up from the most specific path to the least, trying the path as given and wholly
	// positional at each level. Resolving rewrites associative segments one for one, so the two
	// forms walk up together.
	pathSegments := gaby.DotPathToSlice(string(path))
	var positionalSegments []string
	if doc != nil {
		if positional, ok := ResolveAssociativeSegments(doc, string(path)); ok && api.ResolvedPath(positional) != path {
			if segments := gaby.DotPathToSlice(positional); len(segments) == len(pathSegments) {
				positionalSegments = segments
			}
		}
	}
	for depth := len(pathSegments); depth > 0; depth-- {
		candidates := []api.ResolvedPath{api.ResolvedPath(JoinPathSegments(pathSegments[:depth]))}
		if positionalSegments != nil {
			candidates = append(candidates, api.ResolvedPath(JoinPathSegments(positionalSegments[:depth])))
		}
		for _, candidatePath := range candidates {
			if mutInfo, ok := rm.PathMutationMap[candidatePath]; ok {
				return mutInfo.Index, true
			}
			if mutInfo, ok := otherForms[candidatePath]; ok {
				return mutInfo.Index, true
			}
		}
	}

	// No path-level match; fall back to the resource-level index.
	return rm.ResourceMutationInfo.Index, true
}

// SetProtection sets the Protected flag on path-level mutations of a single resource in
// mutations (typically a Unit's accumulated MutationSources), returning the updated list
// and the paths that could not be resolved.
//
// The Protected flag records whether the path is a local override a merge must not
// overwrite: true protects it, false leaves it the merge's to update.
// A merge consumes these stored values, so editing them changes what a subsequent
// upgrade/merge will overwrite.
//
// For each (path, value) in protection:
//
//   - Exact match: the entry at path has its Protected set to value; its other fields
//     (including Value) are left intact.
//   - No exact match: the closest ancestor present in the resource's PathMutationMap (or,
//     failing that, the resource-level mutation) supplies the MutationType and Index, so the
//     new, more-specific entry keeps the same provenance. The entry's Value is taken from the
//     data at path (via YamlSafePathGetDoc) — NOT copied from the ancestor, whose Value is a
//     broader block — and Patch is left empty (it is a line-diff that does not apply to a
//     freshly-set value). Because the protection lookup during PatchMutations walks to the
//     most specific ancestor, this scopes the setting to path without disturbing the ancestor.
//     This mirrors the parent-splitting in SubtractMutations' Case 3.
//
// The empty path addresses the resource as a whole: value is set on the resource-level
// mutation, and its path entries are left as they are. PatchMutations consults the
// resource-level flag before any path, so a resource protected as a whole is withheld from a
// merge entirely -- every change to it, its deletion, and its replacement -- whatever its path
// entries say; they take effect again once it is unprotected. A resource the Unit deleted can
// be protected this way too, which keeps a merge from adding it back.
//
// A path is returned in unresolved (and left unchanged) when its resource is absent, when it
// has neither an ancestor path nor a resource-level mutation to inherit from, or when it does
// not exist in the resource's data (so no Value can be extracted). parsedData and
// resourceProvider are used to locate the resource's document and read the value at each
// path. mutations is modified in place and also returned for convenience.
func SetProtection(parsedData gaby.Container, mutations api.ResourceMutationList, resource api.ResourceInfo, protection map[api.ResolvedPath]bool, resourceProvider ResourceProvider) (api.ResourceMutationList, []api.ResolvedPath) {
	// The record being edited is the stored one, so its keys are read with today's merge keys
	// before a path is looked up in it. Returned as it is edited, so the caller stores the
	// canonical form.
	mutations, _ = CanonicalizeStoredMutationPaths(mutations, parsedData, resourceProvider)

	var unresolved []api.ResolvedPath
	idx := api.NewResourceMutationIndex(resourceProvider, mutations)
	idx.Counterparts(ConfigurationResources(parsedData, resourceProvider))
	mi, found := idx.Find(resource, nil)
	if !found {
		for path := range protection {
			unresolved = append(unresolved, path)
		}
		return mutations, unresolved
	}
	rm := &mutations[mi]
	if rm.PathMutationMap == nil {
		rm.PathMutationMap = make(api.MutationMap)
	}
	doc, _ := FindResourceDoc(parsedData, resourceProvider, &resource)
	// A path into a list with no merge key is typed by position, which is how such a list is
	// addressed from outside, and the record names the element by content. The two meet in
	// positional form, the record's keys resolved against the data they describe.
	byPosition := storedKeysByPosition(doc, rm.PathMutationMap)
	mergeKeyLookup := mergeKeyLookupFor(rm.Resource.ResourceType, resourceProvider)
	for path, protected := range protection {
		if path == "" {
			rm.ResourceMutationInfo.Protected = protected
			continue
		}
		// Stored keys are canonical, as AddMutations writes them: an authored path already
		// is, and one that arrives carrying a ;@index fallback names the same element. The
		// original path is what gets resolved against the data below, where the fallback
		// still earns its keep.
		key := CanonicalMutationPath(path)
		if stored, found := byPosition[key]; found {
			key = stored
		}
		// Exact match: the entry's Value is already correct; just flip the flag.
		if info, ok := rm.PathMutationMap[key]; ok {
			info.Protected = protected
			rm.PathMutationMap[key] = info
			continue
		}
		// Split: inherit MutationType+Index from the closest ancestor (or the
		// resource-level mutation), take Value from the data at path, leave Patch empty.
		_, ancInfo, hasAncestor := api.FindAncestorPath(rm.PathMutationMap, key)
		if !hasAncestor {
			if stored, found := ancestorByPosition(byPosition, key); found {
				ancInfo, hasAncestor = rm.PathMutationMap[stored], true
			}
		}
		if !hasAncestor {
			if rm.ResourceMutationInfo.MutationType == api.MutationTypeNone {
				unresolved = append(unresolved, path)
				continue
			}
			ancInfo = rm.ResourceMutationInfo
		}
		if doc == nil {
			unresolved = append(unresolved, path)
			continue
		}
		resolvedPath, ok := ResolveAssociativeSegments(doc, string(path))
		if !ok {
			unresolved = append(unresolved, path)
			continue
		}
		valueDoc, valueFound, err := YamlSafePathGetDoc(doc, api.ResolvedPath(resolvedPath), true)
		if err != nil || !valueFound || valueDoc == nil {
			unresolved = append(unresolved, path)
			continue
		}
		// Stored as the record keys it, so the next write follows it with the element.
		rm.PathMutationMap[StoredFormOf(doc, key, mergeKeyLookup)] = api.MutationInfo{
			MutationType: ancInfo.MutationType,
			Index:        ancInfo.Index,
			Protected:    protected,
			Value:        valueDoc.String(),
			// Patch intentionally left empty for a freshly-extracted value.
		}
	}
	return mutations, unresolved
}
