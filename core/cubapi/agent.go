// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"os"
	"strings"
)

// AgentEnvVar is the environment variable an AI agent sets to say that it, rather than a person,
// is running the tool. Its value names the agent, such as claude-code; 1, true or yes name none.
const AgentEnvVar = "CONFIGHUB_AGENT"

// maxAgentNameLength bounds the name an agent gives itself, which goes into every request.
const maxAgentNameLength = 64

// IsAgent reports whether [AgentEnvVar] is set, so that the tool is run by an AI agent.
func IsAgent() bool {
	return os.Getenv(AgentEnvVar) != ""
}

// AgentName is the name [AgentEnvVar] gives the agent running the tool, reduced to letters,
// digits and ._-/ so that it fits in a User-Agent comment: empty when no agent runs the tool, or
// when the variable names none.
func AgentName() string {
	value := strings.TrimSpace(os.Getenv(AgentEnvVar))
	switch strings.ToLower(value) {
	case "", "1", "true", "yes", "y", "on":
		return ""
	}
	var name strings.Builder
	for _, r := range value {
		if name.Len() >= maxAgentNameLength {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune("._-/", r):
			name.WriteRune(r)
		case r == ' ':
			name.WriteRune('-')
		}
	}
	return name.String()
}

// AgentUserAgent is userAgent marked, when [AgentEnvVar] is set, as sent on an AI agent's behalf:
// "cub/v1.2.3 (agent)", or "cub/v1.2.3 (agent: claude-code)" when the variable names the agent.
// The server records the User-Agent on the Revisions, ReviewComments and AuditEvents a request
// makes, so the mark is a lasting record of which changes an agent made. The agent declares
// itself, so the mark informs; it does not authenticate. A userAgent already marked is returned
// as it is.
func AgentUserAgent(userAgent string) string {
	if !IsAgent() || strings.Contains(userAgent, "(agent") {
		return userAgent
	}
	mark := "(agent)"
	if name := AgentName(); name != "" {
		mark = "(agent: " + name + ")"
	}
	if userAgent == "" {
		return mark
	}
	return userAgent + " " + mark
}

// AgentMark is the mark [AgentUserAgent] put in a recorded User-Agent, such as "(agent)" or
// "(agent: claude-code)", or "" when the User-Agent has none: a person, or a tool that does not
// mark agents, sent the request.
func AgentMark(userAgent string) string {
	start := strings.Index(userAgent, "(agent")
	if start < 0 {
		return ""
	}
	end := strings.IndexByte(userAgent[start:], ')')
	if end < 0 {
		return ""
	}
	mark := userAgent[start : start+end+1]
	if mark != "(agent)" && !strings.HasPrefix(mark, "(agent: ") {
		return ""
	}
	return mark
}
