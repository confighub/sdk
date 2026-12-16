package gaby

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetComments(t *testing.T) {
	doc := mustParseYAMLDoc(t, "a: 1 # about a\nb: 2\n")
	assert.Equal(t, "# about a", doc.Path("a").GetComments())
	assert.Equal(t, "", doc.Path("b").GetComments())

	node := doc.Path("b").YNode()
	node.HeadComment = "# head"
	node.LineComment = "# line"
	node.FootComment = "# foot"
	assert.Equal(t, "# head\n# line\n# foot", doc.Path("b").GetComments())
}

func TestSetComment(t *testing.T) {
	doc := mustParseYAMLDoc(t, "# top\na: 1 # old\nb: 2\n")
	doc.Path("a").SetComment("new")
	doc.Path("b").SetComment("# added")
	assert.Equal(t, "# top\na: 1 # new\nb: 2 # added\n", doc.String())
	assert.Equal(t, "new", doc.Path("a").GetComments())
}

const commentKeysDoc = `a: 1
$comment$line$a: about a
b:
  $comment$head$c: above c
  c: 2
  l:
  - $comment$line$k: about k
    k: v
`

func TestStripCommentKeys(t *testing.T) {
	doc := mustParseYAMLDoc(t, commentKeysDoc)

	stripped := doc.StripCommentKeys()
	assert.Equal(t, "a: 1\nb:\n  c: 2\n  l:\n  - k: v\n", stripped.String())
	assert.Equal(t, commentKeysDoc, doc.String(), "the original is left untouched")

	assert.Equal(t, stripped.Bytes(), doc.BytesWithoutCommentKeys())

	j, err := doc.MarshalJSONWithoutCommentKeys()
	require.NoError(t, err)
	assert.JSONEq(t, `{"a":1,"b":{"c":2,"l":[{"k":"v"}]}}`, string(j))

	assert.Nil(t, (*YamlDoc)(nil).StripCommentKeys())
}

func TestStripCommentKeysKeepsLookalikes(t *testing.T) {
	// Only head, line and foot are comment kinds; other $comment$ keys are data.
	src := "$comment$other$a: x\n$comment$: y\na: 1 # native\n"
	doc := mustParseYAMLDoc(t, src)
	assert.Equal(t, src, doc.StripCommentKeys().String())
}

func TestGetCommentKeys(t *testing.T) {
	doc := mustParseYAMLDoc(t, "$comment$head$a: h\n$comment$line$a: l\n$comment$foot$a: f\na: 1\nb:\n  $comment$line$c: lc\n  c: 2\nlist: [x]\n")

	tests := []struct {
		path             string
		head, line, foot string
	}{
		{path: "a", head: "h", line: "l", foot: "f"},
		{path: "b.c", line: "lc"},
		{path: "b", head: "", line: "", foot: ""},
		{path: "zz.c"},
		{path: "list.0"},
		{path: ""},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			head, line, foot := doc.GetCommentKeys(tt.path)
			assert.Equal(t, tt.head, head)
			assert.Equal(t, tt.line, line)
			assert.Equal(t, tt.foot, foot)
		})
	}
}

func TestSetCommentKey(t *testing.T) {
	doc := mustParseYAMLDoc(t, "a: 1\nb:\n  c: 2\n")

	require.NoError(t, doc.SetCommentKey("b.c", "line", "about c"))
	require.NoError(t, doc.SetCommentKey("a", "head", "above a"))
	// Setting again overwrites rather than adding a second key.
	require.NoError(t, doc.SetCommentKey("b.c", "line", "about c, again"))

	// With no comment key to set, the comments are written on the nodes.
	assert.Equal(t, "# above a\na: 1\nb:\n  c: 2 # about c, again\n", doc.String())

	head, line, _ := doc.GetCommentKeys("b.c")
	assert.Equal(t, "", head)
	assert.Equal(t, "about c, again", line)
	head, _, _ = doc.GetCommentKeys("a")
	assert.Equal(t, "above a", head)

	assert.ErrorIs(t, doc.SetCommentKey("", "line", "x"), ErrInvalidPath)
	assert.Error(t, doc.SetCommentKey("a.b", "line", "x"), "a is a scalar, so it cannot hold a comment key")
}

func TestDeleteCommentKeysForPath(t *testing.T) {
	doc := mustParseYAMLDoc(t, "b:\n  $comment$head$c: x\n  $comment$line$c: y\n  c: 2\n  $comment$foot$c: z\n  $comment$line$d: other\n  d: 3\n")

	require.NoError(t, doc.DeleteCommentKeysForPath("b.c"))
	assert.Equal(t, "b:\n  c: 2\n  $comment$line$d: other\n  d: 3\n", doc.String())

	// Nothing left to delete, and paths that do not exist, are not errors.
	require.NoError(t, doc.DeleteCommentKeysForPath("b.c"))
	require.NoError(t, doc.DeleteCommentKeysForPath("zz.c"))
	require.NoError(t, doc.DeleteCommentKeysForPath(""))
	assert.Equal(t, "b:\n  c: 2\n  $comment$line$d: other\n  d: 3\n", doc.String())
}

