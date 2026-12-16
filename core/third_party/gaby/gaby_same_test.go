// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package gaby

import (
	"testing"

	"sigs.k8s.io/kustomize/kyaml/yaml"
)

// Same is how a mutating function that changed nothing is told from one that did without
// rendering either side, so it has to see every change that renders differently.
func TestSameSeesEveryRenderedChange(t *testing.T) {
	const text = `# about the document
---
apiVersion: v1
kind: ConfigMap # the kind
metadata:
  name: app
  labels: &labels
    tier: web
data:
  # the key
  key: 'quoted'
  other: *labels
  list:
  - a
  - b
  # after the list
`
	parse := func() Container {
		t.Helper()
		docs, err := ParseAll([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		return docs
	}
	original := parse()
	if !original.Same(original.DeepCopy()) {
		t.Fatal("a copy is not the same")
	}
	if !original.Same(parse()) {
		t.Fatal("the same text parsed twice is not the same")
	}

	for name, change := range map[string]func(Container) Container{
		"value":        func(d Container) Container { d[0].Path("metadata.name").YNode().Value = "other"; return d },
		"style":        func(d Container) Container { d[0].Path("data.key").YNode().Style = yaml.DoubleQuotedStyle; return d },
		"tag":          func(d Container) Container { d[0].Path("data.key").YNode().Tag = yaml.NodeTagInt; return d },
		"kind":         func(d Container) Container { d[0].Path("data.list").YNode().Kind = yaml.MappingNode; return d },
		"anchor":       func(d Container) Container { d[0].Path("metadata.labels").YNode().Anchor = "other"; return d },
		"head comment": func(d Container) Container { setKeyComment(d[0], "data", "key", "changed"); return d },
		"line comment": func(d Container) Container { d[0].Path("kind").YNode().LineComment = "# changed"; return d },
		"foot comment": func(d Container) Container {
			d[0].Path("data.list").YNode().Content[1].FootComment = "# changed"
			return d
		},
		"element added": func(d Container) Container {
			d[0].Path("data.list").YNode().Content = append(d[0].Path("data.list").YNode().Content, yaml.NewStringRNode("c").YNode())
			return d
		},
		"doc comment":    func(d Container) Container { d[0].SetDocComment("# changed"); return d },
		"doc added":      func(d Container) Container { return append(d, d[0].DeepCopy()) },
		"document empty": func(d Container) Container { d[0].isEmptyDoc = true; return d },
	} {
		t.Run(name, func(t *testing.T) {
			changed := change(parse())
			if original.Same(changed) {
				t.Errorf("a change to the %s is not seen", name)
			}
		})
	}
}

func setKeyComment(doc *YamlDoc, mapping, key, comment string) {
	content := doc.Path(mapping).YNode().Content
	for i := 0; i+1 < len(content); i += 2 {
		if content[i].Value == key {
			content[i].HeadComment = "# " + comment
		}
	}
}
