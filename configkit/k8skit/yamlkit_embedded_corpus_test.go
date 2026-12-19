// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package k8skit_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
)

// The schema-free groups of the corpus in yamlkit_corpus_test.go, for a JSON document held in a
// string: a ConfigMap's data value. The merge records a change to such a string as a structural
// patch, mutations at paths inside the document, and applies it to the target's string with the
// same code that applies a resource's mutations. Nothing inside the document has a merge key or a
// schema, so every array in it is positional, and its elements are named by anchor.
//
// Each case is run with the document laid out compactly on one line and indented over several,
// and the corpus properties are checked on the paths inside the document: every change is
// applied or reported, the target's edits survive, and replaying the patch changes nothing.

// embeddedCase is a three-way merge of a JSON document. want maps a path inside the merged
// document to the value expected there with subtraction off. A value that is JSON (an object or
// an array) is compared as JSON, so that a case can state a whole array; absent says the path
// must not exist.
type embeddedCase struct {
	name                       string
	base, upstream, downstream string
	want                       map[string]string
	wantConflicts              []api.ConflictReason
	// skipIdempotence is set, with the reason in a comment, for a case whose patch cannot be
	// replayed onto its own result unchanged.
	skipIdempotence bool
}

const (
	embeddedKey  = "settings.json"
	embeddedPath = api.ResolvedPath("data.settings~1json")
)

// embeddedLayout renders a JSON document as a ConfigMap holds it.
type embeddedLayout struct {
	name   string
	render func(t *testing.T, document string) string
}

var embeddedLayouts = []embeddedLayout{
	{"compact", func(t *testing.T, document string) string {
		var compact bytes.Buffer
		require.NoError(t, json.Compact(&compact, []byte(document)), "case document: %s", document)
		return embeddedConfigMap("  " + embeddedKey + ": '" + strings.ReplaceAll(compact.String(), "'", "''") + "'\n")
	}},
	{"indented", func(t *testing.T, document string) string {
		var indented bytes.Buffer
		require.NoError(t, json.Indent(&indented, []byte(document), "", "  "), "case document: %s", document)
		var b strings.Builder
		b.WriteString("  ")
		b.WriteString(embeddedKey)
		b.WriteString(": |\n")
		for line := range strings.SplitSeq(indented.String(), "\n") {
			b.WriteString("    ")
			b.WriteString(line)
			b.WriteString("\n")
		}
		return embeddedConfigMap(b.String())
	}},
}

func embeddedConfigMap(data string) string {
	return "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  namespace: ns\ndata:\n" + data
}

// ---------------------------------------------------------------------------
// The corpus
// ---------------------------------------------------------------------------

