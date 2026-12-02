// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	sigsyaml "sigs.k8s.io/yaml"
)

// TestMarshalYAMLPreservesFunctionArgumentValue is a regression test for YAML
// output rendering empty FunctionArgument.Value fields. The generated union
// type FunctionArgument_Value keeps its payload in an unexported field and
// implements MarshalJSON but not MarshalYAML, so a plain gopkg.in/yaml.v3
// marshal drops the value. marshalYAML must route through JSON so the value
// survives (matching JSON output).
func TestMarshalYAMLPreservesFunctionArgumentValue(t *testing.T) {
	const celExpr = `has(r.metadata.labels) && "team" in r.metadata.labels`

	var value goclientnew.FunctionArgument_Value
	if err := value.FromFunctionArgumentValue0(celExpr); err != nil {
		t.Fatalf("FromFunctionArgumentValue0: %v", err)
	}
	arg := goclientnew.FunctionArgument{Value: &value}

	out, err := marshalYAML(arg)
	if err != nil {
		t.Fatalf("marshalYAML: %v", err)
	}
	if !strings.Contains(string(out), "team") {
		t.Fatalf("YAML output dropped Value; got:\n%s", out)
	}
}

// TestMarshalYAMLFunctionArgumentValueRoundtrips verifies the value survives a
// full YAML marshal -> unmarshal cycle.
func TestMarshalYAMLFunctionArgumentValueRoundtrips(t *testing.T) {
	cases := map[string]func() goclientnew.FunctionArgument_Value{
		"string": func() goclientnew.FunctionArgument_Value {
			var v goclientnew.FunctionArgument_Value
			if err := v.FromFunctionArgumentValue0("some-string"); err != nil {
				t.Fatalf("FromFunctionArgumentValue0: %v", err)
			}
			return v
		},
		"int": func() goclientnew.FunctionArgument_Value {
			var v goclientnew.FunctionArgument_Value
			if err := v.FromFunctionArgumentValue1(42); err != nil {
				t.Fatalf("FromFunctionArgumentValue1: %v", err)
			}
			return v
		},
		"bool": func() goclientnew.FunctionArgument_Value {
			var v goclientnew.FunctionArgument_Value
			if err := v.FromFunctionArgumentValue2(true); err != nil {
				t.Fatalf("FromFunctionArgumentValue2: %v", err)
			}
			return v
		},
	}

	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			value := build()
			arg := goclientnew.FunctionArgument{Value: &value}

			out, err := marshalYAML(arg)
			if err != nil {
				t.Fatalf("marshalYAML: %v", err)
			}

			var got goclientnew.FunctionArgument
			if err := sigsyaml.Unmarshal(out, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got.Value == nil {
				t.Fatalf("roundtrip lost Value; YAML was:\n%s", out)
			}

			wantJSON, err := value.MarshalJSON()
			if err != nil {
				t.Fatalf("MarshalJSON(want): %v", err)
			}
			gotJSON, err := got.Value.MarshalJSON()
			if err != nil {
				t.Fatalf("MarshalJSON(got): %v", err)
			}
			if string(gotJSON) != string(wantJSON) {
				t.Fatalf("roundtrip mismatch: want %s, got %s", wantJSON, gotJSON)
			}
		})
	}
}

// TestFormatFunctionArgumentValue is a regression test for `cub mutation get`
// rendering arguments as Go objects. FunctionArgument_Value keeps its payload
// in an unexported json.RawMessage, so %v prints the raw bytes.
func TestFormatFunctionArgumentValue(t *testing.T) {
	str := func() *goclientnew.FunctionArgument_Value {
		v := &goclientnew.FunctionArgument_Value{}
		if err := v.FromFunctionArgumentValue0("nginx:1.27"); err != nil {
			t.Fatalf("FromFunctionArgumentValue0: %v", err)
		}
		return v
	}
	num := func() *goclientnew.FunctionArgument_Value {
		v := &goclientnew.FunctionArgument_Value{}
		if err := v.FromFunctionArgumentValue1(3); err != nil {
			t.Fatalf("FromFunctionArgumentValue1: %v", err)
		}
		return v
	}
	boolean := func() *goclientnew.FunctionArgument_Value {
		v := &goclientnew.FunctionArgument_Value{}
		if err := v.FromFunctionArgumentValue2(true); err != nil {
			t.Fatalf("FromFunctionArgumentValue2: %v", err)
		}
		return v
	}

	cases := []struct {
		name  string
		value *goclientnew.FunctionArgument_Value
		want  string
	}{
		{"string", str(), `"nginx:1.27"`},
		{"int", num(), "3"},
		{"bool", boolean(), "true"},
		{"nil", nil, "<nil>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatFunctionArgumentValue(tc.value); got != tc.want {
				t.Fatalf("formatFunctionArgumentValue = %s, want %s", got, tc.want)
			}
		})
	}
}

