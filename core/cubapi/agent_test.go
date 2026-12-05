// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAgentUserAgent(t *testing.T) {
	tests := []struct {
		env, userAgent, want string
	}{
		{"", "cub/v1.2.3", "cub/v1.2.3"},
		{"1", "cub/v1.2.3", "cub/v1.2.3 (agent)"},
		{"true", "cub/v1.2.3", "cub/v1.2.3 (agent)"},
		{"claude-code", "cub/v1.2.3", "cub/v1.2.3 (agent: claude-code)"},
		{" Claude Code ", "cub/v1.2.3", "cub/v1.2.3 (agent: Claude-Code)"},
		// Characters that would break the comment or the header are dropped.
		{"a(b)c;\r\nd", "cub/v1.2.3", "cub/v1.2.3 (agent: abcd)"},
		{"claude-code", "", "(agent: claude-code)"},
		// Marked once, however many times it is passed through.
		{"claude-code", "cub/v1.2.3 (agent: claude-code)", "cub/v1.2.3 (agent: claude-code)"},
		{"x" + strings.Repeat("y", 100), "cub", "cub (agent: x" + strings.Repeat("y", maxAgentNameLength-1) + ")"},
	}
	for _, tt := range tests {
		t.Run(tt.env, func(t *testing.T) {
			t.Setenv(AgentEnvVar, tt.env)
			if got := AgentUserAgent(tt.userAgent); got != tt.want {
				t.Errorf("AgentUserAgent(%q) with %s=%q = %q, want %q", tt.userAgent, AgentEnvVar, tt.env, got, tt.want)
			}
		})
	}
}

func TestClientMarksAgentUserAgent(t *testing.T) {
	t.Setenv(AgentEnvVar, "claude-code")
	var gotAgent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAgent = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"OrganizationID":"00000000-0000-0000-0000-000000000000"}`))
	}))
	defer srv.Close()

	c, err := NewClient(ClientOptions{ServerURL: srv.URL, Token: "secret-token", UserAgent: "cub-test"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, err := c.VerifyAuth(context.Background()); err != nil {
		t.Fatalf("VerifyAuth: %v", err)
	}
	if want := "cub-test (agent: claude-code)"; gotAgent != want {
		t.Errorf("User-Agent = %q, want %q", gotAgent, want)
	}
}

func TestAgentMark(t *testing.T) {
	for userAgent, want := range map[string]string{
		"cub/v1.2.3 (agent)":              "(agent)",
		"cub/v1.2.3 (agent: claude-code)": "(agent: claude-code)",
		"(agent: claude-code)":            "(agent: claude-code)",
		"cub/v1.2.3":                      "",
		"Mozilla/5.0 (agentless)":         "",
		"cub/v1.2.3 (agent":               "",
		"":                                "",
	} {
		if got := AgentMark(userAgent); got != want {
			t.Errorf("AgentMark(%q) = %q, want %q", userAgent, got, want)
		}
	}
}
