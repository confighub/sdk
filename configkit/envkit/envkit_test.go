// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package envkit

import (
	"strings"
	"testing"
)

// Comments are given to functions as YAML comments, on the key they annotate.
func TestEnvToYAMLWithComments(t *testing.T) {
	envData := []byte(`# Database connection
DB_HOST=localhost
DB_PORT=5432
# Application secret
APP_SECRET=mysecret
`)

	yamlData, err := NewEnvResourceProvider().NativeToYAML(envData)
	if err != nil {
		t.Fatalf("Failed to convert env to YAML: %v", err)
	}
	want := `# Database connection
DB_HOST: localhost
DB_PORT: "5432"
# Application secret
APP_SECRET: mysecret
`
	if string(yamlData) != want {
		t.Errorf("YAML:\n%s\nwant:\n%s", yamlData, want)
	}
}

func TestYAMLToEnvWithComments(t *testing.T) {
	yamlData := []byte(`$comment$head$DB_HOST: Database host
DB_HOST: localhost
DB_PORT: 5432
`)

	envData, err := NewEnvResourceProvider().YAMLToNative(yamlData)
	if err != nil {
		t.Fatalf("Failed to convert YAML to env: %v", err)
	}

	envStr := string(envData)
	t.Logf("Env:\n%s", envStr)

	if !strings.Contains(envStr, "# Database host") {
		t.Errorf("Expected '# Database host' comment")
	}
	if strings.Contains(envStr, "$comment") {
		t.Errorf("Env output should not contain $comment keys")
	}
	if !strings.Contains(envStr, "DB_HOST=localhost") {
		t.Errorf("Expected 'DB_HOST=localhost' in output")
	}
}

func TestEnvRoundTripWithComments(t *testing.T) {
	originalEnv := []byte(`# Server port
PORT=8080
# Debug mode
DEBUG=true
`)

	yamlData, err := NewEnvResourceProvider().NativeToYAML(originalEnv)
	if err != nil {
		t.Fatalf("Failed env to YAML: %v", err)
	}
	t.Logf("YAML:\n%s", string(yamlData))

	envData, err := NewEnvResourceProvider().YAMLToNative(yamlData)
	if err != nil {
		t.Fatalf("Failed YAML to env: %v", err)
	}
	t.Logf("Env:\n%s", string(envData))

	envStr := string(envData)
	if !strings.Contains(envStr, "# Server port") {
		t.Errorf("Round trip lost 'Server port' comment")
	}
	if !strings.Contains(envStr, "# Debug mode") {
		t.Errorf("Round trip lost 'Debug mode' comment")
	}
}

func TestEnvInlineComments(t *testing.T) {
	envData := []byte(`DATABASE_PORT=5432 # Two comment
DATABASE_HOST=localhost
`)

	yamlData, err := NewEnvResourceProvider().NativeToYAML(envData)
	if err != nil {
		t.Fatalf("Failed to convert env to YAML: %v", err)
	}
	// The value does not hold the inline comment, which is the value's line comment.
	want := `DATABASE_PORT: "5432" # Two comment
DATABASE_HOST: localhost
`
	if string(yamlData) != want {
		t.Errorf("YAML:\n%s\nwant:\n%s", yamlData, want)
	}

	envOut, err := NewEnvResourceProvider().YAMLToNative(yamlData)
	if err != nil {
		t.Fatalf("Failed YAML to env: %v", err)
	}
	if string(envOut) != string(envData) {
		t.Errorf("Env:\n%s\nwant:\n%s", envOut, envData)
	}
}

func TestEnvValuesAreStrings(t *testing.T) {
	envData := []byte(`PORT=8080
DEBUG=true
NAME=hello
`)

	yamlData, err := NewEnvResourceProvider().NativeToYAML(envData)
	if err != nil {
		t.Fatalf("Failed to convert env to YAML: %v", err)
	}

	yamlStr := string(yamlData)
	t.Logf("YAML:\n%s", yamlStr)

	// All values should be strings (quoted in YAML)
	if !strings.Contains(yamlStr, "PORT: \"8080\"") {
		t.Errorf("Expected PORT to be string '8080', got: %s", yamlStr)
	}
	if !strings.Contains(yamlStr, "DEBUG: \"true\"") {
		t.Errorf("Expected DEBUG to be string 'true', got: %s", yamlStr)
	}
}

func TestEnvNoCommentsUnchanged(t *testing.T) {
	envData := []byte(`PORT=8080
HOST=localhost
`)

	yamlData, err := NewEnvResourceProvider().NativeToYAML(envData)
	if err != nil {
		t.Fatalf("Failed to convert env to YAML: %v", err)
	}

	yamlStr := string(yamlData)
	if strings.Contains(yamlStr, "$comment") {
		t.Errorf("Expected no comment keys in output for uncommented env data")
	}
}