func TestEmbeddedMergeCorpusUnkeyedArrays(t *testing.T) {
	runEmbeddedCases(t, []embeddedCase{
		{
			name:       "insertion just before an element the target customized",
			base:       `{"args": ["--a", "--b", "--c"]}`,
			upstream:   `{"args": ["--a", "--new", "--b", "--c"]}`,
			downstream: `{"args": ["--a", "--b=custom", "--c"]}`,
			want:       map[string]string{"args": `["--a", "--new", "--b=custom", "--c"]`},
		},
		{
			name:       "removal just before an element the target customized",
			base:       `{"args": ["--a", "--b", "--c"]}`,
			upstream:   `{"args": ["--b", "--c"]}`,
			downstream: `{"args": ["--a", "--b=custom", "--c"]}`,
			want:       map[string]string{"args": `["--b=custom", "--c"]`},
		},
		{
			// The tolerations case of the YAML corpus: objects, and no key to merge them on.
			name:       "object removed just before an object the target customized",
			base:       `{"tolerations": [{"key": "spot", "effect": "NoSchedule"}, {"key": "gpu", "effect": "NoSchedule"}]}`,
			upstream:   `{"tolerations": [{"key": "gpu", "effect": "NoSchedule"}]}`,
			downstream: `{"tolerations": [{"key": "spot", "effect": "NoSchedule"}, {"key": "gpu", "effect": "NoExecute"}]}`,
			want:       map[string]string{"tolerations": `[{"key": "gpu", "effect": "NoExecute"}]`},
		},
		{
			// Each insertion renumbers the ones after it, so they are applied front to back, and an
			// index past the end of the target's array appends.
			name:       "several insertions into an array the target shortened",
			base:       `{"args": ["--flag-0", "--flag-1"]}`,
			upstream:   `{"args": ["--added-a", "--flag-0", "--added-b", "--added-c", "--flag-1"]}`,
			downstream: `{"args": ["--flag-0"]}`,
			want:       map[string]string{"args": `["--added-a", "--flag-0", "--added-b", "--added-c"]`},
		},
		{
			// The Add's index is past the end of the target's array, which it appends to.
			name:       "string added past the end of a shortened array",
			base:       `{"hosts": ["a", "b"]}`,
			upstream:   `{"hosts": ["a", "b", "c"]}`,
			downstream: `{"hosts": ["b"]}`,
			want:       map[string]string{"hosts": `["b", "c"]`},
		},
		{
			// The same, with the upstream also changing the element the target removed. That
			// change has no place in the target and is reported; the addition still lands.
			name:       "object added past the end of a shortened array",
			base:       `{"env": [{"name": "VAR_0", "value": "v2"}, {"name": "VAR_1", "value": "v4"}]}`,
			upstream:   `{"env": [{"name": "VAR_0", "value": "e13"}, {"name": "VAR_1", "value": "v4"}, {"name": "NEW", "value": "n1"}]}`,
			downstream: `{"env": [{"name": "VAR_1", "value": "v4"}]}`,
			want: map[string]string{
				"env": `[{"name": "VAR_1", "value": "v4"}, {"name": "NEW", "value": "n1"}]`,
			},
			wantConflicts: []api.ConflictReason{api.ConflictReasonUnresolvedPath},
		},
		{
			// Identical elements all match the same anchor. The one the patch means is the one at
			// the index it recorded.
			name:       "duplicate elements: the patch takes the one at its recorded index",
			base:       `{"args": ["--verbose", "--verbose", "--quiet"], "level": 1}`,
			upstream:   `{"args": ["--verbose", "--loud", "--quiet"], "level": 1}`,
			downstream: `{"args": ["--verbose", "--verbose", "--quiet"], "level": 2}`,
			want: map[string]string{
				"args":  `["--verbose", "--loud", "--quiet"]`,
				"level": "2",
			},
		},
		{
			// Each side removed the element the other changed. The upstream's change to VAR_1 has
			// nowhere to go, and is reported rather than written onto VAR_0, which sits where
			// VAR_1 was.
			name:       "each side removed the element the other changed",
			base:       `{"env": [{"name": "VAR_0", "value": "v1"}, {"name": "VAR_1", "value": "v4"}]}`,
			upstream:   `{"env": [{"name": "VAR_1", "value": "e57"}]}`,
			downstream: `{"env": [{"name": "VAR_0", "value": "e64"}]}`,
			want: map[string]string{
				"env.0.name":  "VAR_0",
				"env.0.value": "e64",
				"env.1":       absent,
			},
			wantConflicts: []api.ConflictReason{api.ConflictReasonUnresolvedPath},
		},
		{
			// The target moved an element of a nested array and edited it. The upstream's change
			// to another element of that array finds its element by content.
			name:       "nested array: change beside an element the target moved and edited",
			base:       `{"routes": [{"match": "/a", "middlewares": ["auth", "gzip", "cors"]}, {"match": "/b", "middlewares": []}]}`,
			upstream:   `{"routes": [{"match": "/a", "middlewares": ["auth", "brotli", "cors"]}, {"match": "/b", "middlewares": []}]}`,
			downstream: `{"routes": [{"match": "/a", "middlewares": ["gzip", "cors", "auth-v2"]}, {"match": "/b", "middlewares": []}]}`,
			want: map[string]string{
				"routes.0.middlewares": `["brotli", "cors", "auth-v2"]`,
				"routes.1.match":       "/b",
			},
		},
		{
			// The upstream changes the element the target moved and edited. Its content and its
			// position have both changed, so nothing in the target is it, and the change is
			// reported rather than written onto the element that now sits where it was.
			name:       "nested array: change to an element the target moved and edited",
			base:       `{"routes": [{"match": "/a", "middlewares": ["auth", "gzip", "cors"]}]}`,
			upstream:   `{"routes": [{"match": "/a", "middlewares": ["auth-strict", "gzip", "cors"]}]}`,
			downstream: `{"routes": [{"match": "/a", "middlewares": ["gzip", "cors", "auth-v2"]}]}`,
			want: map[string]string{
				"routes.0.middlewares": `["gzip", "cors", "auth-v2"]`,
			},
			wantConflicts: []api.ConflictReason{api.ConflictReasonUnresolvedPath},
		},
		{
			// An element of an array of objects the target moved but did not edit, changed by the
			// upstream: the change follows the element.
			name:       "object the target moved, changed upstream",
			base:       `{"users": [{"name": "alice", "role": "viewer"}, {"name": "bob", "role": "viewer"}]}`,
			upstream:   `{"users": [{"name": "alice", "role": "admin"}, {"name": "bob", "role": "viewer"}]}`,
			downstream: `{"users": [{"name": "bob", "role": "owner"}, {"name": "alice", "role": "viewer"}]}`,
			want: map[string]string{
				"users": `[{"name": "bob", "role": "owner"}, {"name": "alice", "role": "admin"}]`,
			},
			// Not idempotent: once changed, alice matches nothing, the array is the length the patch
			// recorded, and the replay writes the change onto bob, at alice's old index. That alice
			// already has it is no evidence, since a sibling can hold the same field value on a
			// first merge, where the change has to be written.
			skipIdempotence: true,
		},
	})
}

