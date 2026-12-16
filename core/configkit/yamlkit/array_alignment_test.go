// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package yamlkit

import (
	"math"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
)

// alignByCostEveryPair is the alignment alignByCost computes, found by weighing every pair of
// elements with a sub-diff instead of only the pairs that could be part of the cheapest
// alignment.
func alignByCostEveryPair(previous, modified []*gaby.YamlDoc, path string) arrayAlignment {
	elementCost := func(doc *gaby.YamlDoc) int { return 2 * max(countLeafNodes(doc.YNode()), 1) }
	pairCost := func(i, j int) int {
		if previous[i].String() == modified[j].String() {
			return 0
		}
		previousIdentity, modifiedIdentity := ElementIdentity(previous[i]), ElementIdentity(modified[j])
		if previousIdentity != "" && modifiedIdentity != "" && previousIdentity != modifiedIdentity {
			return math.MaxInt32
		}
		subPathMap := api.MutationMap{}
		ComputeMutationsForDocs(path+"."+strconv.Itoa(i), previous[i], modified[j], 0, subPathMap, nil, nil, nil)
		return 2*mutationMapCost(subPathMap) + 1
	}
	const (
		pair = iota
		remove
		add
	)
	cost := make([][]int, len(previous)+1)
	move := make([][]int, len(previous)+1)
	for i := range cost {
		cost[i] = make([]int, len(modified)+1)
		move[i] = make([]int, len(modified)+1)
	}
	for i := 1; i <= len(previous); i++ {
		cost[i][0], move[i][0] = cost[i-1][0]+elementCost(previous[i-1]), remove
	}
	for j := 1; j <= len(modified); j++ {
		cost[0][j], move[0][j] = cost[0][j-1]+elementCost(modified[j-1]), add
	}
	for i := 1; i <= len(previous); i++ {
		for j := 1; j <= len(modified); j++ {
			cost[i][j], move[i][j] = cost[i-1][j-1]+pairCost(i-1, j-1), pair
			if c := cost[i-1][j] + elementCost(previous[i-1]); c < cost[i][j] {
				cost[i][j], move[i][j] = c, remove
			}
			if c := cost[i][j-1] + elementCost(modified[j-1]); c < cost[i][j] {
				cost[i][j], move[i][j] = c, add
			}
		}
	}
	var alignment arrayAlignment
	for i, j := len(previous), len(modified); i > 0 || j > 0; {
		switch {
		case i > 0 && j > 0 && move[i][j] == pair:
			alignment.pairs = append(alignment.pairs, [2]int{i - 1, j - 1})
			i, j = i-1, j-1
		case i > 0 && (j == 0 || move[i][j] == remove):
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

// randomElement returns a scalar, mapping or sequence in flow style, drawn from few enough
// keys and values that elements often share some of them.
func randomElement(r *rand.Rand, depth int) string {
	switch k := r.Intn(10); {
	case depth > 2 || k < 4:
		values := []string{"a", "b", "c", "1", "2", "true", "null", "x y", "'q'", `"7"`}
		return values[r.Intn(len(values))]
	case k < 8:
		keys := []string{"name", "image", "port", "env", "args", "x"}
		r.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
		fields := make([]string, r.Intn(4))
		for i := range fields {
			fields[i] = keys[i] + ": " + randomElement(r, depth+1)
		}
		return "{" + strings.Join(fields, ", ") + "}"
	default:
		elements := make([]string, r.Intn(4))
		for i := range elements {
			elements[i] = randomElement(r, depth+1)
		}
		return "[" + strings.Join(elements, ", ") + "]"
	}
}

// randomEdit removes, inserts, replaces and swaps a few elements, and adds a field to some.
func randomEdit(r *rand.Rand, elements []string) []string {
	edited := slices.Clone(elements)
	for range r.Intn(4) + 1 {
		switch op := r.Intn(5); {
		case op == 0 && len(edited) > 0:
			i := r.Intn(len(edited))
			edited = slices.Delete(edited, i, i+1)
		case op == 1:
			edited = slices.Insert(edited, r.Intn(len(edited)+1), randomElement(r, 0))
		case op == 2 && len(edited) > 0:
			edited[r.Intn(len(edited))] = randomElement(r, 0)
		case op == 3 && len(edited) > 1:
			i, j := r.Intn(len(edited)), r.Intn(len(edited))
			edited[i], edited[j] = edited[j], edited[i]
		case op == 4 && len(edited) > 0:
			if i := r.Intn(len(edited)); strings.HasPrefix(edited[i], "{") {
				edited[i] = strings.Replace("{port: "+randomElement(r, 2)+", "+edited[i][1:], ", }", "}", 1)
			}
		}
	}
	return edited
}

// TestAlignByCostWeighsEveryPairThatCouldWin checks that the alignment, which skips the
// sub-diff of a pair that cannot be part of the cheapest alignment, aligns arrays exactly as
// weighing every pair does: elements repeated, edited, moved, inserted and removed, with and
// without comments, some of them naming the element.
func TestAlignByCostWeighsEveryPairThatCouldWin(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	comments := []string{"", "", "", "note", "other", identityDirective + "=web", identityDirective + "=db"}
	render := func(elements []string) string {
		var b strings.Builder
		b.WriteString("list:\n")
		for _, element := range elements {
			if comment := comments[r.Intn(len(comments))]; comment != "" {
				b.WriteString("  # " + comment + "\n")
			}
			b.WriteString("  - " + element + "\n")
		}
		return b.String()
	}
	for range 3000 {
		var elements []string
		for i := range r.Intn(9) {
			// Repeat elements often, so that identical pairs off the diagonal are common.
			if i > 0 && r.Intn(3) == 0 {
				elements = append(elements, elements[r.Intn(i)])
			} else {
				elements = append(elements, randomElement(r, 0))
			}
		}
		edited := randomEdit(r, elements)
		if r.Intn(10) == 0 {
			edited = slices.Clone(elements)
		}
		previousText, modifiedText := render(elements), render(edited)
		previousDoc, err := gaby.ParseYAML([]byte(previousText))
		require.NoError(t, err)
		modifiedDoc, err := gaby.ParseYAML([]byte(modifiedText))
		require.NoError(t, err)
		previous, modified := previousDoc.Path("list").Children(), modifiedDoc.Path("list").Children()

		require.Equal(t, alignByCostEveryPair(previous, modified, "list"), alignByCost(previous, modified, "list", nil),
			"previous:\n%s\nmodified:\n%s", previousText, modifiedText)
	}
}

// TestAlignByCostKeepsUnchangedArrays checks that an array whose elements are all unchanged
// pairs each element with itself, as weighing every pair would, including when elements repeat.
func TestAlignByCostKeepsUnchangedArrays(t *testing.T) {
	doc, err := gaby.ParseYAML([]byte("list: [a, {name: b}, a, [c], {name: b}]\n"))
	require.NoError(t, err)
	elements := doc.Path("list").Children()
	copied := doc.DeepCopy().Path("list").Children()

	alignment := alignByCost(elements, copied, "list", nil)

	require.Equal(t, alignByCostEveryPair(elements, copied, "list"), alignment)
	require.Equal(t, positionalAlignment(len(elements), len(copied)), alignment)
}
