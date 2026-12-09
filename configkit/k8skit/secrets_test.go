// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package k8skit

import "testing"

func TestSecretHoldsValues(t *testing.T) {
	for _, tc := range []struct {
		name, doc string
		want      bool
	}{
		{"no data", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: tls\n", false},
		{"empty maps", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: tls\ndata: {}\nstringData: {}\n", false},
		{"null data", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: tls\ndata:\n", false},
		{"service account token", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: token\n  annotations:\n    kubernetes.io/service-account.name: app\ntype: kubernetes.io/service-account-token\n", false},
		{"data", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\ndata:\n  password: cGFzc3dvcmQ=\n", true},
		{"empty value", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\ndata:\n  password: \"\"\n", true},
		{"stringData", "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\nstringData:\n  password: hunter2\n", true},
		{"ConfigMap with data", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: settings\ndata:\n  password: hunter2\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SecretHoldsValues([]byte(tc.doc))
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("SecretHoldsValues = %v, want %v", got, tc.want)
			}
		})
	}
	if _, err := SecretHoldsValues([]byte("kind: [")); err == nil {
		t.Error("want an error for a document that does not parse")
	}
}
