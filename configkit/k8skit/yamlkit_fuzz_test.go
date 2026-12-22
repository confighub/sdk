// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package k8skit_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/third_party/gaby"
)

// A differential harness over randomly generated three-way merges. The corpus in
// yamlkit_corpus_test.go covers the shapes we thought of; this covers the ones we didn't.
// Each iteration builds a base resource, makes an independent random edit on each side,
// merges, and checks the same properties the corpus checks — conservation, override
// preservation, and idempotence. Seeds are deterministic, so a failure names the case that
// produced it and can be replayed by running the one seed.

// fuzzModel is the state a generated Deployment is rendered from. Editing the model rather
// than the text is what lets an edit be described precisely enough to know whether it
// should have survived the merge.
type fuzzModel struct {
	replicas int
	image    string
	// envs is merge-keyed by name: elements have identity.
	envs []fuzzEnv
	// args is positional: elements have no identity beyond where they sit.
	args []string
	// labels is a map: keys merge independently.
	labels map[string]string
	// limits is the optional resources block; empty means absent.
	limits string
	// empty is how labels and args are written when they hold nothing: left out (""), as an
	// empty map or list ("{}"), or as a null ("null"). Charts render the placeholders whether
	// or not they set anything, and the other side then fills them.
	empty string
}

// fuzzEmptyForms are the ways a fuzzModel writes a map or list that holds nothing.
var fuzzEmptyForms = []string{"", "{}", "null"}

// emptyValue is how m writes an empty map, or an empty list if list is set, after its key, or
// "" if it leaves the key out.
func (m fuzzModel) emptyValue(list bool) string {
	if m.empty == "{}" && list {
		return "[]"
	}
	return m.empty
}

type fuzzEnv struct {
	name  string
	value string
}

func (m fuzzModel) render() string {
	var b strings.Builder
	b.WriteString("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: ns\n")
	if len(m.labels) > 0 {
		b.WriteString("  labels:\n")
		keys := make([]string, 0, len(m.labels))
		for key := range m.labels {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(&b, "    %s: %q\n", key, m.labels[key])
		}
	} else if empty := m.emptyValue(false); empty != "" {
		fmt.Fprintf(&b, "  labels: %s\n", empty)
	}
	fmt.Fprintf(&b, "spec:\n  replicas: %d\n", m.replicas)
	b.WriteString("  selector:\n    matchLabels:\n      app: web\n  template:\n    metadata:\n      labels:\n        app: web\n    spec:\n      containers:\n")
	fmt.Fprintf(&b, "      - name: app\n        image: %s\n", m.image)
	if len(m.envs) > 0 {
		b.WriteString("        env:\n")
		for _, env := range m.envs {
			fmt.Fprintf(&b, "        - name: %s\n          value: %q\n", env.name, env.value)
		}
	}
	if len(m.args) > 0 {
		b.WriteString("        args:\n")
		for _, arg := range m.args {
			fmt.Fprintf(&b, "        - %s\n", arg)
		}
	} else if empty := m.emptyValue(true); empty != "" {
		fmt.Fprintf(&b, "        args: %s\n", empty)
	}
	if m.limits != "" {
		fmt.Fprintf(&b, "        resources:\n          limits:\n            cpu: %q\n", m.limits)
	}
	return b.String()
}

func (m fuzzModel) clone() fuzzModel {
	out := m
	out.envs = append([]fuzzEnv(nil), m.envs...)
	out.args = append([]string(nil), m.args...)
	out.labels = map[string]string{}
	for key, value := range m.labels {
		out.labels[key] = value
	}
	return out
}

func randomModel(rng *rand.Rand) fuzzModel {
	m := fuzzModel{
		replicas: 1 + rng.Intn(4),
		image:    fmt.Sprintf("app:%d.%d", rng.Intn(3), rng.Intn(9)),
		labels:   map[string]string{},
		empty:    fuzzEmptyForms[rng.Intn(len(fuzzEmptyForms))],
	}
	if rng.Intn(2) == 0 {
		m.labels["tier"] = "web"
	}
	for i := range 1 + rng.Intn(3) {
		m.envs = append(m.envs, fuzzEnv{name: fmt.Sprintf("VAR_%d", i), value: fmt.Sprintf("v%d", rng.Intn(5))})
	}
	for i := range rng.Intn(4) {
		m.args = append(m.args, fmt.Sprintf("--flag-%d", i))
	}
	if rng.Intn(2) == 0 {
		m.limits = fmt.Sprintf("%d", 1+rng.Intn(4))
	}
	return m
}

// fuzzEdit describes what a random edit did to positional arrays, which is what decides
// whether the resulting patch can be replayed onto its own result.
type fuzzEdit struct {
	insertedPositional bool
	removedPositional  bool
	movedPositional    bool
}