func TestEmbeddedMergeCorpusMaps(t *testing.T) {
	runEmbeddedCases(t, []embeddedCase{
		{
			// Both sides added the key. The upstream's value wins, as on any path both changed.
			name:       "same key added on both sides",
			base:       `{"level": "info"}`,
			upstream:   `{"level": "info", "owner": "platform"}`,
			downstream: `{"level": "info", "owner": "team-a"}`,
			want:       map[string]string{"owner": "platform", "level": "info"},
		},
		{
			// Neither side's map existed in the base. A map's keys are its identity, so each side
			// owns only the keys it added, and both sets land.
			name:       "map created on both sides merges key by key",
			base:       `{"level": "info"}`,
			upstream:   `{"level": "info", "labels": {"owner": "platform"}}`,
			downstream: `{"level": "info", "labels": {"cost-center": "42"}}`,
			want: map[string]string{
				"labels.owner":       "platform",
				"labels.cost-center": "42",
			},
		},
		{
			name:       "same key changed on both sides",
			base:       `{"level": "info", "port": 8080}`,
			upstream:   `{"level": "warn", "port": 8080}`,
			downstream: `{"level": "debug", "port": 9090}`,
			want:       map[string]string{"level": "warn", "port": "9090"},
		},
		{
			name:       "different keys changed on each side",
			base:       `{"image": "nginx:1.19", "replicas": 2}`,
			upstream:   `{"image": "nginx:1.21", "replicas": 2}`,
			downstream: `{"image": "nginx:1.19", "replicas": 5}`,
			want:       map[string]string{"image": "nginx:1.21", "replicas": "5"},
		},
		{
			name:       "key removed upstream, another changed downstream",
			base:       `{"level": "info", "legacy": true, "port": 8080}`,
			upstream:   `{"level": "info", "port": 8080}`,
			downstream: `{"level": "debug", "legacy": true, "port": 8080}`,
			want:       map[string]string{"legacy": absent, "level": "debug"},
		},
	})
}

