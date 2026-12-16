package gaby

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	orderedmap "github.com/wk8/go-ordered-map/v2"
	"sigs.k8s.io/kustomize/kyaml/yaml"
	"sigs.k8s.io/kustomize/kyaml/yaml/merge2"
)

//------------------------------------------------------------------------------

// Error variables similar to gabs
var (
	// ErrOutOfBounds indicates an index was out of bounds.
	ErrOutOfBounds = errors.New("out of bounds")

	// ErrNotObjOrArray is returned when a target is not an object or array type
	// but needs to be for the intended operation.
	ErrNotObjOrArray = errors.New("not an object or array")

	// ErrNotObj is returned when a target is not an object but needs to be for
	// the intended operation.
	ErrNotObj = errors.New("not an object")

	// ErrInvalidQuery is returned when a search query was not valid.
	ErrInvalidQuery = errors.New("invalid search query")

	// ErrNotArray is returned when a target is not an array but needs to be for
	// the intended operation.
	ErrNotArray = errors.New("not an array")

	// ErrPathCollision is returned when creating a path failed because an
	// element collided with an existing value.
	ErrPathCollision = errors.New("encountered value collision whilst building path")

	// ErrInvalidInputObj is returned when the input value was not a
	// map[string]interface{}.
	ErrInvalidInputObj = errors.New("invalid input object")

	// ErrInvalidInputText is returned when the input data could not be parsed.
	ErrInvalidInputText = errors.New("input text could not be parsed")

	// ErrNotFound is returned when a query leaf is not found.
	ErrNotFound = errors.New("field not found")

	// ErrInvalidPath is returned when the filepath was not valid.
	ErrInvalidPath = errors.New("invalid file path")

	// ErrInvalidBuffer is returned when the input buffer contained an invalid
	// YAML string.
	ErrInvalidBuffer = errors.New("input buffer contained invalid YAML")
)

var EmptyDocument = []byte("null")

var (
	r1 *strings.Replacer
	r2 *strings.Replacer
)

func init() {
	r1 = strings.NewReplacer("~1", "/", "~0", "~")
	r2 = strings.NewReplacer("~1", ".", "~0", "~")
}

//------------------------------------------------------------------------------

// YAMLPointerToSlice parses a YAML pointer path and returns the path segments as a slice.
func YAMLPointerToSlice(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	if path[0] != '/' {
		return nil, errors.New("failed to resolve YAML pointer: path must begin with '/'")
	}
	if path == "/" {
		return []string{""}, nil
	}
	hierarchy := strings.Split(path, "/")[1:]
	for i, v := range hierarchy {
		hierarchy[i] = r1.Replace(v)
	}
	return hierarchy, nil
}

// UnescapeDotsInPathSegment unescapes tilde-encoded characters in a path segment.
// Reverses the encoding done by yamlkit.EscapeDotsInPathSegment:
// - ~1 becomes . (dot)
// - ~0 becomes ~ (tilde)
func UnescapeDotsInPathSegment(segment string) string {
	return r2.Replace(segment)
}

// dotPathSegment matches a quoted segment or a normal one. It is compiled once because every
// lookup of a path splits it, and compiling allocates far more than matching.
var dotPathSegment = regexp.MustCompile(`"([^"]+)"|[^.]+`)

// DotPathToSlice returns a slice of path segments parsed out of a dot path.
func DotPathToSlice(path string) []string {
	matches := dotPathSegment.FindAllString(path, -1)

	// Optional: Process each match if needed (similar to r2.Replace(v))
	for i, v := range matches {
		matches[i] = r2.Replace(strings.Trim(v, `"`)) // Remove quotes around the quoted segments
	}

	return matches
}

//------------------------------------------------------------------------------

// YamlDoc references a specific element within a YAML structure.
type YamlDoc struct {
	// an empty document is a doc that contains only comments
	isEmptyDoc bool
	// hasDocComment records that the document was preceded by a "---" separator, and docComment
	// the comment lines above that separator, if any (see SetDocComment). Only a document of a
	// Container has them.
	hasDocComment bool
	docComment    string
	node          *yaml.RNode
}

// DeepCopy returns a copy of the document that shares no nodes with it, so that editing one
// leaves the other as it was. It is several times cheaper than serializing and parsing again.
func (c *YamlDoc) DeepCopy() *YamlDoc {
	if c == nil {
		return nil
	}
	return &YamlDoc{isEmptyDoc: c.isEmptyDoc, hasDocComment: c.hasDocComment, docComment: c.docComment, node: c.node.Copy()}
}

// DeepCopy returns a copy of every document in the container. See YamlDoc.DeepCopy.
func (m Container) DeepCopy() Container {
	if m == nil {
		return nil
	}
	docs := make(Container, len(m))
	for i, doc := range m {
		docs[i] = doc.DeepCopy()
	}
	return docs
}

// Same reports whether two containers hold the same documents in every field rendering reads, so
// that they render to the same text, without rendering either. It costs a walk of both. Documents
// that differ in some field can still render alike, so false says only that they may differ.
func (m Container) Same(other Container) bool {
	if len(m) != len(other) {
		return false
	}
	for i := range m {
		if !m[i].Same(other[i]) {
			return false
		}
	}
	return true
}

// Same reports whether two documents are the same in every field rendering reads. See
// Container.Same.
func (c *YamlDoc) Same(other *YamlDoc) bool {
	if c == nil || other == nil {
		return c == other
	}
	if c.isEmptyDoc != other.isEmptyDoc || c.hasDocComment != other.hasDocComment || c.docComment != other.docComment {
		return false
	}
	if c.node == nil || other.node == nil {
		return c.node == other.node
	}
	return sameNode(c.node.YNode(), other.node.YNode())
}

// sameNode compares every field of two nodes that rendering reads, and their children. An alias is
// rendered by the name of its anchor, its Value, so what it points to is not compared.
func sameNode(a, b *yaml.Node) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Kind != b.Kind || a.Style != b.Style || a.Tag != b.Tag || a.Value != b.Value || a.Anchor != b.Anchor ||
		a.HeadComment != b.HeadComment || a.LineComment != b.LineComment || a.FootComment != b.FootComment ||
		len(a.Content) != len(b.Content) {
		return false
	}
	for i := range a.Content {
		if !sameNode(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}

// Data returns the underlying node of the target element in the YAML structure.
func (c *YamlDoc) Data() interface{} {
	if c == nil {
		return nil
	}
	var v interface{}
	err := c.node.YNode().Decode(&v)
	if err != nil {
		return nil
	}
	return v
}

// DataOrdered returns the underlying data using *orderedmap.OrderedMap[string, interface{}]
// for mapping nodes, preserving the key order from the YAML source.
func (c *YamlDoc) DataOrdered() interface{} {
	if c == nil {
		return nil
	}
	ynode := c.node.YNode()
	if ynode.Kind == yaml.DocumentNode && len(ynode.Content) > 0 {
		return nodeToDataOrdered(ynode.Content[0])
	}
	return nodeToDataOrdered(ynode)
}

func nodeToDataOrdered(node *yaml.Node) interface{} {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case yaml.MappingNode:
		m := orderedmap.New[string, interface{}]()
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i].Value
			val := nodeToDataOrdered(node.Content[i+1])
			m.Set(key, val)
		}
		return m
	case yaml.SequenceNode:
		result := make([]interface{}, len(node.Content))
		for i, child := range node.Content {
			result[i] = nodeToDataOrdered(child)
		}
		return result
	case yaml.ScalarNode:
		// Decode the scalar to its Go type
		var v interface{}
		if err := node.Decode(&v); err != nil {
			return node.Value
		}
		return v
	case yaml.DocumentNode:
		if len(node.Content) > 0 {
			return nodeToDataOrdered(node.Content[0])
		}
		return nil
	default:
		return nil
	}
}

// YNode returns yaml's Node to prevent the decoding process.
func (c *YamlDoc) YNode() *yaml.Node {
	if c == nil {
		return nil
	}
	return c.node.YNode()
}

//------------------------------------------------------------------------------

// Search attempts to find and return a node within the YAML structure by
// following a provided hierarchy of field names to locate the target.
//
// If the search encounters an array then the next hierarchy field name must be
// either an integer which is interpreted as the index of the target, or the
// character '*', in which case all elements are searched with the remaining
// search hierarchy and the results returned within an array.

func (c *YamlDoc) Search(hierarchy ...string) *YamlDoc {
	result, _ := c.searchStrict(hierarchy...)
	return result
}

