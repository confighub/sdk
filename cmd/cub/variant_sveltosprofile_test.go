// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"reflect"
	"testing"

	"sigs.k8s.io/yaml"
)

// A delete sets only stopMatchingBehavior, and only when the ClusterProfile has
// another, the default included.
func TestWithSveltosStopMatchingBehavior(t *testing.T) {
	parse := func(data string) map[string]any {
		t.Helper()
		var obj map[string]any
		if err := yaml.UnmarshalStrict([]byte(data), &obj); err != nil {
			t.Fatalf("parse %q: %v", data, err)
		}
		return obj
	}
	for _, tc := range []struct {
		prune    bool
		behavior string
		changed  bool
	}{
		{prune: false, behavior: sveltosWithdrawPolicies, changed: true},
		{prune: false, behavior: sveltosLeavePolicies, changed: false},
		{prune: true, behavior: sveltosWithdrawPolicies, changed: false},
		{prune: true, behavior: sveltosLeavePolicies, changed: true},
	} {
		manifest := string(clusterSveltosChildProfileManifest("orders", "oci://172.18.0.1:9092/space/orders", "1m0s", true, tc.prune))
		edited, changed, err := withSveltosStopMatchingBehavior(manifest, tc.behavior)
		if err != nil || changed != tc.changed {
			t.Errorf("prune=%v to %s: changed %v, err %v, want changed %v", tc.prune, tc.behavior, changed, err, tc.changed)
			continue
		}
		want := parse(manifest)
		if tc.changed {
			want["spec"].(map[string]any)["stopMatchingBehavior"] = tc.behavior
		}
		if got := parse(edited); !reflect.DeepEqual(got, want) {
			t.Errorf("prune=%v to %s: edited to %v, want %v", tc.prune, tc.behavior, got, want)
		}
		if again, changed, err := withSveltosStopMatchingBehavior(edited, tc.behavior); err != nil || changed || again != edited {
			t.Errorf("prune=%v to %s, second pass: changed %v, err %v, want no change", tc.prune, tc.behavior, changed, err)
		}
	}
}