func TestEmbeddedMergeCorpusOptionalBlocks(t *testing.T) {
	runEmbeddedCases(t, []embeddedCase{
		{
			name:       "block added upstream",
			base:       `{"replicas": 2}`,
			upstream:   `{"replicas": 2, "resources": {"limits": {"cpu": "1", "memory": "512Mi"}}}`,
			downstream: `{"replicas": 3}`,
			want: map[string]string{
				"resources.limits.cpu": "1",
				"replicas":             "3",
			},
		},
		{
			// The parent is gone, so the target's edit inside it has nowhere to live.
			name:       "block removed upstream after the target customized it",
			base:       `{"replicas": 2, "resources": {"limits": {"cpu": "1", "memory": "512Mi"}}}`,
			upstream:   `{"replicas": 2}`,
			downstream: `{"replicas": 2, "resources": {"limits": {"cpu": "4", "memory": "512Mi"}}}`,
			want:       map[string]string{"resources": absent, "replicas": "2"},
		},
		{
			name:       "block added upstream beside a block the target added",
			base:       `{"replicas": 2}`,
			upstream:   `{"replicas": 2, "probe": {"path": "/healthz", "period": 10}}`,
			downstream: `{"replicas": 2, "resources": {"limits": {"cpu": "4"}}}`,
			want: map[string]string{
				"probe.path":           "/healthz",
				"resources.limits.cpu": "4",
			},
		},
	})
}

func TestEmbeddedMergeCorpusRegressions(t *testing.T) {
	runEmbeddedCases(t, []embeddedCase{
		{
			// Both sides added the element. JSON quotes the strings the patch's values leave
			// plain, so the element the target already has is found only by comparing values,
			// not text.
			name:       "string both sides inserted is inserted once",
			base:       `{"users": ["alice", "carol"], "level": "info"}`,
			upstream:   `{"users": ["alice", "bob", "carol"], "level": "info"}`,
			downstream: `{"users": ["alice", "bob", "carol"], "level": "debug"}`,
			want: map[string]string{
				"users": `["alice", "bob", "carol"]`,
				"level": "debug",
			},
		},
		{
			name:       "string both sides appended is appended once",
			base:       `{"users": ["alice"], "level": "info"}`,
			upstream:   `{"users": ["alice", "bob"], "level": "info"}`,
			downstream: `{"users": ["alice", "bob"], "level": "debug"}`,
			want:       map[string]string{"users": `["alice", "bob"]`},
		},
		{
			name:       "object both sides appended is appended once",
			base:       `{"users": [{"name": "alice"}], "level": "info"}`,
			upstream:   `{"users": [{"name": "alice"}, {"name": "bob"}], "level": "info"}`,
			downstream: `{"users": [{"name": "alice"}, {"name": "bob"}], "level": "debug"}`,
			want:       map[string]string{"users": `[{"name": "alice"}, {"name": "bob"}]`},
		},
		{
			name:       "element both sides removed",
			base:       `{"users": ["a", "b", "c"], "level": "info"}`,
			upstream:   `{"users": ["a", "c"], "level": "info"}`,
			downstream: `{"users": ["a", "c"], "level": "debug"}`,
			want:       map[string]string{"users": `["a", "c"]`, "level": "debug"},
		},
		{
			// The upstream's array changes inside a document that is itself a top-level array.
			name:       "top-level array",
			base:       `[{"name": "a", "port": 80}, {"name": "b", "port": 81}]`,
			upstream:   `[{"name": "a", "port": 80}, {"name": "b", "port": 8081}]`,
			downstream: `[{"name": "a", "port": 8080}, {"name": "b", "port": 81}]`,
			want:       map[string]string{"0.port": "8080", "1.port": "8081"},
		},
	})
}