func (c *YamlDoc) searchStrict(hierarchy ...string) (*YamlDoc, error) {
	if c == nil || c.node == nil {
		return nil, ErrNotFound
	}
	node := c.node
	for target := 0; target < len(hierarchy); target++ {
		pathSeg := hierarchy[target]
		kind := node.YNode().Kind
		switch kind {
		/*case yaml.DocumentNode:
		// Handle the DocumentNode
		if pathSeg == "*" {
			// Handle wildcard to search across all documents
		} else {
			index, err := strconv.Atoi(pathSeg)
			if err != nil {
				return nil, fmt.Errorf("invalid document index '%v'", pathSeg)
			}
			if index < 0 || index >= len(node.Content()) {
				return nil, ErrOutOfBounds
			}
			node = node.
		}*/
		case yaml.MappingNode, yaml.ScalarNode:
			fieldNode, err := node.Pipe(yaml.Get(pathSeg))
			if err != nil {
				return nil, fmt.Errorf("failed to resolve path segment '%v': %v", pathSeg, err)
			}
			if fieldNode == nil {
				return nil, fmt.Errorf("failed to resolve path segment '%v': %w", pathSeg, ErrNotFound)
			}
			node = fieldNode
		case yaml.SequenceNode:
			if pathSeg == "*" {
				var nodes []*yaml.RNode
				elements, err := node.Elements()
				if err != nil {
					return nil, err
				}
				if (target + 1) >= len(hierarchy) {
					nodes = elements
				} else {
					for _, elem := range elements {
						res, err := (&YamlDoc{node: elem}).searchStrict(hierarchy[target+1:]...)
						if err == nil && res != nil {
							nodes = append(nodes, res.node)
						}
					}
				}
				if len(nodes) == 0 {
					return nil, nil
				}
				return &YamlDoc{node: yaml.NewRNode(&yaml.Node{
					Kind:    yaml.SequenceNode,
					Content: nodesToNodes(nodes),
				})}, nil
			}
			index, err := strconv.Atoi(pathSeg)
			if err != nil {
				return nil, fmt.Errorf("failed to resolve path segment '%v': invalid array index", pathSeg)
			}
			elements, err := node.Elements()
			if err != nil {
				return nil, err
			}
			if index < 0 || index >= len(elements) {
				return nil, ErrOutOfBounds
			}
			node = elements[index]
		default:
			return nil, fmt.Errorf("failed to resolve path segment '%v': unexpected node kind %v", pathSeg, kind)
		}
	}
	return &YamlDoc{node: node}, nil
}

func nodesToNodes(rnodes []*yaml.RNode) []*yaml.Node {
	var nodes []*yaml.Node
	for _, rnode := range rnodes {
		nodes = append(nodes, rnode.YNode())
	}
	return nodes
}

// JSONPointerToSlice parses a JSON pointer path
// (https://tools.ietf.org/html/rfc6901) and returns the path segments as a
// slice.
//
// Because the characters '~' (%x7E) and '/' (%x2F) have special meanings in
// gabs paths, '~' needs to be encoded as '~0' and '/' needs to be encoded as
// '~1' when these characters appear in a reference key.
func JSONPointerToSlice(path string) ([]string, error) {
	if path == "" {
		return nil, nil
	}
	if path[0] != '/' {
		return nil, errors.New("failed to resolve JSON pointer: path must begin with '/'")
	}
	if path == "/" {
		return []string{""}, nil
	}
	hierarchy := strings.Split(path, "/")[1:]
	for i, v := range hierarchy {
		hierarchy[i] = r1.Replace(v)
	}
	return hierarchy, nil
}

func (c *YamlDoc) JSONPointer(path string) (*YamlDoc, error) {
	hierarchy, err := JSONPointerToSlice(path)
	if err != nil {
		return nil, err
	}
	return c.searchStrict(hierarchy...)
}

// JSONPointerToPath converts a JSON pointer to a dot path. Each segment is unescaped from the
// pointer's encoding ("~1" for "/", "~0" for "~") and escaped for the dot path's ("~1" for
// ".", "~0" for "~"), so a key holding either character still names one segment.
func JSONPointerToPath(path string) string {
	hierarchy, err := JSONPointerToSlice(path)
	if err != nil {
		// Not a pointer, which has to start with "/"; convert its separators anyway.
		return strings.ReplaceAll(path, "/", ".")
	}
	var b strings.Builder
	for _, segment := range hierarchy {
		b.WriteByte('.')
		b.WriteString(escapeDotPathSegment(segment))
	}
	return b.String()
}

// escapeDotPathSegment escapes a path segment for a dot path, the reverse of
// UnescapeDotsInPathSegment.
func escapeDotPathSegment(segment string) string {
	return strings.ReplaceAll(strings.ReplaceAll(segment, "~", "~0"), ".", "~1")
}

// Path searches the YAML structure following a path in dot notation,
// segments of this path are searched according to the same rules as Search.
func (c *YamlDoc) Path(path string) *YamlDoc {
	return c.Search(DotPathToSlice(path)...)
}

// S is a shorthand alias for Search.
func (c *YamlDoc) S(hierarchy ...string) *YamlDoc {
	return c.Search(hierarchy...)
}

// Exists checks whether a field exists within the hierarchy.
func (c *YamlDoc) Exists(hierarchy ...string) bool {
	res, err := c.searchStrict(hierarchy...)
	return err == nil && res != nil
}

// ExistsP checks whether a dot notation path exists.
func (c *YamlDoc) ExistsP(path string) bool {
	return c.Exists(DotPathToSlice(path)...)
}

// Index attempts to find and return an element within a YAML array by an index.
func (c *YamlDoc) Index(index int) *YamlDoc {
	result, _ := c.index0(index)
	return result
}

func (c *YamlDoc) index0(index int) (*YamlDoc, error) {
	if c == nil || c.node == nil {
		return nil, ErrNotArray
	}
	node := c.node
	if node.YNode().Kind != yaml.SequenceNode {
		return nil, ErrNotArray
	}
	elements, err := node.Elements()
	if err != nil {
		return nil, err
	}
	if index < 0 || index >= len(elements) {
		return nil, ErrOutOfBounds
	}
	return &YamlDoc{node: elements[index]}, nil
}

func (c *YamlDoc) IsEmptyDoc() bool {
	return c.isEmptyDoc || yaml.IsYNodeNilOrEmpty(c.YNode()) || c.YNode().IsZero()
}

func (c *YamlDoc) IsArray() bool {
	if c == nil || c.node == nil {
		return false
	}
	return c.node.YNode().Kind == yaml.SequenceNode
}

// Children returns a slice of all children of an array element. This also works
// for objects; however, the children returned for an object will be in a random
// order, and you lose the names of the returned objects this way. If the
// underlying container value isn't an array or map, nil is returned.
func (c *YamlDoc) Children() []*YamlDoc {
	if c == nil || c.node == nil {
		return nil
	}
	node := c.node
	switch node.YNode().Kind {
	case yaml.SequenceNode:
		elements, err := node.Elements()
		if err != nil {
			return nil
		}
		children := make([]*YamlDoc, len(elements))
		for i, elem := range elements {
			children[i] = &YamlDoc{node: elem}
		}
		return children
	case yaml.MappingNode:
		content := node.YNode().Content
		children := make([]*YamlDoc, 0, len(content)/2)
		for i := 1; i < len(content); i += 2 {
			valueNode := yaml.NewRNode(content[i])
			children = append(children, &YamlDoc{node: valueNode})
		}
		return children
	default:
		return nil
	}
}

// ChildrenMap returns a map of all the children of an object element. If the
// underlying value isn't an object then an empty map is returned.
func (c *YamlDoc) ChildrenMap() map[string]*YamlDoc {
	if c == nil || c.node == nil {
		return map[string]*YamlDoc{}
	}
	node := c.node
	if node.YNode().Kind != yaml.MappingNode {
		return map[string]*YamlDoc{}
	}
	content := node.YNode().Content
	children := make(map[string]*YamlDoc, len(content)/2)
	for i := 0; i < len(content); i += 2 {
		keyNode := content[i]
		valueNode := content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			// Skip non-scalar keys
			continue
		}
		key := keyNode.Value
		children[key] = &YamlDoc{node: yaml.NewRNode(valueNode)}
	}
	return children
}

// Set attempts to set the value of a field located by a hierarchy of field
// names.
func (c *YamlDoc) Set(value interface{}, hierarchy ...string) (*YamlDoc, error) {
	return c.setImpl(value, false, hierarchy...)
}

// SetExpand is like Set but expands arrays on demand when an index is at or
// beyond the current length. Missing elements up to the target index are
// filled with null nodes.
func (c *YamlDoc) SetExpand(value interface{}, hierarchy ...string) (*YamlDoc, error) {
	return c.setImpl(value, true, hierarchy...)
}

