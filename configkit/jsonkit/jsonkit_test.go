// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package jsonkit

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/third_party/gaby"
	"sigs.k8s.io/kustomize/kyaml/yaml"
)

func roundTrip(t *testing.T, in string) (yamlText, out string) {
	t.Helper()
	rp := NewJSONResourceProvider()
	y, err := rp.NativeToYAML([]byte(in))
	if err != nil {
		t.Fatalf("NativeToYAML(%q): %v", in, err)
	}
	o, err := rp.YAMLToNative(y)
	if err != nil {
		t.Fatalf("YAMLToNative of\n%s\n: %v", y, err)
	}
	return string(y), string(o)
}

// A unit's JSON goes through NativeToYAML and YAMLToNative whenever a
// function writes it, so the two have to give back what they were given.
func TestRoundTripIsExact(t *testing.T) {
	cases := map[string]string{
		"application config": `{
  "configHub": {
    "configSchema": "registrybot.confighub.com/v1alpha3",
    "configName": "registry"
  },
  "server": {
    "port": 8080,
    "host": "0.0.0.0",
    "timeoutSeconds": 30.5,
    "tls": false
  },
  "version": "1.10",
  "zip": "02134",
  "ratio": 1.10,
  "maxBytes": 12345678901234567890,
  "int64max": 9223372036854775807,
  "negativeZero": -0,
  "exponent": 1e5,
  "features": [
    "a",
    "b"
  ],
  "limits": {},
  "tags": [],
  "owner": null,
  "message": "line1\nline2",
  "unicode": "é 😀",
  "html": "<b>&amp;</b>"
}
`,
		"top-level array": `[
  {
    "name": "b"
  },
  {
    "name": "a"
  }
]
`,
		"top-level scalar": "\"text\"\n",
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			yamlText, out := roundTrip(t, in)
			if out != in {
				t.Errorf("round trip changed the JSON\nwant:\n%s\ngot:\n%s\nYAML:\n%s", in, out, yamlText)
			}
		})
	}
}

func TestNativeToYAMLKeepsOrderAndText(t *testing.T) {
	yamlText, _ := roundTrip(t, `{"zeta": 1, "alpha": {"b": 2, "a": 1}, "ver": 1.10, "big": 12345678901234567890, "neg0": -0, "on": "on"}`)
	want := `zeta: 1
alpha:
  b: 2
  a: 1
ver: 1.10
big: 12345678901234567890
neg0: -0
"on": "on"
`
	if yamlText != want {
		t.Errorf("got\n%s\nwant\n%s", yamlText, want)
	}
}

// A function edits the YAML; the JSON written back keeps the order of the
// keys and the text of the values the function didn't touch.
func TestYAMLToNativeAfterAnEdit(t *testing.T) {
	rp := NewJSONResourceProvider()
	y, err := rp.NativeToYAML([]byte(`{"zeta": 1.10, "alpha": {"b": 2, "a": 1}, "port": 80}`))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := gaby.ParseYAML(y)
	if err != nil {
		t.Fatal(err)
	}
	if err := yamlkit.SetPath(doc, 8080, "port"); err != nil {
		t.Fatal(err)
	}
	if err := yamlkit.SetPath(doc, "new", "alpha", "c"); err != nil {
		t.Fatal(err)
	}
	out, err := rp.YAMLToNative(doc.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "zeta": 1.10,
  "alpha": {
    "b": 2,
    "a": 1,
    "c": "new"
  },
  "port": 8080
}
`
	if string(out) != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
}

func TestYAMLToNativeOfYAMLForms(t *testing.T) {
	rp := NewJSONResourceProvider()
	out, err := rp.YAMLToNative([]byte("hex: 0x1F\nunderscore: 1_000\nhalf: .5\nnothing: ~\nyes: yes\nwhen: 2024-01-01\nbase: &b {x: 1}\nderived:\n  <<: *b\n  y: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "hex": 31,
  "underscore": 1000,
  "half": 0.5,
  "nothing": null,
  "yes": "yes",
  "when": "2024-01-01",
  "base": {
    "x": 1
  },
  "derived": {
    "x": 1,
    "y": 2
  }
}
`
	if string(out) != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
	if _, err := rp.YAMLToNative([]byte("a: .inf\n")); err == nil {
		t.Error("YAMLToNative wrote infinity as JSON")
	}
}