// TestEmbeddedMergeReplayedRemovalSparesTheShiftedElement is the embedded form of
// TestMergeArrayContextRefusesAShiftedIndex: a removal names its element by index, and the anchor
// records the array around it, so replaying the removal onto its own result finds nothing it can
// vouch for rather than taking the element that moved into the place. Inside a document that is
// not reported: the element the removal names is gone, so the target already has what the patch
// wants.
func TestEmbeddedMergeReplayedRemovalSparesTheShiftedElement(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	for _, layout := range embeddedLayouts {
		t.Run(layout.name, func(t *testing.T) {
			base := layout.render(t, `{"args": ["--alpha", "--beta", "--gamma"]}`)
			upstream := layout.render(t, `{"args": ["--beta", "--gamma"]}`)
			// The target customized every element, so no digest in the patch matches anything in it.
			downstream := layout.render(t, `{"args": ["--alpha=1", "--beta=2", "--gamma=3"]}`)

			patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
			require.NoError(t, err)

			merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, nil, provider, nil)
			require.NoError(t, err)
			assert.Empty(t, conflicts)
			assertEmbeddedValues(t, layout.name, merged, map[string]string{"args": `["--beta=2", "--gamma=3"]`})

			again, replayConflicts, err := yamlkit.PatchMutations(reparse(t, merged), nil, patch, nil, provider, nil)
			require.NoError(t, err)
			assert.Equal(t, merged.String(), again.String(), "replaying the removal changes nothing")
			assert.Empty(t, replayConflicts)
		})
	}
}

// TestEmbeddedMergeCommutativityForDisjointChanges: two upstream changes to disjoint paths of an
// embedded document give the same result applied in either order.
func TestEmbeddedMergeCommutativityForDisjointChanges(t *testing.T) {
	const base = `{"level": "info", "args": ["--a", "--b"], "users": [{"name": "alice", "role": "viewer"}], "limits": {"cpu": "1"}}`
	changes := map[string]string{
		"scalar changed":       `{"level": "warn", "args": ["--a", "--b"], "users": [{"name": "alice", "role": "viewer"}], "limits": {"cpu": "1"}}`,
		"string appended":      `{"level": "info", "args": ["--a", "--b", "--c"], "users": [{"name": "alice", "role": "viewer"}], "limits": {"cpu": "1"}}`,
		"element field edited": `{"level": "info", "args": ["--a", "--b"], "users": [{"name": "alice", "role": "admin"}], "limits": {"cpu": "1"}}`,
		"key added to a map":   `{"level": "info", "args": ["--a", "--b"], "users": [{"name": "alice", "role": "viewer"}], "limits": {"cpu": "1", "memory": "1Gi"}}`,
		"key added":            `{"level": "info", "args": ["--a", "--b"], "users": [{"name": "alice", "role": "viewer"}], "limits": {"cpu": "1"}, "owner": "platform"}`,
	}
	provider := k8skit.NewK8sResourceProvider()
	for _, layout := range embeddedLayouts {
		for nameA, changeA := range changes {
			for nameB, changeB := range changes {
				if nameA >= nameB {
					continue
				}
				t.Run(layout.name+"/"+nameA+" and "+nameB, func(t *testing.T) {
					baseDoc := layout.render(t, base)
					patchA, err := yamlkit.ComputeMutations(parseCorpus(t, baseDoc), parseCorpus(t, layout.render(t, changeA)), 1, provider)
					require.NoError(t, err)
					patchB, err := yamlkit.ComputeMutations(parseCorpus(t, baseDoc), parseCorpus(t, layout.render(t, changeB)), 2, provider)
					require.NoError(t, err)
					applyBoth := func(first, second api.ResourceMutationList) string {
						afterFirst, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, baseDoc), nil, first, nil, provider, nil)
						require.NoError(t, err)
						require.Empty(t, conflicts)
						afterSecond, conflicts, err := yamlkit.PatchMutations(reparse(t, afterFirst), nil, second, nil, provider, nil)
						require.NoError(t, err)
						require.Empty(t, conflicts)
						return afterSecond.String()
					}
					ab, ba := applyBoth(patchA, patchB), applyBoth(patchB, patchA)
					assert.Equal(t, ab, ba, "merging disjoint changes in either order must produce the same result")
				})
			}
		}
	}
}

