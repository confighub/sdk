// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package yamlkit

import (
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
)

const commentShapesBase = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
spec:
  # how many
  replicas: 2 # was 3
  selector: # which pods
    matchLabels:
      app: web
  strategy: {type: Recreate} # for now
  paused: false
  # below paused

  template:
    spec:
      containers:
      # the main container
      - name: main
        image: app:1
        args:
        # first
        - --verbose # noisy
        - --port=80
      - # the sidecar
        name: side
        image: side:1
`

// commentShapes are changes to each shape of comment, made to commentShapesBase.
var commentShapes = []struct {
	name     string
	edit     func(string) string
	expected []string // paths recorded, with each anchored segment written as *
}{
	{"head comment of a key", replace("  # how many\n", "  # how many replicas\n"),
		[]string{"spec.$comment$head$replicas"}},
	{"line comment of a scalar value", replace("# was 3", "# was 4"),
		[]string{"spec.$comment$line$replicas"}},
	{"line comment of a key before a block map", replace("# which pods", "# the pods it manages"),
		[]string{"spec.$comment$line$selector"}},
	{"line comment of a flow map", replace("# for now", "# for good"),
		[]string{"spec.$comment$line$strategy"}},
	{"foot comment", replace("# below paused", "# still below paused"),
		[]string{"spec.$comment$foot$paused"}},
	{"comment added", replace("  paused: false\n", "  paused: false # not yet\n"),
		[]string{"spec.$comment$line$paused"}},
	{"comment removed", replace("  # how many\n", ""),
		[]string{"spec.$comment$head$replicas"}},
	{"key added with a comment", replace("        image: side:1\n", "        image: side:1\n  # the deadline\n  progressDeadlineSeconds: 60\n"),
		[]string{"spec.$comment$head$progressDeadlineSeconds", "spec.progressDeadlineSeconds"}},
	{"map added with comments inside", replace("        image: side:1\n", "        image: side:1\n  # the defaults\n  defaults:\n    # cpu\n    cpu: 1 # one\n"),
		[]string{"spec.$comment$head$defaults", "spec.defaults.$comment$head$cpu", "spec.defaults.$comment$line$cpu", "spec.defaults.cpu"}},
	{"flow map removed with its comment", replace("  strategy: {type: Recreate} # for now\n", ""),
		[]string{"spec.$comment$line$strategy", "spec.strategy"}},
	{"flow map made a scalar, comment kept", replace("strategy: {type: Recreate} # for now", "strategy: Recreate # for now"),
		[]string{"spec.strategy"}},
	{"key removed with its comment", replace("  # how many\n  replicas: 2 # was 3\n", ""),
		[]string{"spec.$comment$head$replicas", "spec.$comment$line$replicas", "spec.replicas"}},
	{"value changed, comment kept", replace("replicas: 2", "replicas: 5"),
		[]string{"spec.replicas"}},
	{"head comment of a scalar element", replace("# first\n", "# the first\n"),
		[]string{"spec.template.spec.containers.*.args.*.$comment$head$"}},
	{"line comment of a scalar element", replace("# noisy", "# very noisy"),
		[]string{"spec.template.spec.containers.*.args.*.$comment$line$"}},
	{"head comment of an element mapping", replace("# the main container", "# the app container"),
		[]string{"spec.template.spec.containers.*.$comment$head$"}},
	{"comment before an element mapping's first key", replace("# the sidecar", "# the logging sidecar"),
		[]string{"spec.template.spec.containers.*.$comment$head$name"}},
	{"element added with comments", replace("        image: side:1\n", "        image: side:1\n      - name: third\n        # pinned\n        image: third:1 # for now\n"),
		[]string{"spec.template.spec.containers.*"}},
	{"element value changed, comments kept", replace("- --verbose # noisy", "- --quiet # noisy"),
		[]string{"spec.template.spec.containers.*.args.*"}},
}

func replace(old, new string) func(string) string {
	return func(s string) string {
		if !strings.Contains(s, old) {
			panic("not in the base: " + old)
		}
		return strings.Replace(s, old, new, 1)
	}
}

func parseCommentShape(t *testing.T, text string, converted bool) gaby.Container {
	t.Helper()
	docs, err := gaby.ParseAll([]byte(text))
	require.NoError(t, err)
	if converted {
		for _, doc := range docs {
			require.NoError(t, doc.ExtractCommentsToKeys())
		}
		// As the converter hands it to functions: rendered and parsed again.
		docs, err = gaby.ParseAll([]byte(docs.String()))
		require.NoError(t, err)
	}
	return docs
}

// renderCommentShape renders documents of either form as native YAML.
func renderCommentShape(t *testing.T, docs gaby.Container) string {
	t.Helper()
	docs, err := gaby.ParseAll([]byte(docs.String()))
	require.NoError(t, err)
	for _, doc := range docs {
		require.NoError(t, doc.InjectCommentsFromKeys())
	}
	return docs.String()
}

// wildcardAnchors writes each anchored segment of a path as *.
func wildcardAnchors(path string) string {
	segments := strings.Split(path, ".")
	for i, segment := range segments {
		if strings.HasPrefix(segment, "?") {
			segments[i] = "*"
		}
	}
	return strings.Join(segments, ".")
}

// normalizedValue renders a recorded value as native YAML, so a value recorded with comment keys
// and one recorded with node comments compare alike.
func normalizedValue(t *testing.T, value string) string {
	t.Helper()
	doc, err := gaby.ParseYAML([]byte(value))
	if err != nil || doc.YNode() == nil {
		return value
	}
	docs := []*gaby.YamlDoc{doc}
	if doc.IsArray() {
		docs = doc.Children()
	}
	for _, d := range docs {
		require.NoError(t, d.InjectCommentsFromKeys())
	}
	return doc.String()
}

// A change to each shape of comment is recorded at the comment's own path, whether the documents
// hold their comments on the nodes or as comment keys, and the mutations recorded from either
// form patch documents of either form to the same text.
func TestCommentShapesInEitherForm(t *testing.T) {
	for _, shape := range commentShapes {
		t.Run(shape.name, func(t *testing.T) {
			modifiedText := shape.edit(commentShapesBase)
			mutations := map[bool]api.ResourceMutationList{}
			for _, converted := range []bool{false, true} {
				previous := parseCommentShape(t, commentShapesBase, converted)
				modified := parseCommentShape(t, modifiedText, converted)
				recorded, err := ComputeMutations(previous, modified, 0, testProvider)
				require.NoError(t, err)
				require.Len(t, recorded, 1)
				mutations[converted] = recorded

				var paths []string
				for path := range recorded[0].PathMutationMap {
					paths = append(paths, wildcardAnchors(string(path)))
				}
				sort.Strings(paths)
				assert.Equal(t, shape.expected, paths, "converted=%v", converted)
			}

			// The two forms record the same mutations, values compared as native YAML.
			onNodes, asKeys := mutations[false][0].PathMutationMap, mutations[true][0].PathMutationMap
			require.Equal(t, len(asKeys), len(onNodes))
			for path, mutation := range onNodes {
				other, found := asKeys[path]
				require.True(t, found, "path %s recorded only from node comments", path)
				assert.Equal(t, other.MutationType, mutation.MutationType, path)
				assert.Equal(t, normalizedValue(t, other.Value), normalizedValue(t, mutation.Value), path)
			}

			// Each form's mutations patch each form of the base to the modified text.
			want := renderCommentShape(t, parseCommentShape(t, modifiedText, false))
			for _, recordedConverted := range []bool{false, true} {
				for _, targetConverted := range []bool{false, true} {
					target := parseCommentShape(t, commentShapesBase, targetConverted)
					patched, conflicts, err := PatchMutations(target, nil, mutations[recordedConverted], nil, testProvider, nil)
					require.NoError(t, err)
					assert.Empty(t, conflicts)
					if !targetConverted {
						// A document that holds its comments on the nodes is given no keys.
						assert.NotContains(t, patched.String(), CommentKeyPrefix,
							"recorded converted=%v", recordedConverted)
					}
					assert.Equal(t, want, renderCommentShape(t, patched),
						"recorded converted=%v, target converted=%v", recordedConverted, targetConverted)
				}
			}
		})
	}
}

// A path recorded when an element's digest included its comment keys still names the element, in
// a document of either form, after the list has shifted under it.
func TestLegacyElementDigestResolves(t *testing.T) {
	const list = `items:
- name: a
- # the commented one
  name: b
  value: 1 # one
`
	const shifted = `items:
- name: first
- name: a
- # the commented one
  name: b
  value: 1 # one
`
	for _, converted := range []bool{false, true} {
		base := parseCommentShape(t, list, converted)[0]
		elements := base.Path("items").Children()
		segment := AnchoredPathSegment(elements, 1, true)
		current := ElementDigest(elements[1])
		legacy := legacyElementDigest(elements[1])
		require.NotEqual(t, current, legacy, "converted=%v", converted)
		recorded := "items." + strings.Replace(segment, "~h="+current, "~h="+legacy, 1) + ".value"

		for _, targetConverted := range []bool{false, true} {
			target := parseCommentShape(t, shifted, targetConverted)[0]
			resolved, ok := ResolveAssociativeSegments(target, recorded)
			assert.True(t, ok, "converted=%v, target converted=%v", converted, targetConverted)
			assert.Equal(t, "items.2.value", resolved, "converted=%v, target converted=%v", converted, targetConverted)
		}
	}
}

// A path recorded when documents held their comments as keys names its element, and the
// element's neighbors, by digests of their data with those keys. Foot comments were not converted
// to keys then, since the parser puts them on the key node, so those digests include an element's
// head and line comments but not its foot comments.
func TestLegacyElementDigestLeavesOutFootComments(t *testing.T) {
	const list = `rules:
- apiGroups: [""]
  resources: [pods] # core
  # end of rule
- verbs: [get]
- verbs: [watch]
`
	// The target edited the element after the rule and appended one. The rule is found by its
	// digest; the element after it only by its index, which its neighbors confirm, since the
	// array's length has changed.
	const changed = `rules:
- apiGroups: [""]
  resources: [pods] # core
  # end of rule
- verbs: [list]
- verbs: [watch]
- verbs: [create]
`
	// The rule as documents held it then, which is what its recorded digest is of.
	legacyRule, err := gaby.ParseYAML([]byte("apiGroups: [\"\"]\nresources: [pods]\n" + CommentKey(CommentLine, "resources") + ": core\n"))
	require.NoError(t, err)
	recorded := digestData(legacyRule.Data())
	require.True(t, strings.HasPrefix(recorded, "379cdfc5"), recorded)

	for _, converted := range []bool{false, true} {
		base := parseCommentShape(t, list, converted)[0]
		elements := base.Path("rules").Children()
		current := ElementDigest(elements[0])
		assert.Equal(t, recorded, legacyElementDigest(elements[0]), "converted=%v", converted)

		rule := "rules." + strings.Replace(AnchoredPathSegment(elements, 0, true),
			"~h="+current[:anchorDigestLength], "~h="+recorded[:anchorDigestLength], 1) + ".resources"
		after := "rules." + strings.Replace(AnchoredPathSegment(elements, 1, true),
			"~p="+current[:neighborDigestLength], "~p="+recorded[:neighborDigestLength], 1) + ".verbs"
		require.NotEqual(t, "rules."+AnchoredPathSegment(elements, 1, true)+".verbs", after)

		for _, targetConverted := range []bool{false, true} {
			target := parseCommentShape(t, changed, targetConverted)[0]
			resolved, ok := ResolveAssociativeSegments(target, rule)
			assert.True(t, ok, "converted=%v, target converted=%v", converted, targetConverted)
			assert.Equal(t, "rules.0.resources", resolved, "converted=%v, target converted=%v", converted, targetConverted)
			resolved, ok = ResolveAssociativeSegments(target, after)
			assert.True(t, ok, "converted=%v, target converted=%v", converted, targetConverted)
			assert.Equal(t, "rules.1.verbs", resolved, "converted=%v, target converted=%v", converted, targetConverted)
		}
	}
}

// A resource a patch adds, recorded from documents holding comment keys, is added to documents
// holding their comments on the nodes with its comments on the nodes.
func TestAddedResourceCommentsInEitherForm(t *testing.T) {
	const added = `---