// truncateWithEllipsis is what every list command cuts free text with, so maxLen has to be a
// width a table can be laid out against: the ellipsis counts against it rather than being added
// on top. Cutting UTF-8 by bytes is the other hazard -- a cut inside a rune leaves a byte that
// renders as a replacement character.
func TestTruncateWithEllipsis(t *testing.T) {
	testCases := []struct {
		name   string
		text   string
		maxLen int
		want   string
	}{
		{name: "short enough is left alone", text: "release 42", maxLen: 50, want: "release 42"},
		{name: "exactly the limit is left alone", text: "abcde", maxLen: 5, want: "abcde"},
		{name: "the ellipsis counts against the limit", text: "abcdefghij", maxLen: 5, want: "ab..."},
		{name: "one over", text: "abcdef", maxLen: 5, want: "ab..."},
		{name: "no room for an ellipsis", text: "abcdef", maxLen: 2, want: "ab"},
		{name: "no room at all", text: "abcdef", maxLen: 0, want: "abcdef"},
		{name: "empty", text: "", maxLen: 10, want: ""},
		// The cut lands mid-rune: "é" is two bytes, so a 5-byte budget minus the ellipsis
		// leaves two, and the second is half of it. The partial rune is dropped rather than
		// emitted.
		{name: "a cut inside a rune drops it", text: "aébcdef", maxLen: 5, want: "a..."},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := truncateWithEllipsis(tc.text, tc.maxLen)
			if got != tc.want {
				t.Errorf("truncateWithEllipsis(%q, %d) = %q, want %q", tc.text, tc.maxLen, got, tc.want)
			}
			if tc.maxLen > 0 && len(got) > tc.maxLen {
				t.Errorf("result %q is %d bytes, over the limit of %d", got, len(got), tc.maxLen)
			}
			if !utf8.ValidString(got) {
				t.Errorf("result %q is not valid UTF-8", got)
			}
		})
	}
}

// TestTableViewTrimsTrailingSpace checks that a table's last column is not padded
// out to its longest value, while the columns before it still line up.
func TestTableViewTrimsTrailingSpace(t *testing.T) {
	var out bytes.Buffer
	table := tableViewTo(&out)
	table.Append([]string{"ID", "1234"})
	table.Append([]string{"Facts", strings.Repeat("x", 200)})
	table.Append([]string{"Name", "target"})
	table.Render()

	want := "ID       1234\n" +
		"Facts    " + strings.Repeat("x", 200) + "\n" +
		"Name     target\n"
	if out.String() != want {
		t.Fatalf("table rendered as\n%q\nwant\n%q", out.String(), want)
	}
}

// TestMapToLinesRow checks that a get command's map row puts one sorted pair per
// line, each starting where the column does.
func TestMapToLinesRow(t *testing.T) {
	var out bytes.Buffer
	table := tableViewTo(&out)
	table.Append([]string{"Facts", mapToLines(map[string]string{"Team": "payments", "Cluster.KubernetesVersion": "1.31.2"})})
	table.Append([]string{"Labels", mapToLines(nil)})
	table.Render()

	want := "Facts     Cluster.KubernetesVersion=1.31.2\n" +
		"          Team=payments\n" +
		"Labels\n"
	if out.String() != want {
		t.Fatalf("table rendered as\n%q\nwant\n%q", out.String(), want)
	}
}

// TestPermissionsToString checks that each action's subjects are named by what include=Permissions
// expanded, a ServiceAccount in place of the User it acts as, and by UUID otherwise.
func TestPermissionsToString(t *testing.T) {
	const (
		userID               = "11111111-1111-1111-1111-111111111111"
		serviceAccountUserID = "22222222-2222-2222-2222-222222222222"
		groupID              = "33333333-3333-3333-3333-333333333333"
		missingUserID        = "44444444-4444-4444-4444-444444444444"
	)
	alice := goclientnew.User{UserID: uuid.MustParse(userID), Username: "alice"}
	own := goclientnew.Permissions{
		"Manage": {UserIDs: map[string]bool{userID: true}},
		"View": {
			UserIDs:  map[string]bool{userID: true, serviceAccountUserID: true, missingUserID: true},
			GroupIDs: map[string]bool{groupID: true},
		},
	}
	expanded := goclientnew.ExtendedPermissions{
		Permissions: &own,
		Subjects: &goclientnew.ExtendedSubjects{
			Users: map[string][]goclientnew.User{
				"Manage": {alice},
				"View":   {alice, {UserID: uuid.MustParse(serviceAccountUserID), Username: "sa-user"}},
			},
			Groups: map[string][]goclientnew.Group{
				"View": {{GroupID: uuid.MustParse(groupID), Slug: "platform"}},
			},
			ServiceAccounts: map[string][]goclientnew.ServiceAccount{
				"View": {{UserID: uuid.MustParse(serviceAccountUserID), Slug: "ci-bot"}},
			},
		},
	}

	got := permissionsToString(&own, &expanded)
	want := "Manage=[alice]\nView=[" + missingUserID + ", alice, ci-bot (service account), platform (group)]"
	if got != want {
		t.Fatalf("permissionsToString = %q, want %q", got, want)
	}

	got = permissionsToString(&own, nil)
	want = "Manage=[" + userID + "]\nView=[" + userID + ", " + serviceAccountUserID + ", " + groupID + ", " + missingUserID + "]"
	if got != want {
		t.Fatalf("permissionsToString without expansion = %q, want %q", got, want)
	}

	if got := permissionsToString(nil, nil); got != "" {
		t.Fatalf("permissionsToString(nil) = %q, want empty", got)
	}
}

