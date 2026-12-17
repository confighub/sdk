// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package k8skit_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/third_party/gaby"
)

// A PrometheusRule's groups are keyed by name, and the rules in a group are deliberately not
// keyed. A rule is named by alert or by record, and charts repeat both: kube-prometheus-stack has
// the same alert at warning and at critical severity, and the same recorded series with different
// labels. A merge key that repeats within a list merges the elements that share it, and severity is
// nested under labels, where a merge key cannot reach. The positional alignment an unkeyed list
// gets is what keeps a variant's edits on the rules it made them to.

type promRule struct {
	alert, severity, expr, forDuration, summary string
}

func promRuleDoc(groups ...[]promRule) []byte {
	var b strings.Builder
	b.WriteString("apiVersion: monitoring.coreos.com/v1\nkind: PrometheusRule\nmetadata:\n  name: etcd\n  namespace: monitoring\nspec:\n  groups:\n")
	for i, rules := range groups {
		fmt.Fprintf(&b, "  - name: group%d\n    rules:\n", i)
		for _, r := range rules {
			fmt.Fprintf(&b, "    - alert: %s\n      annotations:\n        summary: %s\n      expr: %s\n      for: %s\n      labels:\n        severity: %s\n",
				r.alert, r.summary, r.expr, r.forDuration, r.severity)
		}
	}
	return []byte(b.String())
}

// Shaped like the chart's etcd group: two alerts each appear at two severities.
func chartRules() []promRule {
	return []promRule{
		{"etcdMembersDown", "critical", "members_down > 0", "10m", "members down"},
		{"etcdGRPCFailed", "warning", "grpc_failed > 1", "10m", "grpc failing"},
		{"etcdGRPCFailed", "critical", "grpc_failed > 5", "5m", "grpc failing"},
		{"etcdFsyncSlow", "warning", "fsync > 0.5", "10m", "fsync slow"},
		{"etcdFsyncSlow", "critical", "fsync > 1", "10m", "fsync slow"},
	}
}

// The variant raises the threshold of both critical alerts that share a name with a warning.
func withVariantThresholds(rules []promRule) []promRule {
	out := append([]promRule(nil), rules...)
	for i := range out {
		if out[i].severity != "critical" {
			continue
		}
		switch out[i].alert {
		case "etcdGRPCFailed":
			out[i].expr = "grpc_failed > 10"
		case "etcdFsyncSlow":
			out[i].expr = "fsync > 2"
		}
	}
	return out
}

func otherGroup() []promRule {
	return []promRule{{"Down", "critical", "up == 0", "5m", "target down"}}
}

func TestPrometheusRuleMergeKeepsAVariantsRuleEdits(t *testing.T) {
	newRule := promRule{"etcdNoLeader", "critical", "has_leader == 0", "1m", "no leader"}
	cases := []struct {
		name    string
		upgrade func([]promRule) []promRule
		// newGroupFirst puts a new group ahead of the edited one in the upgrade.
		newGroupFirst bool
	}{
		{name: "a rule inserted ahead and another edited", upgrade: func(r []promRule) []promRule {
			r = append([]promRule{newRule}, r...)
			r[4].forDuration = "15m"
			return r
		}},
		{name: "both rules of a repeated name edited", upgrade: func(r []promRule) []promRule {
			r[1].summary = "gRPC failing (warning)"
			r[2].summary = "gRPC failing (critical)"
			return r
		}},
		{name: "the first rule removed", upgrade: func(r []promRule) []promRule { return r[1:] }},
		{name: "one rule of a repeated name removed", upgrade: func(r []promRule) []promRule {
			return append(r[:1:1], r[2:]...)
		}},
		{name: "a third rule of a repeated name appended", upgrade: func(r []promRule) []promRule {
			return append(r, promRule{"etcdFsyncSlow", "info", "fsync > 0.25", "30m", "fsync slow"})
		}},
		{name: "a group inserted ahead", newGroupFirst: true, upgrade: func(r []promRule) []promRule { return r }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			upgraded := c.upgrade(chartRules())
			original := promRuleDoc(otherGroup(), chartRules())
			target := promRuleDoc(otherGroup(), withVariantThresholds(chartRules()))
			modified := promRuleDoc(otherGroup(), upgraded)
			want := promRuleDoc(otherGroup(), withVariantThresholds(upgraded))
			if c.newGroupFirst {
				// Groups are matched by name, so the variant's edits stay with their group
				// when every group after the new one moves down a place.
				modified, want = withGroupFirst(modified), withGroupFirst(want)
			}

			result, _, err := yamlkit.DiffPatch(original, modified, target, k8skit.NewK8sResourceProvider())
			require.NoError(t, err)
			assert.YAMLEq(t, string(want), string(result))
		})
	}
}

