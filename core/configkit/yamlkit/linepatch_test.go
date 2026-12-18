// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package yamlkit

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
)

func TestComputeLinePatch_NoChange(t *testing.T) {
	text := "line one\nline two\nline three\n"
	patch := ComputeLinePatch(text, text)
	assert.Empty(t, patch)
}

func TestComputeLinePatch_SimpleChange(t *testing.T) {
	previous := "line one\nline two\nline three\n"
	modified := "line one\nline TWO\nline three\n"
	patch := ComputeLinePatch(previous, modified)
	assert.NotEmpty(t, patch)
}

func TestApplyLinePatch_ExactMatch(t *testing.T) {
	previous := "line one\nline two\nline three\n"
	modified := "line one\nline TWO\nline three\n"
	patch := ComputeLinePatch(previous, modified)

	result, ok := ApplyLinePatch(previous, patch)
	assert.True(t, ok)
	assert.Equal(t, modified, result)
}

func TestApplyLinePatch_ThreeWayMerge(t *testing.T) {
	// Base version
	base := "line one\nline two\nline three\nline four\n"
	// Upstream changes line two
	upstream := "line one\nline TWO\nline three\nline four\n"
	// Downstream changes line four
	downstream := "line one\nline two\nline three\nline FOUR\n"

	// Compute patch from base -> upstream
	patch := ComputeLinePatch(base, upstream)
	require.NotEmpty(t, patch)

	// Apply upstream patch to downstream (three-way merge)
	result, ok := ApplyLinePatch(downstream, patch)
	assert.True(t, ok)
	// Both changes should be present
	assert.Equal(t, "line one\nline TWO\nline three\nline FOUR\n", result)
}

func TestApplyLinePatch_InsertionMerge(t *testing.T) {
	// Base version
	base := "line one\nline two\nline three\n"
	// Upstream inserts a line after line one
	upstream := "line one\nnew line\nline two\nline three\n"
	// Downstream modifies line three
	downstream := "line one\nline two\nline THREE\n"

	// Compute patch from base -> upstream
	patch := ComputeLinePatch(base, upstream)
	require.NotEmpty(t, patch)

	// Apply upstream insertion to downstream
	result, ok := ApplyLinePatch(downstream, patch)
	assert.True(t, ok)
	// Both the insertion and modification should be present
	assert.Equal(t, "line one\nnew line\nline two\nline THREE\n", result)
}

func TestApplyLinePatch_DeletionMerge(t *testing.T) {
	// Base version
	base := "line one\nline two\nline three\nline four\n"
	// Upstream deletes line two
	upstream := "line one\nline three\nline four\n"
	// Downstream modifies line four
	downstream := "line one\nline two\nline three\nline FOUR\n"

	// Compute patch from base -> upstream
	patch := ComputeLinePatch(base, upstream)
	require.NotEmpty(t, patch)

	// Apply upstream deletion to downstream
	result, ok := ApplyLinePatch(downstream, patch)
	assert.True(t, ok)
	// Deletion and modification should both be present
	assert.Equal(t, "line one\nline three\nline FOUR\n", result)
}

func TestApplyLinePatch_EmptyPatch(t *testing.T) {
	target := "some text\n"
	result, ok := ApplyLinePatch(target, "")
	assert.False(t, ok)
	assert.Equal(t, target, result)
}

func TestApplyLinePatch_InvalidPatch(t *testing.T) {
	target := "some text\n"
	result, ok := ApplyLinePatch(target, "not a valid patch")
	assert.False(t, ok)
	assert.Equal(t, target, result)
}

func TestIsMultiLineString(t *testing.T) {
	assert.False(t, IsMultiLineString("single line"))
	assert.False(t, IsMultiLineString(""))
	assert.False(t, IsMultiLineString("single line\n")) // trailing newline from gaby serialization
	assert.False(t, IsMultiLineString("\n"))            // just a newline
	assert.True(t, IsMultiLineString("line one\nline two"))
	assert.True(t, IsMultiLineString("line one\nline two\n"))
}

