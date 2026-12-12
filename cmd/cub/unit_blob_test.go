// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"strings"
	"testing"
)

func TestEvalYQOnConfig(t *testing.T) {
	data := "apiVersion: v1\nkind: Service\nmetadata:\n  name: web\n---\napiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\nspec:\n  replicas: 3\n"
	got, err := evalYQOnConfig(data, `select(.kind == "Deployment") | .spec.replicas`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != "3" {
		t.Errorf("got %q, want 3", got)
	}
}

func TestYQToolchainsWhere(t *testing.T) {
	want := "ToolchainType IN ('Kubernetes/YAML', 'AppConfig/YAML', 'ConfigHub/YAML')"
	if got := yqToolchainsWhere(); got != want {
		t.Errorf("yqToolchainsWhere() = %q, want %q", got, want)
	}
}
