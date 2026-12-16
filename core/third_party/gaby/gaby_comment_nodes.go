package gaby

import (
	"sigs.k8s.io/kustomize/kyaml/yaml"
)

// A comment is named by a $comment$ path whether the document holds it as a node comment, where
// the parser put it, or as a comment key beside the key it annotates. The functions in this file
// are the one definition of which node a comment path reads and writes:
//
//   - A mapping entry's comments are named <parent>.$comment$<type>$<key>. The head comment is the
//     key's. The line comment is the key's, or else the value's, and is written on the value when
//     the value is a scalar, a flow collection or empty, and otherwise on the key, which is where
//     the parser puts it and where it is rendered. The foot comment is the key's, or else the
//     value's, and is written on the key.
//   - A sequence element has no key, so its own comments are named with an empty target after the
//     element's path, <element>.$comment$<type>$, and are the element node's.
//   - $comment$head$ at a document's root is the document's own comment (see SetDocComment).

// commentTypes are the types of comment, in the order their keys are written before the key they
// annotate.
var commentTypes = [...]string{"head", "line", "foot"}

// commentKeyFor returns the comment key of the given type for a target key; an empty target names
// the comments of the node that holds the key.
func commentKeyFor(commentType, target string) string {
	return commentKeyPrefix + commentType + "$" + target
}

// lineCommentOnValue reports whether a mapping entry's line comment belongs on its value rather
// than its key. yaml.v3 renders a key's line comment only before a block collection.
func lineCommentOnValue(valueNode *yaml.Node) bool {
	return valueNode.Kind == yaml.ScalarNode || valueNode.Style&yaml.FlowStyle != 0 || len(valueNode.Content) == 0
}

// entryComment returns a mapping entry's comment of the given type, as the YAML comment the
// parser read.
func entryComment(keyNode, valueNode *yaml.Node, commentType string) string {
	switch commentType {
	case "head":
		return keyNode.HeadComment
	case "line":
		if keyNode.LineComment != "" {
			return keyNode.LineComment
		}
		return valueNode.LineComment
	case "foot":
		if keyNode.FootComment != "" {
			return keyNode.FootComment
		}
		return valueNode.FootComment
	}
	return ""
}

// setEntryComment sets a mapping entry's comment of the given type to a YAML comment, or removes
// it when comment is empty.
func setEntryComment(keyNode, valueNode *yaml.Node, commentType, comment string) {
	switch commentType {
	case "head":
		keyNode.HeadComment = comment
	case "line":
		keyNode.LineComment, valueNode.LineComment = "", ""
		if comment == "" {
			return
		}
		if lineCommentOnValue(valueNode) {
			valueNode.LineComment = comment
		} else {
			keyNode.LineComment = comment
		}
	case "foot":
		keyNode.FootComment, valueNode.FootComment = "", ""
		keyNode.FootComment = comment
	}
}

// nodeComment returns a node's own comment of the given type.
func nodeComment(node *yaml.Node, commentType string) string {
	switch commentType {
	case "head":
		return node.HeadComment
	case "line":
		return node.LineComment
	case "foot":
		return node.FootComment
	}
	return ""
}

// setNodeComment sets a node's own comment of the given type, or removes it when comment is empty.
func setNodeComment(node *yaml.Node, commentType, comment string) {
	switch commentType {
	case "head":
		node.HeadComment = comment
	case "line":
		node.LineComment = comment
	case "foot":
		node.FootComment = comment
	}
}

// parseCommentKey returns the type and target of a comment key.
func parseCommentKey(key string) (commentType, target string, ok bool) {
	if !IsCommentKey(key) {
		return "", "", false
	}
	rest := key[len(commentKeyPrefix):]
	return rest[:4], rest[5:], true
}

// commentValue is the value a comment key holds for a YAML comment, as ExtractCommentsToKeys
// writes it.
func commentValue(comment string) *YamlDoc {
	return &YamlDoc{node: yaml.NewRNode(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: commentKeyText(comment)})}
}

// contentNode returns the node a document node holds, and any other node as it is.
func contentNode(node *yaml.Node) *yaml.Node {
	if node != nil && node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		return node.Content[0]
	}
	return node
}

// mappingKeyIndex returns the index in a mapping node's Content of the given key, or -1.
func mappingKeyIndex(node *yaml.Node, key string) int {
	node = contentNode(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return -1
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Kind == yaml.ScalarNode && node.Content[i].Value == key {
			return i
		}
	}
	return -1
}