func TestBulkFailureLines(t *testing.T) {
	refused := &goclientnew.ResponseError{
		Message:       "cannot delete unit web: link web-to-ns leads to it",
		ErrorMetadata: &goclientnew.ErrorMetadata{EntitySlug: "web", Items: []goclientnew.ErrorItem{{Item: "web-to-ns", Description: "a link"}}},
	}
	uncreated := &goclientnew.ResponseError{Message: "A Link with the same value already exists."}
	tests := []struct {
		name      string
		operation string
		entity    string
		respName  string
		err       *goclientnew.ResponseError
		want      []string
	}{
		{
			name:      "a message that names the entity stands alone, with its items",
			operation: "delete",
			entity:    "unit",
			err:       refused,
			want:      []string{"cannot delete unit web: link web-to-ns leads to it", "  web-to-ns: a link"},
		},
		{
			name:      "the error's slug names the entity, rather than the response's name with its ID",
			operation: "update",
			entity:    "space",
			respName:  "east (ID: 6b1f0c52-8f43-4b8e-9d6a-1d2b3c4d5e6f)",
			err: &goclientnew.ResponseError{
				Message:       "space east has a delete gate",
				ErrorMetadata: &goclientnew.ErrorMetadata{EntitySlug: "east", EntityID: "6b1f0c52-8f43-4b8e-9d6a-1d2b3c4d5e6f"},
			},
			want: []string{"space east has a delete gate"},
		},
		{
			name:      "an entity the error names only by ID is named by the response",
			operation: "update",
			entity:    "review comment",
			respName:  "the comment on web",
			err: &goclientnew.ResponseError{
				Message:       "locked",
				ErrorMetadata: &goclientnew.ErrorMetadata{EntityID: "6b1f0c52-8f43-4b8e-9d6a-1d2b3c4d5e6f"},
			},
			want: []string{"Failed to update review comment the comment on web: locked"},
		},
		{
			name:      "an error about another type names the operation's entity from the response, and its own with its type",
			operation: "create",
			entity:    "link",
			respName:  "web-to-ns in space east",
			err: &goclientnew.ResponseError{
				Message:       "its configuration could not be read",
				ErrorMetadata: &goclientnew.ErrorMetadata{EntityType: "Unit", EntitySlug: "web"},
			},
			want: []string{"Failed to create link web-to-ns in space east: Unit web: its configuration could not be read"},
		},
		{
			name:      "an error about another type that the message names is not named again",
			operation: "create",
			entity:    "link",
			err: &goclientnew.ResponseError{
				Message:       "cannot create a Link from the Unit web: it has no Link document",
				ErrorMetadata: &goclientnew.ErrorMetadata{EntityType: "Unit", EntitySlug: "web"},
			},
			want: []string{"Failed to create link: cannot create a Link from the Unit web: it has no Link document"},
		},
		{
			name:      "a type of two words matches the entity the command names",
			operation: "update",
			entity:    "review comment",
			err: &goclientnew.ResponseError{
				Message:       "locked",
				ErrorMetadata: &goclientnew.ErrorMetadata{EntityType: "ReviewComment", EntityID: "6b1f0c52-8f43-4b8e-9d6a-1d2b3c4d5e6f"},
			},
			want: []string{"Failed to update review comment 6b1f0c52-8f43-4b8e-9d6a-1d2b3c4d5e6f: locked"},
		},
		{
			name:      "an entity the response names is named, as the error cannot name one not created",
			operation: "create",
			entity:    "link",
			respName:  "web-to-ns in space east",
			err:       uncreated,
			want:      []string{"Failed to create link web-to-ns in space east: A Link with the same value already exists."},
		},
		{
			name:      "an entity neither names is left out",
			operation: "create",
			entity:    "link",
			err:       uncreated,
			want:      []string{"Failed to create link: A Link with the same value already exists."},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := bulkFailureLines(tt.operation, tt.entity, tt.respName, tt.err)
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