// TestComputeMutationsForDocs_MultiLineStringPatch tests that ComputeMutationsForDocs
// populates the Patch field for multi-line string value changes.
func TestComputeMutationsForDocs_MultiLineStringPatch(t *testing.T) {
	previousYAML := `text: |
  line one
  line two
  line three
`
	modifiedYAML := `text: |
  line one
  line TWO
  line three
`

	previousDoc, err := gaby.ParseYAML([]byte(previousYAML))
	require.NoError(t, err)
	modifiedDoc, err := gaby.ParseYAML([]byte(modifiedYAML))
	require.NoError(t, err)

	pathMutationMap := make(api.MutationMap)
	ComputeMutationsForDocs("", previousDoc, modifiedDoc, 0, pathMutationMap, nil, nil, nil)

	mutation, ok := pathMutationMap["text"]
	require.True(t, ok, "expected mutation at path 'text'")
	assert.Equal(t, api.MutationTypeUpdate, mutation.MutationType)
	assert.NotEmpty(t, mutation.Patch, "expected Patch to be populated for multi-line string")
	assert.Contains(t, mutation.Value, "line TWO")
}

// TestComputeMutationsForDocs_SingleLineNoPatch tests that single-line string changes
// do NOT get a Patch field.
func TestComputeMutationsForDocs_SingleLineNoPatch(t *testing.T) {
	previousYAML := `name: alice`
	modifiedYAML := `name: bob`

	previousDoc, err := gaby.ParseYAML([]byte(previousYAML))
	require.NoError(t, err)
	modifiedDoc, err := gaby.ParseYAML([]byte(modifiedYAML))
	require.NoError(t, err)

	pathMutationMap := make(api.MutationMap)
	ComputeMutationsForDocs("", previousDoc, modifiedDoc, 0, pathMutationMap, nil, nil, nil)

	mutation, ok := pathMutationMap["name"]
	require.True(t, ok)
	assert.Equal(t, api.MutationTypeUpdate, mutation.MutationType)
	assert.Empty(t, mutation.Patch, "single-line string should not get a Patch")
}

// TestPatchMutations_LinePatchThreeWayMerge tests the end-to-end three-way merge via
// ComputeMutations + PatchMutations for multi-line string values.
func TestPatchMutations_LinePatchThreeWayMerge(t *testing.T) {
	// Simulate three-way merge:
	// Base has a multi-line text field
	// Upstream modifies one line
	// Downstream (target) modifies a different line
	// Result should have both changes

	// Use explicit \n in the string values to avoid YAML block scalar indentation issues.
	baseYAML := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: myconfig\ndata:\n  readme: \"line one\\nline two\\nline three\\nline four\\n\"\n"
	upstreamYAML := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: myconfig\ndata:\n  readme: \"line one\\nline TWO\\nline three\\nline four\\n\"\n"
	targetYAML := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: myconfig\ndata:\n  readme: \"line one\\nline two\\nline three\\nline FOUR\\n\"\n"

	expectedReadme := "line one\nline TWO\nline three\nline FOUR\n"

	baseParsed, err := gaby.ParseAll([]byte(baseYAML))
	require.NoError(t, err)
	upstreamParsed, err := gaby.ParseAll([]byte(upstreamYAML))
	require.NoError(t, err)
	targetParsed, err := gaby.ParseAll([]byte(targetYAML))
	require.NoError(t, err)

	// Verify the string values are parsed correctly
	baseReadme := baseParsed[0].Path("data.readme")
	require.NotNil(t, baseReadme)
	require.Equal(t, "line one\nline two\nline three\nline four\n", baseReadme.Data().(string))

	// Compute mutations from base -> upstream
	mutations, err := ComputeMutations(baseParsed, upstreamParsed, 0, testProvider)
	require.NoError(t, err)

	// Verify that the mutation has a Patch field
	require.Len(t, mutations, 1)
	readmeMutation, hasMutation := mutations[0].PathMutationMap["data.readme"]
	require.True(t, hasMutation, "expected mutation at data.readme")
	require.NotEmpty(t, readmeMutation.Patch, "expected Patch field for multi-line string")

	// Apply mutations to target (three-way merge)
	result, _, err := PatchMutations(targetParsed, nil, mutations, nil, testProvider, nil)
	require.NoError(t, err)
	require.Len(t, result, 1)

	// Extract the readme field value
	readmeNode := result[0].Path("data.readme")
	require.NotNil(t, readmeNode)
	readmeValue, ok := readmeNode.Data().(string)
	require.True(t, ok)
	assert.Equal(t, expectedReadme, readmeValue)
}

// --- Structural Patch Tests ---