// looksLikeSequenceIndex reports whether a path segment would be interpreted
// as a sequence index ("-" for append, or a non-negative integer for indexing)
// by the SequenceNode case in setImpl/searchStrict. Used to decide whether to
// coerce a null intermediate into a sequence or a mapping.
func looksLikeSequenceIndex(s string) bool {
	if s == "-" {
		return true
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 0
}

func (c *YamlDoc) setImpl(value interface{}, expandArrays bool, hierarchy ...string) (*YamlDoc, error) {
	if c == nil {
		return nil, ErrInvalidInputObj
	}
	node := c.node
	for target := 0; target < len(hierarchy); target++ {
		pathSeg := hierarchy[target]
		kind := node.YNode().Kind
		// Coerce a null scalar (e.g. `annotations:` with no value) into an
		// empty container so we can descend into it. This mirrors yq/jq
		// semantics where `.a.b = x` on `a: null` creates an intermediate.
		// The current path segment decides the kind: a non-negative integer
		// or "-" indicates sequence indexing; anything else is a map key.
		// A non-null scalar still falls through to the default error case.
		if kind == yaml.ScalarNode && node.YNode().Tag == yaml.NodeTagNull {
			yn := node.YNode()
			yn.Value = ""
			if looksLikeSequenceIndex(pathSeg) {
				yn.Kind = yaml.SequenceNode
				yn.Tag = yaml.NodeTagSeq
				kind = yaml.SequenceNode
			} else {
				yn.Kind = yaml.MappingNode
				yn.Tag = yaml.NodeTagMap
				kind = yaml.MappingNode
			}
		}
		switch kind {
		case yaml.MappingNode:
			// Check if field exists
			fieldNode, err := node.Pipe(yaml.Get(pathSeg))
			if err != nil {
				return nil, err
			}
			if fieldNode == nil {
				// Create new field
				newNode := &yaml.Node{}
				if target == len(hierarchy)-1 {
					// Last segment, set the value
					err := setValue(newNode, value)
					if err != nil {
						return nil, err
					}
				} else {
					// Intermediate segment, create a mapping node
					newNode.Kind = yaml.MappingNode
				}
				rNode := yaml.NewRNode(newNode)
				if newNode.Tag == yaml.NodeTagNull {
					rNode.ShouldKeep = true
				}
				err = node.PipeE(yaml.SetField(pathSeg, rNode))
				if err != nil {
					return nil, err
				}
				fieldNode, err = node.Pipe(yaml.Get(pathSeg))
				if err != nil {
					return nil, err
				}
			} else if target == len(hierarchy)-1 {
				// Overwrite existing field
				err := setValue(fieldNode.YNode(), value)
				if err != nil {
					return nil, err
				}
				moveKeyLineCommentToEmptyCollection(node.YNode(), pathSeg, fieldNode.YNode())
			}
			node = fieldNode
		case yaml.SequenceNode:
			if pathSeg == "-" {
				// Append to sequence
				newNode := &yaml.Node{}
				if target == len(hierarchy)-1 {
					err := setValue(newNode, value)
					if err != nil {
						return nil, err
					}
				} else {
					newNode.Kind = yaml.MappingNode
				}
				err := node.PipeE(yaml.Append(newNode))
				if err != nil {
					return nil, err
				}
				elements, err := node.Elements()
				if err != nil {
					return nil, err
				}
				node = elements[len(elements)-1]
			} else {
				index, err := strconv.Atoi(pathSeg)
				if err != nil {
					return nil, fmt.Errorf("invalid array index '%v': %v", pathSeg, err)
				}
				elements, err := node.Elements()
				if err != nil {
					return nil, err
				}
				if index < 0 {
					return nil, ErrOutOfBounds
				}
				if index >= len(elements) {
					if !expandArrays {
						return nil, ErrOutOfBounds
					}
					// Expand the array with null nodes up to and including the target index.
					for i := len(elements); i <= index; i++ {
						newNode := &yaml.Node{}
						if i == index && target == len(hierarchy)-1 {
							err := setValue(newNode, value)
							if err != nil {
								return nil, err
							}
						} else if i == index {
							newNode.Kind = yaml.MappingNode
						} else {
							newNode.Kind = yaml.ScalarNode
							newNode.Value = "null"
							newNode.Tag = yaml.NodeTagNull
						}
						err := node.PipeE(yaml.Append(newNode))
						if err != nil {
							return nil, err
						}
					}
					elements, err = node.Elements()
					if err != nil {
						return nil, err
					}
					node = elements[index]
					if target == len(hierarchy)-1 {
						// Value was already set during expansion
						break
					}
				} else {
					node = elements[index]
					if target == len(hierarchy)-1 {
						err := setValue(node.YNode(), value)
						if err != nil {
							return nil, err
						}
					}
				}
			}
		default:
			return nil, fmt.Errorf("unexpected node kind %v at path segment '%v'", kind, pathSeg)
		}
	}
	return &YamlDoc{node: node}, nil
}

// setValue replaces the value of node. A *yaml.Node or *yaml.RNode value replaces the whole
// node, comments and style included. Any other value is converted to YAML and keeps the node's
// comments, and its style when its kind and tag are unchanged: a quoted string stays quoted and a
// flow sequence stays flow, but a number set over a quoted string is written as a number. A style
// the new value needs to be read back replaces the node's: a string that starts with a tab and
// holds a newline is double-quoted even over a literal block.
func setValue(node *yaml.Node, value interface{}) error {
	switch v := value.(type) {
	case *yaml.Node:
		// direct copy without decoding
		// by using yaml.Node, we solved key/value reordering problem
		// caused by decoding YAML maps into Go's maps, and back again.
		*node = *v
		return nil
	case *yaml.RNode:
		if v == nil || v.YNode() == nil {
			return setValue(node, nil)
		}
		*node = *v.YNode()
		return nil
	}
	replacement := &yaml.Node{}
	if err := buildValue(replacement, value); err != nil {
		return err
	}
	if node.Kind != replacement.Kind || node.Tag != replacement.Tag {
		node.Style = 0
	}
	// A style the new value needs to be read back, such as the double quotes of a string that
	// starts with a tab and holds a newline, replaces whatever style the node had.
	if replacement.Style != 0 {
		node.Style = replacement.Style
	}
	if node.Kind != replacement.Kind {
		// A block mapping or sequence has no line of its own for a line comment: yaml.v3
		// renders one on the value node after whatever follows it, or not at all. Keep it
		// with the value by making it the head comment of the first child.
		if node.LineComment != "" && len(replacement.Content) > 0 {
			first := replacement.Content[0]
			first.HeadComment = joinComments(node.LineComment, first.HeadComment)
			node.LineComment = ""
		}
	}
	node.Kind = replacement.Kind
	node.Tag = replacement.Tag
	node.Value = replacement.Value
	node.Content = replacement.Content
	return nil
}

// moveKeyLineCommentToEmptyCollection moves the line comment of a mapping key onto its value
// when the value is an empty mapping or sequence. yaml.v3 writes such a value, which is always
// in flow style, on the line after a commented key, where it is not valid YAML; on the value it
// renders as "key: {} # comment".
func moveKeyLineCommentToEmptyCollection(mapping *yaml.Node, key string, value *yaml.Node) {
	if (value.Kind != yaml.MappingNode && value.Kind != yaml.SequenceNode) || len(value.Content) > 0 {
		return
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		keyNode := mapping.Content[i]
		if keyNode.Value != key || mapping.Content[i+1] != value || keyNode.LineComment == "" {
			continue
		}
		value.LineComment = joinComments(keyNode.LineComment, value.LineComment)
		keyNode.LineComment = ""
		return
	}
}

// joinComments joins comment text, each on its own lines, skipping empty ones.
func joinComments(comments ...string) string {
	var nonEmpty []string
	for _, c := range comments {
		if c != "" {
			nonEmpty = append(nonEmpty, c)
		}
	}
	return strings.Join(nonEmpty, "\n")
}

// buildValue fills an empty node from a Go value.
func buildValue(node *yaml.Node, value interface{}) error {
	switch v := value.(type) {
	case string:
		node.Kind = yaml.ScalarNode
		node.Value = v
		node.Tag = yaml.NodeTagString
		if style := stringStyle(v); style != 0 {
			node.Style = style
		}
	case int:
		node.Kind = yaml.ScalarNode
		node.Value = strconv.Itoa(v)
		node.Tag = yaml.NodeTagInt
	case bool:
		node.Kind = yaml.ScalarNode
		node.Value = strconv.FormatBool(v)
		node.Tag = yaml.NodeTagBool
	case int64:
		node.Kind = yaml.ScalarNode
		node.Value = strconv.FormatInt(v, 10)
		node.Tag = yaml.NodeTagInt
	case float64:
		node.Kind = yaml.ScalarNode
		node.Value = fmt.Sprintf("%v", v)
		node.Tag = yaml.NodeTagFloat
	case map[string]interface{}:
		node.Kind = yaml.MappingNode
		node.Tag = yaml.NodeTagMap
		for key, val := range v {
			childNode := &yaml.Node{}
			err := setValue(childNode, val)
			if err != nil {
				return err
			}
			node.Content = append(node.Content, &yaml.Node{
				Kind:  yaml.ScalarNode,
				Value: key,
				Tag:   yaml.NodeTagString,
			}, childNode)
		}
	case *orderedmap.OrderedMap[string, interface{}]:
		node.Kind = yaml.MappingNode
		node.Tag = yaml.NodeTagMap
		for pair := v.Oldest(); pair != nil; pair = pair.Next() {
			childNode := &yaml.Node{}
			err := setValue(childNode, pair.Value)
			if err != nil {
				return err
			}
			node.Content = append(node.Content, &yaml.Node{
				Kind:  yaml.ScalarNode,
				Value: pair.Key,
				Tag:   yaml.NodeTagString,
			}, childNode)
		}
	case []interface{}:
		node.Kind = yaml.SequenceNode
		node.Tag = yaml.NodeTagSeq
		for _, val := range v {
			childNode := &yaml.Node{}
			err := setValue(childNode, val)
			if err != nil {
				return err
			}
			node.Content = append(node.Content, childNode)
		}
	case nil:
		node.Kind = yaml.ScalarNode
		node.Value = "null"
		node.Tag = yaml.NodeTagNull
	default:
		return fmt.Errorf("unsupported value type: %T", value)
	}
	return nil
}

// SetP sets the value of a field at a path using dot notation.
func (c *YamlDoc) SetP(value interface{}, path string) (*YamlDoc, error) {
	return c.Set(value, DotPathToSlice(path)...)
}

// SetDocP sets the value of a field to a YamlDoc at a path using dot notation.
func (c *YamlDoc) SetDocP(doc *YamlDoc, path string) (*YamlDoc, error) {
	return c.Set(doc.node.YNode(), DotPathToSlice(path)...)
}

// SetExpandP is like SetP but expands arrays on demand.
func (c *YamlDoc) SetExpandP(value interface{}, path string) (*YamlDoc, error) {
	return c.SetExpand(value, DotPathToSlice(path)...)
}

// SetDocExpandP is like SetDocP but expands arrays on demand.
func (c *YamlDoc) SetDocExpandP(doc *YamlDoc, path string) (*YamlDoc, error) {
	return c.SetExpand(doc.node.YNode(), DotPathToSlice(path)...)
}

// SetIndex attempts to set a value of an array element based on an index.
func (c *YamlDoc) SetIndex(value interface{}, index int) (*YamlDoc, error) {
	if c == nil || c.node == nil {
		return nil, ErrNotArray
	}
	node := c.node
	if node.YNode().Kind != yaml.SequenceNode {
		return nil, ErrNotArray
	}
	elements := node.YNode().Content
	if index < 0 || index >= len(elements) {
		return nil, ErrOutOfBounds
	}

	// Convert the value to a *yaml.Node
	newNode := &yaml.Node{}
	err := setValue(newNode, value)
	if err != nil {
		return nil, err
	}

	// Replace the element at the specified index
	elements[index] = newNode

	return &YamlDoc{node: yaml.NewRNode(newNode)}, nil
}

// SetYAMLPointer parses a YAML pointer path and sets the leaf to a value. Returns
// an error if the pointer could not be resolved due to missing fields.
func (c *YamlDoc) SetYAMLPointer(value interface{}, path string) (*YamlDoc, error) {
	hierarchy, err := YAMLPointerToSlice(path)
	if err != nil {
		return nil, err
	}
	return c.Set(value, hierarchy...)
}

// Object creates a new YAML object at a target path. Returns an error if the
// path contains a collision with a non object type.
func (c *YamlDoc) Object(hierarchy ...string) (*YamlDoc, error) {
	return c.Set(map[string]interface{}{}, hierarchy...)
}

// ObjectP creates a new YAML object at a target path using dot notation.
// Returns an error if the path contains a collision with a non object type.
func (c *YamlDoc) ObjectP(path string) (*YamlDoc, error) {
	return c.Object(DotPathToSlice(path)...)
}

// ObjectI creates a new YAML object at an array index. Returns an error if the
// object is not an array or the index is out of bounds.
func (c *YamlDoc) ObjectI(index int) (*YamlDoc, error) {
	return c.SetIndex(map[string]interface{}{}, index)
}

// Array creates a new YAML array at a path. Returns an error if the path
// contains a collision with a non object type.
func (c *YamlDoc) Array(hierarchy ...string) (*YamlDoc, error) {
	return c.Set([]interface{}{}, hierarchy...)
}

// ArrayP creates a new YAML array at a path using dot notation. Returns an
// error if the path contains a collision with a non object type.
func (c *YamlDoc) ArrayP(path string) (*YamlDoc, error) {
	return c.Array(DotPathToSlice(path)...)
}

// ArrayI creates a new YAML array within an array at an index. Returns an error
// if the element is not an array or the index is out of bounds.
func (c *YamlDoc) ArrayI(index int) (*YamlDoc, error) {
	return c.SetIndex([]interface{}{}, index)
}

// ArrayOfSize creates a new YAML array of a particular size at a path. Returns
// an error if the path contains a collision with a non object type.
func (c *YamlDoc) ArrayOfSize(size int, hierarchy ...string) (*YamlDoc, error) {
	a := make([]interface{}, size)
	return c.Set(a, hierarchy...)
}

// ArrayOfSizeP creates a new YAML array of a particular size at a path using
// dot notation. Returns an error if the path contains a collision with a non
// object type.
func (c *YamlDoc) ArrayOfSizeP(size int, path string) (*YamlDoc, error) {
	return c.ArrayOfSize(size, DotPathToSlice(path)...)
}

// ArrayOfSizeI creates a new YAML array of a particular size within an array at
// an index. Returns an error if the element is not an array or the index is out
// of bounds.
func (c *YamlDoc) ArrayOfSizeI(size, index int) (*YamlDoc, error) {
	a := make([]interface{}, size)
	return c.SetIndex(a, index)
}

type ElementRemover struct {
	Index int
}

func (er ElementRemover) Filter(node *yaml.RNode) (*yaml.RNode, error) {
	seqNode := node.YNode()
	if seqNode.Kind != yaml.SequenceNode {
		return node, fmt.Errorf("node is not a sequence")
	}
	if er.Index < 0 || len(seqNode.Content) <= er.Index {
		return node, ErrOutOfBounds
	}
	seqNode.Content = append(seqNode.Content[:er.Index], seqNode.Content[er.Index+1:]...)
	return node, nil
}

// Delete an element at a path.
func (c *YamlDoc) Delete(hierarchy ...string) error {
	if c == nil || c.node == nil {
		return ErrNotObj
	}
	if len(hierarchy) == 0 {
		return ErrInvalidQuery
	}
	// ConfigHub local fix: traverse intermediate segments using the same logic
	// as searchStrict so that integer segments resolve into sequence elements.
	// The original implementation only used yaml.Get, which is mapping-only.
	node := c.node
	for target := 0; target < len(hierarchy)-1; target++ {
		pathSeg := hierarchy[target]
		switch node.YNode().Kind {
		case yaml.MappingNode, yaml.ScalarNode:
			fieldNode, err := node.Pipe(yaml.Get(pathSeg))
			if err != nil {
				return err
			}
			if fieldNode == nil {
				return ErrNotFound
			}
			node = fieldNode
		case yaml.SequenceNode:
			index, err := strconv.Atoi(pathSeg)
			if err != nil {
				return fmt.Errorf("failed to resolve path segment '%v': invalid array index", pathSeg)
			}
			elements, err := node.Elements()
			if err != nil {
				return err
			}
			if index < 0 || index >= len(elements) {
				return ErrOutOfBounds
			}
			node = elements[index]
		default:
			return fmt.Errorf("failed to resolve path segment '%v': unexpected node kind %v", pathSeg, node.YNode().Kind)
		}
	}
	lastSeg := hierarchy[len(hierarchy)-1]
	if node.YNode().Kind == yaml.SequenceNode {
		index, err := strconv.Atoi(lastSeg)
		if err != nil {
			return fmt.Errorf("failed to resolve path segment '%v': invalid array index", lastSeg)
		}
		if err := node.PipeE(ElementRemover{Index: index}); err != nil {
			return err
		}
	} else {
		// lastSeg is a string key
		if err := node.PipeE(yaml.Clear(lastSeg)); err != nil {
			return err
		}
	}
	return nil
}

// DeleteP deletes an element at a path using dot notation.
func (c *YamlDoc) DeleteP(path string) error {
	return c.Delete(DotPathToSlice(path)...)
}

func (c *YamlDoc) GetComments() string {
	ynode := c.YNode()
	// Combine all the associated comments into one string.
	comments := []string{}
	if ynode.HeadComment != "" {
		comments = append(comments, ynode.HeadComment)
	}
	if ynode.LineComment != "" {
		comments = append(comments, ynode.LineComment)
	}
	if ynode.FootComment != "" {
		comments = append(comments, ynode.FootComment)
	}
	return strings.Join(comments, "\n")
}

func (c *YamlDoc) SetComment(comment string) {
	ynode := c.YNode()
	// Note: currently setting HeadComment puts the comment AFTER the line.
	// FootComment does also, but with an extra newline after.
	// kyaml also doesn't associate those comment positions with the field they appear adjacent to
	// when parsing.
	// So just set the LineComment, which DTRT.
	ynode.LineComment = comment
}

// commentKeyPrefix is the prefix for $comment$ map keys used to store comments
// as structured data. This constant must match yamlkit.CommentKeyPrefix.
const commentKeyPrefix = "$comment$"

// IsCommentKey returns true if the key starts with the $comment$ prefix
// and contains a valid comment type (head, line, or foot) followed by "$".
// Matches keys like "$comment$head$foo" and "$comment$line$" (empty target).
func IsCommentKey(key string) bool {
	if !strings.HasPrefix(key, commentKeyPrefix) {
		return false
	}
	rest := key[len(commentKeyPrefix):]
	return strings.HasPrefix(rest, "head$") || strings.HasPrefix(rest, "line$") || strings.HasPrefix(rest, "foot$")
}

// StripCommentKeys returns a deep copy of this document with all $comment$ keys
// removed from mapping nodes. Useful before JSON schema validation or other
// operations that don't understand comment keys.
func (c *YamlDoc) StripCommentKeys() *YamlDoc {
	if c == nil || c.node == nil {
		return c
	}
	// Deep copy via round-trip through bytes
	data := c.Bytes()
	copy, err := ParseYAML(data)
	if err != nil {
		return c
	}
	stripCommentKeysFromNode(copy.node.YNode())
	return copy
}

func stripCommentKeysFromNode(node *yaml.Node) {
	if node == nil {
		return
	}
	switch node.Kind {
	case yaml.DocumentNode:
		for _, child := range node.Content {
			stripCommentKeysFromNode(child)
		}
	case yaml.MappingNode:
		// Remove $comment$ key-value pairs and recurse into remaining values
		var filtered []*yaml.Node
		for i := 0; i < len(node.Content)-1; i += 2 {
			keyNode := node.Content[i]
			valueNode := node.Content[i+1]
			if keyNode.Kind == yaml.ScalarNode && IsCommentKey(keyNode.Value) {
				continue
			}
			filtered = append(filtered, keyNode, valueNode)
			stripCommentKeysFromNode(valueNode)
		}
		node.Content = filtered
	case yaml.SequenceNode:
		for _, child := range node.Content {
			stripCommentKeysFromNode(child)
		}
	}
}

// BytesWithoutCommentKeys returns the YAML bytes of this document with all
// $comment$ keys removed.
func (c *YamlDoc) BytesWithoutCommentKeys() []byte {
	return c.StripCommentKeys().Bytes()
}

// MarshalJSONWithoutCommentKeys returns the JSON encoding of this document
// with all $comment$ keys removed.
func (c *YamlDoc) MarshalJSONWithoutCommentKeys() ([]byte, error) {
	return c.StripCommentKeys().MarshalJSON()
}

// GetCommentKeys returns the comments of the key or sequence element a path names, as comment keys
// hold them. Each is read from its comment key beside the key when the document holds one, and from
// the nodes otherwise (see ChildrenWithComments), so a document of either form gives the same
// result.
func (c *YamlDoc) GetCommentKeys(path string) (head, line, foot string) {
	holder, commentKeys, ok := c.commentHolder(path)
	if !ok {
		return
	}
	var texts [3]string
	for i, commentKey := range commentKeys {
		if j := mappingKeyIndex(holder.node.YNode(), commentKey); j >= 0 {
			texts[i] = contentNode(holder.node.YNode()).Content[j+1].Value
		} else {
			texts[i], _ = holder.commentAt(commentKey)
		}
	}
	return texts[0], texts[1], texts[2]
}

// SetCommentKey sets the comment of the given type ("head", "line" or "foot") of the key or
// sequence element a path names; empty text removes it. A comment the document holds as a key is
// set as the key, and any other on the node, unless its target is not there, in which case the key
// is set.
func (c *YamlDoc) SetCommentKey(path string, commentType string, text string) error {
	if i := commentTypeIndex(commentType); i >= 0 {
		holder, commentKeys, ok := c.commentHolder(path)
		if ok && mappingKeyIndex(holder.node.YNode(), commentKeys[i]) < 0 && holder.SetCommentAt(commentKeys[i], text) {
			return nil
		}
	}
	segments := DotPathToSlice(path)
	if len(segments) == 0 {
		return ErrInvalidPath
	}
	lastSeg := segments[len(segments)-1]
	_, err := c.Set(text, append(segments[:len(segments)-1:len(segments)-1], commentKeyFor(commentType, lastSeg))...)
	return err
}

// DeleteCommentKeysForPath removes the comments of the key or sequence element a path names,
// whether held as keys or on the nodes.
func (c *YamlDoc) DeleteCommentKeysForPath(path string) error {
	holder, commentKeys, ok := c.commentHolder(path)
	if !ok {
		return nil
	}
	for _, commentKey := range commentKeys {
		// The first removes a comment key, if there is one, and the second the node comment.
		holder.SetCommentAt(commentKey, "")
		holder.SetCommentAt(commentKey, "")
	}
	return nil
}

// commentHolder returns the document that holds, or would hold, the comment keys of the key or
// sequence element a path names, and those keys in the order of commentTypes: the mapping that
// holds the key, with keys naming it, or the element, with keys of an empty target.
func (c *YamlDoc) commentHolder(path string) (*YamlDoc, [3]string, bool) {
	var commentKeys [3]string
	segments := DotPathToSlice(path)
	if len(segments) == 0 {
		return nil, commentKeys, false
	}
	parent := c.Search(segments[:len(segments)-1]...)
	if parent == nil || parent.node == nil {
		return nil, commentKeys, false
	}
	holder, target := parent, segments[len(segments)-1]
	if parent.node.YNode().Kind == yaml.SequenceNode {
		holder, target = parent.Search(target), ""
		if holder == nil || holder.node == nil {
			return nil, commentKeys, false
		}
	}
	for i, commentType := range commentTypes {
		commentKeys[i] = commentKeyFor(commentType, target)
	}
	return holder, commentKeys, true
}

// commentTypeIndex returns the index of a comment type in commentTypes, or -1.
func commentTypeIndex(commentType string) int {
	for i, t := range commentTypes {
		if t == commentType {
			return i
		}
	}
	return -1
}

// ExtractCommentsToKeys walks the YAML document tree and converts native
// HeadComment/LineComment/FootComment on nodes into $comment$ sibling keys
// in the parent mapping. Clears the original node comments.
func (c *YamlDoc) ExtractCommentsToKeys() error {
	if c == nil || c.node == nil {
		return nil
	}
	node := c.node.YNode()
	if node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		return extractCommentsFromMapping(node.Content[0])
	}
	return extractCommentsFromMapping(node)
}