// ChildrenWithComments returns a mapping's children as ChildrenMap does, and its keys in document
// order, with each comment it holds as a node comment added as the comment key that names it, just
// before the key it annotates, where ExtractCommentsToKeys would write it. A comment held as a key
// is a child already. A document of either form, or a mix of the two, therefore has the same
// children. Anything other than a mapping has none.
func (c *YamlDoc) ChildrenWithComments() ([]string, map[string]*YamlDoc) {
	if c == nil || c.node == nil || c.node.YNode().Kind != yaml.MappingNode {
		return nil, map[string]*YamlDoc{}
	}
	content := c.node.YNode().Content
	keys := make([]string, 0, len(content)/2+1)
	children := make(map[string]*YamlDoc, len(content)/2+1)
	for i := 0; i+1 < len(content); i += 2 {
		if content[i].Kind == yaml.ScalarNode {
			children[content[i].Value] = nil
		}
	}
	if _, held := children[docCommentKey]; c.hasDocComment && !held {
		// Held as the key held it: the comment lines, markers included.
		keys = append(keys, docCommentKey)
		children[docCommentKey] = &YamlDoc{node: yaml.NewRNode(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: c.docComment})}
	}
	for i := 0; i+1 < len(content); i += 2 {
		keyNode, valueNode := content[i], content[i+1]
		if keyNode.Kind != yaml.ScalarNode {
			continue
		}
		if !IsCommentKey(keyNode.Value) {
			for _, commentType := range commentTypes {
				comment := entryComment(keyNode, valueNode, commentType)
				if comment == "" {
					continue
				}
				key := commentKeyFor(commentType, keyNode.Value)
				if _, held := children[key]; held {
					continue
				}
				keys = append(keys, key)
				children[key] = commentValue(comment)
			}
		}
		keys = append(keys, keyNode.Value)
		children[keyNode.Value] = &YamlDoc{node: yaml.NewRNode(valueNode)}
	}
	if _, held := children[docFootKey]; !held {
		if foot := c.docFoot(); foot != "" {
			keys = append(keys, docFootKey)
			children[docFootKey] = commentValue(foot)
		}
	}
	return keys, children
}

// OwnComments returns the comments of the node itself, which for a sequence element are named
// <element>.$comment$<type>$, keyed by that last segment and held as comment key values are. A
// mapping that holds one of them as a key leaves it to its children.
func (c *YamlDoc) OwnComments() map[string]*YamlDoc {
	if c == nil || c.node == nil {
		return nil
	}
	node := c.node.YNode()
	var comments map[string]*YamlDoc
	for _, commentType := range commentTypes {
		comment := nodeComment(node, commentType)
		if comment == "" {
			continue
		}
		key := commentKeyFor(commentType, "")
		if mappingKeyIndex(node, key) >= 0 {
			continue
		}
		if comments == nil {
			comments = map[string]*YamlDoc{}
		}
		comments[key] = commentValue(comment)
	}
	return comments
}

// WithoutComments returns the node without the comments of its own that are recorded under paths
// of their own: all of a sequence element's, and the line and foot comments of a mapping's value.
// It shares its content with the node, so comments inside a collection are kept. A node with none
// of those comments is returned as it is.
func (c *YamlDoc) WithoutComments(element bool) *YamlDoc {
	if c == nil || c.node == nil {
		return c
	}
	node := *c.node.YNode()
	if node.LineComment == "" && node.FootComment == "" && (!element || node.HeadComment == "") {
		return c
	}
	if element {
		node.HeadComment = ""
	}
	node.LineComment, node.FootComment = "", ""
	return &YamlDoc{node: yaml.NewRNode(&node)}
}

// SetCommentAt sets the comment that a comment key names in parent, the document that holds the
// key or, for a key with an empty target, the node whose own comment it is. A comment held as a key
// is set as a key; otherwise it is set on the node the key's target names. text is a comment key's
// value, without comment markers; empty text removes the comment. It reports false when parent
// holds neither the key nor its target, so the caller can set the key instead.
func (c *YamlDoc) SetCommentAt(commentKey, text string) bool {
	commentType, target, ok := parseCommentKey(commentKey)
	if !ok || c == nil || c.node == nil {
		return false
	}
	node := contentNode(c.node.YNode())
	comment := ""
	if text != "" {
		comment = yamlComment(text)
	}
	if i := mappingKeyIndex(node, commentKey); i >= 0 {
		if text == "" {
			node.Content = append(node.Content[:i:i], node.Content[i+2:]...)
		} else {
			node.Content[i+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: text}
		}
		return true
	}
	if target == "" {
		setNodeComment(node, commentType, comment)
		return true
	}
	i := mappingKeyIndex(node, target)
	if i < 0 {
		return false
	}
	setEntryComment(node.Content[i], node.Content[i+1], commentType, comment)
	return true
}