func TestComputeScalarPatch_JSON(t *testing.T) {
	previous := `{"name":"alice","age":30,"city":"NYC"}`
	modified := `{"name":"alice","age":31,"city":"NYC"}`

	patch := ComputeScalarPatch(previous, modified)
	require.NotEmpty(t, patch)
	// Should be a structural patch (starts with '{')
	assert.True(t, strings.HasPrefix(patch, "{"), "expected structural JSON patch, got: %s", patch)
	assert.Contains(t, patch, `"format":"json"`)
}

func TestComputeScalarPatch_YAML(t *testing.T) {
	// YAML autodetection is disabled (frontmatter in text documents would be
	// misidentified), so YAML content gets a line-level text patch instead of
	// a structural one.
	previous := "name: alice\nage: 30\ncity: NYC\n"
	modified := "name: alice\nage: 31\ncity: NYC\n"

	patch := ComputeScalarPatch(previous, modified)
	require.NotEmpty(t, patch)
	assert.True(t, strings.HasPrefix(patch, "@@ "), "expected line-level text patch, got: %s", patch)
}

func TestComputeScalarPatch_PlainText(t *testing.T) {
	previous := "line one\nline two\nline three\n"
	modified := "line one\nline TWO\nline three\n"

	patch := ComputeScalarPatch(previous, modified)
	require.NotEmpty(t, patch)
	// Should be a line-level text patch (starts with '@@ ')
	assert.True(t, strings.HasPrefix(patch, "@@ "), "expected line-level text patch, got: %s", patch)
}

func TestApplyScalarPatch_JSONThreeWayMerge(t *testing.T) {
	base := `{"name":"alice","age":30,"city":"NYC"}`
	// Upstream changes age
	upstream := `{"name":"alice","age":31,"city":"NYC"}`
	// Downstream changes city
	downstream := `{"name":"alice","age":30,"city":"LA"}`

	patch := ComputeScalarPatch(base, upstream)
	require.NotEmpty(t, patch)

	result, ok, _ := applyScalarPatch(downstream, patch)
	assert.True(t, ok)

	// Both changes should be present: age=31, city=LA
	ja := &JSONAccessor{}
	age, err := ja.Extract(result, "age")
	require.NoError(t, err)
	assert.Equal(t, 31, age)

	city, err := ja.Extract(result, "city")
	require.NoError(t, err)
	assert.Equal(t, "LA", city)
}

func TestApplyScalarPatch_YAMLThreeWayMerge(t *testing.T) {
	// YAML autodetection is disabled, so this uses line-level patching.
	// Line-level three-way merge still works when changes are on different lines.
	base := "name: alice\nage: 30\ncity: NYC\n"
	// Upstream changes age
	upstream := "name: alice\nage: 31\ncity: NYC\n"
	// Downstream changes city
	downstream := "name: alice\nage: 30\ncity: LA\n"

	patch := ComputeScalarPatch(base, upstream)
	require.NotEmpty(t, patch)

	result, ok, _ := applyScalarPatch(downstream, patch)
	assert.True(t, ok)

	// Both changes should be present
	assert.Contains(t, result, "age: 31")
	assert.Contains(t, result, "city: LA")
}

func TestApplyScalarPatch_JSONFieldAddition(t *testing.T) {
	base := `{"name":"alice"}`
	upstream := `{"name":"alice","role":"admin"}`
	downstream := `{"name":"bob"}`

	patch := ComputeScalarPatch(base, upstream)
	require.NotEmpty(t, patch)

	result, ok, _ := applyScalarPatch(downstream, patch)
	assert.True(t, ok)

	// Downstream's name change and upstream's role addition should both be present
	ja := &JSONAccessor{}
	name, err := ja.Extract(result, "name")
	require.NoError(t, err)
	assert.Equal(t, "bob", name)

	role, err := ja.Extract(result, "role")
	require.NoError(t, err)
	assert.Equal(t, "admin", role)
}

func TestApplyScalarPatch_JSONFieldDeletion(t *testing.T) {
	base := `{"name":"alice","age":30,"city":"NYC"}`
	// Upstream deletes city
	upstream := `{"name":"alice","age":30}`
	// Downstream changes name
	downstream := `{"name":"bob","age":30,"city":"NYC"}`

	patch := ComputeScalarPatch(base, upstream)
	require.NotEmpty(t, patch)

	result, ok, _ := applyScalarPatch(downstream, patch)
	assert.True(t, ok)

	ja := &JSONAccessor{}
	name, err := ja.Extract(result, "name")
	require.NoError(t, err)
	assert.Equal(t, "bob", name)

	// city should be deleted
	_, err = ja.Extract(result, "city")
	assert.Error(t, err)
}