// TestEmbeddedMergeFiltersTheWholeField: subtraction, protection and guards act on the string
// field, not on paths inside the document it holds. The base and the variant edit different keys
// of one JSON value, which the default merge combines; each filter instead withholds the base's
// whole change and keeps the variant's value as it is.
func TestEmbeddedMergeFiltersTheWholeField(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	render := embeddedLayouts[1].render
	base := render(t, `{"image": "nginx:1.19", "replicas": 2}`)
	upstream := render(t, `{"image": "nginx:1.21", "replicas": 2}`)
	downstream := render(t, `{"image": "nginx:1.19", "replicas": 5}`)
	keptValue := embeddedValue(t, parseCorpus(t, downstream))

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)
	targetDiff, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
	require.NoError(t, err)

	t.Run("no filter", func(t *testing.T) {
		merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, nil, provider, nil)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
		assertEmbeddedValues(t, "no filter", merged, map[string]string{"image": "nginx:1.21", "replicas": "5"})
	})

	withheld := func(t *testing.T, merged gaby.Container, conflicts api.MutationConflictList, reason api.ConflictReason) {
		t.Helper()
		assert.Equal(t, keptValue, embeddedValue(t, merged), "the variant's value is kept whole")
		require.Len(t, conflicts, 1)
		assert.Equal(t, reason, conflicts[0].Reason)
		assert.Equal(t, embeddedPath, conflicts[0].Path, "the conflict names the field, not a path inside it")
	}

	t.Run("subtraction", func(t *testing.T) {
		merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, targetDiff, provider, nil)
		require.NoError(t, err)
		withheld(t, merged, conflicts, api.ConflictReasonSubtracted)
	})

	t.Run("protection", func(t *testing.T) {
		protection, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
		require.NoError(t, err)
		for i := range protection {
			for path, info := range protection[i].PathMutationMap {
				info.Protected = true
				protection[i].PathMutationMap[path] = info
			}
		}
		merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), protection, patch, nil, provider, nil)
		require.NoError(t, err)
		withheld(t, merged, conflicts, api.ConflictReasonProtectedPath)
	})

	t.Run("guard on the field", func(t *testing.T) {
		guards := &yamlkit.GuardFilter{Annotations: configMapGuardTable(map[api.ResolvedPath]map[string]string{
			embeddedPath: {api.GuardKeyOverride: api.GuardOverrideUpstream},
		})}
		merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, downstream), targetDiff, patch, nil,
			guards, provider, nil)
		require.NoError(t, err)
		withheld(t, merged, conflicts, api.ConflictReasonGuarded)
	})

	t.Run("guard on a path inside the document", func(t *testing.T) {
		// A path inside the document is not a path of the resource: the guard holds nothing, and
		// the patch lands whole, the guarded key included.
		guards := &yamlkit.GuardFilter{Annotations: configMapGuardTable(map[api.ResolvedPath]map[string]string{
			embeddedPath + ".replicas": {api.GuardKeyOverride: api.GuardOverrideUpstream},
		})}
		merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, downstream), targetDiff, patch, nil,
			guards, provider, nil)
		require.NoError(t, err)
		assert.Empty(t, conflicts)
		assertEmbeddedValues(t, "inner guard", merged, map[string]string{"image": "nginx:1.21", "replicas": "5"})
	})
}

func configMapGuardTable(guards map[api.ResolvedPath]map[string]string) api.PathAnnotationList {
	entry := api.ResourcePathAnnotations{
		Resource: api.ResourceInfo{
			ResourceType:             "v1/ConfigMap",
			ResourceName:             "ns/app",
			ResourceNameWithoutScope: "app",
		},
		PathAnnotationMap: map[api.ResolvedPath]api.PathAnnotations{},
	}
	for path, entries := range guards {
		entry.PathAnnotationMap[path] = api.PathAnnotations{api.AnnotationKindGuard: entries}
	}
	return api.PathAnnotationList{entry}
}

// ---------------------------------------------------------------------------
// Harness
// ---------------------------------------------------------------------------

func runEmbeddedCases(t *testing.T, cases []embeddedCase) {
	t.Helper()
	for _, c := range cases {
		for _, layout := range embeddedLayouts {
			t.Run(c.name+"/"+layout.name, func(t *testing.T) { runEmbeddedCase(t, c, layout) })
		}
	}
}