func extractCommentsFromMapping(node *yaml.Node) error {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}

	// Collect comments to add as keys
	var entries []commentEntry

	for i := 0; i < len(node.Content)-1; i += 2 {
		keyNode := node.Content[i]
		valueNode := node.Content[i+1]

		if keyNode.Kind != yaml.ScalarNode {
			continue
		}
		// Skip existing comment keys
		if IsCommentKey(keyNode.Value) {
			continue
		}

		key := keyNode.Value

		for _, commentType := range commentTypes {
			if comment := entryComment(keyNode, valueNode, commentType); comment != "" {
				entries = append(entries, commentEntry{
					commentKey: commentKeyFor(commentType, key),
					text:       commentKeyText(comment),
				})
				setEntryComment(keyNode, valueNode, commentType, "")
			}
		}

		// Recurse into child mappings and sequence elements
		if valueNode.Kind == yaml.MappingNode {
			extractCommentsFromMapping(valueNode)
		} else if valueNode.Kind == yaml.SequenceNode {
			for _, elem := range valueNode.Content {
				if elem.Kind == yaml.MappingNode {
					extractCommentsFromMapping(elem)
				}
			}
		}
	}

	// Insert comment key-value pairs into the mapping
	for _, entry := range entries {
		newContent := make([]*yaml.Node, 0, len(node.Content)+2)
		inserted := false
		// Insert each comment key just before its target data key
		targetKey := strings.TrimPrefix(entry.commentKey, commentKeyPrefix)
		targetKey = targetKey[strings.Index(targetKey, "$")+1:]
		for i := 0; i < len(node.Content)-1; i += 2 {
			kn := node.Content[i]
			if !inserted && kn.Kind == yaml.ScalarNode && kn.Value == targetKey {
				newContent = append(newContent,
					&yaml.Node{Kind: yaml.ScalarNode, Value: entry.commentKey, Tag: "!!str"},
					&yaml.Node{Kind: yaml.ScalarNode, Value: entry.text, Tag: "!!str"},
				)
				inserted = true
			}
			newContent = append(newContent, node.Content[i], node.Content[i+1])
		}
		if !inserted {
			// Append at end if target not found
			newContent = append(newContent,
				&yaml.Node{Kind: yaml.ScalarNode, Value: entry.commentKey, Tag: "!!str"},
				&yaml.Node{Kind: yaml.ScalarNode, Value: entry.text, Tag: "!!str"},
			)
		}
		node.Content = newContent
	}

	return nil
}

