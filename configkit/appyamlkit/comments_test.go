// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package appyamlkit

import (
	"strings"
	"testing"

	"github.com/confighub/sdk/core/configkit/yamlkit"
)

// Comment handling for the AppConfig/YAML converter.
//
// AppConfig/YAML is YAML, so NativeToYAML returns it as it is, comments where the parser puts
// them, and YAMLToNative turns any $comment$TYPE$TARGET map keys it is given -- as documents held
// their comments before functions read them on the nodes -- into YAML comments.
//
// Three properties, in order of how much depends on them: comments survive the round trip, the
// round trip is idempotent so any normalisation it applies happens at most once, and
// configuration with no comments is returned byte for byte.

const commentedAppConfig = `# leading comment block
# second line of the leading block
server:
  host: localhost # inline comment on host
  # head comment on port
  port: 8080
logging:
  level: info
`

// TestNativeToYAMLKeepsTheData pins that functions are given the configuration as it is written,
// comments where the parser puts them. The query form converts them to keys itself.
func TestNativeToYAMLKeepsTheData(t *testing.T) {
	converted, err := NewAppConfigYAMLResourceProvider().NativeToYAML([]byte(commentedAppConfig))
	if err != nil {
		t.Fatalf("NativeToYAML: %v", err)
	}
	if string(converted) != commentedAppConfig {
		t.Errorf("NativeToYAML changed the data:\n%s", converted)
	}
}

// TestRoundTripPreservesComments is the behaviour that lets an AppConfig Unit pass through the
// JSON projection without the author losing what they wrote.
func TestRoundTripPreservesComments(t *testing.T) {
	provider := NewAppConfigYAMLResourceProvider()

	converted, err := provider.NativeToYAML([]byte(commentedAppConfig))
	if err != nil {
		t.Fatalf("NativeToYAML: %v", err)
	}
	restored, err := provider.YAMLToNative(converted)
	if err != nil {
		t.Fatalf("YAMLToNative: %v", err)
	}
	native := string(restored)
	t.Logf("native:\n%s", native)

	for _, comment := range []string{
		"# leading comment block",
		"# second line of the leading block",
		"# inline comment on host",
		"# head comment on port",
	} {
		if !strings.Contains(native, comment) {
			t.Errorf("round trip lost the comment %q", comment)
		}
	}
	if !strings.Contains(native, "port: 8080") {
		t.Errorf("round trip lost a value")
	}
	if strings.Contains(native, yamlkit.CommentKeyPrefix) {
		t.Errorf("the native form leaked the synthetic comment keys")
	}
}

// TestRoundTripIsIdempotent is the property that matters most and is the easiest to lose by
// accident. The round trip is not byte-for-byte lossless -- it normalises the column an inline
// comment sits in, among other cosmetics -- so what makes the native form safe to regenerate is
// that a second pass changes nothing. Normalising once is a one-time edit to a user's file;
// normalising differently on each pass would be a file that never stops changing.
func TestRoundTripIsIdempotent(t *testing.T) {
	provider := NewAppConfigYAMLResourceProvider()

	roundTrip := func(t *testing.T, in []byte) []byte {
		t.Helper()
		converted, err := provider.NativeToYAML(in)
		if err != nil {
			t.Fatalf("NativeToYAML: %v", err)
		}
		restored, err := provider.YAMLToNative(converted)
		if err != nil {
			t.Fatalf("YAMLToNative: %v", err)
		}
		return restored
	}

	first := roundTrip(t, []byte(commentedAppConfig))
	second := roundTrip(t, first)

	if string(first) != string(second) {
		t.Errorf("a second round trip must be a fixed point, so normalisation happens at most once\nfirst:\n%s\nsecond:\n%s",
			string(first), string(second))
	}
}

// TestRoundTripWithoutCommentsIsUnchanged is the base case, worth asserting separately so that
// the conversion is provably invisible to the configuration that carries no comments at all.
func TestRoundTripWithoutCommentsIsUnchanged(t *testing.T) {
	provider := NewAppConfigYAMLResourceProvider()

	const config = `server:
  host: localhost
  port: 8080
`

	converted, err := provider.NativeToYAML([]byte(config))
	if err != nil {
		t.Fatalf("NativeToYAML: %v", err)
	}
	restored, err := provider.YAMLToNative(converted)
	if err != nil {
		t.Fatalf("YAMLToNative: %v", err)
	}
	if string(restored) != config {
		t.Errorf("round trip changed comment-free configuration\nwant:\n%s\ngot:\n%s", config, string(restored))
	}
}

// TestEmptyDataIsUnchanged covers the early return in both directions. Empty configuration is
// not a hypothetical: every Unit starts with an empty Revision.
func TestEmptyDataIsUnchanged(t *testing.T) {
	provider := NewAppConfigYAMLResourceProvider()

	converted, err := provider.NativeToYAML(nil)
	if err != nil {
		t.Fatalf("NativeToYAML: %v", err)
	}
	if len(converted) != 0 {
		t.Errorf("NativeToYAML(nil) returned %q", string(converted))
	}

	restored, err := provider.YAMLToNative(nil)
	if err != nil {
		t.Fatalf("YAMLToNative: %v", err)
	}
	if len(restored) != 0 {
		t.Errorf("YAMLToNative(nil) returned %q", string(restored))
	}
}

// TestCommentOnlyDataIsUnchanged covers data with no documents but comments, such as a
// placeholder Unit. It parses to no documents, which would render as nothing.
func TestCommentOnlyDataIsUnchanged(t *testing.T) {
	provider := NewAppConfigYAMLResourceProvider()

	for _, data := range []string{
		"# placeholder\n",
		"# placeholder\n---\n# more\n",
	} {
		converted, err := provider.NativeToYAML([]byte(data))
		if err != nil {
			t.Fatalf("NativeToYAML: %v", err)
		}
		if string(converted) != data {
			t.Errorf("NativeToYAML(%q) returned %q", data, string(converted))
		}
		restored, err := provider.YAMLToNative([]byte(data))
		if err != nil {
			t.Fatalf("YAMLToNative: %v", err)
		}
		if string(restored) != data {
			t.Errorf("YAMLToNative(%q) returned %q", data, string(restored))
		}
	}
}