// splitCommentPath splits a path whose last segment is a comment key into the segments of the
// document that holds the comment and the key.
func splitCommentPath(path string) (parent []string, commentKey string, ok bool) {
	segments := DotPathToSlice(path)
	if len(segments) == 0 || !IsCommentKey(segments[len(segments)-1]) {
		return nil, "", false
	}
	return segments[:len(segments)-1], segments[len(segments)-1], true
}

// commentNodeParent returns the document that holds the comment a path names, when that comment
// is a node comment: not held as a key, and not one of the document's own comments, a comment key
// with an empty target at the root, which are always keys.
func (c *YamlDoc) commentNodeParent(path string) (*YamlDoc, string, bool) {
	parentSegments, commentKey, ok := splitCommentPath(path)
	if !ok {
		return nil, "", false
	}
	if _, target, _ := parseCommentKey(commentKey); len(parentSegments) == 0 && target == "" {
		return nil, "", false
	}
	parent := c.Search(parentSegments...)
	if parent == nil || parent.node == nil || mappingKeyIndex(parent.node.YNode(), commentKey) >= 0 {
		return nil, "", false
	}
	return parent, commentKey, true
}

// commentAt returns the node comment a comment key names in the document that would hold the key,
// as a comment key holds it, and whether its target is there.
func (c *YamlDoc) commentAt(commentKey string) (string, bool) {
	commentType, target, _ := parseCommentKey(commentKey)
	node := contentNode(c.node.YNode())
	if target == "" {
		return commentKeyText(nodeComment(node, commentType)), true
	}
	i := mappingKeyIndex(node, target)
	if i < 0 {
		return "", false
	}
	return commentKeyText(entryComment(node.Content[i], node.Content[i+1], commentType)), true
}

// isDocCommentPath reports whether a path names the document's own comment, which it holds beside
// its nodes, rather than as a key.
func (c *YamlDoc) isDocCommentPath(path string) bool {
	return path == docCommentKey && mappingKeyIndex(c.node.YNode(), docCommentKey) < 0
}

// documentNode returns the document node of a document parsed from text, or nil for a document
// built from nodes or a part of one.
func (c *YamlDoc) documentNode() *yaml.Node {
	if c == nil || c.node == nil {
		return nil
	}
	if document := c.node.Document(); document != nil && document.Kind == yaml.DocumentNode {
		return document
	}
	return nil
}

// docFoot returns the document's foot comment. A comment after all of the content that YAML does
// not give the last entry is the document node's, or the root's when set on a built document
// before it is rendered, which renders the same.
func (c *YamlDoc) docFoot() string {
	document := c.documentNode()
	if document == nil {
		return ""
	}
	if document.FootComment != "" {
		return document.FootComment
	}
	return contentNode(document).FootComment
}

// setDocFoot sets the document's foot comment, or removes it when comment is empty. A document
// built from nodes has no document node, so the root holds it, and renders it as YAML holds it.
func (c *YamlDoc) setDocFoot(comment string) {
	if document := c.documentNode(); document != nil {
		document.FootComment = comment
		contentNode(document).FootComment = ""
		return
	}
	if c != nil && c.node != nil {
		contentNode(c.node.YNode()).FootComment = comment
	}
}

// isDocFootPath reports whether a path names the document's foot comment, which it holds beside its
// nodes, rather than as a key.
func (c *YamlDoc) isDocFootPath(path string) bool {
	return path == docFootKey && c.documentNode() != nil && mappingKeyIndex(c.node.YNode(), docFootKey) < 0
}

// CommentP returns the text of the node comment a path ending in a comment key names, as a
// comment key holds it. It reports false when the path names no node comment: one held as a key is
// read as the key's value, like any other path. For the document's own comment, it reports whether
// the document has one.
func (c *YamlDoc) CommentP(path string) (string, bool) {
	if c != nil && c.node != nil && c.isDocCommentPath(path) {
		return c.GetDocComment()
	}
	if c.isDocFootPath(path) {
		foot := c.docFoot()
		return commentKeyText(foot), foot != ""
	}
	parent, commentKey, ok := c.commentNodeParent(path)
	if !ok {
		return "", false
	}
	return parent.commentAt(commentKey)
}