func TestEmptyAndInvalidJSON(t *testing.T) {
	rp := NewJSONResourceProvider()
	for _, in := range []string{"", "  \n"} {
		y, err := rp.NativeToYAML([]byte(in))
		if err != nil || len(y) != 0 {
			t.Errorf("NativeToYAML(%q) = %q, %v; want empty", in, y, err)
		}
	}
	if out, err := rp.YAMLToNative(nil); err != nil || len(out) != 0 {
		t.Errorf("YAMLToNative(nil) = %q, %v; want empty", out, err)
	}
	for _, in := range []string{"a: 1", "{a: 1}", `{"a": 1,}`, `{"a": 1} {"b": 2}`, `{"a": 01}`} {
		if y, err := rp.NativeToYAML([]byte(in)); err == nil {
			t.Errorf("NativeToYAML(%q) accepted invalid JSON, giving\n%s", in, y)
		}
	}
}

func TestResourceNameAndType(t *testing.T) {
	rp := NewJSONResourceProvider()
	y, err := rp.NativeToYAML([]byte(`{"configHub": {"configSchema": "app/v1", "configName": "my-app"}, "a": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := gaby.ParseYAML(y)
	if err != nil {
		t.Fatal(err)
	}
	name, err := rp.ResourceNameGetter(doc)
	if err != nil || name != "my-app" {
		t.Errorf("ResourceNameGetter = %q, %v", name, err)
	}
	typ, err := rp.ResourceTypeGetter(doc)
	if err != nil || typ != "app/v1" {
		t.Errorf("ResourceTypeGetter = %q, %v", typ, err)
	}
}

// FuzzRoundTrip checks that converting valid JSON to YAML and back keeps its
// value, and that the output converts to itself.
func FuzzRoundTrip(f *testing.F) {
	for _, seed := range []string{
		`{"zeta": 1, "alpha": {"b": 2, "a": 1}, "ver": 1.10, "big": 12345678901234567890}`,
		`[1, "2", null, true, {"x": [{}]}]`,
		`{"yes": "yes", "date": "2024-01-01", "multi": "a\n b\n", "<<": {"<<": 1}}`,
		`"😀"`,
		`-0`,
	} {
		f.Add(seed)
	}
	rp := NewJSONResourceProvider()
	f.Fuzz(func(t *testing.T, in string) {
		if !json.Valid([]byte(in)) || strings.TrimSpace(in) == "" {
			return
		}
		y, err := rp.NativeToYAML([]byte(in))
		if err != nil {
			t.Fatalf("NativeToYAML(%q): %v", in, err)
		}
		out, err := rp.YAMLToNative(y)
		if err != nil {
			t.Fatalf("YAMLToNative of\n%s\n: %v", y, err)
		}
		var want, got any
		if err := json.Unmarshal([]byte(in), &want); err != nil {
			// A number too large for a float64.
			return
		}
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("YAMLToNative wrote invalid JSON for %q: %s", in, out)
		}
		wantJSON, _ := json.Marshal(want)
		gotJSON, _ := json.Marshal(got)
		if string(wantJSON) != string(gotJSON) {
			t.Fatalf("round trip of %q changed the value to %s", in, out)
		}
		out2, err := rp.YAMLToNative(mustNativeToYAML(t, rp, out))
		if err != nil {
			t.Fatal(err)
		}
		if string(out2) != string(out) {
			t.Fatalf("second round trip of %q changed\n%s\nto\n%s", in, out, out2)
		}
	})
}

func mustNativeToYAML(t *testing.T, rp *JSONResourceProviderType, data []byte) []byte {
	t.Helper()
	y, err := rp.NativeToYAML(data)
	if err != nil {
		t.Fatalf("NativeToYAML(%q): %v", data, err)
	}
	return y
}

// Functions and the server read a JSON Unit with ParseNative, and read it as converting it and
// parsing the YAML before, so the two have to give the same documents: the same kinds, tags and
// values, rendering the same text. Only styles and line numbers, which rendering sets, may differ.
func TestParseNativeReadsWhatConvertingParsesTo(t *testing.T) {
	rp := NewJSONResourceProvider()
	for name, in := range map[string]string{
		"object":      `{"name": "web", "replicas": 3, "enabled": true, "extra": null}`,
		"nested":      `{"a": {"b": [1, {"c": [true, false, null]}], "d": {}}, "e": [], "f": [[], [{}]]}`,
		"top array":   `[1, "two", {"three": 3}]`,
		"top scalar":  `"just a string"`,
		"top number":  `42`,
		"numbers":     `{"a": 1, "b": -0, "c": 1.0, "d": 1e3, "e": 1E-5, "f": 12345678901234567890123, "g": 0.1, "h": -9223372036854775808}`,
		"typed words": `{"yes": "yes", "Off": "Off", "y": "y", "t": "true", "n": "null", "num": "123", "float": "1.5", "time": "1:20", "merge": "<<", "empty": "", "tilde": "~"}`,
		"punctuation": `{"sp": " x ", "hash": "a #b", "colon": "a: b", "url": "http://x/y", "dash": "- x", "star": "*x", "amp": "&x", "bang": "!x", "q": "it's", "dq": "say \"hi\"", "bs": "a\\b", "brace": "{x}", "pct": "%x", "at": "@x", "tick": "` + "`x" + `"}`,
		"multi-line":  `{"multi": "a\nb\n", "tabmulti": "\ta\nb", "trailing": "a \nb", "crlf": "a\r\nb"}`,
		"escapes":     `{"uni": "café 😀", "slash": "http:\/\/x", "control": "\u0001\u001f\u007f"}`,
		"keys":        `{"$comment$head$name": "the name", "name": "x", "123": 1, "true": 2, "": 3, "a b": 4, "<<": 5, "a: b": 6}`,
		"tabs":        "{\n\t\"a\": {\n\t\t\"b\": 1\n\t}\n}",
		"duplicate":   `{"a": 1, "a": 2}`,
		"long line":   `{"s": "` + strings.Repeat("word ", 40) + `"}`,
		"blank":       " \n",
	} {
		t.Run(name, func(t *testing.T) {
			yamlData, err := rp.NativeToYAML([]byte(in))
			if err != nil {
				t.Fatalf("NativeToYAML: %v", err)
			}
			converted, err := gaby.ParseAll(yamlData)
			if err != nil {
				t.Fatalf("ParseAll: %v", err)
			}
			parsed, err := rp.ParseNative([]byte(in))
			if err != nil {
				t.Fatalf("ParseNative: %v", err)
			}
			if len(parsed) != len(converted) {
				t.Fatalf("ParseNative read %d documents, converting %d", len(parsed), len(converted))
			}
			if got, want := parsed.String(), converted.String(); got != want {
				t.Errorf("ParseNative renders\n%s\nconverting renders\n%s", got, want)
			}
			for i := range parsed {
				sameNodes(t, "", parsed[i].YNode(), converted[i].YNode())
			}
		})
	}
	for _, in := range []string{`{"a": }`, `{"a": 1} {"b": 2}`, `{a: 1}`, `{"a": 1 # comment
}`, "\xef\xbb\xbf{}"} {
		if _, err := rp.ParseNative([]byte(in)); err == nil {
			t.Errorf("ParseNative(%q) read data that is not JSON", in)
		}
	}
}

func sameNodes(t *testing.T, path string, got, want *yaml.Node) {
	t.Helper()
	if got.Kind != want.Kind || got.Tag != want.Tag || got.Value != want.Value || len(got.Content) != len(want.Content) {
		t.Errorf("at %q ParseNative read kind %v tag %s value %q with %d children, converting %v %s %q with %d",
			path, got.Kind, got.Tag, got.Value, len(got.Content), want.Kind, want.Tag, want.Value, len(want.Content))
		return
	}
	for i := range got.Content {
		sameNodes(t, fmt.Sprintf("%s/%d", path, i), got.Content[i], want.Content[i])
	}
}

// Functions' changes to a JSON Unit are rendered with TreeToNative, which has to write what
// rendering the documents as YAML and converting that with YAMLToNative wrote before it. The
// documents are those JSON reads as, and documents as functions build them: scalars tagged as
// their text resolves or not at all, and strings in any style.
func TestTreeToNativeWritesWhatConvertingTheYAMLWrites(t *testing.T) {
	rp := NewJSONResourceProvider()
	check := func(t *testing.T, docs gaby.Container) {
		t.Helper()
		want, wantErr := rp.YAMLToNative(docs.Bytes())
		got, err := rp.TreeToNative(docs)
		if (err == nil) != (wantErr == nil) || string(got) != string(want) {
			t.Errorf("TreeToNative of\n%s\nwrote\n%s %v\nconverting the YAML\n%s %v", docs.Bytes(), got, err, want, wantErr)
		}
	}
	for _, in := range []string{
		`{"name": "web", "replicas": 3, "enabled": true, "extra": null}`,
		`{"a": {"b": [1, {"c": [true, false, null]}], "d": {}}, "e": [], "f": [[], [{}]]}`,
		`[1, "two", {"three": 3}]`, `"just a string"`, `42`, " \n",
		`{"a": 1, "b": -0, "c": 1.0, "d": 1e3, "e": 1E-5, "f": 12345678901234567890123, "g": 0.1}`,
		`{"yes": "yes", "n": "null", "num": "123", "merge": "<<", "empty": "", "tilde": "~"}`,
		`{"sp": " x ", "hash": "a #b", "colon": "a: b", "dash": "- x", "star": "*x", "q": "it's", "dq": "say \"hi\""}`,
		`{"multi": "a\nb\n", "tabmulti": "\ta\nb", "trailing": "a \nb", "crlf": "a\r\nb", "control": "\u0001\u007f"}`,
		`{"": 3, "a b": 4, "<<": {"x": 1}, "true": 2}`,
	} {
		docs, err := rp.ParseNative([]byte(in))
		if err != nil {
			t.Fatalf("ParseNative(%q): %v", in, err)
		}
		check(t, docs)
	}

	values := []string{"x", "123", "0x1F", "1e3", "1.0", "-0", "01", "+1", "1_000", "true", "yes", "False", "null",
		"NULL", "~", "a: b", "-", " lead", "trail ", "line\nline", "line\n", "\n", "tab\tx", " ", "a\u0085b", "#x",
		"'", "\"", "@x", "!x", "*a", "&a", "%x", "|", ">", "\x01", "é", "2001-12-14"}
	styles := []yaml.Style{0, yaml.DoubleQuotedStyle, yaml.SingleQuotedStyle, yaml.LiteralStyle, yaml.FoldedStyle, yaml.FlowStyle}
	r := rand.New(rand.NewSource(1))
	scalar := func() *yaml.Node {
		v := values[r.Intn(len(values))]
		switch r.Intn(4) {
		case 0:
			return &yaml.Node{Kind: yaml.ScalarNode, Value: v}
		case 1:
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: (&yaml.Node{Kind: yaml.ScalarNode, Value: v}).ShortTag(), Value: v}
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: yaml.NodeTagString, Style: styles[r.Intn(len(styles))], Value: v}
	}
	var node func(depth int) *yaml.Node
	node = func(depth int) *yaml.Node {
		kind := yaml.Kind(0)
		if depth < 4 {
			kind = []yaml.Kind{0, yaml.MappingNode, yaml.SequenceNode}[r.Intn(3)]
		}
		if kind == 0 {
			return scalar()
		}
		n := &yaml.Node{Kind: kind}
		if r.Intn(4) == 0 {
			n.Style = yaml.FlowStyle
		}
		for i := r.Intn(4); i > 0; i-- {
			if kind == yaml.MappingNode {
				n.Content = append(n.Content, scalar())
			}
			n.Content = append(n.Content, node(depth+1))
		}
		return n
	}
	for i := 0; i < 20000; i++ {
		check(t, gaby.Container{gaby.Wrap(yaml.NewRNode(node(0)))})
	}

	// A "<<" key without a tag is a merge key, which YAML reads it as, and one tagged as a string is
	// a key.
	for _, tag := range []string{"", yaml.NodeTagString} {
		check(t, gaby.Container{gaby.Wrap(yaml.NewRNode(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: tag, Value: "<<"}, {Kind: yaml.ScalarNode, Tag: yaml.NodeTagString, Value: "v"}}}))})
	}

	// Where the YAML would not read back as the nodes, TreeToNative writes the nodes.
	emptyInFlow := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle, Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Tag: yaml.NodeTagBool, Value: "true"}, {Kind: yaml.ScalarNode}}}
	got, err := rp.TreeToNative(gaby.Container{gaby.Wrap(yaml.NewRNode(emptyInFlow))})
	if want := "[\n  true,\n  null\n]\n"; err != nil || string(got) != want {
		t.Errorf("TreeToNative wrote %q %v, want %q", got, err, want)
	}

	// Of several documents YAMLToNative reads the first.
	docs, err := gaby.ParseAll([]byte("a: 1\n---\nb: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	check(t, docs)
	check(t, gaby.Container{})
}