// commentKeyText is the text a $comment$ key holds for a YAML comment: its lines without their
// comment markers, as the comment keys of the other formats hold theirs. A marker is a "#" and the
// space after it, if there is one, so "## Heading" is "# Heading". A line that is only a marker is
// an empty line of the text.
func commentKeyText(comment string) string {
	lines := strings.Split(comment, "\n")
	for i, line := range lines {
		line = strings.TrimLeft(line, " \t")
		lines[i] = strings.TrimPrefix(strings.TrimPrefix(line, "# "), "#")
	}
	return strings.Join(lines, "\n")
}

// yamlComment is the YAML comment for the text a $comment$ key holds, each of its lines marked.
//
// Keys once held a comment with only its first line's marker removed, and such text is still
// stored -- a value a Unit records as what set a path, or a withheld change. It is recognized by
// every line after the first being marked, or empty, and only its first line is marked. Text
// written since is read the same way only when every line after its first began with "##", which
// loses one "#" from each of those lines.
func yamlComment(text string) string {
	lines := strings.Split(text, "\n")
	if markedAfterFirstLine(lines) {
		return "# " + text
	}
	for i, line := range lines {
		switch {
		case line == "":
			lines[i] = "#"
		case strings.HasPrefix(line, "#"):
			// A line that began "##", as a heading in a comment does.
			lines[i] = "#" + line
		default:
			lines[i] = "# " + line
		}
	}
	return strings.Join(lines, "\n")
}