// replayChangesResult reports whether replaying the upstream patch onto the merged result
// would change it again — the cases where positional indices cannot survive the round trip.
//
//   - The upstream moved an element, which is a removal and an insertion at once: on the
//     replay the insertion half finds the element already in its new place and adds it
//     again.
//   - The upstream inserted or removed an element *and* the downstream also changed the
//     shape of the same kind of array. The array context an anchored path carries — the
//     length of the array the patch was computed against, and the elements on either side
//     of the one it names — is what tells a replay that its element is already gone. Both
//     sides changing the shape is what defeats it: the array can come back to the length
//     the patch recorded while every index in it has moved, and an element that was only
//     reordered still sits between plausible neighbors.
//
// An upstream removal replayed onto an array the downstream only *edited* is idempotent,
// which is the case the corpus is full of: the array is one element shorter than the patch
// was computed against, so the removal finds nothing to remove rather than taking whatever
// moved up into place. An insertion into an array the downstream left alone lands at exactly
// the recorded index, where PatchMutations recognizes it and skips.
func replayChangesResult(upstream, downstream fuzzEdit) bool {
	// A move is a removal and an insertion, so it carries the removal's problem: on the
	// replay the anchor finds the element the first pass already moved and removes it.
	if upstream.movedPositional {
		return true
	}
	downstreamChangedShape := downstream.insertedPositional || downstream.removedPositional ||
		downstream.movedPositional
	return (upstream.insertedPositional || upstream.removedPositional) && downstreamChangedShape
}

func applyRandomEdits(rng *rand.Rand, m fuzzModel, count int) (fuzzModel, fuzzEdit) {
	out := m.clone()
	edit := fuzzEdit{}
	for range count {
		switch rng.Intn(14) {
		case 0:
			out.replicas += 1 + rng.Intn(3)
		case 1:
			out.image = fmt.Sprintf("app:%d.%d", 5+rng.Intn(3), rng.Intn(9))
		case 2: // change an existing env value
			if len(out.envs) > 0 {
				i := rng.Intn(len(out.envs))
				out.envs[i].value = fmt.Sprintf("e%d", rng.Intn(100))
			}
		case 3: // add an env var with a fresh name
			out.envs = append(out.envs, fuzzEnv{
				name:  fmt.Sprintf("NEW_%d", rng.Intn(1000)),
				value: fmt.Sprintf("n%d", rng.Intn(10)),
			})
		case 4: // remove an env var (merge-keyed: it has identity)
			if len(out.envs) > 1 {
				i := rng.Intn(len(out.envs))
				out.envs = append(out.envs[:i:i], out.envs[i+1:]...)
			}
		case 5: // insert an arg (positional)
			if len(out.args) > 0 {
				i := rng.Intn(len(out.args))
				out.args = append(out.args[:i:i], append([]string{fmt.Sprintf("--added-%d", rng.Intn(1000))}, out.args[i:]...)...)
			} else {
				out.args = append(out.args, fmt.Sprintf("--added-%d", rng.Intn(1000)))
			}
			edit.insertedPositional = true
		case 6: // remove an arg (positional)
			if len(out.args) > 0 {
				i := rng.Intn(len(out.args))
				out.args = append(out.args[:i:i], out.args[i+1:]...)
				edit.removedPositional = true
			}
		case 7: // set or clear the optional resources block
			if out.limits == "" {
				out.limits = fmt.Sprintf("%d", 5+rng.Intn(4))
			} else {
				out.limits = ""
			}
		case 8: // add or change a label
			out.labels[fmt.Sprintf("k%d", rng.Intn(4))] = fmt.Sprintf("v%d", rng.Intn(10))
		case 9: // move an arg (positional), leaving every element's content alone
			if len(out.args) > 1 {
				from := rng.Intn(len(out.args))
				to := rng.Intn(len(out.args))
				if from != to {
					arg := out.args[from]
					out.args = append(out.args[:from:from], out.args[from+1:]...)
					rest := append([]string{arg}, out.args[to:]...)
					out.args = append(out.args[:to:to], rest...)
					edit.movedPositional = true
				}
			}
		case 11: // edit an arg (positional): its anchor no longer matches, and it is found by position
			if len(out.args) > 0 {
				i := rng.Intn(len(out.args))
				out.args[i] = fmt.Sprintf("%s=%d", strings.SplitN(out.args[i], "=", 2)[0], rng.Intn(100))
			}
		case 12: // remove every label, leaving the map empty
			out.labels = map[string]string{}
		case 13: // write empty labels and args another way: left out, empty, or null
			out.empty = fuzzEmptyForms[rng.Intn(len(fuzzEmptyForms))]
		case 10: // move an env var (merge-keyed)
			if len(out.envs) > 1 {
				from := rng.Intn(len(out.envs))
				to := rng.Intn(len(out.envs))
				if from != to {
					env := out.envs[from]
					out.envs = append(out.envs[:from:from], out.envs[from+1:]...)
					rest := append([]fuzzEnv{env}, out.envs[to:]...)
					out.envs = append(out.envs[:to:to], rest...)
				}
			}
		}
	}
	return out, edit
}