func runEmbeddedCase(t *testing.T, c embeddedCase, layout embeddedLayout) {
	t.Helper()
	provider := k8skit.NewK8sResourceProvider()
	base, upstream, downstream := layout.render(t, c.base), layout.render(t, c.upstream), layout.render(t, c.downstream)

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err, "computing the upstream patch")
	targetDiff, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
	require.NoError(t, err, "computing the downstream diff")
	innerPatch := embeddedMutations(t, patch)
	require.NotEmpty(t, innerPatch, "the upstream change is recorded as a structural patch")
	innerTargetDiff := embeddedMutations(t, targetDiff)

	merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, nil, provider, nil)
	require.NoError(t, err)
	assertEmbeddedValues(t, "subtraction off", merged, c.want)
	assertConflictReasons(t, conflicts, c.wantConflicts)
	if len(c.wantConflicts) == 0 {
		assert.Empty(t, conflicts, "no conflict is expected")
	}
	checkMergeProperties(t, "subtraction off", provider, patch, targetDiff,
		parseCorpus(t, upstream), parseCorpus(t, downstream), merged, conflicts, false, c.skipIdempotence)
	checkEmbeddedProperties(t, "subtraction off", innerPatch, innerTargetDiff,
		embeddedDocument(t, parseCorpus(t, upstream)), embeddedDocument(t, parseCorpus(t, downstream)),
		embeddedDocument(t, merged), conflicts)

	// With subtraction on, the base's change is compared with the variant's whole field, so a
	// variant that edited the document at all keeps it whole, and the change is reported.
	mergedSub, conflictsSub, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, targetDiff, provider, nil)
	require.NoError(t, err)
	checkMergeProperties(t, "subtraction on", provider, patch, targetDiff,
		parseCorpus(t, upstream), parseCorpus(t, downstream), mergedSub, conflictsSub, true, true)
	switch {
	case len(innerTargetDiff) == 0:
		assert.Equal(t, merged.String(), mergedSub.String(),
			"[subtraction on] the variant left the document alone, so there is nothing to subtract")
	case embeddedValue(t, parseCorpus(t, upstream)) == embeddedValue(t, parseCorpus(t, downstream)):
		// Both sides made the same change, which is not an overlap.
	default:
		assert.Equal(t, embeddedValue(t, parseCorpus(t, downstream)), embeddedValue(t, mergedSub),
			"[subtraction on] the variant's value is kept whole")
		assertConflictReasons(t, conflictsSub, []api.ConflictReason{api.ConflictReasonSubtracted})
	}
}

// checkEmbeddedProperties checks the corpus properties on the paths inside the embedded document,
// which checkMergeProperties sees only as the one string field: conservation (every change of the
// patch is applied or reported) and override preservation (every edit of the target the patch did
// not touch survives). As there, only stable paths are checked, and the cases state what they
// expect of array elements.
func checkEmbeddedProperties(t *testing.T, mode string, innerPatch, innerTargetDiff api.MutationMap,
	upstream, downstream, merged *gaby.YamlDoc, conflicts api.MutationConflictList) {
	t.Helper()
	reported := func(path api.ResolvedPath) bool {
		for _, conflict := range conflicts {
			if conflict.Path != embeddedPath {
				continue
			}
			if conflict.Reason != api.ConflictReasonUnresolvedPath || strings.Contains(conflict.Details, string(path)) {
				return true
			}
		}
		return false
	}

	for path, info := range innerPatch {
		if !isStablePath(string(path)) || reported(path) {
			continue
		}
		got, gotFound := embeddedDataAt(merged, path)
		if info.MutationType == api.MutationTypeDelete {
			assert.Truef(t, !gotFound || holdsNoneOf(got, info.Value),
				"[%s] conservation: the patch deletes %s inside the document but it is still present and no conflict was reported", mode, path)
			continue
		}
		if !assert.Truef(t, gotFound,
			"[%s] conservation: the patch sets %s inside the document but it is absent and no conflict was reported", mode, path) {
			continue
		}
		if wanted, wantedFound := embeddedDataAt(upstream, path); wantedFound {
			assert.Truef(t, dataContains(got, wanted),
				"[%s] conservation: the patch sets %s inside the document to %v but the result has %v and no conflict was reported",
				mode, path, wanted, got)
		}
	}

	patchPaths := api.MutationMap{}
	for path, info := range innerPatch {
		patchPaths[yamlkit.CanonicalMutationPath(path)] = info
	}
	for path, info := range innerTargetDiff {
		if !isStablePath(string(path)) || info.MutationType == api.MutationTypeDelete {
			continue
		}
		if _, _, touched := api.FindAncestorPath(patchPaths, yamlkit.CanonicalMutationPath(path)); touched {
			continue
		}
		wanted, wantedFound := embeddedDataAt(downstream, path)
		if !wantedFound {
			continue
		}
		got, gotFound := embeddedDataAt(merged, path)
		if !assert.Truef(t, gotFound,
			"[%s] override preservation: the target set %s inside the document and the patch did not touch it, but it is gone", mode, path) {
			continue
		}
		assert.Truef(t, dataContains(got, wanted),
			"[%s] override preservation: the target set %s inside the document to %v and the patch did not touch it, but the result has %v",
			mode, path, wanted, got)
	}
}