// SetCommentP sets the node comment a path ending in a comment key names, to text as a comment key
// holds it, or removes it when text is empty. It reports false when the path names no node comment
// -- one held as a key, or one whose target is not there -- so the caller can set or delete the
// path as a key. The document's own comment is set to text even when it is empty, which keeps the
// separator it records; DeleteDocComment removes it.
func (c *YamlDoc) SetCommentP(path, text string) bool {
	if c != nil && c.node != nil && c.isDocCommentPath(path) {
		c.SetDocComment(text)
		return true
	}
	if c.isDocFootPath(path) {
		if text == "" {
			c.setDocFoot("")
		} else {
			c.setDocFoot(yamlComment(text))
		}
		return true
	}
	parent, commentKey, ok := c.commentNodeParent(path)
	if !ok {
		return false
	}
	return parent.SetCommentAt(commentKey, text)
}

// NodeCommentPath reports whether a path names a comment the document holds, or would hold, on a
// node, or beside its nodes: its last segment is a comment key, the document that would hold the
// key is there and does not hold it, and, at the root, it is the document's own comment or its foot
// comment, since the root's other comments are always keys.
func (c *YamlDoc) NodeCommentPath(path string) bool {
	if c != nil && c.node != nil && (c.isDocCommentPath(path) || c.isDocFootPath(path)) {
		return true
	}
	_, _, ok := c.commentNodeParent(path)
	return ok
}

// HoldsCommentKeys reports whether the document holds any comment key other than its own comment,
// which is how a document converted with ExtractCommentsToKeys holds its comments.
func (c *YamlDoc) HoldsCommentKeys() bool {
	if c == nil || c.node == nil {
		return false
	}
	var holds func(node *yaml.Node, root bool) bool
	holds = func(node *yaml.Node, root bool) bool {
		switch node.Kind {
		case yaml.DocumentNode:
			for _, child := range node.Content {
				if holds(child, root) {
					return true
				}
			}
		case yaml.MappingNode:
			for i := 0; i+1 < len(node.Content); i += 2 {
				key := node.Content[i]
				if key.Kind == yaml.ScalarNode && IsCommentKey(key.Value) && !(root && key.Value == docCommentKey) {
					return true
				}
				if holds(node.Content[i+1], false) {
					return true
				}
			}
		case yaml.SequenceNode:
			for _, child := range node.Content {
				if holds(child, false) {
					return true
				}
			}
		}
		return false
	}
	return holds(c.node.YNode(), true)
}

// KeepComments gives a node each comment that previous had, in place of its own of that type: a
// node whose value an update replaced keeps the comments it had, which are not part of the value.
func (c *YamlDoc) KeepComments(previous *yaml.Node) {
	if c == nil || c.node == nil || previous == nil {
		return
	}
	node := c.node.YNode()
	for _, commentType := range commentTypes {
		if comment := nodeComment(previous, commentType); comment != "" {
			setNodeComment(node, commentType, comment)
		}
	}
}

// ExtractCommentsToQueryKeys turns the document's comments into comment keys, as the query form
// holds them: those ExtractCommentsToKeys converts, and the own comments of each sequence element
// that is a mapping, as keys with an empty target at the start of the element, which matches the
// path that names them. Other elements have no place for a key, and keep their comments.
func (c *YamlDoc) ExtractCommentsToQueryKeys() error {
	if c == nil || c.node == nil {
		return nil
	}
	extractElementComments(contentNode(c.node.YNode()))
	if err := c.ExtractCommentsToKeys(); err != nil {
		return err
	}
	// The document's foot comment, last, where its key names it.
	root := contentNode(c.node.YNode())
	if foot := c.docFoot(); foot != "" && root.Kind == yaml.MappingNode && mappingKeyIndex(root, docFootKey) < 0 {
		root.Content = append(root.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: docFootKey},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: commentKeyText(foot)})
		c.setDocFoot("")
	}
	return nil
}

// extractElementComments turns the own comments of each sequence element under node that is a
// mapping into keys with an empty target.
func extractElementComments(node *yaml.Node) {
	switch node.Kind {
	case yaml.MappingNode:
		for i := 1; i < len(node.Content); i += 2 {
			extractElementComments(node.Content[i])
		}
	case yaml.SequenceNode:
		for _, element := range node.Content {
			if element.Kind == yaml.MappingNode {
				var keys []*yaml.Node
				for _, commentType := range commentTypes {
					if comment := nodeComment(element, commentType); comment != "" {
						keys = append(keys,
							&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: commentKeyFor(commentType, "")},
							&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: commentKeyText(comment)})
						setNodeComment(element, commentType, "")
					}
				}
				if keys != nil {
					element.Content = append(keys, element.Content...)
				}
			}
			extractElementComments(element)
		}
	}
}