// markedAfterFirstLine reports whether the lines after the first all carry a comment marker or are
// empty, and at least one carries a marker.
func markedAfterFirstLine(lines []string) bool {
	marked := false
	for _, line := range lines[1:] {
		switch {
		case strings.HasPrefix(line, "#"):
			marked = true
		case line != "":
			return false
		}
	}
	return marked
}

// HoldsOnlyCommentKeys reports whether the document is a mapping that holds comment keys and
// nothing else. Its comments turned into the comments they name would leave an empty mapping, and
// an empty document is no document (see ParseAll).
func (c *YamlDoc) HoldsOnlyCommentKeys() bool {
	if c == nil || c.node == nil {
		return false
	}
	node := contentNode(c.node.YNode())
	if node == nil || node.Kind != yaml.MappingNode || len(node.Content) == 0 {
		return false
	}
	for i := 0; i < len(node.Content); i += 2 {
		if !IsCommentKey(node.Content[i].Value) {
			return false
		}
	}
	return true
}

// commentEntry is used during ExtractCommentsToKeys to collect comment key-value pairs.
type commentEntry struct {
	commentKey string
	text       string
}

// InjectCommentsFromKeys walks the YAML document and converts $comment$ sibling keys
// back into HeadComment/LineComment/FootComment on the corresponding data nodes.
// Removes the $comment$ keys from the document.
//
// A document comment key ($comment$head$ at the root), which documents held before the document
// comment was kept beside them, becomes the document's comment (see SetDocComment).
func (c *YamlDoc) InjectCommentsFromKeys() error {
	if c == nil || c.node == nil {
		return nil
	}
	if err := injectCommentsIntoMapping(contentNode(c.node.YNode()), true, false); err != nil {
		return err
	}
	c.takeDocCommentKey()
	c.takeDocFootKey()
	return nil
}

// injectCommentsIntoMapping turns the comment keys of a mapping, and of the mappings under it, into
// the comments they name. A key with an empty target names the comment of the node that holds it:
// at the root, the document's own comments, which InjectCommentsFromKeys takes from the keys left
// in place, and in a sequence element, the element's own comments. A mapping that is neither has
// no comment of its own a path names, so such a key is left as a key.
func injectCommentsIntoMapping(node *yaml.Node, root, element bool) error {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}

	// First, collect all comment keys and their targets
	type commentInfo struct {
		commentType string // "head", "line", or "foot"
		targetKey   string
		text        string
	}
	var commentInfos []commentInfo

	for i := 0; i < len(node.Content)-1; i += 2 {
		keyNode := node.Content[i]
		valueNode := node.Content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			continue
		}
		if IsCommentKey(keyNode.Value) {
			rest := keyNode.Value[len(commentKeyPrefix):]
			colonIdx := strings.Index(rest, "$")
			if colonIdx >= 0 {
				commentInfos = append(commentInfos, commentInfo{
					commentType: rest[:colonIdx],
					targetKey:   rest[colonIdx+1:],
					text:        valueNode.Value,
				})
			}
		}
	}

	// Apply comments to their target key nodes and remove comment keys
	var filtered []*yaml.Node
	for i := 0; i < len(node.Content)-1; i += 2 {
		keyNode := node.Content[i]
		valueNode := node.Content[i+1]
		if keyNode.Kind == yaml.ScalarNode && IsCommentKey(keyNode.Value) {
			if _, target, _ := parseCommentKey(keyNode.Value); target == "" && !element &&
				(!root || keyNode.Value == docCommentKey || keyNode.Value == docFootKey) {
				filtered = append(filtered, keyNode, valueNode)
			}
			continue // Skip other comment keys — they'll be applied to target nodes
		}
		// Apply any matching comments to this key
		if keyNode.Kind == yaml.ScalarNode {
			for _, ci := range commentInfos {
				if ci.targetKey == keyNode.Value {
					setEntryComment(keyNode, valueNode, ci.commentType, yamlComment(ci.text))
				}
			}
		}
		filtered = append(filtered, keyNode, valueNode)

		// Recurse into child mappings and sequence elements
		if valueNode.Kind == yaml.MappingNode {
			injectCommentsIntoMapping(valueNode, false, false)
		} else if valueNode.Kind == yaml.SequenceNode {
			for _, elem := range valueNode.Content {
				if elem.Kind == yaml.MappingNode {
					injectCommentsIntoMapping(elem, false, true)
				}
			}
		}
	}
	node.Content = filtered
	if element {
		for _, ci := range commentInfos {
			if ci.targetKey == "" {
				setNodeComment(node, ci.commentType, yamlComment(ci.text))
			}
		}
	}

	return nil
}

// MergeFn merges two objects using a provided function to resolve collisions.
//
// The collision function receives two interface{} arguments, destination (the
// original object) and source (the object being merged into the destination),
// decoded as Data decodes them. Whichever value is returned becomes the new value in the destination object
// at the location of the collision.
func (c *YamlDoc) MergeFn(source *YamlDoc, collisionFn func(destination, source interface{}) interface{}) error {
	if source.node.YNode().Kind != yaml.MappingNode {
		return nil
	}

	var recursiveFn func(destNode, sourceNode *yaml.RNode, path []string) error

	recursiveFn = func(destNode, sourceNode *yaml.RNode, path []string) error {
		if destNode.YNode().Kind == yaml.MappingNode && sourceNode.YNode().Kind == yaml.MappingNode {
			sourceFields, err := sourceNode.Fields()
			if err != nil {
				return err
			}
			for _, key := range sourceFields {
				newPath := append(path, key)
				sourceValueNode, err := sourceNode.Pipe(yaml.Get(key))
				if err != nil {
					return err
				}
				destValueNode, err := destNode.Pipe(yaml.Get(key))
				if err != nil {
					return err
				}
				if destValueNode == nil {
					// Key does not exist in dest, set it
					err := destNode.PipeE(yaml.SetField(key, sourceValueNode))
					if err != nil {
						return err
					}
				} else {
					// Key exists in dest, need to resolve collision
					if destValueNode.YNode().Kind == yaml.MappingNode && sourceValueNode.YNode().Kind == yaml.MappingNode {
						// Both are mappings, recurse
						err := recursiveFn(destValueNode, sourceValueNode, newPath)
						if err != nil {
							return err
						}
					} else {
						// Not both mappings, resolve collision
						destValue := (&YamlDoc{node: destValueNode}).Data()
						sourceValue := (&YamlDoc{node: sourceValueNode}).Data()
						resolvedValue := collisionFn(destValue, sourceValue)
						// Set the resolved value in dest
						newValueNode := &yaml.Node{}
						err = setValue(newValueNode, resolvedValue)
						if err != nil {
							return err
						}
						err = destNode.PipeE(yaml.SetField(key, yaml.NewRNode(newValueNode)))
						if err != nil {
							return err
						}
					}
				}
			}
		} else {
			// Nodes are not both mappings, resolve collision at this node
			destValue := (&YamlDoc{node: destNode}).Data()
			sourceValue := (&YamlDoc{node: sourceNode}).Data()
			resolvedValue := collisionFn(destValue, sourceValue)
			// Set the resolved value in destNode
			err := setValue(destNode.YNode(), resolvedValue)
			if err != nil {
				return err
			}
		}
		return nil
	}

	return recursiveFn(c.node, source.node, []string{})
}

