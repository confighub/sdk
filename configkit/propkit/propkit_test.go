// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package propkit

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/confighub/sdk/core/function/api"
)

func TestPropToYAML(t *testing.T) {
	tests := []struct {
		name   api.ResourceName
		schema api.ResourceType
		data   string
		want   string
	}{
		{
			name:   "MyApplicationConfig",
			schema: "SimpleApp",
			data: `configHub.configSchema=SimpleApp
configHub.configName=MyApplicationConfig
app.features.0=authentication
app.features.1=logging
app.name=MyApplication
app.version=1.0.0
database.host=localhost
database.port=5432
database.ssl.enabled=true
`,
			want: `configHub:
  configSchema: SimpleApp
  configName: MyApplicationConfig
app:
  features:
  - authentication
  - logging
  name: MyApplication
  version: 1.0.0
database:
  host: localhost
  port: "5432"
  ssl:
    enabled: "true"
`,
		},
	}

	for _, tt := range tests {
		t.Run(string(tt.name), func(t *testing.T) {
			yamlData, err := NewPropertiesResourceProvider().NativeToYAML([]byte(tt.data))
			assert.NoError(t, err)
			if !slices.Equal(yamlData, []byte(tt.want)) {
				t.Errorf("%s: want %s got %s", tt.name, tt.want, string(yamlData))
			}
		})
	}
}

func TestYAMLToProp(t *testing.T) {
	tests := []struct {
		name   api.ResourceName
		schema api.ResourceType
		data   string
		want   string
	}{
		{
			name:   "MyApplicationConfig",
			schema: "SimpleApp",
			data: `app:
  features:
    "0": authentication
    "1": logging
  name: MyApplication
  version: 1.0.0
configHub:
  configName: MyApplicationConfig
  configSchema: SimpleApp
database:
  host: localhost
  port: 5432
  ssl:
    enabled: true
`,
			want: `app.features.0=authentication
app.features.1=logging
app.name=MyApplication
app.version=1.0.0
configHub.configName=MyApplicationConfig
configHub.configSchema=SimpleApp
database.host=localhost
database.port=5432
database.ssl.enabled=true
`,
		},
	}

	for _, tt := range tests {
		t.Run(string(tt.name), func(t *testing.T) {
			propData, err := NewPropertiesResourceProvider().YAMLToNative([]byte(tt.data))
			assert.NoError(t, err)
			if !slices.Equal(propData, []byte(tt.want)) {
				t.Errorf("%s: want %s got %s", tt.name, tt.want, string(propData))
			}
		})
	}
}

// Comments are given to functions as YAML comments, on the key they annotate.
func TestPropertiesToYAMLWithComments(t *testing.T) {
	propData := []byte(`# Database settings
database.host=localhost
database.port=5432
# Application name
app.name=MyApp
`)

	yamlData, err := NewPropertiesResourceProvider().NativeToYAML(propData)
	if err != nil {
		t.Fatalf("Failed to convert Properties to YAML: %v", err)
	}
	want := `database:
  # Database settings
  host: localhost
  port: "5432"
app:
  # Application name
  name: MyApp
`
	if string(yamlData) != want {
		t.Errorf("YAML:\n%s\nwant:\n%s", yamlData, want)
	}
}

// A key that is also the prefix of another key cannot be both a value and a map
// in YAML, so the conversion fails rather than dropping one of them.
func TestPropertiesToYAMLKeyPrefixConflict(t *testing.T) {
	_, err := NewPropertiesResourceProvider().NativeToYAML([]byte("a=1\na.b=2\n"))
	if err == nil || !strings.Contains(err.Error(), `"a.b"`) {
		t.Fatalf("Expected an error naming a.b, got %v", err)
	}
}

func TestYAMLToPropertiesWithComments(t *testing.T) {
	yamlData := []byte(`database:
  $comment$head$host: Database host
  host: localhost
  port: 5432
`)

	propData, err := NewPropertiesResourceProvider().YAMLToNative(yamlData)
	if err != nil {
		t.Fatalf("Failed to convert YAML to Properties: %v", err)
	}

	propStr := string(propData)
	t.Logf("Properties:\n%s", propStr)

	if !strings.Contains(propStr, "# Database host") {
		t.Errorf("Expected '# Database host' comment")
	}
	if strings.Contains(propStr, "$comment") {
		t.Errorf("Properties output should not contain $comment keys")
	}
	if !strings.Contains(propStr, "database.host=localhost") {
		t.Errorf("Expected 'database.host=localhost' in output")
	}
}

func TestPropertiesInlineComments(t *testing.T) {
	propData := []byte(`database.port=5432 # Two comment
database.host=localhost
`)

	yamlData, err := NewPropertiesResourceProvider().NativeToYAML(propData)
	if err != nil {
		t.Fatalf("Failed to convert Properties to YAML: %v", err)
	}
	// The value does not hold the inline comment, which is the value's line comment.
	want := `database:
  port: "5432" # Two comment
  host: localhost
`
	if string(yamlData) != want {
		t.Errorf("YAML:\n%s\nwant:\n%s", yamlData, want)
	}

	propsOut, err := NewPropertiesResourceProvider().YAMLToNative(yamlData)
	if err != nil {
		t.Fatalf("Failed YAML to Properties: %v", err)
	}
	if string(propsOut) != string(propData) {
		t.Errorf("Properties:\n%s\nwant:\n%s", propsOut, propData)
	}
}

func TestPropertiesRoundTripWithComments(t *testing.T) {
	originalProps := []byte(`# Server configuration
server.host=localhost
server.port=8080
`)

	yamlData, err := NewPropertiesResourceProvider().NativeToYAML(originalProps)
	if err != nil {
		t.Fatalf("Failed Properties to YAML: %v", err)
	}
	t.Logf("YAML:\n%s", string(yamlData))

	propData, err := NewPropertiesResourceProvider().YAMLToNative(yamlData)
	if err != nil {
		t.Fatalf("Failed YAML to Properties: %v", err)
	}
	t.Logf("Properties:\n%s", string(propData))

	propStr := string(propData)
	if !strings.Contains(propStr, "# Server configuration") {
		t.Errorf("Round trip lost 'Server configuration' comment")
	}
}