func TestPatchMutations_JSONStructuralThreeWayMerge(t *testing.T) {
	// End-to-end: a ConfigMap data field containing JSON
	baseYAML := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: myconfig\ndata:\n  config: '{\"host\":\"localhost\",\"port\":8080,\"debug\":false}'\n"
	upstreamYAML := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: myconfig\ndata:\n  config: '{\"host\":\"localhost\",\"port\":9090,\"debug\":false}'\n"
	targetYAML := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: myconfig\ndata:\n  config: '{\"host\":\"prod.example.com\",\"port\":8080,\"debug\":false}'\n"

	baseParsed, err := gaby.ParseAll([]byte(baseYAML))
	require.NoError(t, err)
	upstreamParsed, err := gaby.ParseAll([]byte(upstreamYAML))
	require.NoError(t, err)
	targetParsed, err := gaby.ParseAll([]byte(targetYAML))
	require.NoError(t, err)

	mutations, err := ComputeMutations(baseParsed, upstreamParsed, 0, testProvider)
	require.NoError(t, err)

	// Verify structural JSON patch was computed
	require.Len(t, mutations, 1)
	configMutation, hasMutation := mutations[0].PathMutationMap["data.config"]
	require.True(t, hasMutation)
	require.True(t, strings.HasPrefix(configMutation.Patch, "{"), "expected structural patch")

	// Apply to target
	result, _, err := PatchMutations(targetParsed, nil, mutations, nil, testProvider, nil)
	require.NoError(t, err)
	require.Len(t, result, 1)

	configNode := result[0].Path("data.config")
	require.NotNil(t, configNode)
	configValue, ok := configNode.Data().(string)
	require.True(t, ok)

	// Both changes: host=prod.example.com (downstream), port=9090 (upstream)
	ja := &JSONAccessor{}
	host, err := ja.Extract(configValue, "host")
	require.NoError(t, err)
	assert.Equal(t, "prod.example.com", host)

	port, err := ja.Extract(configValue, "port")
	require.NoError(t, err)
	assert.Equal(t, 9090, port)
}

func TestApplyScalarPatch_JSONArrays(t *testing.T) {
	// Elements of an array are recorded by their content, not their index, and have to be
	// found in the target before the patch can change them.
	cases := []struct {
		name, base, upstream string
	}{
		{"object element field", `{"users":[{"name":"alice","role":"viewer"}]}`, `{"users":[{"name":"alice","role":"admin"}]}`},
		{"object element without a name", `{"rules":[{"port":80},{"port":443}]}`, `{"rules":[{"port":80},{"port":8443}]}`},
		{"string appended", `{"users":["alice"]}`, `{"users":["alice","bob"]}`},
		{"string inserted", `{"users":["alice","carol"]}`, `{"users":["alice","bob","carol"]}`},
		{"string removed", `{"users":["alice","bob"]}`, `{"users":["bob"]}`},
		{"string changed", `{"users":["alice","bob"]}`, `{"users":["alice","carol"]}`},
		{"nested array", `{"m":[["a"],["b"]]}`, `{"m":[["a"],["c"]]}`},
		{"top-level array", `["a","b"]`, `["a","c"]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			patch := ComputeScalarPatch(tc.base, tc.upstream)
			require.True(t, strings.HasPrefix(patch, "{"), "expected a structural patch, got: %s", patch)
			result, ok, _ := applyScalarPatch(tc.base, patch)
			require.True(t, ok)
			assert.JSONEq(t, tc.upstream, result)
		})
	}
}

func TestApplyScalarPatch_JSONArrayThreeWayMerge(t *testing.T) {
	base := `{"users":[{"name":"alice","role":"viewer"},{"name":"bob","role":"viewer"}]}`
	upstream := `{"users":[{"name":"alice","role":"admin"},{"name":"bob","role":"viewer"}]}`
	downstream := `{"users":[{"name":"bob","role":"owner"},{"name":"alice","role":"viewer"}]}`

	result, ok, _ := applyScalarPatch(downstream, ComputeScalarPatch(base, upstream))
	require.True(t, ok)
	assert.JSONEq(t, `{"users":[{"name":"bob","role":"owner"},{"name":"alice","role":"admin"}]}`, result,
		"the upstream change lands on alice wherever the target has her, and the target's change to bob stays")
}

func TestApplyScalarPatch_JSONArrayElementGone(t *testing.T) {
	// The target removed the element the patch changes. Reporting the patch as applied would
	// drop the change without a word.
	base := `{"users":[{"name":"alice","role":"viewer"}]}`
	upstream := `{"users":[{"name":"alice","role":"admin"}]}`
	downstream := `{"users":[{"name":"carol","role":"viewer"},{"name":"dave","role":"viewer"}]}`

	result, ok, unplaced := applyScalarPatch(downstream, ComputeScalarPatch(base, upstream))
	require.True(t, ok)
	assert.JSONEq(t, downstream, result)
	assert.Len(t, unplaced, 1, "the change is left out and named, for the caller to report")
}

func TestApplyScalarPatch_JSONArrayInsertionAlreadyMade(t *testing.T) {
	// The target already has the element the patch inserts: the patch has been applied before,
	// or both sides added it. JSON quotes the strings the patch's values leave plain, and the
	// element is not added a second time.
	cases := []struct {
		name, base, upstream, downstream string
	}{
		{"inserted in the middle", `{"u":["a","c"]}`, `{"u":["a","b","c"]}`, `{"u":["a","b","c"]}`},
		{"appended", `{"u":["a"]}`, `{"u":["a","b"]}`, `{"u":["a","b"]}`},
		{"an object appended", `{"u":[{"n":"a"}]}`, `{"u":[{"n":"a"},{"n":"b"}]}`, `{"u":[{"n":"a"},{"n":"b"}],"x":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, ok, unplaced := applyScalarPatch(tc.downstream, ComputeScalarPatch(tc.base, tc.upstream))
			require.True(t, ok)
			assert.Empty(t, unplaced)
			assert.JSONEq(t, tc.downstream, result)
		})
	}
}

