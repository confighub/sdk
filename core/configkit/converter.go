// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package configkit

import (
	"bytes"

	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
)

type ConfigConverter interface {
	NativeToYAML(data []byte) ([]byte, error)
	YAMLToNative(yamlData []byte) ([]byte, error)
	DataType() api.DataType
}

// NativeParser is implemented by converters that read their native form as documents without
// rendering it as YAML text and parsing that. ParseNative returns the documents that parsing
// NativeToYAML's output gives -- the same kinds, tags and values, rendering the same text -- but as
// the converter builds them before rendering them: without the styles rendering chose, which are
// left for rendering to choose again, and without line numbers.
//
// A NativeParser that is also a TreeConverter has functions' changes rendered with TreeToNative,
// and the text read back with ParseNative, rather than rendered as YAML. Its TreeToNative must
// leave the documents unchanged, and write what YAMLToNative writes for their YAML wherever that
// YAML reads back as the same documents.
type NativeParser interface {
	ParseNative(data []byte) (gaby.Container, error)
}

// ParseNative reads data in a converter's native form as the documents functions are given:
// directly when the converter can, and otherwise by converting it to YAML and parsing that.
func ParseNative(converter ConfigConverter, data []byte) (gaby.Container, error) {
	if parser, ok := converter.(NativeParser); ok {
		return parser.ParseNative(data)
	}
	yamlData, err := converter.NativeToYAML(data)
	if err != nil {
		return nil, err
	}
	return gaby.ParseAll(yamlData)
}

// TreeConverter is implemented by converters that render parsed documents in the native form
// directly, where YAMLToNative is given them serialized: those whose native form is YAML, and
// JSON's.
type TreeConverter interface {
	// TreeToNative renders documents in the native form. It may change the documents it is given.
	// For documents parsed from YAML this converter produced, it returns exactly what YAMLToNative
	// returns for their serialization.
	TreeToNative(docs gaby.Container) ([]byte, error)
}

// RenderNative renders documents in the native form. It may change the documents it is given, so
// a caller that keeps using them passes a copy.
func RenderNative(converter ConfigConverter, docs gaby.Container) ([]byte, error) {
	if treeConverter, ok := converter.(TreeConverter); ok {
		return treeConverter.TreeToNative(docs)
	}
	return converter.YAMLToNative(docs.Bytes())
}

// YAMLTreeToNative is TreeToNative for a toolchain whose native form is YAML: it turns any $comment$
// keys into YAML comments, in place, and renders the documents. Documents read from YAML hold their
// comments on the nodes; a document recorded when they were converted to keys may still hold keys.
func YAMLTreeToNative(docs gaby.Container) ([]byte, error) {
	for _, doc := range docs {
		if err := doc.InjectCommentsFromKeys(); err != nil {
			return nil, err
		}
	}
	return docs.Bytes(), nil
}

// YAMLNativeToYAML is NativeToYAML for a toolchain whose native form is YAML: the data is returned
// as it is. Its comments stay where the parser puts them, on the nodes, and are read and written by
// the $comment$ path that names each (see gaby.YamlDoc.ChildrenWithComments), as the comment keys
// other toolchains' converters write are.
func YAMLNativeToYAML(data []byte) ([]byte, error) {
	return data, nil
}

// commentKeyPrefix is how YAMLYAMLToNative recognizes text that may hold comment keys.
var commentKeyPrefix = []byte("$comment$")

// YAMLYAMLToNative is YAMLToNative for a toolchain whose native form is YAML: the data is returned
// as it is, unless it holds $comment$ keys, which are turned into YAML comments. Data that does not
// parse is returned as it is.
func YAMLYAMLToNative(yamlData []byte) ([]byte, error) {
	if len(yamlData) == 0 || !bytes.Contains(yamlData, commentKeyPrefix) {
		return yamlData, nil
	}
	docs, err := gaby.ParseAll(yamlData)
	if err != nil {
		return yamlData, nil //nolint:nilerr // returned unchanged, as callers expect
	}
	// Data that is only comments parses to no documents, which would render as nothing.
	if len(docs) == 0 {
		return yamlData, nil
	}
	return YAMLTreeToNative(docs)
}