// Merge merges a source object into an existing destination object. When a collision
// is found within the merged structures (both a source and destination object
// contain the same non-object keys), the result will be a sequence containing both
// values, where values that are already sequences will be expanded into the
// resulting sequence.
//
// It is possible to merge structures with different collision behaviours with
// MergeFn.
func (c *YamlDoc) Merge(source *YamlDoc) error {
	return c.MergeFn(source, func(dest, src interface{}) interface{} {
		destSlice, destIsSlice := dest.([]interface{})
		srcSlice, srcIsSlice := src.([]interface{})

		if destIsSlice {
			if srcIsSlice {
				return append(destSlice, srcSlice...)
			}
			return append(destSlice, src)
		}
		if srcIsSlice {
			return append([]interface{}{dest}, srcSlice...)
		}
		return []interface{}{dest, src}
	})
}

// MergeDoc merges a source document into the destination document using kyaml's merge2 strategy.
// This merge preserves comments and follows Kubernetes strategic merge patch semantics.
// Unlike Merge, MergeDoc uses kustomize's merge2 implementation which better handles
// YAML metadata like comments, anchors, and preserves field order where possible.
func (c *YamlDoc) MergeDoc(source *YamlDoc) error {
	if c == nil || c.node == nil {
		return ErrInvalidInputObj
	}
	if source == nil || source.node == nil {
		return nil // Nothing to merge
	}

	// Use kyaml's merge2 to merge the source into the destination
	// merge2.Merge merges src into dest and returns the merged result
	mergedNode, err := merge2.Merge(source.node, c.node, yaml.MergeOptions{
		// ListIncreaseDirection can be "prepend" or "append"
		// For Kubernetes resources, "append" is more common
		ListIncreaseDirection: yaml.MergeOptionsListAppend,
	})
	if err != nil {
		return fmt.Errorf("failed to merge documents: %w", err)
	}

	// Update the destination node with the merged result
	c.node = mergedNode

	return nil
}

// MergeDocP merges a source document into the destination at a specific path using dot notation.
// The path specifies where in the destination document the merge should occur.
func (c *YamlDoc) MergeDocP(source *YamlDoc, path string) error {
	target, err := c.searchStrict(DotPathToSlice(path)...)
	if err != nil {
		return fmt.Errorf("failed to find merge target at path %s: %w", path, err)
	}

	targetDoc := &YamlDoc{node: target.node}
	return targetDoc.MergeDoc(source)
}

//------------------------------------------------------------------------------

/*
Array modification/search - Keeping these options simple right now, no need for
anything more complicated since you can just cast to []interface{}, modify and
then reassign with Set.
*/

// ArrayAppend attempts to append a value onto a YAML array at a path. If the
// target is not a YAML array then it will be converted into one, with its
// original contents set to the first element of the array. A missing or null
// target becomes an array holding only the value.
func (c *YamlDoc) ArrayAppend(value interface{}, hierarchy ...string) error {
	return c.arrayAppendValues([]interface{}{value}, hierarchy)
}

// arrayAppendValues appends values to the array at a path, converting the target
// into an array as ArrayAppend describes.
func (c *YamlDoc) arrayAppendValues(values []interface{}, hierarchy []string) error {
	targetContainer, err := c.searchStrict(hierarchy...)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	var target *yaml.Node
	if err == nil && targetContainer != nil && targetContainer.node != nil {
		target = targetContainer.node.YNode()
	}

	var elements []*yaml.Node
	for _, value := range values {
		valueNode := &yaml.Node{}
		if err := setValue(valueNode, value); err != nil {
			return err
		}
		elements = append(elements, valueNode)
	}

	if target != nil && target.Kind == yaml.SequenceNode {
		target.Content = append(target.Content, elements...)
		return nil
	}
	if target == nil {
		_, err := c.Set(&yaml.Node{Kind: yaml.SequenceNode, Tag: yaml.NodeTagSeq, Content: elements}, hierarchy...)
		return err
	}
	isNull := target.Kind == yaml.ScalarNode && target.Tag == yaml.NodeTagNull
	if isNull && len(elements) == 0 && len(hierarchy) > 0 {
		// An empty sequence is written in flow style, on the key's line, so it keeps the
		// null's comments itself. Set moves a line comment on the key there too, since the
		// encoder writes the sequence on the next line, where it is not YAML, after one. A
		// root has no key, so it is converted in place below.
		_, err := c.Set(&yaml.Node{
			Kind:        yaml.SequenceNode,
			Tag:         yaml.NodeTagSeq,
			HeadComment: target.HeadComment,
			LineComment: target.LineComment,
			FootComment: target.FootComment,
		}, hierarchy...)
		return err
	}

	// Convert the target in place, so it keeps its head and foot comments. Its old value is
	// copied into the first element, and its line comment, which a block sequence has no
	// line for, moves with it.
	if !isNull {
		first := *target
		first.HeadComment, first.FootComment = "", ""
		target.LineComment = ""
		elements = append([]*yaml.Node{&first}, elements...)
	} else if target.LineComment != "" && len(elements) > 0 {
		elements[0].LineComment = joinComments(elements[0].LineComment, target.LineComment)
		target.LineComment = ""
	}
	target.Kind = yaml.SequenceNode
	target.Tag = yaml.NodeTagSeq
	target.Value = ""
	target.Style = 0
	target.Content = elements
	return nil
}

// ArrayAppendP attempts to append a value onto a YAML array at a path using dot
// notation. If the target is not a YAML array then it will be converted into
// one, with its original contents set to the first element of the array.
func (c *YamlDoc) ArrayAppendP(value interface{}, path string) error {
	return c.ArrayAppend(value, DotPathToSlice(path)...)
}

// ArrayConcat attempts to append a value onto a YAML array at a path. If the
// target is not a YAML array then it will be converted into one, with its
// original contents set to the first element of the array.
//
// ArrayConcat differs from ArrayAppend in that it will expand a value of type
// []interface{} during the append operation, resulting in concatenation of each
// element, rather than appending as a single element.
func (c *YamlDoc) ArrayConcat(value interface{}, hierarchy ...string) error {
	if values, ok := value.([]interface{}); ok {
		return c.arrayAppendValues(values, hierarchy)
	}
	return c.arrayAppendValues([]interface{}{value}, hierarchy)
}

// ArrayConcatP attempts to append a value onto a YAML array at a path using dot
// notation. If the target is not a YAML array then it will be converted into one,
// with its original contents set to the first element of the array.
//
// ArrayConcatP differs from ArrayAppendP in that it will expand a value of type
// []interface{} during the append operation, resulting in concatenation of each
// element, rather than appending as a single element.
func (c *YamlDoc) ArrayConcatP(value interface{}, path string) error {
	return c.ArrayConcat(value, DotPathToSlice(path)...)
}

// ArrayRemove attempts to remove an element identified by an index from a YAML
// array at a path.
func (c *YamlDoc) ArrayRemove(index int, hierarchy ...string) error {
	if index < 0 {
		return ErrOutOfBounds
	}
	targetContainer, err := c.searchStrict(hierarchy...)
	if err != nil {
		return err
	}
	node := targetContainer.node
	if node.YNode().Kind != yaml.SequenceNode {
		return ErrNotArray
	}
	elements := node.YNode().Content
	if index >= len(elements) {
		return ErrOutOfBounds
	}
	// Remove the element
	elements = append(elements[:index], elements[index+1:]...)
	// Update the sequence node
	node.YNode().Content = elements
	return nil
}

// ArrayRemoveP attempts to remove an element identified by an index from a YAML
// array at a path using dot notation.
func (c *YamlDoc) ArrayRemoveP(index int, path string) error {
	return c.ArrayRemove(index, DotPathToSlice(path)...)
}

// ArrayElement attempts to access an element by an index from a YAML array at a
// path.
func (c *YamlDoc) ArrayElement(index int, hierarchy ...string) (*YamlDoc, error) {
	if index < 0 {
		return nil, ErrOutOfBounds
	}
	targetContainer, err := c.searchStrict(hierarchy...)
	if err != nil {
		return nil, err
	}
	node := targetContainer.node
	if node.YNode().Kind != yaml.SequenceNode {
		return nil, ErrNotArray
	}
	elements := node.YNode().Content
	if index >= len(elements) {
		return nil, ErrOutOfBounds
	}
	return &YamlDoc{node: yaml.NewRNode(elements[index])}, nil
}

// ArrayElementP attempts to access an element by an index from a YAML array at
// a path using dot notation.
func (c *YamlDoc) ArrayElementP(index int, path string) (*YamlDoc, error) {
	return c.ArrayElement(index, DotPathToSlice(path)...)
}

// ArrayCount counts the number of elements in a YAML array at a path.
func (c *YamlDoc) ArrayCount(hierarchy ...string) (int, error) {
	targetContainer, err := c.searchStrict(hierarchy...)
	if err != nil {
		return 0, err
	}
	node := targetContainer.node
	if node.YNode().Kind != yaml.SequenceNode {
		return 0, ErrNotArray
	}
	count := len(node.YNode().Content)
	return count, nil
}