func TestApplyScalarPatch_JSONArrayElementRemovedOnBothSides(t *testing.T) {
	// Both sides removed the same element. The target already has what the patch wants, so
	// the patch applies, and the target's other edits stay.
	base := `{"users":["a","b","c"]}`
	upstream := `{"users":["a","c"]}`
	downstream := `{"users":["a","c"],"x":1}`

	result, ok, unplaced := applyScalarPatch(downstream, ComputeScalarPatch(base, upstream))
	require.True(t, ok)
	assert.Empty(t, unplaced)
	assert.JSONEq(t, downstream, result)
}

func TestPatchMutations_JSONArrayElementGoneIsAConflict(t *testing.T) {
	// The upstream changes an element the target removed, and a field the target did not
	// touch. The field change is applied, the target keeps its own edits, and the element
	// change is reported, with the upstream's whole value to apply.
	configMap := func(json string) string {
		return "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\ndata:\n  app.json: '" + json + "'\n"
	}
	base := `{"level":"info","users":[{"name":"alice","role":"viewer"}]}`
	upstream := `{"level":"debug","users":[{"name":"alice","role":"admin"}]}`
	target := `{"level":"info","users":[{"name":"carol","role":"viewer"},{"name":"dave","role":"viewer"}]}`

	baseParsed, err := gaby.ParseAll([]byte(configMap(base)))
	require.NoError(t, err)
	upstreamParsed, err := gaby.ParseAll([]byte(configMap(upstream)))
	require.NoError(t, err)
	targetParsed, err := gaby.ParseAll([]byte(configMap(target)))
	require.NoError(t, err)

	mutations, err := ComputeMutations(baseParsed, upstreamParsed, 0, testProvider)
	require.NoError(t, err)
	result, conflicts, err := PatchMutations(targetParsed, nil, mutations, nil, testProvider, nil)
	require.NoError(t, err)
	require.Len(t, result, 1)
	value, ok := result[0].Path("data.app~1json").Data().(string)
	require.True(t, ok)
	assert.JSONEq(t, `{"level":"debug","users":[{"name":"carol","role":"viewer"},{"name":"dave","role":"viewer"}]}`, value)

	require.Len(t, conflicts, 1)
	assert.Equal(t, api.ConflictReasonUnresolvedPath, conflicts[0].Reason)
	assert.Equal(t, api.ResolvedPath("data.app~1json"), conflicts[0].Path)
	assert.Empty(t, conflicts[0].Source.Patch, "applying the conflict takes the whole value")
	sourceValue, err := gaby.ParseYAML([]byte(conflicts[0].Source.Value))
	require.NoError(t, err)
	assert.Equal(t, upstream, sourceValue.Data())
	assert.Contains(t, conflicts[0].Details, "users.")
}