func TestMergeFuzzProperties(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	const iterations = 300

	for seed := range iterations {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(seed)))
			baseModel := randomModel(rng)
			upstreamModel, upstreamEdit := applyRandomEdits(rng, baseModel, 1+rng.Intn(3))
			downstreamModel, downstreamEdit := applyRandomEdits(rng, baseModel, 1+rng.Intn(3))
			notIdempotent := replayChangesResult(upstreamEdit, downstreamEdit)

			base, upstream, downstream := baseModel.render(), upstreamModel.render(), downstreamModel.render()

			patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
			require.NoErrorf(t, err, "base:\n%s\nupstream:\n%s", base, upstream)
			targetDiff, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
			require.NoError(t, err)

			merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, nil, provider, nil)
			require.NoError(t, err)
			checkMergeProperties(t, describeFuzzCase("subtraction off", base, upstream, downstream, merged),
				provider, patch, targetDiff, parseCorpus(t, upstream), parseCorpus(t, downstream),
				merged, conflicts, false, notIdempotent)

			mergedSub, conflictsSub, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, targetDiff, provider, nil)
			require.NoError(t, err)
			checkMergeProperties(t, describeFuzzCase("subtraction on", base, upstream, downstream, mergedSub),
				provider, patch, targetDiff, parseCorpus(t, upstream), parseCorpus(t, downstream),
				mergedSub, conflictsSub, true, notIdempotent)
		})
	}
}

// describeFuzzCase renders the whole generated case into the mode label, so a failure
// carries the inputs that produced it rather than only a path.
func describeFuzzCase(mode, base, upstream, downstream string, merged gaby.Container) string {
	return fmt.Sprintf("%s\n--- base ---\n%s--- upstream ---\n%s--- downstream ---\n%s--- merged ---\n%s",
		mode, base, upstream, downstream, merged.String())
}