// embeddedMutations decodes the structural patch a diff records for the embedded document: the
// mutations at paths inside it. It is empty when the diff did not change the document.
func embeddedMutations(t *testing.T, mutations api.ResourceMutationList) api.MutationMap {
	t.Helper()
	for _, resourceMutation := range mutations {
		info, found := resourceMutation.PathMutationMap[embeddedPath]
		if !found {
			continue
		}
		require.Truef(t, strings.HasPrefix(info.Patch, "{"), "expected a structural patch, got %q", info.Patch)
		var patch struct {
			Format    string          `json:"format"`
			Mutations api.MutationMap `json:"mutations"`
		}
		require.NoError(t, json.Unmarshal([]byte(info.Patch), &patch))
		require.Equal(t, yamlkit.PatchFormatJSON, patch.Format)
		return patch.Mutations
	}
	return nil
}

func embeddedValue(t *testing.T, docs gaby.Container) string {
	t.Helper()
	require.NotEmpty(t, docs)
	node := docs[0].Path(string(embeddedPath))
	require.NotNil(t, node, "the ConfigMap has its data value")
	value, ok := node.Data().(string)
	require.True(t, ok, "the data value is a string")
	return value
}

func embeddedDocument(t *testing.T, docs gaby.Container) *gaby.YamlDoc {
	t.Helper()
	value := embeddedValue(t, docs)
	doc, err := gaby.ParseJSON([]byte(value))
	require.NoErrorf(t, err, "the data value is JSON: %s", value)
	return doc
}

func embeddedDataAt(doc *gaby.YamlDoc, path api.ResolvedPath) (any, bool) {
	resolved, ok := yamlkit.ResolveAssociativeSegments(doc, string(path))
	if !ok {
		return nil, false
	}
	node := doc.Path(resolved)
	if node == nil {
		return nil, false
	}
	return node.Data(), true
}

func assertEmbeddedValues(t *testing.T, mode string, merged gaby.Container, want map[string]string) {
	t.Helper()
	doc := embeddedDocument(t, merged)
	for path, wanted := range want {
		node := doc.Path(path)
		if wanted == absent {
			assert.Nilf(t, node, "[%s] expected %s to be absent from the document, found %v", mode, path, node)
			continue
		}
		if !assert.NotNilf(t, node, "[%s] expected %s in the document:\n%s", mode, path, embeddedValue(t, merged)) {
			continue
		}
		if strings.HasPrefix(wanted, "[") || strings.HasPrefix(wanted, "{") {
			got, err := json.Marshal(node.Data())
			require.NoError(t, err)
			assert.JSONEqf(t, wanted, string(got), "[%s] value at %s", mode, path)
			continue
		}
		assert.Equalf(t, wanted, fmt.Sprintf("%v", node.Data()), "[%s] value at %s", mode, path)
	}
}