func TestPatchMutations_JSONArrayInConfigMap(t *testing.T) {
	configMap := func(role string) string {
		return "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  namespace: demo\ndata:\n  app.json: |\n" +
			"    {\n      \"users\": [\n        {\n          \"name\": \"alice\",\n          \"role\": \"" + role + "\"\n        }\n      ]\n    }\n"
	}
	baseParsed, err := gaby.ParseAll([]byte(configMap("viewer")))
	require.NoError(t, err)
	upstreamParsed, err := gaby.ParseAll([]byte(configMap("admin")))
	require.NoError(t, err)
	targetParsed, err := gaby.ParseAll([]byte(configMap("viewer")))
	require.NoError(t, err)

	mutations, err := ComputeMutations(baseParsed, upstreamParsed, 0, testProvider)
	require.NoError(t, err)
	result, conflicts, err := PatchMutations(targetParsed, nil, mutations, nil, testProvider, nil)
	require.NoError(t, err)
	assert.Empty(t, conflicts)
	require.Len(t, result, 1)
	assert.Equal(t, configMap("admin"), result.String())
}

func TestApplyScalarPatch_JSONKeepsTheTargetsLayout(t *testing.T) {
	// A Grafana dashboard as a ConfigMap holds it: indented, keys in the author's order, a
	// trailing newline, HTML in a description, and a float written with its decimal point.
	base := "{\n  \"title\": \"App\",\n  \"description\": \"<b>errors</b> & warnings\",\n  \"version\": 1.0,\n  \"panels\": [\n    {\n      \"id\": 1\n    }\n  ]\n}\n"
	upstream := strings.Replace(base, `"title": "App"`, `"title": "App (prod)"`, 1)
	downstream := strings.Replace(base, `"id": 1`, `"id": 2`, 1)

	patch := ComputeScalarPatch(base, upstream)
	require.True(t, strings.HasPrefix(patch, "{"), "expected a structural patch, got: %s", patch)

	result, ok, _ := applyScalarPatch(downstream, patch)
	require.True(t, ok)
	assert.Equal(t, strings.Replace(downstream, `"title": "App"`, `"title": "App (prod)"`, 1), result,
		"only the patched value changes; order, indentation, escaping, numbers and the final newline are the target's")

	compact := `{"b":1,"a":2}`
	result, ok, _ = applyScalarPatch(compact, ComputeScalarPatch(compact, `{"b":1,"a":3}`))
	require.True(t, ok)
	assert.Equal(t, `{"b":1,"a":3}`, result, "a target on one line stays on one line")

	spaced := `{"debug": false, "name": "a, b: c"}` + "\n"
	result, ok, _ = applyScalarPatch(spaced, ComputeScalarPatch(spaced, `{"debug": true, "name": "a, b: c"}`+"\n"))
	require.True(t, ok)
	assert.Equal(t, `{"debug": true, "name": "a, b: c"}`+"\n", result,
		"a target on one line keeps the spaces after its separators, and its strings as they are")
}

// Scalars are compared by their fields before their text. Equal scalars record nothing, a change
// to a rendered field such as the style is recorded, and a change to an element's comment is
// recorded at the comment's own path rather than as a change to the element.
func TestComputeMutationsForDocs_ScalarFields(t *testing.T) {
	previousYAML := `same: x
quoted: x
typed: 1
list:
- a # one
- b
`
	modifiedYAML := `same: x
quoted: "x"
typed: "1"
list:
- a # two
- b
`
	previousDoc, err := gaby.ParseYAML([]byte(previousYAML))
	require.NoError(t, err)
	modifiedDoc, err := gaby.ParseYAML([]byte(modifiedYAML))
	require.NoError(t, err)

	pathMutationMap := make(api.MutationMap)
	ComputeMutationsForDocs("", previousDoc, modifiedDoc, 0, pathMutationMap, nil, nil, nil)

	var paths []string
	for path, mutation := range pathMutationMap {
		assert.Equal(t, api.MutationTypeUpdate, mutation.MutationType, path)
		paths = append(paths, wildcardAnchors(string(path)))
	}
	assert.ElementsMatch(t, []string{"quoted", "typed", "list.*.$comment$line$"}, paths)
}