// The alignment preserves order, so two rules that trade places cannot both be paired: the new
// order is not carried to the variant. Neither rule's contents are disturbed, though, and the
// variant's thresholds stay on the critical rules.
func TestPrometheusRuleMergeOfSwappedRulesKeepsEachRulesContents(t *testing.T) {
	swapped := chartRules()
	swapped[1], swapped[2] = swapped[2], swapped[1]
	original := promRuleDoc(otherGroup(), chartRules())
	target := promRuleDoc(otherGroup(), withVariantThresholds(chartRules()))
	modified := promRuleDoc(otherGroup(), swapped)

	result, _, err := yamlkit.DiffPatch(original, modified, target, k8skit.NewK8sResourceProvider())
	require.NoError(t, err)
	assert.ElementsMatch(t, rulesOf(t, promRuleDoc(otherGroup(), withVariantThresholds(swapped))), rulesOf(t, result))
}

func withGroupFirst(doc []byte) []byte {
	return []byte(strings.Replace(string(doc), "  groups:\n",
		"  groups:\n  - name: new\n    rules:\n    - record: r\n      expr: vector(1)\n", 1))
}

// rulesOf returns the rules of the second group, each as its YAML text.
func rulesOf(t *testing.T, data []byte) []string {
	t.Helper()
	parsed, err := gaby.ParseAll(data)
	require.NoError(t, err)
	require.Len(t, parsed, 1)
	rules := parsed[0].Path("spec.groups.1.rules").Children()
	out := make([]string, 0, len(rules))
	for _, rule := range rules {
		out = append(out, rule.String())
	}
	return out
}

// Groups trading places is what the merge key on groups is for. Without it they are aligned by
// position and content, which preserves order, so one of the two would be read as removed and
// added again, and the variant's edits in it replaced by the chart's.
func TestPrometheusRuleMergeOfSwappedGroupsKeepsAVariantsRuleEdits(t *testing.T) {
	// The variant edits a rule in each group, since alignment would keep one of the two.
	editedOther := otherGroup()
	editedOther[0].forDuration = "15m"
	original := promRuleDoc(otherGroup(), chartRules())
	target := promRuleDoc(editedOther, withVariantThresholds(chartRules()))
	modified := swapGroups(promRuleDoc(otherGroup(), chartRules()))
	want := swapGroups(promRuleDoc(editedOther, withVariantThresholds(chartRules())))

	result, _, err := yamlkit.DiffPatch(original, modified, target, k8skit.NewK8sResourceProvider())
	require.NoError(t, err)
	assert.YAMLEq(t, string(want), string(result))
}

// swapGroups puts the second group of a document from promRuleDoc first.
func swapGroups(doc []byte) []byte {
	head, groups, _ := strings.Cut(string(doc), "  groups:\n")
	first, second, _ := strings.Cut(strings.TrimPrefix(groups, "  - name: group0\n"), "  - name: group1\n")
	return []byte(head + "  groups:\n  - name: group1\n" + second + "  - name: group0\n" + first)
}

// A Prometheus's spec is a pod spec, so its containers are matched by name. These containers are
// patches the operator merges into the ones it generates, and a chart that reorders them must not
// move a variant's edits onto the wrong one.
func TestPrometheusMergeOfSwappedContainersKeepsAVariantsEdits(t *testing.T) {
	doc := func(first, second string) []byte {
		return []byte("apiVersion: monitoring.coreos.com/v1\nkind: Prometheus\nmetadata:\n  name: k8s\n  namespace: monitoring\nspec:\n  containers:\n" + first + second)
	}
	container := func(name, cpu string) string {
		return fmt.Sprintf("  - name: %s\n    resources:\n      limits:\n        cpu: %s\n", name, cpu)
	}
	original := doc(container("prometheus", "1"), container("config-reloader", "100m"))
	target := doc(container("prometheus", "2"), container("config-reloader", "200m"))
	modified := doc(container("config-reloader", "100m"), container("prometheus", "1"))
	want := doc(container("config-reloader", "200m"), container("prometheus", "2"))

	result, _, err := yamlkit.DiffPatch(original, modified, target, k8skit.NewK8sResourceProvider())
	require.NoError(t, err)
	assert.YAMLEq(t, string(want), string(result))
}