# the settings
apiVersion: v1
kind: ConfigMap
metadata:
  name: settings # shared
data:
  # how loud
  level: debug
`
	want := renderCommentShape(t, parseCommentShape(t, commentShapesBase+added, false))
	for _, recordedConverted := range []bool{false, true} {
		recorded, err := ComputeMutations(parseCommentShape(t, commentShapesBase, recordedConverted),
			parseCommentShape(t, commentShapesBase+added, recordedConverted), 0, testProvider)
		require.NoError(t, err)
		for _, targetConverted := range []bool{false, true} {
			patched, _, err := PatchMutations(parseCommentShape(t, commentShapesBase, targetConverted), nil, recorded, nil, testProvider, nil)
			require.NoError(t, err)
			if !targetConverted {
				assert.NotContains(t, patched.String(), CommentKeyPrefix, "recorded converted=%v", recordedConverted)
			}
			assert.Equal(t, want, renderCommentShape(t, patched),
				"recorded converted=%v, target converted=%v", recordedConverted, targetConverted)
		}
	}
}

// A target already holds a comment mutation when its node comment is what the mutation writes.
func TestTargetHoldsNodeCommentMutation(t *testing.T) {
	doc, err := gaby.ParseYAML([]byte("a: 1 # same\nlist:\n- x # elem\n"))
	require.NoError(t, err)
	assert.True(t, targetHoldsPathMutation(doc, "$comment$line$a", &api.MutationInfo{MutationType: api.MutationTypeUpdate, Value: "same\n"}))
	assert.False(t, targetHoldsPathMutation(doc, "$comment$line$a", &api.MutationInfo{MutationType: api.MutationTypeUpdate, Value: "other\n"}))
	assert.False(t, targetHoldsPathMutation(doc, "$comment$line$a", &api.MutationInfo{MutationType: api.MutationTypeDelete}))
	assert.True(t, targetHoldsPathMutation(doc, "$comment$head$a", &api.MutationInfo{MutationType: api.MutationTypeDelete}))
	assert.True(t, targetHoldsPathMutation(doc, "list.0.$comment$line$", &api.MutationInfo{MutationType: api.MutationTypeAdd, Value: "elem\n"}))
}

// A document's own comment, the separator above it and the comment lines above that, is kept
// beside the document rather than in its data, and is still named $comment$head$ at the root, with
// the value the comment key held.
func TestDocCommentMutations(t *testing.T) {
	const cm = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\ndata:\n  x: \"1\"\n"
	cases := []struct {
		name, previous, modified string
		want                     map[string]api.MutationInfo
	}{
		{"changed", "# top\n---\n" + cm, "# changed\n# two\n---\n" + cm,
			map[string]api.MutationInfo{"$comment$head$": {MutationType: api.MutationTypeUpdate, Value: "|-\n  # changed\n  # two\n"}}},
		{"removed with its separator", "# top\n---\n" + cm, cm,
			map[string]api.MutationInfo{"$comment$head$": {MutationType: api.MutationTypeDelete, Value: "'# top'\n"}}},
		{"separator added", cm, "---\n" + cm,
			map[string]api.MutationInfo{"$comment$head$": {MutationType: api.MutationTypeAdd, Value: "\"\"\n"}}},
		{"kept while a value changes", "---\n" + cm, "---\n" + strings.Replace(cm, `"1"`, `"2"`, 1),
			map[string]api.MutationInfo{"data.x": {MutationType: api.MutationTypeUpdate, Value: "\"2\"\n"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			previous, modified := parseCommentShape(t, tc.previous, false), parseCommentShape(t, tc.modified, false)
			_, hasComment := previous[0].GetDocComment()
			assert.NotContains(t, previous[0].String(), CommentKeyPrefix)
			assert.Equal(t, hasComment, strings.HasPrefix(tc.previous, "#") || strings.HasPrefix(tc.previous, "---"))

			mutations, err := ComputeMutations(previous, modified, 0, testProvider)
			require.NoError(t, err)
			require.Len(t, mutations, 1)
			got := map[string]api.MutationInfo{}
			for path, info := range mutations[0].PathMutationMap {
				got[string(path)] = api.MutationInfo{MutationType: info.MutationType, Value: info.Value}
			}
			assert.Equal(t, tc.want, got)

			patched, _, err := PatchMutations(parseCommentShape(t, tc.previous, false), nil, mutations, nil, testProvider, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.modified, patched.String())
		})
	}
}

// A comment after all of a document's content, apart from it by a blank line, is the document's
// foot comment, named $comment$foot$ at the root. One right after the last entry is that entry's.
func TestDocFootCommentMutations(t *testing.T) {
	const cm = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\ndata:\n  x: \"1\"\n"
	cases := []struct {
		name, previous, modified string
		want                     map[string]api.MutationInfo
	}{
		{"changed", cm + "\n# end\n", cm + "\n# the end\n# two\n",
			map[string]api.MutationInfo{"$comment$foot$": {MutationType: api.MutationTypeUpdate, Value: "|-\n  the end\n  two\n"}}},
		{"added", cm, cm + "\n# end\n",
			map[string]api.MutationInfo{"$comment$foot$": {MutationType: api.MutationTypeAdd, Value: "end\n"}}},
		{"removed", cm + "\n# end\n", cm,
			map[string]api.MutationInfo{"$comment$foot$": {MutationType: api.MutationTypeDelete, Value: "end\n"}}},
		{"kept while a value changes", cm + "\n# end\n", strings.Replace(cm, `"1"`, `"2"`, 1) + "\n# end\n",
			map[string]api.MutationInfo{"data.x": {MutationType: api.MutationTypeUpdate, Value: "\"2\"\n"}}},
		{"the last entry's", cm + "# end\n", cm + "# the end\n",
			map[string]api.MutationInfo{"$comment$foot$data": {MutationType: api.MutationTypeUpdate, Value: "the end\n"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			previous, modified := parseCommentShape(t, tc.previous, false), parseCommentShape(t, tc.modified, false)
			mutations, err := ComputeMutations(previous, modified, 0, testProvider)
			require.NoError(t, err)
			require.Len(t, mutations, 1)
			got := map[string]api.MutationInfo{}
			for path, info := range mutations[0].PathMutationMap {
				got[string(path)] = api.MutationInfo{MutationType: info.MutationType, Value: info.Value}
			}
			assert.Equal(t, tc.want, got)

			patched, _, err := PatchMutations(parseCommentShape(t, tc.previous, false), nil, mutations, nil, testProvider, nil)
			require.NoError(t, err)
			assert.Equal(t, tc.modified, patched.String())
		})
	}
}

// A resource recorded when documents held their own comment as a key at the root is added with
// that comment as the document's comment, rendered above its separator.
func TestAddedResourceDocCommentKey(t *testing.T) {
	const cm = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\n"
	target := parseCommentShape(t, cm, false)
	added := api.ResourceMutationList{{
		Resource: api.ResourceInfo{ResourceType: "v1/ConfigMap", ResourceName: "/b", ResourceNameWithoutScope: "b"},
		ResourceMutationInfo: api.MutationInfo{
			MutationType: api.MutationTypeAdd,
			Value:        "$comment$head$: '# b'\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: b\n",
		},
		PathMutationMap: api.MutationMap{},
	}}
	patched, _, err := PatchMutations(target, nil, added, nil, testProvider, nil)
	require.NoError(t, err)
	assert.Equal(t, cm+"# b\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: b\n", patched.String())
	assert.NotContains(t, patched[1].Data(), CommentKey(CommentHead, ""))
}

func TestSameRecordedValue(t *testing.T) {
	assert.True(t, SameRecordedValue("'nginx:2'\n", "nginx:2\n"))
	assert.True(t, SameRecordedValue("{a: 1}\n", "a: 1\n"))
	assert.True(t, SameRecordedValue("$comment$line$a: one\na: 1\n", "a: 1 # one\n"))
	assert.False(t, SameRecordedValue("'1'\n", "1\n"), "a string is not a number")
	assert.False(t, SameRecordedValue("nginx:2\n", "nginx:3\n"))
}