// ArrayCountP counts the number of elements in a YAML array at a path using dot
// notation.
func (c *YamlDoc) ArrayCountP(path string) (int, error) {
	return c.ArrayCount(DotPathToSlice(path)...)
}

// ArrayInsert attempts to insert an element at a specified index into a YAML array at a path.
func (c *YamlDoc) ArrayInsert(value interface{}, index int, hierarchy ...string) error {
	if index < 0 {
		return ErrOutOfBounds
	}
	targetContainer, err := c.searchStrict(hierarchy...)
	if err != nil {
		return err
	}
	node := targetContainer.node
	if node.YNode().Kind != yaml.SequenceNode {
		return ErrNotArray
	}
	elements := node.YNode().Content
	if index > len(elements) {
		return ErrOutOfBounds
	}

	// Convert value to yaml.Node
	newNode := &yaml.Node{}
	err = setValue(newNode, value)
	if err != nil {
		return err
	}

	// Insert the element at specified index
	elements = append(elements[:index], append([]*yaml.Node{newNode}, elements[index:]...)...)
	node.YNode().Content = elements
	return nil
}

// ArrayInsertP attempts to insert an element at a specified index into a YAML array at a path
// using dot notation.
func (c *YamlDoc) ArrayInsertP(value interface{}, index int, path string) error {
	return c.ArrayInsert(value, index, DotPathToSlice(path)...)
}

func walkMappingNode(path string, node *yaml.RNode, flat map[string]interface{}, includeEmpty bool) error {
	content := node.YNode().Content
	for i := 0; i < len(content); i += 2 {
		keyNode := content[i]
		valueNode := content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			continue // Skip non-scalar keys
		}
		key := keyNode.Value
		var newPath string
		if path == "" {
			newPath = key
		} else {
			newPath = path + "." + key
		}
		err := walkNode(newPath, yaml.NewRNode(valueNode), flat, includeEmpty)
		if err != nil {
			return err
		}
	}
	return nil
}

func walkSequenceNode(path string, node *yaml.RNode, flat map[string]interface{}, includeEmpty bool) error {
	elements := node.YNode().Content
	for i, elem := range elements {
		var newPath string
		indexStr := strconv.Itoa(i)
		if path == "" {
			newPath = indexStr
		} else {
			newPath = path + "." + indexStr
		}
		err := walkNode(newPath, yaml.NewRNode(elem), flat, includeEmpty)
		if err != nil {
			return err
		}
	}
	return nil
}

func walkNode(path string, node *yaml.RNode, flat map[string]interface{}, includeEmpty bool) error {
	if node == nil {
		return nil
	}
	switch node.YNode().Kind {
	case yaml.MappingNode:
		if includeEmpty && len(node.YNode().Content) == 0 {
			flat[path] = struct{}{}
		}
		return walkMappingNode(path, node, flat, includeEmpty)
	case yaml.SequenceNode:
		if includeEmpty && len(node.YNode().Content) == 0 {
			flat[path] = []struct{}{}
		}
		return walkSequenceNode(path, node, flat, includeEmpty)
	case yaml.ScalarNode:
		if path != "" {
			var value interface{}
			if err := node.YNode().Decode(&value); err != nil {
				return err
			}
			flat[path] = value
		}
		return nil
	default:
		return nil
	}
}

// Flatten a YAML array or object into an object of key/value pairs for each
// field, where the key is the full path of the structured field in dot path
// notation matching the spec for the method Path.
//
// Returns an error if the target is not a YAML object or array.
func (c *YamlDoc) Flatten() (map[string]interface{}, error) {
	return c.flatten(false)
}

// FlattenIncludeEmpty a YAML array or object into an object of key/value pairs
// for each field, just as Flatten, but includes empty arrays and objects, where
// the key is the full path of the structured field in dot path notation matching
// the spec for the method Path.
//
// Returns an error if the target is not a YAML object or array.
func (c *YamlDoc) FlattenIncludeEmpty() (map[string]interface{}, error) {
	return c.flatten(true)
}

func (c *YamlDoc) flatten(includeEmpty bool) (map[string]interface{}, error) {
	if c == nil || c.node == nil {
		return nil, ErrNotObjOrArray
	}
	if kind := c.node.YNode().Kind; kind != yaml.MappingNode && kind != yaml.SequenceNode {
		return nil, ErrNotObjOrArray
	}
	flattened := make(map[string]interface{})
	err := walkNode("", c.node, flattened, includeEmpty)
	if err != nil {
		return nil, err
	}
	return flattened, nil
}

// Bytes marshals an element to a YAML []byte blob.
func (c *YamlDoc) Bytes() []byte {
	if c == nil || c.node == nil {
		return EmptyDocument
	}
	var (
		data string
		err  error
	)
	ynode := c.node.YNode()
	// Handle empty YAML document case
	if ynode.Kind == yaml.ScalarNode && ynode.Tag == "" && ynode.Value == "" {
		data, err = yaml.String(c.node.YNode(), yaml.Trim)
		// Make sure to add a newline at the end and there must be only one newline
		data = data + "\n"
	} else {
		data, err = c.node.String()
	}
	if err != nil {
		return EmptyDocument
	}
	return []byte(data)
}

// BytesIndent marshals an element to a YAML []byte blob formatted with a specified indent.
// Since YAML inherently supports indentation, this function allows you to set the indentation level.
func (c *YamlDoc) BytesIndent(indent int) []byte {
	if c == nil || c.node == nil {
		return []byte{}
	}
	var b bytes.Buffer
	encoder := yaml.NewEncoder(&b)
	encoder.SetIndent(indent)
	err := encoder.Encode(c.node.YNode())
	if err != nil {
		return []byte{}
	}
	encoder.Close()
	return b.Bytes()
}

// String marshals an element to a YAML formatted string.
func (c *YamlDoc) String() string {
	return string(c.Bytes())
}

// StringIndent marshals an element to a YAML string formatted with indents.
func (c *YamlDoc) StringIndent(indent int) string {
	return string(c.BytesIndent(indent))
}

// MarshalYAML returns the YAML encoding of this container.
func (c *YamlDoc) MarshalYAML() ([]byte, error) {
	str := c.String()
	return []byte(str), nil
}

// MarshalJSON returns the compact JSON encoding of this container, with
// mapping keys in their order and numbers as they are written (see
// NodeToJSON).
func (c *YamlDoc) MarshalJSON() ([]byte, error) {
	if c == nil || c.node == nil {
		return EmptyDocument, nil
	}
	data, err := NodeToJSON(c.node.YNode(), "")
	if err != nil {
		return EmptyDocument, err
	}
	return data, nil
}

// ParseYAML reads a YAML byte slice and returns a *YamlDoc.
func ParseYAML(y []byte) (*YamlDoc, error) {
	node, err := yaml.Parse(string(y))
	if errors.Is(err, io.EOF) {
		// TODO: Technically such comments should be attached to the following
		// yaml document.
		// Handle empty YAML document
		childNode := &yaml.Node{
			Kind:        yaml.ScalarNode,
			HeadComment: strings.TrimSpace(string(y)),
		}
		documentNode := &yaml.Node{
			Kind:    yaml.DocumentNode,
			Content: []*yaml.Node{childNode},
		}
		node := yaml.NewRNode(documentNode) // Wrap in RNode
		return &YamlDoc{isEmptyDoc: true, node: node}, nil
	} else if err != nil {
		return nil, err
	}

	return &YamlDoc{node: node}, nil
}

// ParseYAMLFile reads a file and unmarshals the contents into a *YamlDoc.
func ParseYAMLFile(path string) (*YamlDoc, error) {
	if len(path) == 0 {
		return nil, ErrInvalidPath
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseYAML(data)
}

// ParseYAMLBuffer reads a buffer and unmarshals the contents into a *YamlDoc.
func ParseYAMLBuffer(buffer io.Reader) (*YamlDoc, error) {
	content, err := io.ReadAll(buffer)
	if err != nil {
		return nil, err
	}
	return ParseYAML(content)
}

// New creates a new gyabs YAML object.
func New() *YamlDoc {
	node := &yaml.Node{Kind: yaml.MappingNode}
	return &YamlDoc{node: yaml.NewRNode(node)}
}

// NewFromData creates a YamlDoc from arbitrary Go data. Supports map[string]interface{},
// *orderedmap.OrderedMap[string, interface{}], []interface{}, and scalar types.
func NewFromData(data interface{}) (*YamlDoc, error) {
	node := &yaml.Node{}
	if err := setValue(node, data); err != nil {
		return nil, err
	}
	return &YamlDoc{node: yaml.NewRNode(node)}, nil
}

// Wrap wraps an existing *yaml.RNode into a *YamlDoc.
func Wrap(node *yaml.RNode) *YamlDoc {
	return &YamlDoc{node: node}
}

func SetRoot(doc *YamlDoc, node *yaml.RNode) {
	doc.node = node
}

func GetRoot(doc *YamlDoc) *yaml.RNode {
	return doc.node
}