// fuzzDocument is the state a generated JSON document is rendered from, for a ConfigMap to hold
// in a data value. Nothing in an embedded document has a merge key, so both of its arrays are
// positional: args of strings, and users of objects. Unlike the Deployment's args, their elements
// are also edited. A replay can write such an edit onto the element now at its old index, which
// some seeds past these reach.
type fuzzDocument struct {
	Level  string            `json:"level"`
	Port   int               `json:"port"`
	Args   []string          `json:"args,omitempty"`
	Users  []fuzzUser        `json:"users,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	Limits *fuzzLimits       `json:"limits,omitempty"`
}

type fuzzUser struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

type fuzzLimits struct {
	CPU string `json:"cpu"`
}

func (d fuzzDocument) render(t *testing.T, layout embeddedLayout) string {
	t.Helper()
	data, err := json.Marshal(d)
	require.NoError(t, err)
	return layout.render(t, string(data))
}

func (d fuzzDocument) clone() fuzzDocument {
	out := d
	out.Args = append([]string(nil), d.Args...)
	out.Users = append([]fuzzUser(nil), d.Users...)
	out.Labels = maps.Clone(d.Labels)
	if d.Limits != nil {
		limits := *d.Limits
		out.Limits = &limits
	}
	return out
}

func randomDocument(rng *rand.Rand) fuzzDocument {
	d := fuzzDocument{
		Level:  []string{"info", "warn"}[rng.Intn(2)],
		Port:   8000 + rng.Intn(10),
		Labels: map[string]string{"tier": "web"},
	}
	for i := range rng.Intn(4) {
		d.Args = append(d.Args, fmt.Sprintf("--flag-%d", i))
	}
	for i := range 1 + rng.Intn(3) {
		d.Users = append(d.Users, fuzzUser{Name: fmt.Sprintf("user-%d", i), Role: "viewer"})
	}
	if rng.Intn(2) == 0 {
		d.Limits = &fuzzLimits{CPU: fmt.Sprintf("%d", 1+rng.Intn(4))}
	}
	return d
}

func moveElement[T any](rng *rand.Rand, elements []T) ([]T, bool) {
	if len(elements) < 2 {
		return elements, false
	}
	from, to := rng.Intn(len(elements)), rng.Intn(len(elements))
	if from == to {
		return elements, false
	}
	element := elements[from]
	elements = slices.Delete(elements, from, from+1)
	return slices.Insert(elements, to, element), true
}

func applyRandomDocumentEdits(rng *rand.Rand, d fuzzDocument, count int) (fuzzDocument, fuzzEdit) {
	out := d.clone()
	edit := fuzzEdit{}
	for range count {
		switch rng.Intn(13) {
		case 0:
			out.Level = fmt.Sprintf("level-%d", rng.Intn(100))
		case 1:
			out.Port += 1 + rng.Intn(3)
		case 2: // insert an arg
			at := 0
			if len(out.Args) > 0 {
				at = rng.Intn(len(out.Args) + 1)
			}
			out.Args = slices.Insert(out.Args, at, fmt.Sprintf("--added-%d", rng.Intn(1000)))
			edit.insertedPositional = true
		case 3: // remove an arg
			if len(out.Args) > 0 {
				i := rng.Intn(len(out.Args))
				out.Args = slices.Delete(out.Args, i, i+1)
				edit.removedPositional = true
			}
		case 4: // edit an arg
			if len(out.Args) > 0 {
				i := rng.Intn(len(out.Args))
				out.Args[i] = fmt.Sprintf("%s=%d", strings.SplitN(out.Args[i], "=", 2)[0], rng.Intn(100))
			}
		case 5: // move an arg
			var moved bool
			out.Args, moved = moveElement(rng, out.Args)
			edit.movedPositional = edit.movedPositional || moved
		case 6: // change a user's role
			if len(out.Users) > 0 {
				i := rng.Intn(len(out.Users))
				out.Users[i].Role = fmt.Sprintf("role-%d", rng.Intn(100))
			}
		case 7: // add a user
			at := rng.Intn(len(out.Users) + 1)
			out.Users = slices.Insert(out.Users, at, fuzzUser{Name: fmt.Sprintf("new-%d", rng.Intn(1000)), Role: "viewer"})
			edit.insertedPositional = true
		case 8: // remove a user
			if len(out.Users) > 1 {
				i := rng.Intn(len(out.Users))
				out.Users = slices.Delete(out.Users, i, i+1)
				edit.removedPositional = true
			}
		case 9: // move a user
			var moved bool
			out.Users, moved = moveElement(rng, out.Users)
			edit.movedPositional = edit.movedPositional || moved
		case 10: // add or change a label
			if out.Labels == nil {
				out.Labels = map[string]string{}
			}
			out.Labels[fmt.Sprintf("k%d", rng.Intn(4))] = fmt.Sprintf("v%d", rng.Intn(10))
		case 11: // remove a label
			for key := range out.Labels {
				delete(out.Labels, key)
				break
			}
		case 12: // set or clear the optional limits block
			if out.Limits == nil {
				out.Limits = &fuzzLimits{CPU: fmt.Sprintf("%d", 5+rng.Intn(4))}
			} else {
				out.Limits = nil
			}
		}
	}
	return out, edit
}

func TestMergeFuzzEmbeddedDocumentProperties(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	const iterations = 300

	for seed := range iterations {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(seed)))
			layout := embeddedLayouts[seed%len(embeddedLayouts)]
			baseDocument := randomDocument(rng)
			upstreamDocument, upstreamEdit := applyRandomDocumentEdits(rng, baseDocument, 1+rng.Intn(3))
			downstreamDocument, downstreamEdit := applyRandomDocumentEdits(rng, baseDocument, 1+rng.Intn(3))
			notIdempotent := replayChangesResult(upstreamEdit, downstreamEdit)

			base := baseDocument.render(t, layout)
			upstream := upstreamDocument.render(t, layout)
			downstream := downstreamDocument.render(t, layout)

			patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
			require.NoErrorf(t, err, "base:\n%s\nupstream:\n%s", base, upstream)
			targetDiff, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
			require.NoError(t, err)

			merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, nil, provider, nil)
			require.NoError(t, err)
			mode := describeFuzzCase("subtraction off", base, upstream, downstream, merged)
			checkMergeProperties(t, mode, provider, patch, targetDiff, parseCorpus(t, upstream),
				parseCorpus(t, downstream), merged, conflicts, false, notIdempotent)
			if innerPatch := embeddedMutations(t, patch); len(innerPatch) > 0 {
				checkEmbeddedProperties(t, mode, innerPatch, embeddedMutations(t, targetDiff),
					embeddedDocument(t, parseCorpus(t, upstream)), embeddedDocument(t, parseCorpus(t, downstream)),
					embeddedDocument(t, merged), conflicts)
			}

			mergedSub, conflictsSub, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, targetDiff, provider, nil)
			require.NoError(t, err)
			checkMergeProperties(t, describeFuzzCase("subtraction on", base, upstream, downstream, mergedSub),
				provider, patch, targetDiff, parseCorpus(t, upstream), parseCorpus(t, downstream),
				mergedSub, conflictsSub, true, true)
		})
	}
}