// A comment the document holds as a key is set as the key, so a converted document stays in its
// form.
func TestSetCommentKeyHeldAsKey(t *testing.T) {
	doc := mustParseYAMLDoc(t, "$comment$head$a: old\na: 1\n")
	require.NoError(t, doc.SetCommentKey("a", "head", "new"))
	assert.Equal(t, "$comment$head$a: new\na: 1\n", doc.String())
}

// The accessors read a comment from its key when the document holds one and from the nodes
// otherwise, sequence elements and foot comments included.
func TestCommentKeysOnNodes(t *testing.T) {
	doc := mustParseYAMLDoc(t, `# above a
a: 1 # beside a
# below a

flow: {x: 1} # beside flow
list:
# above the first
- one # beside the first
- name: web
  image: app
$comment$line$b: held as a key
b: 2 # ignored for the key
`)
	tests := []struct {
		path             string
		head, line, foot string
	}{
		{path: "a", head: "above a", line: "beside a", foot: "below a"},
		{path: "flow", line: "beside flow"},
		{path: "list.0", head: "above the first", line: "beside the first"},
		{path: "list.1"},
		{path: "b", line: "held as a key"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			head, line, foot := doc.GetCommentKeys(tt.path)
			assert.Equal(t, tt.head, head)
			assert.Equal(t, tt.line, line)
			assert.Equal(t, tt.foot, foot)
		})
	}

	require.NoError(t, doc.SetCommentKey("list.1", "head", "the web container"))
	require.NoError(t, doc.SetCommentKey("list.0", "line", ""))
	require.NoError(t, doc.SetCommentKey("flow", "line", "still beside flow"))
	require.NoError(t, doc.DeleteCommentKeysForPath("a"))
	require.NoError(t, doc.DeleteCommentKeysForPath("list.0"))
	require.NoError(t, doc.DeleteCommentKeysForPath("b"))
	assert.Equal(t, `a: 1
flow: {x: 1} # still beside flow
list:
- one
# the web container
- name: web
  image: app
b: 2
`, doc.String())
}

// A document's own comment is kept beside the document: its data does not include it, a copy
// keeps it, and a document comment key, as documents once held it, becomes it.
func TestDocCommentBesideTheDocument(t *testing.T) {
	docs, err := ParseAll([]byte("# top\n---\na: 1\n---\nb: 2\n"))
	require.NoError(t, err)
	require.Len(t, docs, 2)
	assert.Equal(t, map[string]any{"a": 1}, docs[0].Data())
	assert.Equal(t, "a: 1\n", docs[0].String())
	comment, ok := docs[0].GetDocComment()
	assert.True(t, ok)
	assert.Equal(t, "# top", comment)
	assert.Equal(t, "# top\n---\na: 1\n---\nb: 2\n", docs.String())
	assert.Equal(t, "# top\n---\na: 1\n---\nb: 2\n", docs.DeepCopy().String())

	docs[0].SetDocComment("")
	assert.Equal(t, "---\na: 1\n---\nb: 2\n", docs.String())
	docs[0].DeleteDocComment()
	assert.Equal(t, "a: 1\n---\nb: 2\n", docs.String())

	legacy, err := ParseYAML([]byte("$comment$head$: '# old'\n$comment$line$a: one\na: 1\n"))
	require.NoError(t, err)
	require.NoError(t, legacy.InjectCommentsFromKeys())
	assert.Equal(t, map[string]any{"a": 1}, legacy.Data())
	assert.Equal(t, "# old\n---\na: 1 # one\n", Container{legacy}.String())
}

// Comment keys with an empty target name the comments of the node that holds them: at the root,
// the document's, and in a sequence element, the element's. They become those comments, and the
// query form holds them as those keys again.
func TestEmptyTargetCommentKeysInEitherForm(t *testing.T) {
	const keys = `$comment$head$a: about a
a: 1
servers:
- name: alpha
- $comment$head$: second
  name: beta
nested:
  $comment$head$: no node of its own
  k: v
$comment$foot$: |-
  the end
  two
`
	docs, err := ParseAll([]byte(keys))
	require.NoError(t, err)
	require.NoError(t, docs[0].InjectCommentsFromKeys())
	const comments = `# about a
a: 1
servers:
- name: alpha
# second
- name: beta
nested:
  $comment$head$: no node of its own
  k: v

# the end
# two
`
	assert.Equal(t, comments, docs.String())

	// Read from the text, as functions are given it.
	reparsed, err := ParseAll([]byte(comments))
	require.NoError(t, err)
	text, found := reparsed[0].CommentP("$comment$foot$")
	assert.True(t, found)
	assert.Equal(t, "the end\ntwo", text)
	keysOf, _ := reparsed[0].ChildrenWithComments()
	assert.Equal(t, "$comment$foot$", keysOf[len(keysOf)-1])

	require.NoError(t, reparsed[0].ExtractCommentsToQueryKeys())
	assert.Equal(t, keys, reparsed.String())

	// Set and removed by its path.
	reparsed, err = ParseAll([]byte(comments))
	require.NoError(t, err)
	assert.True(t, reparsed[0].SetCommentP("$comment$foot$", "finally"))
	assert.True(t, strings.HasSuffix(reparsed.String(), "  k: v\n\n# finally\n"), reparsed.String())
	assert.True(t, reparsed[0].SetCommentP("$comment$foot$", ""))
	assert.True(t, strings.HasSuffix(reparsed.String(), "  k: v\n"), reparsed.String())
}
