// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package k8skit_test

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
)

// A corpus of three-way merges, organized by the structure that makes each one hard, and a
// set of properties checked over every case in it.
//
// Coverage is driven by what teams actually vary between an upstream and a downstream
// variant — the things people patch with Kustomize and conditionalize or parameterize in
// Helm charts — because those are exactly the paths a merge has to get right: images,
// replicas, env vars, resource limits, probes, sidecars, node selectors, annotations,
// optional blocks that exist in one environment and not another, and the unkeyed lists
// (args, tolerations, RBAC rules, ingress paths) that have no identity to merge on.
//
// Each case states the values it cares about; the properties in checkMergeProperties are
// checked for every case whether it states them or not, and are where a regression in a
// path nobody thought to assert on shows up.

// ---------------------------------------------------------------------------
// Case definition
// ---------------------------------------------------------------------------

// absent is the wanted "value" for a path that must not exist in the merged result.
const absent = "\x00absent"

type mergeCase struct {
	name string
	// base is the shared ancestor. upstream and downstream are each an edit of it.
	base, upstream, downstream string
	// want maps a path to the value expected in the merged result when subtraction is
	// off — the default merge, in which the upstream change wins on a path both sides
	// changed. Paths are resolved against the merged document, so array indices are
	// positions in the result.
	want map[string]string
	// wantSubtracted overrides individual want entries for the run with subtraction on,
	// in which the downstream's difference from the base wins instead. Paths not
	// mentioned are expected to be unchanged from want.
	wantSubtracted map[string]string
	// wantConflicts are the conflict reasons the merge must report, for the run with
	// subtraction off. Order-insensitive; reasons not listed are not checked.
	wantConflicts []api.ConflictReason
	// wantConflictsSubtracted is the same for the run with subtraction on, which is
	// where Subtracted and DeleteShadowed can arise at all — both are products of
	// comparing the patch with the target's own diff.
	wantConflictsSubtracted []api.ConflictReason
}

// ---------------------------------------------------------------------------
// Document builders
// ---------------------------------------------------------------------------

// dep renders a Deployment from its varying parts, so a case can be written as the small
// difference between a base and an edit of it. Empty fields are omitted.
type dep struct {
	Replicas int
	// Meta is extra metadata YAML, indented 2 spaces.
	Meta string
	// SpecExtra is extra Deployment-spec YAML, indented 2 spaces.
	SpecExtra string
	// PodExtra is extra pod-spec YAML, indented 6 spaces.
	PodExtra string
	// InitContainers and Containers are list YAML, indented 6 spaces.
	InitContainers string
	Containers     string
}

func (d dep) String() string {
	var b strings.Builder
	b.WriteString("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: ns\n")
	b.WriteString(d.Meta)
	fmt.Fprintf(&b, "spec:\n  replicas: %d\n", d.Replicas)
	b.WriteString(d.SpecExtra)
	b.WriteString("  selector:\n    matchLabels:\n      app: web\n  template:\n    metadata:\n      labels:\n        app: web\n    spec:\n")
	b.WriteString(d.PodExtra)
	if d.InitContainers != "" {
		b.WriteString("      initContainers:\n")
		b.WriteString(d.InitContainers)
	}
	b.WriteString("      containers:\n")
	b.WriteString(d.Containers)
	return b.String()
}

// oneContainer is the default containers list: a single container named app.
const oneContainer = `      - name: app
        image: nginx:1.19
        ports:
        - containerPort: 8080
          protocol: TCP
        env:
        - name: LOG_LEVEL
          value: info
        - name: REGION
          value: us-east
`

func baseDep() dep {
	return dep{Replicas: 2, Containers: oneContainer}
}

// ---------------------------------------------------------------------------
// The corpus
// ---------------------------------------------------------------------------

func TestMergeCorpusKeyedArrays(t *testing.T) {
	runMergeCases(t, []mergeCase{
		{
			// The bread-and-butter promotion: upstream bumps the image, downstream
			// runs a different replica count. Neither may disturb the other.
			name: "image bump with downstream replicas",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "nginx:1.19", "nginx:1.21", 1)
				return d.String()
			}(),
			downstream: func() string { d := baseDep(); d.Replicas = 5; return d.String() }(),
			want: map[string]string{
				"spec.replicas":                         "5",
				"spec.template.spec.containers.0.image": "nginx:1.21",
			},
		},
		{
			// Sidecar injection upstream, container customized downstream.
			name: "sidecar added upstream",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "      - name: sidecar\n        image: envoy:1.28\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "value: us-east", "value: eu-west", 1)
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.1.name":        "sidecar",
				"spec.template.spec.containers.0.env.1.value": "eu-west",
				"spec.template.spec.containers.0.image":       "nginx:1.19",
			},
		},
		{
			// An env var added on each side of the same container. Merge keys mean
			// both land; without them one would clobber the other.
			name: "env var added on both sides",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "" // container list edited below
				d.Containers = strings.Replace(oneContainer,
					"        - name: REGION\n          value: us-east\n",
					"        - name: REGION\n          value: us-east\n        - name: FEATURE_X\n          value: \"on\"\n", 1)
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer,
					"        - name: REGION\n          value: us-east\n",
					"        - name: REGION\n          value: us-east\n        - name: DEBUG\n          value: \"true\"\n", 1)
				return d.String()
			}(),
			// The reorder pass puts the array in the source's order, so the upstream's
			// new element precedes the downstream's own.
			want: map[string]string{
				"spec.template.spec.containers.0.env.2.name": "FEATURE_X",
				"spec.template.spec.containers.0.env.3.name": "DEBUG",
			},
		},
		{
			// Both sides changed the same env var. Upstream wins by default; the
			// downstream override wins when subtraction is enabled.
			name: "same env var changed on both sides",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "value: info", "value: warn", 1)
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "value: info", "value: debug", 1)
				return d.String()
			}(),
			want:           map[string]string{"spec.template.spec.containers.0.env.0.value": "warn"},
			wantSubtracted: map[string]string{"spec.template.spec.containers.0.env.0.value": "debug"},
		},
		{
			// An init container removed upstream while downstream customized a
			// different one. The removal propagates; the customization survives.
			name: "init container removed upstream",
			base: func() string {
				d := baseDep()
				d.InitContainers = "      - name: migrate\n        image: migrate:1.0\n      - name: warm\n        image: warm:1.0\n"
				return d.String()
			}(),
			upstream: func() string {
				d := baseDep()
				d.InitContainers = "      - name: warm\n        image: warm:1.0\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.InitContainers = "      - name: migrate\n        image: migrate:1.0\n      - name: warm\n        image: warm:2.0-custom\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.initContainers.0.name":  "warm",
				"spec.template.spec.initContainers.0.image": "warm:2.0-custom",
				"spec.template.spec.initContainers.1.name":  absent,
			},
		},
		{
			// Two ports share a number and differ only in protocol. Keyed on the
			// number alone they are the same element, so an upstream change to one
			// lands on whichever the target happens to hold — and a downstream change
			// to the other is lost. The port's identity is the pair.
			name: "same port number, different protocols",
			base: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer,
					"        - containerPort: 8080\n          protocol: TCP\n",
					"        - containerPort: 8080\n          protocol: TCP\n          name: web\n"+
						"        - containerPort: 8080\n          protocol: UDP\n          name: quic\n", 1)
				return d.String()
			}(),
			upstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer,
					"        - containerPort: 8080\n          protocol: TCP\n",
					"        - containerPort: 8080\n          protocol: TCP\n          name: web-v2\n"+
						"        - containerPort: 8080\n          protocol: UDP\n          name: quic\n", 1)
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer,
					"        - containerPort: 8080\n          protocol: TCP\n",
					"        - containerPort: 8080\n          protocol: TCP\n          name: web\n"+
						"        - containerPort: 8080\n          protocol: UDP\n          name: quic-custom\n", 1)
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.0.ports.0.name":     "web-v2",
				"spec.template.spec.containers.0.ports.0.protocol": "TCP",
				"spec.template.spec.containers.0.ports.1.name":     "quic-custom",
				"spec.template.spec.containers.0.ports.1.protocol": "UDP",
			},
		},
		{
			// An env var renamed upstream with its value kept is a rename, however small the
			// element, so the value the downstream gave it follows it to the new name.
			name: "env var renamed upstream, its value changed downstream",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "name: REGION", "name: AWS_REGION", 1)
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "value: us-east", "value: eu-west", 1)
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.0.env.1.name":  "AWS_REGION",
				"spec.template.spec.containers.0.env.1.value": "eu-west",
				"spec.template.spec.containers.0.env.2":       absent,
			},
		},
		{
			// Two env vars with the same value removed and one with that value added: either
			// could be the one renamed, so neither is, and the downstream's change to one of
			// them goes with its removal.
			name: "env vars with the same value removed, one added",
			base: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "value: us-east", "value: info", 1)
				return d.String()
			}(),
			upstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer,
					"        - name: LOG_LEVEL\n          value: info\n        - name: REGION\n          value: us-east\n",
					"        - name: LEVEL\n          value: info\n", 1)
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "value: us-east", "value: debug", 1)
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.0.env.0.name":  "LEVEL",
				"spec.template.spec.containers.0.env.0.value": "info",
				"spec.template.spec.containers.0.env.1":       absent,
			},
			wantConflictsSubtracted: []api.ConflictReason{api.ConflictReasonDeleteShadowed},
		},
		{
			// An element that holds nothing but its merge key has nothing a downstream could have
			// changed, so replacing it is a swap of references, not a rename: a downstream that
			// removed the old secret is given the new one.
			name: "imagePullSecret replaced upstream, the old one removed downstream",
			base: func() string {
				d := baseDep()
				d.PodExtra = "      imagePullSecrets:\n      - name: regcred\n      - name: mirror\n"
				return d.String()
			}(),
			upstream: func() string {
				d := baseDep()
				d.PodExtra = "      imagePullSecrets:\n      - name: regcred-v2\n      - name: mirror\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.PodExtra = "      imagePullSecrets:\n      - name: mirror\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.imagePullSecrets.0.name": "regcred-v2",
				"spec.template.spec.imagePullSecrets.1.name": "mirror",
				"spec.template.spec.imagePullSecrets.2":      absent,
			},
		},
		{
			// A volumeMount's merge key is its mountPath. Moving the mount upstream keeps the
			// field the downstream added to it.
			name: "volumeMount moved upstream, readOnly added downstream",
			base: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        volumeMounts:\n        - name: data\n          mountPath: /data\n"
				return d.String()
			}(),
			upstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        volumeMounts:\n        - name: data\n          mountPath: /var/data\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Containers = oneContainer +
					"        volumeMounts:\n        - name: data\n          mountPath: /data\n          readOnly: true\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.0.volumeMounts.0.mountPath": "/var/data",
				"spec.template.spec.containers.0.volumeMounts.0.readOnly":  "true",
				"spec.template.spec.containers.0.volumeMounts.1":           absent,
			},
		},
		{
			// A port's merge key is its containerPort and protocol. Changing the port upstream
			// keeps the name the downstream gave it.
			name: "containerPort changed upstream, port renamed downstream",
			base: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "          protocol: TCP\n", "          protocol: TCP\n          name: http\n", 1)
				return d.String()
			}(),
			upstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(
					strings.Replace(oneContainer, "          protocol: TCP\n", "          protocol: TCP\n          name: http\n", 1),
					"containerPort: 8080", "containerPort: 9090", 1)
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "          protocol: TCP\n", "          protocol: TCP\n          name: web\n", 1)
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.0.ports.0.containerPort": "9090",
				"spec.template.spec.containers.0.ports.0.name":          "web",
				"spec.template.spec.containers.0.ports.1":               absent,
			},
		},
		{
			// The upstream removes its only volume and mount, so each list is removed whole
			// upstream. Downstream, the lists also hold a volume and mount of its own, which
			// stay: the removal takes the elements the upstream had.
			name: "volume and volumeMount removed upstream beside the downstream's own",
			base: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: cache\n        emptyDir: {}\n"
				d.Containers = oneContainer + "        volumeMounts:\n        - name: cache\n          mountPath: /cache\n"
				return d.String()
			}(),
			upstream: baseDep().String(),
			downstream: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: cache\n        emptyDir: {}\n      - name: secrets\n        secret:\n          secretName: app\n"
				d.Containers = oneContainer + "        volumeMounts:\n        - name: cache\n          mountPath: /cache\n" +
					"        - name: secrets\n          mountPath: /secrets\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.volumes.0.name":                        "secrets",
				"spec.template.spec.volumes.1":                             absent,
				"spec.template.spec.containers.0.volumeMounts.0.mountPath": "/secrets",
				"spec.template.spec.containers.0.volumeMounts.1":           absent,
			},
		},
		{
			// With nothing of the downstream's own in them, the lists go.
			name: "volume and volumeMount removed upstream",
			base: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: cache\n        emptyDir: {}\n"
				d.Containers = oneContainer + "        volumeMounts:\n        - name: cache\n          mountPath: /cache\n"
				return d.String()
			}(),
			upstream:   baseDep().String(),
			downstream: func() string { d := baseDep(); d.Replicas = 4; return d.String() }(),
			want: map[string]string{
				"spec.template.spec.volumes":                   absent,
				"spec.template.spec.containers.0.volumeMounts": absent,
				"spec.replicas":                                "4",
			},
		},
		{
			// An element the downstream changed is still the upstream's to remove; the
			// downstream's own element stays.
			name: "volume the downstream changed, removed upstream with its list",
			base: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: cache\n        emptyDir: {}\n"
				d.Containers = oneContainer + "        volumeMounts:\n        - name: cache\n          mountPath: /cache\n"
				return d.String()
			}(),
			upstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        volumeMounts:\n        - name: cache\n          mountPath: /cache\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: cache\n        emptyDir:\n          sizeLimit: 1Gi\n" +
					"      - name: secrets\n        secret:\n          secretName: app\n"
				d.Containers = oneContainer + "        volumeMounts:\n        - name: cache\n          mountPath: /cache\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.volumes.0.name": "secrets",
				"spec.template.spec.volumes.1":      absent,
			},
			wantConflictsSubtracted: []api.ConflictReason{api.ConflictReasonDeleteShadowed},
		},
		{
			// A map removed upstream keeps the key the downstream added to it.
			name: "annotations removed upstream beside the downstream's own",
			base: func() string {
				d := baseDep()
				d.Meta = "  annotations:\n    owner: platform\n"
				return d.String()
			}(),
			upstream: baseDep().String(),
			downstream: func() string {
				d := baseDep()
				d.Meta = "  annotations:\n    owner: platform\n    team: infra\n"
				return d.String()
			}(),
			want: map[string]string{
				"metadata.annotations.owner": absent,
				"metadata.annotations.team":  "infra",
			},
		},
		{
			// Below a map removed upstream, a map the downstream added to keeps what it added.
			name: "resources removed upstream, requests added downstream",
			base: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        resources:\n          limits:\n            cpu: \"1\"\n"
				return d.String()
			}(),
			upstream: baseDep().String(),
			downstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        resources:\n          limits:\n            cpu: \"1\"\n            memory: 1Gi\n" +
					"          requests:\n            cpu: 500m\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.0.resources.limits.cpu":    absent,
				"spec.template.spec.containers.0.resources.limits.memory": "1Gi",
				"spec.template.spec.containers.0.resources.requests.cpu":  "500m",
			},
		},
		{
			// An empty map the upstream removes held nothing of the upstream's, so what the
			// downstream set in it stays.
			name: "empty resources removed upstream, limits set downstream",
			base: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        resources: {}\n"
				return d.String()
			}(),
			upstream: baseDep().String(),
			downstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        resources:\n          limits:\n            cpu: \"1\"\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.0.resources.limits.cpu": "1",
			},
		},
		{
			// A single element removed upstream goes whole, with the field the downstream added
			// to it: what is left of an element without its merge key is not an element.
			name: "volumeMount removed upstream, readOnly added to it downstream",
			base: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        volumeMounts:\n        - name: cache\n          mountPath: /cache\n" +
					"        - name: data\n          mountPath: /data\n"
				return d.String()
			}(),
			upstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        volumeMounts:\n        - name: data\n          mountPath: /data\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        volumeMounts:\n        - name: cache\n          mountPath: /cache\n          readOnly: true\n" +
					"        - name: data\n          mountPath: /data\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.0.volumeMounts.0.mountPath": "/data",
				"spec.template.spec.containers.0.volumeMounts.1":           absent,
			},
			wantConflictsSubtracted: []api.ConflictReason{api.ConflictReasonDeleteShadowed},
		},
		{
			// A volume and its mount added together upstream.
			name: "volume and volumeMount added upstream",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: cache\n        emptyDir: {}\n"
				d.Containers = oneContainer + "        volumeMounts:\n        - name: cache\n          mountPath: /cache\n"
				return d.String()
			}(),
			downstream: func() string { d := baseDep(); d.Replicas = 4; return d.String() }(),
			want: map[string]string{
				"spec.template.spec.volumes.0.name":                        "cache",
				"spec.template.spec.containers.0.volumeMounts.0.mountPath": "/cache",
				"spec.replicas": "4",
			},
		},
		{
			// Several volumes added upstream where the downstream has none make a list, in the
			// upstream's order, whatever order their paths are applied in.
			name: "volumes added upstream where the downstream has none",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: d\n        emptyDir: {}\n      - name: b\n        emptyDir: {}\n" +
					"      - name: a\n        emptyDir: {}\n      - name: c\n        emptyDir: {}\n"
				return d.String()
			}(),
			downstream: func() string { d := baseDep(); d.Replicas = 4; return d.String() }(),
			want: map[string]string{
				"spec.template.spec.volumes.0.name": "d",
				"spec.template.spec.volumes.1.name": "b",
				"spec.template.spec.volumes.2.name": "a",
				"spec.template.spec.volumes.3.name": "c",
				"spec.template.spec.volumes.4":      absent,
				"spec.replicas":                     "4",
			},
		},
		{
			// A volume and its mount added upstream where the downstream already has its own:
			// each list is new upstream but not downstream, and keeps the downstream's
			// element. The upstream's come first, as they do beside the elements a downstream
			// adds to a list both sides have.
			name: "volume and volumeMount added upstream beside the downstream's own",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: cache\n        emptyDir: {}\n"
				d.Containers = oneContainer + "        volumeMounts:\n        - name: cache\n          mountPath: /cache\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: secrets\n        secret:\n          secretName: app\n"
				d.Containers = oneContainer + "        volumeMounts:\n        - name: secrets\n          mountPath: /secrets\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.volumes.0.name":                        "cache",
				"spec.template.spec.volumes.1.name":                        "secrets",
				"spec.template.spec.volumes.1.secret.secretName":           "app",
				"spec.template.spec.volumes.2":                             absent,
				"spec.template.spec.containers.0.volumeMounts.0.mountPath": "/cache",
				"spec.template.spec.containers.0.volumeMounts.1.mountPath": "/secrets",
				"spec.template.spec.containers.0.volumeMounts.2":           absent,
			},
		},
		{
			// Two volumes added upstream to a list the downstream started with one of its own
			// keep the upstream's order between them.
			name: "two volumes added upstream beside the downstream's own",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: zeta\n        emptyDir: {}\n      - name: alpha\n        emptyDir: {}\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: secrets\n        secret:\n          secretName: app\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.volumes.0.name": "zeta",
				"spec.template.spec.volumes.1.name": "alpha",
				"spec.template.spec.volumes.2.name": "secrets",
				"spec.template.spec.volumes.3":      absent,
			},
		},
		{
			// The same volume added on both sides is there once.
			name: "the same volume added on both sides",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: cache\n        emptyDir: {}\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.PodExtra = "      volumes:\n      - name: cache\n        emptyDir: {}\n      - name: secrets\n        secret:\n          secretName: app\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.volumes.0.name": "cache",
				"spec.template.spec.volumes.1.name": "secrets",
				"spec.template.spec.volumes.2":      absent,
			},
		},
	})
}

func TestMergeCorpusUnkeyedArrays(t *testing.T) {
	runMergeCases(t, []mergeCase{
		{
			// args has no merge key: elements are identified positionally, which is
			// why inserting one in the middle used to renumber every downstream
			// customization after it.
			name: "arg inserted in the middle",
			base: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        args:\n        - --a\n        - --b\n        - --c\n"
				return d.String()
			}(),
			upstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        args:\n        - --a\n        - --new\n        - --b\n        - --c\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        args:\n        - --a\n        - --b=custom\n        - --c\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.0.args.0": "--a",
				"spec.template.spec.containers.0.args.1": "--new",
				"spec.template.spec.containers.0.args.2": "--b=custom",
				"spec.template.spec.containers.0.args.3": "--c",
			},
			// Subtraction leaves the insertion alone. It compares the patch and the
			// downstream diff path by path, and before anchors both the insertion and
			// the downstream's edit to a different element were "args.1", so the one was
			// taken for the other and the insertion was subtracted away. The anchors
			// name the two elements by their content, so they no longer collide.
		},
		{
			name: "toleration removed upstream",
			base: func() string {
				d := baseDep()
				d.PodExtra = "      tolerations:\n      - key: spot\n        effect: NoSchedule\n      - key: gpu\n        effect: NoSchedule\n"
				return d.String()
			}(),
			upstream: func() string {
				d := baseDep()
				d.PodExtra = "      tolerations:\n      - key: gpu\n        effect: NoSchedule\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.PodExtra = "      tolerations:\n      - key: spot\n        effect: NoSchedule\n      - key: gpu\n        effect: NoExecute\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.tolerations.0.key":    "gpu",
				"spec.template.spec.tolerations.0.effect": "NoExecute",
				"spec.template.spec.tolerations.1.key":    absent,
			},
		},
		{
			// RBAC rules are an unkeyed list of maps whose elements contain lists.
			name: "rbac rule appended upstream, verbs customized downstream",
			base: `apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: app
  namespace: ns
rules:
- apiGroups: [""]
  resources: ["configmaps"]
  verbs: ["get", "list"]
`,
			upstream: `apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: app
  namespace: ns
rules:
- apiGroups: [""]
  resources: ["configmaps"]
  verbs: ["get", "list"]
- apiGroups: [""]
  resources: ["secrets"]
  verbs: ["get"]
`,
			downstream: `apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: app
  namespace: ns
rules:
- apiGroups: [""]
  resources: ["configmaps"]
  verbs: ["get", "list", "watch"]
`,
			want: map[string]string{
				"rules.0.verbs.2":     "watch",
				"rules.1.resources.0": "secrets",
			},
		},
	})
}

// TestMergeCorpusCustomResources covers a CRD whose spec holds an unkeyed array of maps.
// The resource provider declares no merge key for it — it cannot, since it knows nothing
// about the type — so the elements are matched by alignment and named by anchor. This is
// the shape that started the work: a Traefik IngressRoute with two routes, both customized
// downstream, whose first route is dropped upstream.
// TestMergeCorpusCommandLineArgs covers the most common unkeyed array in a Kubernetes
// workload: a container's args. The list in test-data/traefik-deployment.yaml is the shape
// these are drawn from — twenty-odd pflags-style flags, most with an inline value, a few
// bare.
//
// A flag with an inline value carries its own identity: `--log.level=INFO` and
// `--log.level=DEBUG` are the same flag. That is what lets a merge find the flag a variant
// customized wherever either side has since moved it, instead of writing over whatever now
// occupies its old index. Bare flags, separate flag/value pairs, positional arguments and
// the `--` separator have no such identity and fall back to position, which is what a
// textual patch does too.
func TestMergeCorpusCommandLineArgs(t *testing.T) {
	// Drawn from test-data/traefik-deployment.yaml.
	traefikArgs := []string{
		"--entryPoints.metrics.address=:9100/tcp",
		"--entryPoints.web.address=:8000/tcp",
		"--entryPoints.websecure.address=:8443/tcp",
		"--api.dashboard=true",
		"--ping=true",
		"--providers.kubernetescrd",
		"--providers.kubernetesingress",
		"--log.level=INFO",
		"--accesslog=true",
		"--accesslog.format=json",
	}
	withArgs := func(args ...string) string {
		var b strings.Builder
		b.WriteString("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: traefik\n  namespace: ns\nspec:\n  template:\n    spec:\n      containers:\n      - name: traefik\n        image: traefik:v3.3\n        args:\n")
		for _, arg := range args {
			fmt.Fprintf(&b, "        - %q\n", arg)
		}
		return b.String()
	}
	replaceArg := func(args []string, old, replacement string) []string {
		out := append([]string(nil), args...)
		for i, arg := range out {
			if arg == old {
				out[i] = replacement
			}
		}
		return out
	}
	removeArg := func(args []string, drop string) []string {
		out := []string{}
		for _, arg := range args {
			if arg != drop {
				out = append(out, arg)
			}
		}
		return out
	}
	insertArgAt := func(args []string, index int, arg string) []string {
		out := append([]string(nil), args[:index]...)
		out = append(out, arg)
		return append(out, args[index:]...)
	}
	argPath := func(index int) string {
		return fmt.Sprintf("spec.template.spec.containers.0.args.%d", index)
	}

	runMergeCases(t, []mergeCase{
		{
			// The everyday case: each side tuned a different flag.
			name:       "each side changed a different flag",
			base:       withArgs(traefikArgs...),
			upstream:   withArgs(replaceArg(traefikArgs, "--log.level=INFO", "--log.level=DEBUG")...),
			downstream: withArgs(replaceArg(traefikArgs, "--api.dashboard=true", "--api.dashboard=false")...),
			want: map[string]string{
				argPath(3): "--api.dashboard=false",
				argPath(7): "--log.level=DEBUG",
			},
		},
		{
			// Both sides changed the same flag. The upstream wins by default; the
			// downstream's own value wins when subtraction is on.
			name:           "both sides changed the same flag",
			base:           withArgs(traefikArgs...),
			upstream:       withArgs(replaceArg(traefikArgs, "--log.level=INFO", "--log.level=DEBUG")...),
			downstream:     withArgs(replaceArg(traefikArgs, "--log.level=INFO", "--log.level=WARN")...),
			want:           map[string]string{argPath(7): "--log.level=DEBUG"},
			wantSubtracted: map[string]string{argPath(7): "--log.level=WARN"},
		},
		{
			// A flag added upstream, ahead of one the downstream customized.
			name:       "flag added upstream ahead of a customized one",
			base:       withArgs(traefikArgs...),
			upstream:   withArgs(insertArgAt(traefikArgs, 3, "--metrics.prometheus=true")...),
			downstream: withArgs(replaceArg(traefikArgs, "--log.level=INFO", "--log.level=WARN")...),
			want: map[string]string{
				argPath(3): "--metrics.prometheus=true",
				argPath(8): "--log.level=WARN",
			},
		},
		{
			// A flag removed upstream, ahead of one the downstream customized.
			name:       "flag removed upstream ahead of a customized one",
			base:       withArgs(traefikArgs...),
			upstream:   withArgs(removeArg(traefikArgs, "--ping=true")...),
			downstream: withArgs(replaceArg(traefikArgs, "--log.level=INFO", "--log.level=WARN")...),
			want: map[string]string{
				argPath(4):                    "--providers.kubernetescrd",
				argPath(6):                    "--log.level=WARN",
				argPath(len(traefikArgs) - 1): absent,
			},
		},
		{
			// The case an anchor alone cannot reach: the downstream changed a flag's
			// value *and* moved it. No digest matches it any more, and the index it
			// used to occupy now holds something else — which is how an upstream change
			// to that flag used to overwrite an unrelated one and lose it. The flag name
			// is what finds it.
			name:       "downstream changed a flag's value and moved it",
			base:       withArgs(traefikArgs...),
			upstream:   withArgs(replaceArg(traefikArgs, "--log.level=INFO", "--log.level=DEBUG")...),
			downstream: withArgs(append([]string{"--log.level=WARN"}, removeArg(traefikArgs, "--log.level=INFO")...)...),
			want: map[string]string{
				argPath(0): "--log.level=DEBUG",
				argPath(1): "--entryPoints.metrics.address=:9100/tcp",
				argPath(8): "--accesslog=true",
				argPath(9): "--accesslog.format=json",
			},
			// With subtraction the downstream's own value for that flag wins, and the
			// identity is what makes the two sides agree they are talking about it.
			wantSubtracted: map[string]string{argPath(0): "--log.level=WARN"},
		},
		{
			// Bare flags have no inline value to separate a name from, so they are
			// identified by their content like any other scalar.
			name:       "bare flag removed upstream",
			base:       withArgs(traefikArgs...),
			upstream:   withArgs(removeArg(traefikArgs, "--providers.kubernetesingress")...),
			downstream: withArgs(replaceArg(traefikArgs, "--accesslog.format=json", "--accesslog.format=common")...),
			want: map[string]string{
				argPath(5): "--providers.kubernetescrd",
				argPath(6): "--log.level=INFO",
				argPath(8): "--accesslog.format=common",
			},
		},
		{
			// A flag and its value as separate elements, which is the harder shape: the
			// value is an element of its own with nothing to identify it but its
			// position after the flag. Position is what a textual patch uses too.
			name:       "separate flag and value, upstream changes the value",
			base:       withArgs("--provider", "kubernetes", "--log-level", "info", "--port", "8080"),
			upstream:   withArgs("--provider", "kubernetes", "--log-level", "debug", "--port", "8080"),
			downstream: withArgs("--provider", "kubernetes", "--log-level", "info", "--port", "9090"),
			want: map[string]string{
				argPath(3): "debug",
				argPath(5): "9090",
			},
		},
		{
			// A flag/value pair inserted upstream, while the downstream changed a later
			// value.
			name:       "separate flag and value, upstream inserts a pair",
			base:       withArgs("--provider", "kubernetes", "--log-level", "info", "--port", "8080"),
			upstream:   withArgs("--provider", "kubernetes", "--verbose", "true", "--log-level", "info", "--port", "8080"),
			downstream: withArgs("--provider", "kubernetes", "--log-level", "warn", "--port", "8080"),
			want: map[string]string{
				argPath(2): "--verbose",
				argPath(3): "true",
				argPath(5): "warn",
			},
		},
		{
			// A flag an application accepts more than once — helm's --set, kubectl's
			// --from-file — repeated in the inline-value form. The name is a type here
			// rather than a name, so no occurrence identifies itself and every case
			// below turns on position, as a textual patch would.
			//
			// This one rewrites the pairs into the separate-token form, which is the
			// change that must produce as many "--set" elements as it names: two
			// insertions of the same token, one of them at an index an update in the
			// same patch just wrote.
			name:       "repeated flag rewritten into separate tokens",
			base:       withArgs("--set=a=1", "--set=b=2"),
			upstream:   withArgs("--set", "a=1", "--set", "b=2"),
			downstream: withArgs("--set=a=1", "--set=b=2"),
			want: map[string]string{
				argPath(0): "--set",
				argPath(1): "a=1",
				argPath(2): "--set",
				argPath(3): "b=2",
				argPath(4): absent,
			},
		},
		{
			// The separate-token form throughout, with each side tuning a different
			// occurrence's value.
			name:       "repeated flag in separate tokens, each side changed a value",
			base:       withArgs("--set", "a=1", "--set", "b=2"),
			upstream:   withArgs("--set", "a=5", "--set", "b=2"),
			downstream: withArgs("--set", "a=1", "--set", "b=7"),
			want: map[string]string{
				argPath(0): "--set",
				argPath(1): "a=5",
				argPath(2): "--set",
				argPath(3): "b=7",
				argPath(4): absent,
			},
		},
		{
			// An upstream append in the separate-token form: the flag token it adds
			// already appears in the array, and the insertion belongs where the patch
			// put it rather than beside the copy that was already there.
			name:       "repeated flag, upstream appends another pair",
			base:       withArgs("--set", "a=1"),
			upstream:   withArgs("--set", "a=1", "--set", "b=2"),
			downstream: withArgs("--set", "a=1"),
			want: map[string]string{
				argPath(0): "--set",
				argPath(1): "a=1",
				argPath(2): "--set",
				argPath(3): "b=2",
				argPath(4): absent,
			},
		},
		{
			// Each side added an occurrence of its own. Both are additions, so both
			// survive: nothing here asks the merge to decide that two elements are the
			// same one.
			name:       "each side added an occurrence of a repeated flag",
			base:       withArgs("--log.level=INFO", "--set=a=1"),
			upstream:   withArgs("--log.level=INFO", "--set=a=1", "--set=b=2"),
			downstream: withArgs("--log.level=INFO", "--set=a=1", "--set=c=3"),
			want: map[string]string{
				argPath(1): "--set=a=1",
				argPath(2): "--set=b=2",
				argPath(3): "--set=c=3",
				argPath(4): absent,
			},
		},
		{
			// The downstream edited one occurrence and dropped an earlier flag, so the
			// upstream's change to the other occurrence has no digest to match and a
			// stale index to fall back on. The flag name is the same on both, which is
			// no help: an identity that names two elements names neither, and the
			// merge reports the change rather than writing it over the occurrence that
			// happens to sit at the index.
			name:       "repeated flag, downstream dropped the flag ahead of it",
			base:       withArgs("--log.level=INFO", "--set=a=1", "--set=b=2"),
			upstream:   withArgs("--log.level=INFO", "--set=a=5", "--set=b=2"),
			downstream: withArgs("--set=a=9", "--set=b=2"),
			want: map[string]string{
				argPath(0): "--set=a=9",
				argPath(1): "--set=b=2",
				argPath(2): absent,
			},
			wantConflicts: []api.ConflictReason{api.ConflictReasonUnresolvedPath},
		},
		{
			// The flag is repeated only downstream, which is where an occurrence the
			// upstream has never seen comes from. The upstream's edit of the one
			// occurrence it knows about must not land on the new one.
			name:       "flag repeated only downstream",
			base:       withArgs("--log.level=INFO", "--set=a=1"),
			upstream:   withArgs("--log.level=INFO", "--set=a=2"),
			downstream: withArgs("--log.level=INFO", "--set=b=3", "--set=a=9"),
			want: map[string]string{
				argPath(0): "--log.level=INFO",
				argPath(1): "--set=b=3",
				argPath(2): "--set=a=9",
				argPath(3): absent,
			},
			wantConflicts: []api.ConflictReason{api.ConflictReasonUnresolvedPath},
		},
		{
			// Positional arguments and the `--` separator, none of which carry identity.
			name:       "positional arguments and the -- separator",
			base:       withArgs("serve", "--config", "/etc/app.yaml", "--", "extra1", "extra2"),
			upstream:   withArgs("serve", "--config", "/etc/app.yaml", "--verbose", "--", "extra1", "extra2"),
			downstream: withArgs("serve", "--config", "/etc/custom.yaml", "--", "extra1", "extra2"),
			want: map[string]string{
				argPath(2): "/etc/custom.yaml",
				argPath(3): "--verbose",
				argPath(4): "--",
				argPath(5): "extra1",
			},
		},
	})
}

func TestMergeCorpusCustomResources(t *testing.T) {
	route := func(match, service string, priority int) string {
		return fmt.Sprintf("  - match: %s\n    kind: Rule\n    priority: %d\n    services:\n    - name: %s\n      port: 80\n",
			match, priority, service)
	}
	ingressRoute := func(routes ...string) string {
		return "apiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n  name: web\n  namespace: ns\nspec:\n  entryPoints:\n  - websecure\n  routes:\n" +
			strings.Join(routes, "") + "  tls:\n    certResolver: letsencrypt\n"
	}

	runMergeCases(t, []mergeCase{
		{
			// The reported case. Both routes' match rules differ downstream — host and
			// path expressions are exactly what varies between variants — so no anchor
			// matches and every element falls back to its index. The removal still has
			// to take the route it means and leave the other one alone.
			name:       "route removed upstream, both routes customized downstream",
			base:       ingressRoute(route("Host(`a.example.com`)", "svc-a", 100), route("Host(`b.example.com`)", "svc-b", 50)),
			upstream:   ingressRoute(route("Host(`b.example.com`)", "svc-b", 50)),
			downstream: ingressRoute(route("Host(`a.internal`)", "svc-a", 100), route("Host(`b.internal`)", "svc-b", 50)),
			want: map[string]string{
				"spec.routes.0.match":           "Host(`b.internal`)",
				"spec.routes.0.services.0.name": "svc-b",
				"spec.routes.1.match":           absent,
				"spec.tls.certResolver":         "letsencrypt",
			},
		},
		{
			// A route inserted upstream, in front of one the downstream customized.
			name:       "route inserted upstream ahead of a customized one",
			base:       ingressRoute(route("Host(`a.example.com`)", "svc-a", 100)),
			upstream:   ingressRoute(route("Host(`new.example.com`)", "svc-new", 200), route("Host(`a.example.com`)", "svc-a", 100)),
			downstream: ingressRoute(route("Host(`a.internal`)", "svc-a", 100)),
			want: map[string]string{
				"spec.routes.0.match":           "Host(`new.example.com`)",
				"spec.routes.1.match":           "Host(`a.internal`)",
				"spec.routes.1.services.0.name": "svc-a",
			},
		},
		{
			// A field of one route changed upstream while the downstream customized a
			// different field of the same route. The route is unedited apart from that
			// field on the downstream side, so its anchor still matches.
			name:       "route priority changed upstream, service customized downstream",
			base:       ingressRoute(route("Host(`a.example.com`)", "svc-a", 100), route("Host(`b.example.com`)", "svc-b", 50)),
			upstream:   ingressRoute(route("Host(`a.example.com`)", "svc-a", 100), route("Host(`b.example.com`)", "svc-b", 75)),
			downstream: ingressRoute(route("Host(`a.example.com`)", "svc-a", 100), route("Host(`b.example.com`)", "svc-b-custom", 50)),
			want: map[string]string{
				"spec.routes.1.priority":        "75",
				"spec.routes.1.services.0.name": "svc-b-custom",
			},
		},
	})
}

// TestMergeCorpusPolicyRules covers the unkeyed arrays of maps that policy resources are
// made of, where an element is itself full of arrays: NetworkPolicy ingress rules and
// Ingress paths. Nothing in them is a merge key, so they are matched by alignment.
func TestMergeCorpusPolicyRules(t *testing.T) {
	netpol := func(rules ...string) string {
		return "apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata:\n  name: web\n  namespace: ns\nspec:\n  podSelector:\n    matchLabels:\n      app: web\n  policyTypes:\n  - Ingress\n  ingress:\n" +
			strings.Join(rules, "")
	}
	ingressRule := func(fromApp string, port int) string {
		return fmt.Sprintf("  - from:\n    - podSelector:\n        matchLabels:\n          app: %s\n    ports:\n    - protocol: TCP\n      port: %d\n", fromApp, port)
	}

	ingress := func(paths ...string) string {
		return "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: web\n  namespace: ns\nspec:\n  rules:\n  - host: example.com\n    http:\n      paths:\n" +
			strings.Join(paths, "")
	}
	httpPath := func(path, service string) string {
		return fmt.Sprintf("      - path: %s\n        pathType: Prefix\n        backend:\n          service:\n            name: %s\n            port:\n              number: 80\n", path, service)
	}

	runMergeCases(t, []mergeCase{
		{
			name:       "network policy rule added upstream, port customized downstream",
			base:       netpol(ingressRule("api", 8080)),
			upstream:   netpol(ingressRule("api", 8080), ingressRule("metrics", 9090)),
			downstream: netpol(ingressRule("api", 8443)),
			want: map[string]string{
				"spec.ingress.0.ports.0.port":                       "8443",
				"spec.ingress.1.from.0.podSelector.matchLabels.app": "metrics",
			},
		},
		{
			name:       "network policy rule removed upstream, another customized downstream",
			base:       netpol(ingressRule("api", 8080), ingressRule("metrics", 9090)),
			upstream:   netpol(ingressRule("metrics", 9090)),
			downstream: netpol(ingressRule("api", 8080), ingressRule("metrics", 9443)),
			want: map[string]string{
				"spec.ingress.0.from.0.podSelector.matchLabels.app": "metrics",
				"spec.ingress.0.ports.0.port":                       "9443",
				"spec.ingress.1.from":                               absent,
			},
		},
		{
			name:       "ingress path added upstream, backend customized downstream",
			base:       ingress(httpPath("/", "web")),
			upstream:   ingress(httpPath("/", "web"), httpPath("/api", "api")),
			downstream: ingress(httpPath("/", "web-custom")),
			want: map[string]string{
				"spec.rules.0.http.paths.0.backend.service.name": "web-custom",
				"spec.rules.0.http.paths.1.path":                 "/api",
			},
		},
	})
}

func TestMergeCorpusMaps(t *testing.T) {
	runMergeCases(t, []mergeCase{
		{
			// Annotations merge per key, so an annotation added on each side survives.
			name: "annotation added on both sides",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.Meta = "  annotations:\n    owner: platform\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Meta = "  annotations:\n    cost-center: \"42\"\n"
				return d.String()
			}(),
			want: map[string]string{
				"metadata.annotations.owner":       "platform",
				"metadata.annotations.cost-center": "42",
			},
			// Both keys survive subtraction too. Neither side's annotations existed in
			// the base, and a map that did not exist used to be diffed as one Add of
			// the whole map — so the downstream owned metadata.annotations entire and
			// the upstream's key was subtracted along with it. A map's keys are its
			// identity, so the addition is recorded per key and each side owns only
			// what it added.
		},
		{
			// The config-checksum annotation people put on pod templates changes on
			// every upstream release and must propagate.
			name: "pod template checksum annotation churns upstream",
			base: func() string {
				d := baseDep()
				d.Containers = oneContainer
				return strings.Replace(d.String(), "    metadata:\n      labels:",
					"    metadata:\n      annotations:\n        checksum/config: aaa\n      labels:", 1)
			}(),
			upstream: func() string {
				d := baseDep()
				return strings.Replace(d.String(), "    metadata:\n      labels:",
					"    metadata:\n      annotations:\n        checksum/config: bbb\n      labels:", 1)
			}(),
			downstream: func() string {
				d := baseDep()
				d.Replicas = 3
				return strings.Replace(d.String(), "    metadata:\n      labels:",
					"    metadata:\n      annotations:\n        checksum/config: aaa\n      labels:", 1)
			}(),
			want: map[string]string{
				"spec.template.metadata.annotations.checksum/config": "bbb",
				"spec.replicas": "3",
			},
		},
		{
			// A map created on one side and extended on the other, which is the
			// asymmetric half of the case above: the downstream created the
			// annotations block, and the upstream's later annotation has to land in
			// the map the downstream made rather than be blocked by it.
			name: "annotation added upstream to a map the downstream created",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.Meta = "  annotations:\n    owner: platform\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Meta = "  annotations:\n    cost-center: \"42\"\n"
				d.Replicas = 4
				return d.String()
			}(),
			want: map[string]string{
				"metadata.annotations.owner":       "platform",
				"metadata.annotations.cost-center": "42",
				"spec.replicas":                    "4",
			},
		},
		{
			name: "node selector key added upstream",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.PodExtra = "      nodeSelector:\n        kubernetes.io/os: linux\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.PodExtra = "      nodeSelector:\n        pool: batch\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.nodeSelector.kubernetes~1io/os": "linux",
				"spec.template.spec.nodeSelector.pool":              "batch",
			},
			// Per-key ownership of a created map, as in the annotations case above:
			// each side keeps its own selector key.
		},
	})
}

// TestMergeCorpusCrossCuttingRewrites covers the rewrites a variant applies to every
// resource it owns — a namespace, a set of common labels, a name prefix. They are the
// changes most likely to defeat resource matching, because they alter the very fields the
// match is made on.
func TestMergeCorpusCrossCuttingRewrites(t *testing.T) {
	deployment := func(name, namespace, image string, extraMeta string) string {
		return fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s
  namespace: %s
%sspec:
  replicas: 2
  template:
    spec:
      containers:
      - name: app
        image: %s
`, name, namespace, extraMeta, image)
	}
	service := func(name, namespace string, port int, extraMeta string) string {
		return fmt.Sprintf(`apiVersion: v1
kind: Service
metadata:
  name: %s
  namespace: %s
%sspec:
  ports:
  - port: %d
    protocol: TCP
`, name, namespace, extraMeta, port)
	}
	const commonLabels = "  labels:\n    owner: platform\n    tier: web\n"

	runMergeCases(t, []mergeCase{
		{
			// The downstream moved everything to its own namespace. The resource name
			// carries the namespace as a scope, so the names differ — but matching
			// falls back to the name without the scope, which still agrees.
			name:       "downstream moved the resource to its own namespace",
			base:       deployment("web", "ns", "nginx:1.19", ""),
			upstream:   deployment("web", "ns", "nginx:1.21", ""),
			downstream: deployment("web", "prod", "nginx:1.19", ""),
			want: map[string]string{
				"metadata.namespace":                    "prod",
				"spec.template.spec.containers.0.image": "nginx:1.21",
			},
		},
		{
			// commonLabels, applied to every resource the downstream owns. They are a
			// map the upstream never touches, so they survive, and the upstream's own
			// changes still land on both resources.
			name: "downstream applied common labels to every resource",
			base: deployment("web", "ns", "nginx:1.19", "") + "---\n" +
				service("web", "ns", 80, ""),
			upstream: deployment("web", "ns", "nginx:1.21", "") + "---\n" +
				service("web", "ns", 8080, ""),
			downstream: deployment("web", "ns", "nginx:1.19", commonLabels) + "---\n" +
				service("web", "ns", 80, commonLabels),
			want: map[string]string{
				"metadata.labels.owner":                 "platform",
				"metadata.labels.tier":                  "web",
				"spec.template.spec.containers.0.image": "nginx:1.21",
			},
		},
		{
			// A name prefix, with no accumulated provenance to match on. The patch names
			// a resource this Unit does not have, so nothing lands — and since a
			// resource-level mutation with nowhere to land is reported rather than
			// dropped, the merge says so. TestMergeAcrossADownstreamRename covers the
			// other half, where the Unit's own history carries the old name.
			name:       "downstream renamed the resource, with no history to match on",
			base:       deployment("web", "ns", "nginx:1.19", ""),
			upstream:   deployment("web", "ns", "nginx:1.21", ""),
			downstream: deployment("prod-web", "ns", "nginx:1.19", ""),
			want: map[string]string{
				"metadata.name":                         "prod-web",
				"spec.template.spec.containers.0.image": "nginx:1.19",
			},
			wantConflicts: []api.ConflictReason{api.ConflictReasonUnresolvedPath},
		},
	})
}

// TestMergeAcrossADownstreamRename covers the rename that a variant actually performs: one
// recorded in the Unit's own accumulated mutations. Matching a patch to a target resource
// tries the name, then the name without its scope, then the aliases the target's
// MutationSources carry — which is where a renamed resource's previous name lives. Without
// that history the patch has nothing to match on and the change is withheld and reported
// (see the corpus case above); with it, the merge lands on the renamed resource.
func TestMergeAcrossADownstreamRename(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	deployment := func(name, image string) string {
		return fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s
  namespace: ns
spec:
  replicas: 2
  template:
    spec:
      containers:
      - name: app
        image: %s
`, name, image)
	}
	base := deployment("web", "nginx:1.19")
	upstream := deployment("web", "nginx:1.21")
	downstream := deployment("prod-web", "nginx:1.19")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	// The downstream's diff from the base is what its MutationSources hold, and a rename
	// records both names as aliases.
	protection, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
	require.NoError(t, err)
	require.Len(t, protection, 1)
	assert.Contains(t, protection[0].AliasesWithoutScopes, api.ResourceName("web"),
		"the previous name is what a later merge matches on")

	merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), protection, patch, nil, provider, nil)
	require.NoError(t, err)

	assert.Equal(t, "prod-web", merged[0].Path("metadata.name").Data(),
		"the downstream keeps its own name")
	assert.Equal(t, "nginx:1.21", merged[0].Path("spec.template.spec.containers.0.image").Data(),
		"and still receives the upstream change")
	assert.Empty(t, conflicts)
}

func TestMergeCorpusOptionalBlocks(t *testing.T) {
	runMergeCases(t, []mergeCase{
		{
			// The Helm "resources: {}" story: the block exists in prod and not in dev,
			// and upstream starts setting it.
			name: "resources block added upstream",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        resources:\n          limits:\n            cpu: \"1\"\n            memory: 512Mi\n"
				return d.String()
			}(),
			downstream: func() string { d := baseDep(); d.Replicas = 3; return d.String() }(),
			want: map[string]string{
				"spec.template.spec.containers.0.resources.limits.cpu": "1",
				"spec.replicas": "3",
			},
		},
		{
			// Upstream removes a block the downstream customized inside. The removal
			// still applies — the parent is gone, so the downstream's edits have
			// nowhere to live — and the merge reports what it displaced.
			name: "resources block removed upstream after downstream customized it",
			base: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        resources:\n          limits:\n            cpu: \"1\"\n            memory: 512Mi\n"
				return d.String()
			}(),
			upstream: baseDep().String(),
			downstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        resources:\n          limits:\n            cpu: \"4\"\n            memory: 512Mi\n"
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.0.resources": absent,
			},
			// The removal wins even with subtraction on: the parent is gone, so the
			// downstream's edit inside it has nowhere to live. What subtraction adds is
			// the report — DeleteShadowed names each displaced target mutation — which
			// is only computable when the target's diff is supplied.
			wantConflictsSubtracted: []api.ConflictReason{api.ConflictReasonDeleteShadowed},
		},
		{
			name: "probes added upstream",
			base: baseDep().String(),
			upstream: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        readinessProbe:\n          httpGet:\n            path: /healthz\n            port: 8080\n          periodSeconds: 10\n"
				return d.String()
			}(),
			downstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "nginx:1.19", "nginx:1.19-custom", 1)
				return d.String()
			}(),
			want: map[string]string{
				"spec.template.spec.containers.0.readinessProbe.httpGet.path": "/healthz",
				"spec.template.spec.containers.0.image":                       "nginx:1.19-custom",
			},
		},
	})
}

// TestMergeCorpusFilledEmptyContainers covers a map or list the upstream fills where the base had
// it empty or null: the Helm "annotations: {}" and "tolerations: []" placeholders, which a chart
// renders whether or not it sets anything. The downstream removed the field, kept it, or filled it
// itself, and each side also made an unrelated change that has to land whatever happens to the
// field.
func TestMergeCorpusFilledEmptyContainers(t *testing.T) {
	const imageBump = "nginx:1.21"
	withMeta := func(meta string, upstream bool) string {
		d := baseDep()
		d.Meta = meta
		if upstream {
			d.Containers = strings.Replace(oneContainer, "nginx:1.19", imageBump, 1)
		}
		return d.String()
	}
	downstreamWithMeta := func(meta string) string {
		d := baseDep()
		d.Meta = meta
		d.Replicas = 5
		return d.String()
	}
	withPod := func(pod string, upstream bool) string {
		d := baseDep()
		d.PodExtra = pod
		if upstream {
			d.Containers = strings.Replace(oneContainer, "nginx:1.19", imageBump, 1)
		}
		return d.String()
	}
	downstreamWithPod := func(pod string) string {
		d := baseDep()
		d.PodExtra = pod
		d.Replicas = 5
		return d.String()
	}
	unrelated := map[string]string{
		"spec.template.spec.containers.0.image": imageBump,
		"spec.replicas":                         "5",
	}
	with := func(values map[string]string) map[string]string {
		out := maps.Clone(unrelated)
		maps.Copy(out, values)
		return out
	}
	// With subtraction on, a downstream that removed the field keeps it removed, and the
	// upstream's change is reported, as it is when the base's map already had keys.
	removed := []api.ConflictReason{api.ConflictReasonSubtracted}
	gone := func(paths ...string) map[string]string {
		out := map[string]string{}
		for _, path := range paths {
			out[path] = absent
		}
		return out
	}
	configMap := func(data string) string {
		return "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cfg\n  namespace: ns\n" + data
	}
	widget := func(spec string) string {
		return "apiVersion: example.com/v1\nkind: Widget\nmetadata:\n  name: w\n  namespace: ns\nspec:\n" + spec
	}

	runMergeCases(t, []mergeCase{
		{
			name:                    "empty annotations filled upstream, removed downstream",
			base:                    withMeta("  annotations: {}\n", false),
			upstream:                withMeta("  annotations:\n    owner: platform\n", true),
			downstream:              downstreamWithMeta(""),
			want:                    with(map[string]string{"metadata.annotations.owner": "platform"}),
			wantSubtracted:          gone("metadata.annotations", "metadata.annotations.owner"),
			wantConflictsSubtracted: removed,
		},
		{
			// The same as the case above, except that the base's map had a key. Filling an
			// empty map is adding keys to it, so the two merge alike.
			name:       "annotations added to upstream, removed downstream",
			base:       withMeta("  annotations:\n    keep: \"yes\"\n", false),
			upstream:   withMeta("  annotations:\n    keep: \"yes\"\n    owner: platform\n", true),
			downstream: downstreamWithMeta(""),
			want: with(map[string]string{
				"metadata.annotations.owner": "platform",
				"metadata.annotations.keep":  absent,
			}),
			wantSubtracted:          gone("metadata.annotations", "metadata.annotations.owner", "metadata.annotations.keep"),
			wantConflictsSubtracted: removed,
		},
		{
			// Each side owns the keys it added, as when neither side had the map: recorded as
			// one change of the whole map, the downstream's filling would subtract the
			// upstream's.
			name:       "empty annotations filled on both sides",
			base:       withMeta("  annotations: {}\n", false),
			upstream:   withMeta("  annotations:\n    owner: platform\n", true),
			downstream: downstreamWithMeta("  annotations:\n    cost-center: \"42\"\n"),
			want: with(map[string]string{
				"metadata.annotations.owner":       "platform",
				"metadata.annotations.cost-center": "42",
			}),
		},
		{
			name:       "empty annotations filled upstream, kept downstream",
			base:       withMeta("  annotations: {}\n", false),
			upstream:   withMeta("  annotations:\n    owner: platform\n", true),
			downstream: downstreamWithMeta("  annotations: {}\n"),
			want:       with(map[string]string{"metadata.annotations.owner": "platform"}),
		},
		{
			name:                    "null annotations filled upstream, removed downstream",
			base:                    withMeta("  annotations: null\n", false),
			upstream:                withMeta("  annotations:\n    owner: platform\n", true),
			downstream:              downstreamWithMeta(""),
			want:                    with(map[string]string{"metadata.annotations.owner": "platform"}),
			wantSubtracted:          gone("metadata.annotations", "metadata.annotations.owner"),
			wantConflictsSubtracted: removed,
		},
		{
			name:       "null annotations filled upstream, kept downstream",
			base:       withMeta("  annotations: null\n", false),
			upstream:   withMeta("  annotations:\n    owner: platform\n", true),
			downstream: downstreamWithMeta("  annotations: null\n"),
			want:       with(map[string]string{"metadata.annotations.owner": "platform"}),
		},
		{
			name:       "null annotations filled on both sides",
			base:       withMeta("  annotations: null\n", false),
			upstream:   withMeta("  annotations:\n    owner: platform\n", true),
			downstream: downstreamWithMeta("  annotations:\n    cost-center: \"42\"\n"),
			want: with(map[string]string{
				"metadata.annotations.owner":       "platform",
				"metadata.annotations.cost-center": "42",
			}),
		},
		{
			// The other direction. A map nulled upstream is emptied of the upstream's keys, as
			// one emptied to {} or removed is, so a key the downstream added stays.
			name:       "annotations nulled upstream, one added downstream",
			base:       withMeta("  annotations:\n    keep: \"yes\"\n", false),
			upstream:   withMeta("  annotations: null\n", true),
			downstream: downstreamWithMeta("  annotations:\n    keep: \"yes\"\n    cost-center: \"42\"\n"),
			want: with(map[string]string{
				"metadata.annotations.keep":        absent,
				"metadata.annotations.cost-center": "42",
			}),
		},
		{
			// Nulling an empty map removes nothing of the downstream's, which filled it: an
			// empty map removed goes only if the target left it empty.
			name:       "empty annotations nulled upstream, filled downstream",
			base:       withMeta("  annotations: {}\n", false),
			upstream:   withMeta("  annotations: null\n", true),
			downstream: downstreamWithMeta("  annotations:\n    cost-center: \"42\"\n"),
			want: with(map[string]string{
				"metadata.annotations.cost-center": "42",
			}),
		},
		{
			// A null added beside a map the downstream added holds nothing, so it adds
			// nothing to it, as an empty map would not. With subtraction on, the null is
			// reported as not landing.
			name:       "null annotations added upstream, filled downstream",
			base:       withMeta("", false),
			upstream:   withMeta("  annotations: null\n", true),
			downstream: downstreamWithMeta("  annotations:\n    cost-center: \"42\"\n"),
			want: with(map[string]string{
				"metadata.annotations.cost-center": "42",
			}),
			wantConflictsSubtracted: removed,
		},
		{
			name:                    "empty labels filled upstream, removed downstream",
			base:                    withMeta("  labels: {}\n", false),
			upstream:                withMeta("  labels:\n    tier: web\n", true),
			downstream:              downstreamWithMeta(""),
			want:                    with(map[string]string{"metadata.labels.tier": "web"}),
			wantSubtracted:          gone("metadata.labels", "metadata.labels.tier"),
			wantConflictsSubtracted: removed,
		},
		{
			name:                    "empty nodeSelector filled upstream, removed downstream",
			base:                    withPod("      nodeSelector: {}\n", false),
			upstream:                withPod("      nodeSelector:\n        kubernetes.io/os: linux\n", true),
			downstream:              downstreamWithPod(""),
			want:                    with(map[string]string{"spec.template.spec.nodeSelector.kubernetes~1io/os": "linux"}),
			wantSubtracted:          gone("spec.template.spec.nodeSelector", "spec.template.spec.nodeSelector.kubernetes~1io/os"),
			wantConflictsSubtracted: removed,
		},
		{
			name:                    "empty securityContext filled upstream with a nested map, removed downstream",
			base:                    withPod("      securityContext: {}\n", false),
			upstream:                withPod("      securityContext:\n        seccompProfile:\n          type: RuntimeDefault\n", true),
			downstream:              downstreamWithPod(""),
			want:                    with(map[string]string{"spec.template.spec.securityContext.seccompProfile.type": "RuntimeDefault"}),
			wantSubtracted:          gone("spec.template.spec.securityContext", "spec.template.spec.securityContext.seccompProfile.type"),
			wantConflictsSubtracted: removed,
		},
		{
			name: "empty resources filled upstream, removed downstream",
			base: func() string {
				d := baseDep()
				d.Containers = oneContainer + "        resources: {}\n"
				return d.String()
			}(),
			upstream: func() string {
				d := baseDep()
				d.Containers = strings.Replace(oneContainer, "nginx:1.19", imageBump, 1) +
					"        resources:\n          limits:\n            cpu: \"1\"\n"
				return d.String()
			}(),
			downstream:              func() string { d := baseDep(); d.Replicas = 5; return d.String() }(),
			want:                    with(map[string]string{"spec.template.spec.containers.0.resources.limits.cpu": "1"}),
			wantSubtracted:          gone("spec.template.spec.containers.0.resources", "spec.template.spec.containers.0.resources.limits.cpu"),
			wantConflictsSubtracted: removed,
		},
		{
			name:                    "empty unkeyed list filled upstream, removed downstream",
			base:                    withPod("      tolerations: []\n", false),
			upstream:                withPod("      tolerations:\n      - key: dedicated\n        operator: Exists\n", true),
			downstream:              downstreamWithPod(""),
			want:                    with(map[string]string{"spec.template.spec.tolerations.0.key": "dedicated"}),
			wantSubtracted:          gone("spec.template.spec.tolerations", "spec.template.spec.tolerations.0.key"),
			wantConflictsSubtracted: removed,
		},
		{
			name:                    "null unkeyed list filled upstream, removed downstream",
			base:                    withPod("      tolerations: null\n", false),
			upstream:                withPod("      tolerations:\n      - key: dedicated\n        operator: Exists\n", true),
			downstream:              downstreamWithPod(""),
			want:                    with(map[string]string{"spec.template.spec.tolerations.0.key": "dedicated"}),
			wantSubtracted:          gone("spec.template.spec.tolerations", "spec.template.spec.tolerations.0.key"),
			wantConflictsSubtracted: removed,
		},
		{
			name:       "null unkeyed list filled upstream, kept downstream",
			base:       withPod("      tolerations: null\n", false),
			upstream:   withPod("      tolerations:\n      - key: dedicated\n        operator: Exists\n", true),
			downstream: downstreamWithPod("      tolerations: null\n"),
			want:       with(map[string]string{"spec.template.spec.tolerations.0.key": "dedicated"}),
		},
		{
			name:                    "empty keyed list filled upstream, removed downstream",
			base:                    withPod("      volumes: []\n", false),
			upstream:                withPod("      volumes:\n      - name: cache\n        emptyDir: {}\n", true),
			downstream:              downstreamWithPod(""),
			want:                    with(map[string]string{"spec.template.spec.volumes.0.name": "cache"}),
			wantSubtracted:          gone("spec.template.spec.volumes", "spec.template.spec.volumes.0.name"),
			wantConflictsSubtracted: removed,
		},
		{
			name:                    "null keyed list filled upstream, removed downstream",
			base:                    withPod("      imagePullSecrets: null\n", false),
			upstream:                withPod("      imagePullSecrets:\n      - name: regcred\n", true),
			downstream:              downstreamWithPod(""),
			want:                    with(map[string]string{"spec.template.spec.imagePullSecrets.0.name": "regcred"}),
			wantSubtracted:          gone("spec.template.spec.imagePullSecrets", "spec.template.spec.imagePullSecrets.0.name"),
			wantConflictsSubtracted: removed,
		},
		{
			name:       "null keyed list filled on both sides",
			base:       withPod("      imagePullSecrets: null\n", false),
			upstream:   withPod("      imagePullSecrets:\n      - name: regcred\n", true),
			downstream: downstreamWithPod("      imagePullSecrets:\n      - name: mirror\n"),
			want: with(map[string]string{
				"spec.template.spec.imagePullSecrets.0.name": "regcred",
				"spec.template.spec.imagePullSecrets.1.name": "mirror",
				"spec.template.spec.imagePullSecrets.2":      absent,
			}),
		},
		{
			name:       "empty ConfigMap data filled upstream, removed downstream",
			base:       configMap("data: {}\n"),
			upstream:   configMap("data:\n  LOG_LEVEL: info\n"),
			downstream: strings.Replace(configMap(""), "  namespace: ns\n", "  namespace: ns\n  labels:\n    env: prod\n", 1),
			want: map[string]string{
				"data.LOG_LEVEL":      "info",
				"metadata.labels.env": "prod",
			},
			wantSubtracted:          gone("data", "data.LOG_LEVEL"),
			wantConflictsSubtracted: removed,
		},
		{
			// A value whose kind changed is replaced whole, so there is nothing of the target's
			// to merge it into: it is set where the downstream removed the field.
			name:       "scalar replaced by a map upstream, removed downstream",
			base:       widget("  size: 1\n  config: none\n"),
			upstream:   widget("  size: 1\n  config:\n    mode: fast\n"),
			downstream: widget("  size: 3\n"),
			want: map[string]string{
				"spec.config.mode": "fast",
				"spec.size":        "3",
			},
			wantSubtracted:          gone("spec.config", "spec.config.mode"),
			wantConflictsSubtracted: removed,
		},
		{
			name:       "scalar replaced by a list upstream, removed downstream",
			base:       widget("  size: 1\n  config: none\n"),
			upstream:   widget("  size: 1\n  config:\n  - fast\n"),
			downstream: widget("  size: 3\n"),
			want: map[string]string{
				"spec.config.0": "fast",
				"spec.size":     "3",
			},
			wantSubtracted:          gone("spec.config", "spec.config.0"),
			wantConflictsSubtracted: removed,
		},
		{
			// With subtraction on, the downstream's change inside the map keeps the map,
			// and the upstream's scalar, which has nowhere to hold it, is withheld whole.
			name:       "map replaced by a scalar upstream, changed inside downstream",
			base:       widget("  size: 1\n  config:\n    mode: slow\n    level: 1\n"),
			upstream:   widget("  size: 1\n  config: none\n"),
			downstream: widget("  size: 3\n  config:\n    mode: fast\n    level: 1\n"),
			want: map[string]string{
				"spec.config": "none",
				"spec.size":   "3",
			},
			wantSubtracted: map[string]string{
				"spec.config":       "map[level:1 mode:fast]",
				"spec.config.mode":  "fast",
				"spec.config.level": "1",
			},
			wantConflictsSubtracted: removed,
		},
		{
			name:       "map replaced by a list upstream, kept downstream",
			base:       widget("  size: 1\n  config:\n    mode: slow\n"),
			upstream:   widget("  size: 1\n  config:\n  - fast\n"),
			downstream: widget("  size: 3\n  config:\n    mode: slow\n"),
			want: map[string]string{
				"spec.config.0": "fast",
				"spec.size":     "3",
			},
		},
	})
}

// TestMergeFilledEmptyContainerIsRecordedPerKey holds that a map filled where there was an empty
// map or a null, and a list filled where there was a null, are recorded as if there had been
// nothing: a key, or a keyed element, at a time, with nothing recorded at the container itself.
// Recorded at the container, the side that filled it owns every key in it.
func TestMergeFilledEmptyContainerIsRecordedPerKey(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	withPod := func(meta, pod string) string {
		d := baseDep()
		d.Meta = meta
		d.PodExtra = pod
		return d.String()
	}
	annotations := withPod("  annotations:\n    owner: platform\n    tier: web\n", "")
	pullSecrets := withPod("", "      imagePullSecrets:\n      - name: regcred\n")
	for _, c := range []struct {
		name, previous, modified string
		container                string
		added                    []string
	}{
		{"empty map", withPod("  annotations: {}\n", ""), annotations, "metadata.annotations",
			[]string{"metadata.annotations.owner", "metadata.annotations.tier"}},
		{"null map", withPod("  annotations: null\n", ""), annotations, "metadata.annotations",
			[]string{"metadata.annotations.owner", "metadata.annotations.tier"}},
		{"null keyed list", withPod("", "      imagePullSecrets: null\n"), pullSecrets,
			"spec.template.spec.imagePullSecrets", []string{"spec.template.spec.imagePullSecrets.?name=regcred;@0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			mutations, err := yamlkit.ComputeMutations(parseCorpus(t, c.previous), parseCorpus(t, c.modified), 1, provider)
			require.NoError(t, err)
			require.Len(t, mutations, 1)
			paths := mutations[0].PathMutationMap
			assert.NotContains(t, paths, api.ResolvedPath(c.container))
			for _, path := range c.added {
				if assert.Contains(t, paths, api.ResolvedPath(path)) {
					assert.Equal(t, api.MutationTypeAdd, paths[api.ResolvedPath(path)].MutationType, path)
				}
			}
		})
	}
}

// TestMergeWholeContainerUpdateWhereTheTargetHasNone applies the Update of a whole map or list,
// as a diff records one whose kind changed, and as older diffs recorded one filled from empty,
// to a target that has no map or list of that kind at the path: one that removed the field, holds
// a null, or holds the other kind. It is set, as a scalar is, and the rest of the patch lands
// with it.
func TestMergeWholeContainerUpdateWhereTheTargetHasNone(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	withPod := func(meta, pod string, replicas int) string {
		d := baseDep()
		d.Meta = meta
		d.PodExtra = pod
		d.Replicas = replicas
		return d.String()
	}
	base := withPod("", "", 2)
	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, withPod("", "", 7)), 1, provider)
	require.NoError(t, err)
	require.Len(t, patch, 1)
	patch[0].PathMutationMap["metadata.annotations"] = api.MutationInfo{
		MutationType: api.MutationTypeUpdate, Index: 1, Value: "owner: platform\n"}
	patch[0].PathMutationMap["spec.template.spec.tolerations"] = api.MutationInfo{
		MutationType: api.MutationTypeUpdate, Index: 1, Value: "- key: dedicated\n  operator: Exists\n"}

	for _, c := range []struct{ name, target string }{
		{"removed", withPod("", "", 2)},
		{"null", withPod("  annotations: null\n", "      tolerations: null\n", 2)},
		{"other kind", withPod("  annotations:\n  - owner\n", "      tolerations:\n        key: dedicated\n", 2)},
	} {
		t.Run(c.name, func(t *testing.T) {
			merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, c.target), nil, patch, nil, provider, nil)
			require.NoError(t, err)
			assert.Empty(t, conflicts)
			assert.Equal(t, "platform", merged[0].Path("metadata.annotations.owner").Data())
			assert.Equal(t, "dedicated", merged[0].Path("spec.template.spec.tolerations.0.key").Data())
			assert.Equal(t, 7, merged[0].Path("spec.replicas").Data(), "the rest of the patch lands too")
		})
	}
}

func TestMergeCorpusMultiResource(t *testing.T) {
	const service = `apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: ns
spec:
  type: ClusterIP
  ports:
  - port: 80
    targetPort: 8080
    protocol: TCP
`
	const hpa = `apiVersion: autoscaling/v2
kind: HorizontalPodAutoscaler
metadata:
  name: web
  namespace: ns
spec:
  minReplicas: 2
  maxReplicas: 10
  scaleTargetRef:
    apiVersion: apps/v1
    kind: Deployment
    name: web
`
	runMergeCases(t, []mergeCase{
		{
			// A sibling resource appears upstream while the downstream has edited the
			// resources it already had.
			name:     "hpa added upstream",
			base:     baseDep().String() + "---\n" + service,
			upstream: baseDep().String() + "---\n" + service + "---\n" + hpa,
			downstream: func() string {
				d := baseDep()
				d.Replicas = 6
				return d.String() + "---\n" + strings.Replace(service, "type: ClusterIP", "type: LoadBalancer", 1)
			}(),
			want: map[string]string{
				"spec.replicas": "6",
			},
		},
		{
			// The Service's ports are keyed on port number; changing targetPort
			// upstream must find the same element downstream.
			name:       "service target port changed upstream",
			base:       service,
			upstream:   strings.Replace(service, "targetPort: 8080", "targetPort: 9090", 1),
			downstream: strings.Replace(service, "type: ClusterIP", "type: NodePort", 1),
			want: map[string]string{
				"spec.ports.0.targetPort": "9090",
				"spec.type":               "NodePort",
			},
		},
	})
}

// TestMergeCorpusRegressions pins the merges that were producing wrong output, each of
// which the property harness or the fuzzer surfaced rather than a bug report. They are
// kept as their own group because what each one is guarding is a specific way for a
// source-side index to land somewhere it does not belong in a target that has drifted.
func TestMergeCorpusRegressions(t *testing.T) {
	envDoc := func(entries ...string) string {
		d := baseDep()
		var b strings.Builder
		b.WriteString("      - name: app\n        image: nginx:1.19\n        env:\n")
		for _, entry := range entries {
			name, value, _ := strings.Cut(entry, "=")
			fmt.Fprintf(&b, "        - name: %s\n          value: %q\n", name, value)
		}
		d.Containers = b.String()
		return d.String()
	}
	argsDoc := func(args ...string) string {
		d := baseDep()
		var b strings.Builder
		b.WriteString("      - name: app\n        image: nginx:1.19\n        args:\n")
		for _, arg := range args {
			fmt.Fprintf(&b, "        - %s\n", arg)
		}
		d.Containers = b.String()
		return d.String()
	}

	runMergeCases(t, []mergeCase{
		{
			// The upstream adds a third element to an array the downstream has trimmed
			// to one. The Add's source-side index is two positions past the end of the
			// target's array, and writing there asks for a gap the setter cannot
			// express: it used to replace the whole document with a null.
			name:       "element added past the end of a shortened array",
			base:       envDoc("VAR_0=v2", "VAR_1=v4"),
			upstream:   envDoc("VAR_0=e13", "VAR_1=v4", "NEW=n1"),
			downstream: envDoc("VAR_1=v4"),
			want: map[string]string{
				"spec.template.spec.containers.0.env.0.name": "VAR_1",
				"spec.template.spec.containers.0.env.1.name": "NEW",
				"spec.template.spec.containers.0.env.2.name": absent,
			},
		},
		{
			// Each side removed the element the other kept. The upstream's update to
			// VAR_1 cannot land — the downstream deleted it — and the fallback index
			// for its merge key is the append position, so the update used to be
			// applied there, producing an element with a value and no name.
			name:       "each side removed the element the other changed",
			base:       envDoc("VAR_0=v1", "VAR_1=v4"),
			upstream:   envDoc("VAR_1=e57"),
			downstream: envDoc("VAR_0=e64"),
			want: map[string]string{
				"spec.template.spec.containers.0.env.0": absent,
			},
			wantConflicts: []api.ConflictReason{api.ConflictReasonUnresolvedPath},
		},
		{
			// Several insertions in one patch, into an array the downstream is shorter
			// than. Each insertion renumbers the ones after it, so they have to be
			// applied front to back and an index past the end has to append rather
			// than be clamped ahead of an insertion already made.
			name:       "several insertions into a shorter array keep their order",
			base:       argsDoc("--flag-0", "--flag-1"),
			upstream:   argsDoc("--added-a", "--flag-0", "--added-b", "--added-c", "--flag-1"),
			downstream: argsDoc("--flag-0"),
			want: map[string]string{
				"spec.template.spec.containers.0.args.0": "--added-a",
				"spec.template.spec.containers.0.args.1": "--flag-0",
				"spec.template.spec.containers.0.args.2": "--added-b",
				"spec.template.spec.containers.0.args.3": "--added-c",
			},
		},
		{
			// Both sides changed VAR_2, which sits at a different index on each side
			// because the downstream removed an earlier element. Subtraction compares
			// the two diffs path by path, and the paths carry that index, so the
			// overlap used to go unnoticed and the downstream's override was
			// overwritten by a merge that had been asked to preserve it.
			name:       "subtraction sees an element that moved",
			base:       envDoc("VAR_0=v1", "VAR_1=v0", "VAR_2=v1"),
			upstream:   envDoc("VAR_0=v1", "VAR_1=v0", "VAR_2=e11"),
			downstream: envDoc("VAR_0=v1", "VAR_2=e28"),
			want: map[string]string{
				"spec.template.spec.containers.0.env.1.value": "e11",
			},
			wantSubtracted: map[string]string{
				"spec.template.spec.containers.0.env.1.value": "e28",
			},
			wantConflictsSubtracted: []api.ConflictReason{api.ConflictReasonSubtracted},
		},
	})
}

func TestMergeCorpusOpaqueStrings(t *testing.T) {
	configMap := func(body string) string {
		return "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  namespace: ns\ndata:\n  app.conf: |\n" + body
	}
	annotated := func(body string) string {
		return "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  namespace: ns\n  annotations:\n    kubectl.kubernetes.io/last-applied-configuration: |\n" +
			body + "data:\n  keep: \"1\"\n"
	}
	embedded := func(replicas int, image string) string {
		return fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  namespace: ns\ndata:\n  settings.json: '{\"image\": \"%s\", \"replicas\": %d}'\n", image, replicas)
	}

	runMergeCases(t, []mergeCase{
		{
			// A large annotation is an opaque string like any other, and merges by line.
			name:       "different lines of an annotation edited on each side",
			base:       annotated("      first: one\n      second: two\n      third: three\n"),
			upstream:   annotated("      first: ONE\n      second: two\n      third: three\n"),
			downstream: annotated("      first: one\n      second: two\n      third: THREE\n"),
			want: map[string]string{
				"metadata.annotations.kubectl~1kubernetes~1io/last-applied-configuration": "first: ONE\nsecond: two\nthird: THREE",
			},
			wantSubtracted: map[string]string{
				"metadata.annotations.kubectl~1kubernetes~1io/last-applied-configuration": "first: one\nsecond: two\nthird: THREE",
			},
			wantConflictsSubtracted: []api.ConflictReason{api.ConflictReasonSubtracted},
		},
		{
			// Structured data embedded in a string field: each side changed a different
			// key of the same JSON document, and both changes land. The document is
			// re-serialized compactly on the way through, so the author's spacing does
			// not survive — the same kind of fidelity loss as the trailing newline
			// below, and worth fixing for the same reason: a merge rewrites bytes it
			// was not asked to change.
			name:       "different keys of an embedded JSON document edited on each side",
			base:       embedded(2, "nginx:1.19"),
			upstream:   embedded(2, "nginx:1.21"),
			downstream: embedded(5, "nginx:1.19"),
			want: map[string]string{
				"data.settings~1json": `{"image": "nginx:1.21", "replicas": 5}`,
			},
			// Subtraction removes the upstream's change: both sides changed the one
			// path, which is the whole document.
			wantSubtracted: map[string]string{
				"data.settings~1json": `{"image": "nginx:1.19", "replicas": 5}`,
			},
			wantConflictsSubtracted: []api.ConflictReason{api.ConflictReasonSubtracted},
		},
		{
			// A multi-line string value is merged as text, so an upstream edit to one
			// line and a downstream edit to another both survive.
			name:       "different lines of a config file edited on each side",
			base:       configMap("    listen = 8080\n    workers = 4\n    log = info\n"),
			upstream:   configMap("    listen = 8080\n    workers = 8\n    log = info\n"),
			downstream: configMap("    listen = 8080\n    workers = 4\n    log = debug\n"),
			// Both edits land. The trailing newline of the block scalar is not
			// preserved through the line-level sub-merge, which is a fidelity loss
			// worth fixing but not a merge error.
			want: map[string]string{
				"data.app~1conf": "listen = 8080\nworkers = 8\nlog = debug",
			},
			// Subtraction discards the upstream's edit: both sides changed the same
			// path, and the path is the whole file. The line-level sub-merge that makes
			// the default merge work on this case never runs, because subtraction
			// removes the mutation before the patch is applied.
			wantSubtracted: map[string]string{
				"data.app~1conf": "listen = 8080\nworkers = 4\nlog = debug",
			},
			wantConflictsSubtracted: []api.ConflictReason{api.ConflictReasonSubtracted},
		},
	})
}

// TestMergeHonorsDownstreamDeletions covers deletions as provenance. A path or resource the
// downstream deleted is a local override like any other: it is recorded in MutationSources
// with its protection, and a merge must not re-add what a protected deletion removed — nor
// drop the upstream's change to it without a word.
func TestMergeHonorsDownstreamDeletions(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	const base = `apiVersion: v1
kind: ConfigMap
metadata:
  name: cm
  namespace: ns
data:
  keep: "1"
  gone: "2"
---
apiVersion: v1
kind: Secret
metadata:
  name: sec
  namespace: ns
type: Opaque
`
	// The downstream removed a key and a whole resource.
	const downstream = `apiVersion: v1
kind: ConfigMap
metadata:
  name: cm
  namespace: ns
data:
  keep: "1"
`
	// The upstream changed both of the things the downstream removed.
	const upstream = `apiVersion: v1
kind: ConfigMap
metadata:
  name: cm
  namespace: ns
data:
  keep: "9"
  gone: "22"
---
apiVersion: v1
kind: Secret
metadata:
  name: sec
  namespace: ns
type: Opaque
stringData:
  added: upstream
`

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	// The downstream's own diff from the base is what its MutationSources hold. Mark the
	// deletions protected and leave everything else overwritable, the way an edit that did
	// not come from a clone or a merge is marked.
	protection, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
	require.NoError(t, err)
	sawResourceDelete, sawPathDelete := false, false
	for i := range protection {
		if protection[i].ResourceMutationInfo.MutationType == api.MutationTypeDelete {
			sawResourceDelete = true
		}
		protection[i].ResourceMutationInfo.Protected =
			protection[i].ResourceMutationInfo.MutationType == api.MutationTypeDelete
		for path, info := range protection[i].PathMutationMap {
			if info.MutationType == api.MutationTypeDelete {
				sawPathDelete = true
			}
			info.Protected = info.MutationType == api.MutationTypeDelete
			protection[i].PathMutationMap[path] = info
		}
	}
	assert.True(t, sawPathDelete, "a deleted path is recorded in the accumulated mutations")
	assert.True(t, sawResourceDelete, "a deleted resource is recorded in the accumulated mutations")

	merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), protection, patch, nil, provider, nil)
	require.NoError(t, err)

	assert.Nil(t, merged[0].Path("data.gone"),
		"a key the downstream deleted and protected must not come back")
	assert.Equal(t, "9", merged[0].Path("data.keep").Data(),
		"the rest of the upstream change still lands")
	assert.Len(t, merged, 1, "a resource the downstream deleted must not come back")
	assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonProtectedPath})

	// The upstream's change to the deleted resource is reported rather than dropped in
	// silence: once for the resource, once for each path it carried.
	var secretConflicts int
	for _, conflict := range conflicts {
		if conflict.Resource.ResourceName == "ns/sec" {
			secretConflicts++
			assert.Equal(t, api.ConflictReasonProtectedPath, conflict.Reason,
				"the target owns the deletion, so the reason is its protection, not a lost path")
		}
	}
	assert.GreaterOrEqual(t, secretConflicts, 1,
		"a whole resource's worth of upstream change must not disappear without a word")
}

// TestMergeDoesNotResurrectDeletedResource covers the other half of the same rule: an
// upstream Add or Replace of a resource the downstream deleted and protected. The
// unmatched-resource branch of PatchMutations used to append such a resource without
// consulting the protection list at all — the matched branch got it, this one was passed
// nil — so a delete-and-recreate upstream brought back what the downstream had removed.
func TestMergeDoesNotResurrectDeletedResource(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	const base = `apiVersion: v1
kind: ConfigMap
metadata:
  name: cm
  namespace: ns
data:
  keep: "1"
---
apiVersion: v1
kind: Secret
metadata:
  name: sec
  namespace: ns
type: Opaque
`
	// The downstream removed the Secret.
	const downstream = `apiVersion: v1
kind: ConfigMap
metadata:
  name: cm
  namespace: ns
data:
  keep: "1"
`
	// The upstream removed and recreated it, which is what produces an Add rather than an
	// Update on the patch side.
	const upstream = `apiVersion: v1
kind: ConfigMap
metadata:
  name: cm
  namespace: ns
data:
  keep: "1"
---
apiVersion: v1
kind: Secret
metadata:
  name: sec-v2
  namespace: ns
type: Opaque
`
	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	protection, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
	require.NoError(t, err)
	protectedDeletion := false
	for i := range protection {
		if protection[i].ResourceMutationInfo.MutationType == api.MutationTypeDelete {
			protection[i].ResourceMutationInfo.Protected = true
			protectedDeletion = true
		}
	}
	require.True(t, protectedDeletion, "the downstream's deletion is what this is about")

	merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), protection, patch, nil, provider, nil)
	require.NoError(t, err)

	assert.Len(t, merged, 1, "the resource the downstream deleted and protected must not come back")
	assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonProtectedPath})
}

// TestMergeMarkupIdentifiesAnEditedAndMovedElement covers the identity a person writes.
//
// This is the case nothing the engine infers can reach: the downstream edited the field the
// element would be recognized by *and* moved it. The digest is stale, there is no merge key,
// a route's match expression is exactly what varies between variants so it is no use as an
// identity, and the position now holds a different route. The upstream's change lands on the
// wrong route, silently.
//
// A `# confighub:id=` comment on each route settles it. It is legible, it is the person's
// own, and it is the one mechanism on the list that lets them correct the engine rather than
// work around it. Both sides have to carry it — the source records it in the path and the
// target is matched against it — which is why it belongs upstream, where a clone inherits it.
func TestMergeMarkupIdentifiesAnEditedAndMovedElement(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	route := func(id, match, service string, priority int) string {
		marking := ""
		if id != "" {
			marking = fmt.Sprintf("    # confighub:id=%s\n", id)
		}
		return fmt.Sprintf("  - match: %s\n%s    kind: Rule\n    priority: %d\n    services:\n    - name: %s\n      port: 80\n",
			match, marking, priority, service)
	}
	ingressRoute := func(routes ...string) string {
		return "apiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n  name: web\n  namespace: ns\nspec:\n  routes:\n" +
			strings.Join(routes, "")
	}
	priorityOf := func(t *testing.T, merged gaby.Container, service string) string {
		t.Helper()
		routes := merged[0].Path("spec.routes")
		require.NotNil(t, routes)
		for _, element := range routes.Children() {
			if fmt.Sprintf("%v", element.Path("services.0.name").Data()) == service {
				return fmt.Sprintf("%v", element.Path("priority").Data())
			}
		}
		t.Fatalf("no route for service %s in %s", service, merged.String())
		return ""
	}

	// The upstream raises the priority of the second route. The downstream customized both
	// match expressions and swapped the order.
	run := func(t *testing.T, idA, idB string) gaby.Container {
		t.Helper()
		base := ingressRoute(
			route(idA, "Host(`a.example.com`)", "svc-a", 100),
			route(idB, "Host(`b.example.com`)", "svc-b", 50))
		upstream := ingressRoute(
			route(idA, "Host(`a.example.com`)", "svc-a", 100),
			route(idB, "Host(`b.example.com`)", "svc-b", 75))
		downstream := ingressRoute(
			route(idB, "Host(`b.internal`)", "svc-b", 50),
			route(idA, "Host(`a.internal`)", "svc-a", 100))

		patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
		require.NoError(t, err)
		merged, _, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, nil, provider, nil)
		require.NoError(t, err)
		return merged
	}

	t.Run("without markup the change lands on the wrong route", func(t *testing.T) {
		merged := run(t, "", "")
		assert.Equal(t, "50", priorityOf(t, merged, "svc-b"),
			"the route the upstream meant keeps its old priority")
		assert.Equal(t, "75", priorityOf(t, merged, "svc-a"),
			"and the route that took its index gets the change instead")
	})

	t.Run("markup finds the route the upstream meant", func(t *testing.T) {
		merged := run(t, "a", "b")
		assert.Equal(t, "75", priorityOf(t, merged, "svc-b"))
		assert.Equal(t, "100", priorityOf(t, merged, "svc-a"))
		assert.Contains(t, merged.String(), "# confighub:id=b",
			"the markup survives the merge, or it would only work once")
	})

	// The default merge runs on the stored protection, so identity has to reach the *diff*
	// and not only the patch. The alignment is order-preserving: two routes that swap places
	// can never both be paired, so without identity the loser is recorded as a removal and an
	// insertion, the whole route becomes the downstream's, and the upstream's change to a
	// field of it is filtered out as an override — with the merge reporting nothing wrong.
	t.Run("markup survives the protection filter", func(t *testing.T) {
		base := ingressRoute(
			route("a", "Host(`a.example.com`)", "svc-a", 100),
			route("b", "Host(`b.example.com`)", "svc-b", 50))
		upstream := ingressRoute(
			route("a", "Host(`a.example.com`)", "svc-a", 100),
			route("b", "Host(`b.example.com`)", "svc-b", 75))
		downstream := ingressRoute(
			route("b", "Host(`b.internal`)", "svc-b", 50),
			route("a", "Host(`a.internal`)", "svc-a", 100))

		patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
		require.NoError(t, err)
		// The downstream's own diff, with every path it touched protected, which is what
		// the stored protection amount to.
		protection, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
		require.NoError(t, err)
		for _, resourceMutation := range protection {
			for path, mutation := range resourceMutation.PathMutationMap {
				mutation.Protected = true
				resourceMutation.PathMutationMap[path] = mutation
			}
		}

		merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), protection, patch, nil, provider, nil)
		require.NoError(t, err)
		assert.Equal(t, "75", priorityOf(t, merged, "svc-b"),
			"the downstream owns the match it rewrote, not the whole route")
		assert.Equal(t, "Host(`b.internal`)", fmt.Sprintf("%v",
			merged[0].Path("spec.routes.0.match").Data()),
			"and its own match survives")
		assertConflictReasons(t, conflicts, nil)
	})
}

// TestMergeCoarsePatchProtectsALeaf covers what a target can protect inside a subtree the
// source replaces wholesale.
//
// Protection is found by walking up from the patch's path to the closest ancestor that has
// an entry. A coarse patch entry is therefore matched by a coarse one, and the finer ones
// underneath never get a say: protecting one field of a block did nothing when the source's
// own diff recorded a single Update of the whole block, and the block was written entire
// with no conflict reported. The advice used to be to protect the whole subtree.
//
// The source's diff goes coarse whenever the base held something other than a mapping at that
// path -- here a placeholder string that both sides replaced with a block, which is how a
// variant and its base diverge on a field that was stubbed out.
func TestMergeCoarsePatchProtectsALeaf(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	route := func(tls string) string {
		return "apiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n  name: web\n  namespace: ns\nspec:\n  routes:\n  - match: Host(`a.example.com`)\n  tlsConfig: " + tls
	}
	base := route("none\n")
	downstream := route("\n    secretName: local-tls\n")
	upstream := route("\n    secretName: upstream-tls\n    caBundle: up-ca\n")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)
	require.Contains(t, patch[0].PathMutationMap, api.ResolvedPath("spec.tlsConfig"),
		"the case only means anything while the source's entry is the whole block")

	// The downstream's own diff is coarse too. The operator narrows it the way
	// cub unit set-protection does: reopen the block, protect the one field.
	protection, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
	require.NoError(t, err)
	for _, resource := range protection {
		for path, mutation := range resource.PathMutationMap {
			mutation.Protected = false
			resource.PathMutationMap[path] = mutation
		}
		resource.PathMutationMap["spec.tlsConfig.secretName"] = api.MutationInfo{
			MutationType: api.MutationTypeUpdate, Index: 2, Protected: true, Value: "local-tls\n",
		}
	}

	merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), protection, patch, nil, provider, nil)
	require.NoError(t, err)
	tls := merged[0].Path("spec.tlsConfig")
	require.NotNil(t, tls)
	assert.Equal(t, "local-tls", fmt.Sprintf("%v", tls.Path("secretName").Data()),
		"the protected field is the downstream's")
	assert.Equal(t, "up-ca", fmt.Sprintf("%v", tls.Path("caBundle").Data()),
		"and the rest of the block still comes from the source")
	assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonProtectedPath})
	for _, conflict := range conflicts {
		assert.Equal(t, api.ResolvedPath("spec.tlsConfig.secretName"), conflict.Path,
			"the conflict names the field that was withheld, not the block it sat in")
	}
}

// TestMergeCoarsePatchSplitPreservesRemovals covers the reason the split is a sub-diff of the
// entry's value against the target rather than a walk of the value alone: a coarse Update
// *replaces* a subtree, while a set of leaf Updates merges into it. A field the source
// removed has to keep being removed.
func TestMergeCoarsePatchSplitPreservesRemovals(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	route := func(tls string) string {
		return "apiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n  name: web\n  namespace: ns\nspec:\n  tlsConfig: " + tls
	}
	base := route("none\n")
	// The downstream has a field the source's block does not.
	downstream := route("\n    secretName: local-tls\n    insecure: true\n")
	upstream := route("\n    secretName: upstream-tls\n    caBundle: up-ca\n")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)
	protection, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
	require.NoError(t, err)
	for _, resource := range protection {
		for path, mutation := range resource.PathMutationMap {
			mutation.Protected = false
			resource.PathMutationMap[path] = mutation
		}
		resource.PathMutationMap["spec.tlsConfig.secretName"] = api.MutationInfo{
			MutationType: api.MutationTypeUpdate, Index: 2, Protected: true, Value: "local-tls\n",
		}
	}

	merged, _, err := yamlkit.PatchMutations(parseCorpus(t, downstream), protection, patch, nil, provider, nil)
	require.NoError(t, err)
	tls := merged[0].Path("spec.tlsConfig")
	require.NotNil(t, tls)
	assert.Equal(t, "local-tls", fmt.Sprintf("%v", tls.Path("secretName").Data()))
	assert.Equal(t, "up-ca", fmt.Sprintf("%v", tls.Path("caBundle").Data()))
	assert.Nil(t, tls.Path("insecure"),
		"the source replaced the block, so a field only the target had is still removed")
}

// TestMergeCorpusExclusiveFields covers the sets of sibling fields of which at most one may
// be present — a volume's source, a rollout strategy's rollingUpdate under its type. This is
// what Kubernetes handles with patchStrategy:"retainKeys", and a field-level merge does not
// get it for free: the addition of the new member applies and the removal of the old one is
// withheld against the target's ownership or subtracted as one of the target's own
// differences, leaving a resource the API server rejects.
func TestMergeCorpusExclusiveFields(t *testing.T) {
	volume := func(source string) string {
		return "      volumes:\n      - name: data\n" + source
	}
	emptyDir := "        emptyDir: {}\n"
	emptyDirSized := "        emptyDir:\n          sizeLimit: 2Gi\n"
	configMap := "        configMap:\n          name: settings\n"
	rollingUpdate := func(maxUnavailable int) string {
		return fmt.Sprintf("  strategy:\n    type: RollingUpdate\n    rollingUpdate:\n      maxSurge: 1\n      maxUnavailable: %d\n", maxUnavailable)
	}
	recreate := "  strategy:\n    type: Recreate\n"
	withPod := func(podExtra string) string {
		d := baseDep()
		d.PodExtra = podExtra
		return d.String()
	}
	withStrategy := func(strategy string) string {
		d := baseDep()
		d.SpecExtra = strategy
		return d.String()
	}

	runMergeCases(t, []mergeCase{
		{
			// The most recognized case. The downstream sized the emptyDir, so the
			// removal of the upstream's empty one leaves the downstream's sizeLimit, and
			// the volume ends up with two sources unless the addition of configMap
			// clears it.
			name:       "volume source switched upstream, downstream sized the old source",
			base:       withPod(volume(emptyDir)),
			upstream:   withPod(volume(configMap)),
			downstream: withPod(volume(emptyDirSized)),
			want: map[string]string{
				"spec.template.spec.volumes.0.configMap.name":     "settings",
				"spec.template.spec.volumes.0.emptyDir":           absent,
				"spec.template.spec.volumes.0.emptyDir.sizeLimit": absent,
			},
			// With subtraction on too: the downstream tuned a field of the source it
			// inherited rather than choosing a source, as in the rollingUpdate case
			// below, so the switch applies and the cleared emptyDir is reported. Filling
			// the empty emptyDir is adding sizeLimit to it, as adding a field to one that
			// had a medium would be.
			wantConflictsSubtracted: []api.ConflictReason{api.ConflictReasonExclusiveCleared},
		},
		{
			// A switch onto a target that has not touched the volume needs nothing
			// special: the removal applies on its own. Here to show the mechanism does
			// not fire when it is not needed.
			name:       "volume source switched upstream, downstream elsewhere",
			base:       withPod(volume(emptyDir)),
			upstream:   withPod(volume(configMap)),
			downstream: func() string { d := baseDep(); d.PodExtra = volume(emptyDir); d.Replicas = 5; return d.String() }(),
			want: map[string]string{
				"spec.template.spec.volumes.0.configMap.name": "settings",
				"spec.template.spec.volumes.0.emptyDir":       absent,
				"spec.replicas":                               "5",
			},
		},
		{
			// The discriminated shape, and the direction that needs the document to
			// decide rather than the patch: the upstream tunes rollingUpdate, the
			// downstream has already moved to Recreate, and nothing withholds the
			// upstream's change. Recreate permits no rollingUpdate, so the field the
			// update would have re-created has to go.
			name:       "rollingUpdate tuned upstream, downstream moved to Recreate",
			base:       withStrategy(rollingUpdate(0)),
			upstream:   withStrategy(rollingUpdate(3)),
			downstream: withStrategy(recreate),
			want: map[string]string{
				"spec.strategy.type":          "Recreate",
				"spec.strategy.rollingUpdate": absent,
			},
		},
		{
			// The other direction: the upstream moves off RollingUpdate while the
			// downstream had tuned it.
			name:       "strategy moved to Recreate upstream, downstream tuned rollingUpdate",
			base:       withStrategy(rollingUpdate(0)),
			upstream:   withStrategy(recreate),
			downstream: withStrategy(rollingUpdate(2)),
			want: map[string]string{
				"spec.strategy.type":          "Recreate",
				"spec.strategy.rollingUpdate": absent,
			},
			wantConflictsSubtracted: []api.ConflictReason{api.ConflictReasonDeleteShadowed},
		},
	})
}

// TestMergeExclusiveFieldKeepsTheTargetsChoice: with subtraction on, a downstream that switched
// its volume to a source of its own keeps it, and the upstream's switch to another source is
// withheld whole and reported, rather than added beside it. Applying the conflict later performs
// the switch, because replayed on its own there is no ownership left to withhold it.
func TestMergeExclusiveFieldKeepsTheTargetsChoice(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	volume := func(source string) string {
		d := baseDep()
		d.PodExtra = "      volumes:\n      - name: data\n" + source
		return d.String()
	}
	base := volume("        configMap:\n          name: settings\n")
	upstream := volume("        secret:\n          secretName: app\n")
	downstream := volume("        emptyDir: {}\n")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)
	targetDiff, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
	require.NoError(t, err)

	merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, targetDiff,
		provider, nil)
	require.NoError(t, err)
	assert.NotNil(t, merged[0].Path("spec.template.spec.volumes.0.emptyDir"), "the downstream's source is kept")
	assert.Nil(t, merged[0].Path("spec.template.spec.volumes.0.secret"),
		"the upstream's source is not added beside it")
	assert.Nil(t, merged[0].Path("spec.template.spec.volumes.0.configMap"), "the base's source is gone")
	assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonExclusiveWithheld})
}

// TestMergeExclusiveFieldKeepsAGuardedMember: a downstream that guarded the volume source it
// chose -- an Override guard, which a merge is not cleared for -- owns it, so an upstream switch to
// another source is withheld whole and reported, rather than adding the new source beside the one
// the guard keeps. Two sources on one volume would not apply.
func TestMergeExclusiveFieldKeepsAGuardedMember(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	volume := func(source string) string {
		d := baseDep()
		d.PodExtra = "      volumes:\n      - name: data\n" + source
		return d.String()
	}
	base := volume("        emptyDir: {}\n")
	upstream := volume("        configMap:\n          name: settings\n")
	downstream := volume("        emptyDir:\n          sizeLimit: 2Gi\n")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)
	guards := &yamlkit.GuardFilter{
		Annotations: guardTable(map[api.ResolvedPath]map[string]string{
			"spec.template.spec.volumes.?name=data.emptyDir": {api.GuardKeyOverride: api.GuardOverrideUpstream},
		}),
	}

	merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, downstream), nil, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, "2Gi", merged[0].Path("spec.template.spec.volumes.0.emptyDir.sizeLimit").Data(),
		"the guarded source is kept")
	assert.Nil(t, merged[0].Path("spec.template.spec.volumes.0.configMap").Data(),
		"the upstream's source is not added beside it")
	var reasons []api.ConflictReason
	for _, conflict := range conflicts {
		reasons = append(reasons, conflict.Reason)
	}
	assert.Contains(t, reasons, api.ConflictReasonExclusiveWithheld)

	// Cleared for the guard, the merge performs the switch.
	guards.Clearance = api.Clearance{{Key: api.GuardKeyOverride, Operator: api.ClearanceOperatorExists}}
	merged, _, err = yamlkit.PatchMutationsGuarded(parseCorpus(t, downstream), nil, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, "settings", merged[0].Path("spec.template.spec.volumes.0.configMap.name").Data())
	assert.Nil(t, merged[0].Path("spec.template.spec.volumes.0.emptyDir").Data())
}

// TestMergeAnchorLocatesMovedElement covers what the anchor on a positional array element
// is for. The elements of an array with no declared merge key have no identity beyond
// where they sit, so a patch computed against one arrangement used to land on whatever
// occupied that position in the target. The anchor carries a digest of the element's
// content in the merge base, so a target that reordered the array — without editing the
// element itself — is still patched in the right place.
func TestMergeAnchorLocatesMovedElement(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	withArgs := func(args ...string) string {
		d := baseDep()
		var b strings.Builder
		b.WriteString("      - name: app\n        image: nginx:1.19\n        args:\n")
		for _, arg := range args {
			fmt.Fprintf(&b, "        - %s\n", arg)
		}
		d.Containers = b.String()
		return d.String()
	}

	base := withArgs("--alpha", "--beta", "--gamma")
	// Upstream changes the third argument.
	upstream := withArgs("--alpha", "--beta", "--gamma=2")
	// Downstream reordered, leaving every element's content alone.
	downstream := withArgs("--gamma", "--alpha", "--beta")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	merged, _, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, nil, provider, nil)
	require.NoError(t, err)

	args := merged[0].Path("spec.template.spec.containers.0.args")
	require.NotNil(t, args)
	values := []string{}
	for _, element := range args.Children() {
		values = append(values, fmt.Sprintf("%v", element.Data()))
	}
	assert.Equal(t, []string{"--gamma=2", "--alpha", "--beta"}, values,
		"the change belongs to the element the upstream edited, wherever the downstream moved it")
}

// TestMergeAnchorPrefersRecordedIndexAmongDuplicates covers an array holding several
// identical elements. They all match the same anchor, and the one the patch means is the
// one at the index it recorded — taking the first match would send a change meant for the
// second occurrence to the first.
func TestMergeAnchorPrefersRecordedIndexAmongDuplicates(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	withArgs := func(args ...string) string {
		d := baseDep()
		var b strings.Builder
		b.WriteString("      - name: app\n        image: nginx:1.19\n        args:\n")
		for _, arg := range args {
			fmt.Fprintf(&b, "        - %s\n", arg)
		}
		d.Containers = b.String()
		return d.String()
	}

	base := withArgs("--verbose", "--verbose", "--quiet")
	// Upstream changes the second of the two identical arguments.
	upstream := withArgs("--verbose", "--loud", "--quiet")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)
	merged, _, err := yamlkit.PatchMutations(parseCorpus(t, base), nil, patch, nil, provider, nil)
	require.NoError(t, err)

	args := merged[0].Path("spec.template.spec.containers.0.args")
	require.NotNil(t, args)
	values := []string{}
	for _, element := range args.Children() {
		values = append(values, fmt.Sprintf("%v", element.Data()))
	}
	assert.Equal(t, []string{"--verbose", "--loud", "--quiet"}, values)
}

// TestMergeArrayContextRefusesAShiftedIndex covers the other half of an anchor: what it
// records about the array around its element, and what that stops the resolver from doing.
//
// A positional removal names its element by index. Once the removal has been applied the
// element is gone, and the index it named holds the element that followed it — so replaying
// the same patch used to remove that one too, and the one after it on the next replay. A
// merge is not supposed to be an operation you can only afford to run once.
//
// The anchor records the length of the array the patch was computed against and the digests
// of the elements on either side. An array that has lost an element is no longer that
// length, and the elements around the index are no longer the recorded ones, so the removal
// finds nothing it can vouch for and reports an unresolved path instead of taking a
// bystander with it.
func TestMergeArrayContextRefusesAShiftedIndex(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	withArgs := func(args ...string) string {
		d := baseDep()
		var b strings.Builder
		b.WriteString("      - name: app\n        image: nginx:1.19\n        args:\n")
		for _, arg := range args {
			fmt.Fprintf(&b, "        - %s\n", arg)
		}
		d.Containers = b.String()
		return d.String()
	}
	argsOf := func(t *testing.T, doc gaby.Container) []string {
		t.Helper()
		array := doc[0].Path("spec.template.spec.containers.0.args")
		require.NotNil(t, array)
		values := []string{}
		for _, element := range array.Children() {
			values = append(values, fmt.Sprintf("%v", element.Data()))
		}
		return values
	}

	base := withArgs("--alpha", "--beta", "--gamma")
	// Upstream drops the first argument.
	upstream := withArgs("--beta", "--gamma")
	// The downstream customized every argument, so no digest in the patch matches anything
	// in it — the case the positional-array machinery exists for. The removal still has to
	// take the argument it means.
	downstream := withArgs("--alpha=1", "--beta=2", "--gamma=3")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), nil, patch, nil, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"--beta=2", "--gamma=3"}, argsOf(t, merged),
		"the array is the length the patch was computed against, so its indices still mean what the patch meant")
	assert.Empty(t, conflicts)

	// Replaying the same patch onto its own result must do nothing at all.
	again, replayConflicts, err := yamlkit.PatchMutations(reparse(t, merged), nil, patch, nil, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"--beta=2", "--gamma=3"}, argsOf(t, again),
		"the element the removal names is gone, and the argument that took its index is not it")
	assertConflictReasons(t, replayConflicts, []api.ConflictReason{api.ConflictReasonUnresolvedPath})
}

// TestMergeProtectionProtectsMergeKeyedPath covers the default override-preservation
// mechanism on a path inside a merge-keyed array — a container image, which is the single
// most commonly customized field in a variant.
//
// The stored MutationSources name such a path by merge key, while the path being applied
// has been resolved into numeric indices against the target document. Comparing the two
// forms directly never matches, so a protected path under any merge-keyed array used to be
// overwritten silently, with no ProtectedPath conflict to show for it. The e2e coverage
// missed it because the path it protects is spec.replicas, which has no array in it.
func TestMergeProtectionProtectsMergeKeyedPath(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	image := func(tag string) string {
		d := baseDep()
		d.Containers = strings.Replace(oneContainer, "nginx:1.19", tag, 1)
		return d.String()
	}
	base, upstream, downstream := image("nginx:1.19"), image("nginx:1.21"), image("nginx:custom")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	// The downstream's own diff from the base is what its MutationSources hold; mark it
	// protected, the way an edit that did not come from a clone or a merge is marked.
	protection, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
	require.NoError(t, err)
	for i := range protection {
		for path, info := range protection[i].PathMutationMap {
			info.Protected = true
			protection[i].PathMutationMap[path] = info
		}
	}

	merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), protection, patch, nil, provider, nil)
	require.NoError(t, err)

	assert.Equal(t, "nginx:custom", merged[0].Path("spec.template.spec.containers.0.image").Data(),
		"a protected path inside a merge-keyed array must survive the merge")
	assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonProtectedPath})
}

// sidecarContainer is a second container, added ahead of app so that app moves from index
// 0 to index 1 without anything about app itself changing.
const sidecarContainer = `      - name: logger
        image: fluentd:1.0
`

// TestMutationSourcesKeepOneEntryPerElementAcrossAnInsertion is the accumulation half of
// what protects a leaf inside a merge-keyed array.
//
// A Unit's MutationSources is built by folding each edit's diff onto the record with
// AddMutations, keyed by path. An associative segment's ;@index says where the element sat
// in the document the diff was computed against, not which element it is -- so keyed raw,
// one container acquired a second entry the moment a sidecar was inserted ahead of it. The
// first entry said ?name=app;@0.image and carried whatever protection its owner set; the
// second said ?name=app;@1.image and carried none. Nothing reconciled them: the protection
// lookups walked raw ancestors and missed the stale entry, and applyPathMutations folded
// both onto one canonical key with map iteration deciding which survived.
//
// Keying canonically is what collapses them, and it is a property of the record itself, so
// it is stated here rather than through a merge.
func TestMutationSourcesKeepOneEntryPerElementAcrossAnInsertion(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	withImage := func(containers, tag string) string {
		d := baseDep()
		d.Containers = strings.Replace(containers, "nginx:1.19", tag, 1)
		return d.String()
	}
	base := baseDep().String()
	// The downstream sets its own image, then takes a sidecar ahead of it, then changes
	// its image again -- the second edit naming the same container at its new position.
	edited := withImage(oneContainer, "nginx:custom")
	withSidecar := withImage(sidecarContainer+oneContainer, "nginx:custom")
	editedAgain := withImage(sidecarContainer+oneContainer, "nginx:custom2")

	stored := api.ResourceMutationList{}
	for step, pair := range [][2]string{{base, edited}, {edited, withSidecar}, {withSidecar, editedAgain}} {
		diff, err := yamlkit.ComputeMutations(parseCorpus(t, pair[0]), parseCorpus(t, pair[1]),
			int64(step+1), provider)
		require.NoError(t, err, "computing the downstream's diff for step %d", step+1)
		stored, _ = yamlkit.AddMutations(k8skit.NewK8sResourceProvider(), stored, diff)
	}

	require.Len(t, stored, 1, "one resource was edited")
	var imagePaths []api.ResolvedPath
	for path := range stored[0].PathMutationMap {
		if strings.HasSuffix(string(path), ".image") {
			imagePaths = append(imagePaths, path)
		}
	}
	slices.Sort(imagePaths)
	assert.Equal(t, []api.ResolvedPath{"spec.template.spec.containers.?name=app.image"}, imagePaths,
		"one element, one entry, named by merge key and not by where it sat")
}

// TestMergeProtectionSurvivesAnInsertionAheadOfIt is the merge half: a protected leaf
// inside a merge-keyed array stays the downstream's after a sidecar is inserted ahead of
// it upstream and the upstream also changes the leaf.
//
// Whether the entry carrying the protection is still there to be found is the accumulation
// half above, and stamping a newly written path with what the Unit already recorded for it
// is internal/views' preserveMutationProtection. What this states is the part yamlkit owns:
// given a record that protects the element, the merge withholds the change wherever the
// element has moved to.
func TestMergeProtectionSurvivesAnInsertionAheadOfIt(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	withImage := func(containers, tag string) string {
		d := baseDep()
		d.Containers = strings.Replace(containers, "nginx:1.19", tag, 1)
		return d.String()
	}
	base := baseDep().String()
	downstream := withImage(oneContainer, "nginx:custom")
	// The upstream adds a sidecar ahead of app and bumps app's image in the same change.
	upstream := withImage(sidecarContainer+oneContainer, "nginx:1.21")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	protection, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
	require.NoError(t, err)
	for i := range protection {
		for path, info := range protection[i].PathMutationMap {
			info.Protected = true
			protection[i].PathMutationMap[path] = info
		}
	}

	merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), protection, patch, nil, provider, nil)
	require.NoError(t, err)

	assert.Equal(t, "fluentd:1.0", merged[0].Path("spec.template.spec.containers.0.image").Data(),
		"the upstream's sidecar lands")
	assert.Equal(t, "nginx:custom", merged[0].Path("spec.template.spec.containers.1.image").Data(),
		"the protected image is still the downstream's, at the position the insertion moved it to")
	assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonProtectedPath})
}

// TestMergeProtectionSurvivesDuplicateStoredEntries covers the record a Unit already has
// when this code first runs against it: the two entries for one element that raw keying
// left behind, disagreeing about Protected.
//
// applyPathMutations folds stored protection onto canonical keys, and used to do it in map
// iteration order, so which of the two decided the merge was a coin flip -- hence the
// repetition, which is what makes the old behavior fail rather than pass half the time.
// The rule is that protection wins: an entry saying a path is its owner's is the one piece
// of the record a merge cannot re-derive from the data.
func TestMergeProtectionSurvivesDuplicateStoredEntries(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	image := func(tag string) string {
		d := baseDep()
		d.Containers = strings.Replace(oneContainer, "nginx:1.19", tag, 1)
		return d.String()
	}
	base, upstream, downstream := image("nginx:1.19"), image("nginx:1.21"), image("nginx:custom")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	storedProtection := func() api.ResourceMutationList {
		protection, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
		require.NoError(t, err)
		require.Len(t, protection, 1)
		imagePath := api.ResolvedPath("spec.template.spec.containers.?name=app;@0.image")
		info, ok := protection[0].PathMutationMap[imagePath]
		require.True(t, ok, "the downstream's diff names the image where it sat")
		info.Protected = true
		protection[0].PathMutationMap[imagePath] = info
		// The stale twin: the same element, recorded again after something was inserted
		// ahead of it, with no protection of its own.
		protection[0].PathMutationMap["spec.template.spec.containers.?name=app;@1.image"] = api.MutationInfo{
			MutationType: api.MutationTypeUpdate,
			Index:        3,
			Value:        "nginx:custom\n",
		}
		return protection
	}

	for range 20 {
		merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), storedProtection(), patch, nil, provider, nil)
		require.NoError(t, err)
		require.Equal(t, "nginx:custom", merged[0].Path("spec.template.spec.containers.0.image").Data(),
			"the protected entry decides, whichever order the duplicates are folded in")
		assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonProtectedPath})
	}
}

// guardTable builds a one-resource annotation table for the corpus Deployment.
func guardTable(guards map[api.ResolvedPath]map[string]string) api.PathAnnotationList {
	entry := api.ResourcePathAnnotations{
		Resource: api.ResourceInfo{
			ResourceType:             "apps/v1/Deployment",
			ResourceName:             "ns/web",
			ResourceNameWithoutScope: "web",
		},
		PathAnnotationMap: map[api.ResolvedPath]api.PathAnnotations{},
	}
	for path, entries := range guards {
		entry.PathAnnotationMap[path] = api.PathAnnotations{api.AnnotationKindGuard: entries}
	}
	return api.PathAnnotationList{entry}
}

// TestMergeExclusiveFieldGuardedSourceSwitch: a downstream that switched a volume to a source of
// its own keeps it against the upstream's change when it guards the source, whether the guard is
// on the member or on a field under it, which is where `cub unit update --guard` records one on the
// fields an edit sets. Clearing the member would remove the guarded value with it, as a Delete of
// the member would, so the member is held. A guarded field of a source the downstream inherited
// holds it the same way, and holds it whole: the upstream's removal of the source is part of the
// switch, and is withheld with it, so the volume is not left with a source missing its name. Without a guard the upstream's change applies: a switch
// of source clears the downstream's, with subtraction too, since the downstream's record of the
// fields it set is not a choice of the member; and a field the upstream added to the source the
// downstream left comes back with the source it belongs to.
func TestMergeExclusiveFieldGuardedSourceSwitch(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	volume := func(source string) string {
		d := baseDep()
		d.PodExtra = "      volumes:\n      - name: data\n" + source
		return d.String()
	}
	const (
		emptyDir         = "        emptyDir: {}\n"
		sizedEmptyDir    = "        emptyDir:\n          sizeLimit: 2Gi\n"
		configMap        = "        configMap:\n          name: settings\n"
		optionalConfig   = "        configMap:\n          name: settings\n          optional: true\n"
		secret           = "        secret:\n          secretName: app\n"
		volumePath       = "spec.template.spec.volumes.0"
		guardedPathStart = "spec.template.spec.volumes.?name=data."
	)
	cases := []struct {
		name                       string
		base, upstream, downstream string
		guard                      string // the path under the volume the downstream guards, or ""
		subtract                   bool
		want                       map[string]any // the volume's sources after the merge, by name
		wantReason                 api.ConflictReason
		// The paths under the volume reported with wantReason, when the case checks them.
		wantPaths []string
	}{
		{
			name: "upstream switches source, downstream chose one with fields, unguarded, subtracted",
			base: emptyDir, upstream: configMap, downstream: secret, subtract: true,
			want:       map[string]any{"configMap": map[string]any{"name": "settings"}},
			wantReason: api.ConflictReasonExclusiveCleared,
		},
		{
			name: "upstream sizes the source downstream switched away from, subtracted",
			base: emptyDir, upstream: sizedEmptyDir, downstream: secret, subtract: true,
			want:       map[string]any{"secret": map[string]any{"secretName": "app"}},
			wantReason: api.ConflictReasonSubtracted,
		},
		{
			name: "upstream switches source, downstream guards its source",
			base: emptyDir, upstream: configMap, downstream: secret, guard: "secret",
			want:       map[string]any{"secret": map[string]any{"secretName": "app"}},
			wantReason: api.ConflictReasonExclusiveWithheld,
		},
		{
			name: "upstream switches source, downstream guards its source, subtracted",
			base: emptyDir, upstream: configMap, downstream: secret, guard: "secret", subtract: true,
			want:       map[string]any{"secret": map[string]any{"secretName": "app"}},
			wantReason: api.ConflictReasonExclusiveWithheld,
		},
		{
			name: "upstream switches source, downstream guards a field of its source",
			base: emptyDir, upstream: configMap, downstream: secret, guard: "secret.secretName",
			want:       map[string]any{"secret": map[string]any{"secretName": "app"}},
			wantReason: api.ConflictReasonExclusiveWithheld,
		},
		{
			name: "upstream switches source, downstream guards a field of its source, subtracted",
			base: emptyDir, upstream: configMap, downstream: secret, guard: "secret.secretName", subtract: true,
			want:       map[string]any{"secret": map[string]any{"secretName": "app"}},
			wantReason: api.ConflictReasonExclusiveWithheld,
		},
		{
			name: "upstream switches source, downstream guards a field it tuned in the inherited source",
			base: configMap, upstream: secret, downstream: optionalConfig, guard: "configMap.optional",
			want:       map[string]any{"configMap": map[string]any{"name": "settings", "optional": true}},
			wantReason: api.ConflictReasonExclusiveWithheld,
			wantPaths:  []string{"configMap.name", "secret.secretName"},
		},
		{
			name: "upstream switches source, downstream guards a field it tuned in the inherited source, subtracted",
			base: configMap, upstream: secret, downstream: optionalConfig, guard: "configMap.optional", subtract: true,
			want:       map[string]any{"configMap": map[string]any{"name": "settings", "optional": true}},
			wantReason: api.ConflictReasonExclusiveWithheld,
			wantPaths:  []string{"configMap.name", "secret.secretName"},
		},
		{
			name: "upstream switches source, downstream tuned the inherited source, unguarded",
			base: configMap, upstream: secret, downstream: optionalConfig,
			want:       map[string]any{"secret": map[string]any{"secretName": "app"}},
			wantReason: api.ConflictReasonExclusiveCleared,
		},
		{
			name: "upstream changes the source downstream switched away from, unguarded",
			base: configMap, upstream: optionalConfig, downstream: emptyDir,
			want:       map[string]any{"configMap": map[string]any{"optional": true}},
			wantReason: api.ConflictReasonExclusiveCleared,
		},
		{
			name: "upstream changes the source downstream switched away from, downstream guards its source",
			base: configMap, upstream: optionalConfig, downstream: emptyDir, guard: "emptyDir",
			want:       map[string]any{"emptyDir": map[string]any{}},
			wantReason: api.ConflictReasonExclusiveWithheld,
		},
		{
			name: "upstream changes the source downstream switched away from, downstream guards its source, subtracted",
			base: configMap, upstream: optionalConfig, downstream: emptyDir, guard: "emptyDir", subtract: true,
			want:       map[string]any{"emptyDir": map[string]any{}},
			wantReason: api.ConflictReasonSubtracted,
		},
		{
			name: "upstream changes the source downstream switched away from, downstream guards a field of its source",
			base: configMap, upstream: optionalConfig, downstream: sizedEmptyDir, guard: "emptyDir.sizeLimit",
			want:       map[string]any{"emptyDir": map[string]any{"sizeLimit": "2Gi"}},
			wantReason: api.ConflictReasonExclusiveWithheld,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base, upstream, downstream := volume(tc.base), volume(tc.upstream), volume(tc.downstream)
			patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
			require.NoError(t, err)
			var subtracted api.ResourceMutationList
			if tc.subtract {
				subtracted, err = yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
				require.NoError(t, err)
			}
			var guards *yamlkit.GuardFilter
			if tc.guard != "" {
				guards = &yamlkit.GuardFilter{Annotations: guardTable(map[api.ResolvedPath]map[string]string{
					api.ResolvedPath(guardedPathStart + tc.guard): {api.GuardKeyOverride: api.GuardOverrideUpstream},
				})}
			}
			merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, downstream), nil, patch,
				subtracted, guards, provider, nil)
			require.NoError(t, err)
			got, ok := merged[0].Path(volumePath).Data().(map[string]any)
			require.True(t, ok, "the volume is a mapping")
			delete(got, "name")
			assert.Equal(t, tc.want, got)
			var reasons []api.ConflictReason
			var paths []string
			for _, conflict := range conflicts {
				reasons = append(reasons, conflict.Reason)
				if conflict.Reason == tc.wantReason {
					paths = append(paths, strings.TrimPrefix(string(conflict.Path), guardedPathStart[:len(guardedPathStart)-1]+";@0."))
				}
			}
			assert.Contains(t, reasons, tc.wantReason)
			if tc.wantPaths != nil {
				assert.ElementsMatch(t, tc.wantPaths, paths)
			}
		})
	}
}

// TestGuardedConflictSaysWhatTheTargetKeeps: a change a guard withholds is reported with the
// target's record of the path, which carries the value it keeps, as a protected path's was. A
// promotion preview reads it to say what the variant keeps instead of the incoming value.
func TestGuardedConflictSaysWhatTheTargetKeeps(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	image := func(tag string) string {
		d := baseDep()
		d.Containers = strings.Replace(oneContainer, "nginx:1.19", tag, 1)
		return d.String()
	}
	base, upstream, downstream := image("nginx:1.19"), image("nginx:1.21"), image("nginx:custom")
	const imagePath = api.ResolvedPath("spec.template.spec.containers.?name=app.image")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)
	record, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 2, provider)
	require.NoError(t, err)

	guards := &yamlkit.GuardFilter{
		Annotations: guardTable(map[api.ResolvedPath]map[string]string{
			imagePath: {api.GuardKeyOverride: api.GuardOverrideUpstream},
		}),
	}
	_, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, downstream), record, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)
	require.Len(t, conflicts, 1)
	assert.Equal(t, api.ConflictReasonGuarded, conflicts[0].Reason)
	require.NotNil(t, conflicts[0].Target, "the conflict says what the target has at the path")
	assert.Equal(t, "nginx:custom", strings.TrimSpace(conflicts[0].Target.Value))
	assert.Equal(t, int64(2), conflicts[0].Target.Index, "and which of its Mutations wrote it")
	assert.Equal(t, "nginx:1.21", strings.TrimSpace(conflicts[0].Source.Value))
}

// TestGuardDoesNotWithholdWhatThePathHas: a change that writes the value a guarded path already
// has, in another form, writes nothing and is not withheld. A document saved whole rewrites every
// value, and one quoted in the stored data and plain in the saved document is the same value;
// reported as withheld, it would ask the reader to clear a guard for nothing.
func TestGuardDoesNotWithholdWhatThePathHas(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	const stored = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: ns
spec:
  minReadySeconds: "10"
  template:
    spec:
      containers:
      - name: app
        image: "nginx:1.19"
`
	saved := strings.Replace(strings.Replace(stored, `"nginx:1.19"`, `nginx:1.19`, 1), `"10"`, `"42"`, 1)
	patch, err := yamlkit.ComputeMutations(parseCorpus(t, stored), parseCorpus(t, saved), 1, provider)
	require.NoError(t, err)
	guards := &yamlkit.GuardFilter{
		Annotations: guardTable(map[api.ResolvedPath]map[string]string{
			"spec.template.spec.containers.?name=app.image": {api.GuardKeyOverride: api.GuardOverrideExternal},
			"spec.minReadySeconds":                          {api.GuardKeyOverride: api.GuardOverrideExternal},
		}),
	}
	merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, stored), nil, patch, nil, guards, provider, nil)
	require.NoError(t, err)
	require.Len(t, conflicts, 1, "only the change of value is withheld")
	assert.Equal(t, api.ResolvedPath("spec.minReadySeconds"), conflicts[0].Path)
	assert.Equal(t, "10", merged[0].Path("spec.minReadySeconds").Data())
	assert.Equal(t, "nginx:1.19", merged[0].Path("spec.template.spec.containers.0.image").Data())
}

// TestMergeWithheldByAGuard is the first thing a guard has to do: stop a merge from overwriting
// a value whose reason the merge does not know about, and say which reason stopped it.
//
// The motivating case from the design, in the form it actually occurs: the image is maintained
// by a TransformPaths Link, and an UpgradeUnit merge from the base must not overwrite it. Today
// that needs a WhereMutation expression restating the arrangement on the Link; the guard states
// it once, on the path.
func TestMergeWithheldByAGuard(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	image := func(tag string) string {
		d := baseDep()
		d.Containers = strings.Replace(oneContainer, "nginx:1.19", tag, 1)
		return d.String()
	}
	base, upstream, downstream := image("nginx:1.19"), image("nginx:1.21"), image("nginx:custom")
	const imagePath = api.ResolvedPath("spec.template.spec.containers.?name=app.image")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	guards := &yamlkit.GuardFilter{
		Annotations: guardTable(map[api.ResolvedPath]map[string]string{
			imagePath: {"owner": "transform-link"},
		}),
	}

	// The upgrade carries no clearance, so it is not cleared for the reason the image holds
	// its value, and the write is withheld.
	merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, downstream), nil, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, "nginx:custom", merged[0].Path("spec.template.spec.containers.0.image").Data(),
		"a guarded path the merge is not cleared for keeps its value")
	require.Len(t, conflicts, 1)
	assert.Equal(t, api.ConflictReasonGuarded, conflicts[0].Reason)
	require.NotNil(t, conflicts[0].Guard, "the report says which reason stopped the write")
	assert.Equal(t, "owner", conflicts[0].Guard.Key)
	assert.Equal(t, "transform-link", conflicts[0].Guard.Value)

	// The Link that maintains the field carries the matching clearance, so it writes.
	guards.Clearance = api.Clearance{{
		Key: "owner", Operator: api.ClearanceOperatorIn, Values: []string{"transform-link"},
	}}
	merged, conflicts, err = yamlkit.PatchMutationsGuarded(parseCorpus(t, downstream), nil, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, "nginx:1.21", merged[0].Path("spec.template.spec.containers.0.image").Data(),
		"an operation cleared for the reason may write the path")
	assert.Empty(t, conflicts)
}

// TestGuardCoversAPathAddedLater is what makes a guard policy rather than a description: guard a
// subtree, and something added inside it afterwards is guarded too. A per-path record written
// when the guard was set could not do this, because the path did not exist to be recorded.
func TestGuardCoversAPathAddedLater(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	base := baseDep().String()
	// The upstream adds a sidecar with its own image.
	upstream := func() string {
		d := baseDep()
		d.Containers = sidecarContainer + oneContainer
		return d.String()
	}()

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	// The guard is on the containers array, written before the sidecar existed.
	guards := &yamlkit.GuardFilter{
		Annotations: guardTable(map[api.ResolvedPath]map[string]string{
			"spec.template.spec.containers": {"policy-exception": "reviewed-images"},
		}),
	}

	merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, base), nil, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)

	assert.NotEmpty(t, conflicts, "the guard on the array covers what the patch adds inside it")
	for _, conflict := range conflicts {
		assert.Equal(t, api.ConflictReasonGuarded, conflict.Reason)
		require.NotNil(t, conflict.Guard)
		assert.Equal(t, "policy-exception", conflict.Guard.Key)
	}
	assert.Equal(t, 1, len(merged[0].Path("spec.template.spec.containers").Children()),
		"the sidecar was not added")
}

// TestUnguardedPathsAreUntouchedByTheFilter is the property that makes this affordable: a Unit
// with no guards merges exactly as it did before, and a guard on one path does not disturb any
// other.
func TestUnguardedPathsAreUntouchedByTheFilter(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	base := baseDep().String()
	upstream := func() string {
		d := baseDep()
		d.Replicas = 7
		d.Containers = strings.Replace(oneContainer, "nginx:1.19", "nginx:1.21", 1)
		return d.String()
	}()

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	// Guard the image only. The replica count is not guarded and must merge untouched.
	guards := &yamlkit.GuardFilter{
		Annotations: guardTable(map[api.ResolvedPath]map[string]string{
			"spec.template.spec.containers.?name=app.image": {"owner": "transform-link"},
		}),
	}
	merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, base), nil, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, 7, merged[0].Path("spec.replicas").Data(), "an unguarded path is the merge's to update")
	assert.Equal(t, "nginx:1.19", merged[0].Path("spec.template.spec.containers.0.image").Data())
	require.Len(t, conflicts, 1, "only the guarded path is reported")

	// And an empty table is the same as no filter at all.
	empty := &yamlkit.GuardFilter{Annotations: api.PathAnnotationList{}}
	mergedUnguarded, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, base), nil, patch, nil,
		empty, provider, nil)
	require.NoError(t, err)
	assert.Empty(t, conflicts)
	mergedPlain, _, err := yamlkit.PatchMutations(parseCorpus(t, base), nil, patch, nil, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, mergedPlain.String(), mergedUnguarded.String(),
		"a Unit that has never been guarded merges exactly as it did before")
}

// resourceGuardTable builds a one-resource annotation table whose guards sit on the resource
// as a whole rather than on any path -- the empty-path entry, which covers every path in the
// resource that has no more specific one.
func resourceGuardTable(entries map[string]string) api.PathAnnotationList {
	table := guardTable(nil)
	table[0].ResourceAnnotations = api.PathAnnotations{api.AnnotationKindGuard: entries}
	return table
}

// TestGuardSurvivesAnInsertionAheadOfIt is the guard half of what
// TestMergeProtectionSurvivesAnInsertionAheadOfIt states for protection, and it is the test
// under the design's load-bearing claim that annotation paths need no positional anchor.
//
// A guard is stored canonically -- ?name=app.image, never ?name=app;@0.image -- precisely so
// that inserting a sidecar ahead of the container it names does not move the guard off it.
// Protection needed a canonicalization pass and a duplicate-entry rule to get here, because
// its record is rewritten by every write; a guard's is not, so the property should hold by
// construction. "Should hold by construction" is the kind of claim that stops holding
// silently, which is why it is stated here.
func TestGuardSurvivesAnInsertionAheadOfIt(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	withImage := func(containers, tag string) string {
		d := baseDep()
		d.Containers = strings.Replace(containers, "nginx:1.19", tag, 1)
		return d.String()
	}
	base := baseDep().String()
	downstream := withImage(oneContainer, "nginx:custom")
	// The upstream adds a sidecar ahead of app and bumps app's image in the same change, so
	// app moves from index 0 to index 1 while the patch also targets it.
	upstream := withImage(sidecarContainer+oneContainer, "nginx:1.21")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	guards := &yamlkit.GuardFilter{
		Annotations: guardTable(map[api.ResolvedPath]map[string]string{
			"spec.template.spec.containers.?name=app.image": {"owner": "transform-link"},
		}),
	}

	merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, downstream), nil, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, "fluentd:1.0", merged[0].Path("spec.template.spec.containers.0.image").Data(),
		"the upstream's sidecar lands: it is not what the guard is about")
	assert.Equal(t, "nginx:custom", merged[0].Path("spec.template.spec.containers.1.image").Data(),
		"the guarded image is still the downstream's, at the position the insertion moved it to")
	assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonGuarded})

	// And the clearance still reaches the element after it moved, or the guard would be a
	// wall rather than a question: a merge that knows the reason writes the path.
	guards.Clearance = api.Clearance{{
		Key: "owner", Operator: api.ClearanceOperatorIn, Values: []string{"transform-link"},
	}}
	merged, conflicts, err = yamlkit.PatchMutationsGuarded(parseCorpus(t, downstream), nil, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, "nginx:1.21", merged[0].Path("spec.template.spec.containers.1.image").Data(),
		"a cleared merge writes the moved element")
	assert.Empty(t, conflicts)
}

// TestGuardHoldsALeafUnderACoarsePatch is the guard half of TestMergeCoarsePatchProtectsALeaf.
//
// The source's diff is one entry for a whole block, because that is what a block rewrite
// produces. Splitting it so that a guard on one field inside the block withholds that field
// and nothing else is the part yamlkit owns, and it is a separate code path from the leaf
// case: the entry the filter is looking at names an ancestor of the guarded path, not the
// path itself.
func TestGuardHoldsALeafUnderACoarsePatch(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	route := func(tls string) string {
		return "apiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n  name: web\n  namespace: ns\nspec:\n  routes:\n  - match: Host(`a.example.com`)\n  tlsConfig: " + tls
	}
	base := route("none\n")
	downstream := route("\n    secretName: local-tls\n")
	upstream := route("\n    secretName: upstream-tls\n    caBundle: up-ca\n")

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)
	require.Contains(t, patch[0].PathMutationMap, api.ResolvedPath("spec.tlsConfig"),
		"the case only means anything while the source's entry is the whole block")

	// The guard names the one field, and the table is not derived from any diff -- which is
	// the difference from protection, where the operator has to narrow a coarse entry first.
	table := guardTable(map[api.ResolvedPath]map[string]string{
		"spec.tlsConfig.secretName": {"policy-exception": "local-tls"},
	})
	table[0].Resource = api.ResourceInfo{
		ResourceType:             "traefik.io/v1alpha1/IngressRoute",
		ResourceName:             "ns/web",
		ResourceNameWithoutScope: "web",
	}

	merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, downstream), nil, patch, nil,
		&yamlkit.GuardFilter{Annotations: table}, provider, nil)
	require.NoError(t, err)
	tls := merged[0].Path("spec.tlsConfig")
	require.NotNil(t, tls)
	assert.Equal(t, "local-tls", fmt.Sprintf("%v", tls.Path("secretName").Data()),
		"the guarded field keeps the value whose reason the merge does not know")
	assert.Equal(t, "up-ca", fmt.Sprintf("%v", tls.Path("caBundle").Data()),
		"and the rest of the block still comes from the source")
	assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonGuarded})
	for _, conflict := range conflicts {
		assert.Equal(t, api.ResolvedPath("spec.tlsConfig.secretName"), conflict.Path,
			"the conflict names the field that was withheld, not the block it sat in")
	}
}

// TestHeldKeyUnderAnEmptyMap: a guard or protection on a key the target does not have yet holds
// that key, and only that key, when the map it would go in is empty or missing. A diff records a
// map filled where there was an empty one a key at a time; one recorded before that holds a single
// Update of the whole map, which the merge splits, and each case is run on both.
func TestHeldKeyUnderAnEmptyMap(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	deployment := func(metadata, spec string) string {
		return "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: ns\n" +
			metadata + "spec:\n  replicas: 1\n" + spec
	}
	const (
		annotations    = "  annotations:\n    example.com/key: new\n    example.com/other: new\n"
		podAnnotations = "  template:\n    metadata:\n      annotations:\n" +
			"        example.com/key: new\n        example.com/other: new\n"
	)
	for _, tc := range []struct {
		name                       string
		base, downstream, upstream string
		parent                     string
		coarse                     api.ResolvedPath // the whole-map entry an older diff recorded, if any
	}{
		{
			name:       "empty map",
			base:       deployment("  annotations: {}\n", ""),
			downstream: deployment("  annotations: {}\n", ""),
			upstream:   deployment(annotations, ""),
			parent:     "metadata.annotations",
			coarse:     "metadata.annotations",
		},
		{
			name:       "null map",
			base:       deployment("  annotations: null\n", ""),
			downstream: deployment("  annotations: null\n", ""),
			upstream:   deployment(annotations, ""),
			parent:     "metadata.annotations",
			coarse:     "metadata.annotations",
		},
		{
			name:       "nested map under an empty one",
			base:       deployment("", "  template: {}\n"),
			downstream: deployment("", "  template: {}\n"),
			upstream:   deployment("", podAnnotations),
			parent:     "spec.template.metadata.annotations",
			coarse:     "spec.template",
		},
		{
			name:       "empty map inside the target's own",
			base:       deployment("", "  template: {}\n"),
			downstream: deployment("", "  template:\n    metadata:\n      annotations: {}\n"),
			upstream:   deployment("", podAnnotations),
			parent:     "spec.template.metadata.annotations",
			coarse:     "spec.template",
		},
		{
			name:       "no map at all",
			base:       deployment("", ""),
			downstream: deployment("", ""),
			upstream:   deployment(annotations, ""),
			parent:     "metadata.annotations",
		},
	} {
		held := api.ResolvedPath(tc.parent + ".example~1com/key")
		protection := api.ResourceMutationList{{
			Resource:             guardTable(nil)[0].Resource,
			ResourceMutationInfo: api.MutationInfo{MutationType: api.MutationTypeUpdate},
			PathMutationMap: api.MutationMap{
				held: api.MutationInfo{MutationType: api.MutationTypeUpdate, Protected: true},
			},
		}}
		guards := &yamlkit.GuardFilter{
			Annotations: guardTable(map[api.ResolvedPath]map[string]string{
				held: {"Override": "Upstream"},
			}),
		}
		recordings := []string{"recorded"}
		if tc.coarse != "" {
			recordings = append(recordings, "whole map")
		}
		for _, hold := range []struct {
			name       string
			protection api.ResourceMutationList
			guards     *yamlkit.GuardFilter
			reason     api.ConflictReason
		}{
			{"guard", nil, guards, api.ConflictReasonGuarded},
			{"protection", protection, nil, api.ConflictReasonProtectedPath},
		} {
			for _, recording := range recordings {
				t.Run(tc.name+"/"+hold.name+"/"+recording, func(t *testing.T) {
					patch, err := yamlkit.ComputeMutations(parseCorpus(t, tc.base), parseCorpus(t, tc.upstream), 1, provider)
					require.NoError(t, err)
					if recording == "whole map" {
						paths := patch[0].PathMutationMap
						for path := range paths {
							if strings.HasPrefix(string(path), string(tc.coarse)+".") {
								delete(paths, path)
							}
						}
						paths[tc.coarse] = api.MutationInfo{MutationType: api.MutationTypeUpdate, Index: 1,
							Value: parseCorpus(t, tc.upstream)[0].Path(string(tc.coarse)).String()}
					}

					merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, tc.downstream),
						hold.protection, patch, nil, hold.guards, provider, nil)
					require.NoError(t, err)
					assert.False(t, merged[0].ExistsP(string(held)), "the held key is not added")
					other := merged[0].Path(tc.parent + ".example~1com/other")
					require.NotNil(t, other, "its sibling still lands")
					assert.Equal(t, "new", other.Data())
					require.Len(t, conflicts, 1)
					assert.Equal(t, hold.reason, conflicts[0].Reason)
					assert.Equal(t, held, conflicts[0].Path)
				})
			}
		}
	}
}

// TestSplitKeepsTheSourcesOrder: a write split around a guard leaves its merge-keyed lists in the
// source's order, which is the order init containers run in.
func TestSplitKeepsTheSourcesOrder(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	deployment := func(template string) string {
		return "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: ns\nspec:\n  template:" + template
	}
	upstream := deployment("\n    metadata:\n      annotations:\n        example.com/key: new\n    spec:\n" +
		"      initContainers:\n      - name: migrate\n        image: m:1\n      - name: check\n        image: c:1\n")
	patch, err := yamlkit.ComputeMutations(parseCorpus(t, deployment(" {}\n")), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)
	guards := &yamlkit.GuardFilter{
		Annotations: guardTable(map[api.ResolvedPath]map[string]string{
			"spec.template.metadata.annotations.example~1com/key": {"Override": "Upstream"},
		}),
	}
	for name, template := range map[string]string{
		"empty map":     " {}\n",
		"map with keys": "\n    metadata:\n      labels:\n        app: web\n",
	} {
		t.Run(name, func(t *testing.T) {
			merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, deployment(template)), nil, patch,
				nil, guards, provider, nil)
			require.NoError(t, err)
			assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonGuarded})
			var got []string
			for _, container := range merged[0].Path("spec.template.spec.initContainers").Children() {
				got = append(got, fmt.Sprintf("%v", container.Path("name").Data()))
			}
			assert.Equal(t, []string{"migrate", "check"}, got)
		})
	}
}

// TestGuardInsideANewListElement: a guard on a field of an element the target does not have yet
// withholds the element whole, and nothing else the source changed.
func TestGuardInsideANewListElement(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	const logger = "spec.template.spec.containers.?name=logger"
	upstream := baseDep()
	upstream.Replicas = 7
	upstream.Containers = oneContainer + sidecarContainer +
		"        env:\n        - name: TOKEN\n          value: upstream\n"
	upstream.PodExtra = "      volumes:\n      - name: cache\n        emptyDir: {}\n"
	patch, err := yamlkit.ComputeMutations(parseCorpus(t, baseDep().String()),
		parseCorpus(t, upstream.String()), 1, provider)
	require.NoError(t, err)

	for _, tc := range []struct {
		name                string
		guarded             api.ResolvedPath
		clearance           api.Clearance
		containers, volumes int
		withheld            string
	}{
		{name: "field", guarded: logger + ".image", containers: 1, volumes: 1, withheld: logger},
		{name: "field of a nested element", guarded: logger + ".env.?name=TOKEN.value",
			containers: 1, volumes: 1, withheld: logger},
		{name: "list the target does not have", guarded: "spec.template.spec.volumes.?name=cache.emptyDir",
			containers: 2, volumes: 0, withheld: "spec.template.spec.volumes.?name=cache"},
		{name: "field the element does not have", guarded: logger + ".command", containers: 2, volumes: 1},
		{name: "cleared", guarded: logger + ".image", containers: 2, volumes: 1,
			clearance: api.Clearance{{
				Key: "Override", Operator: api.ClearanceOperatorIn, Values: []string{"Upstream"},
			}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guards := &yamlkit.GuardFilter{
				Annotations: guardTable(map[api.ResolvedPath]map[string]string{
					tc.guarded: {"Override": "Upstream"},
				}),
				Clearance: tc.clearance,
			}
			merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, baseDep().String()),
				nil, patch, nil, guards, provider, nil)
			require.NoError(t, err)
			assert.Len(t, merged[0].Path("spec.template.spec.containers").Children(), tc.containers)
			assert.Len(t, merged[0].Path("spec.template.spec.volumes").Children(), tc.volumes)
			assert.Equal(t, 7, merged[0].Path("spec.replicas").Data(), "unrelated changes land")
			if tc.withheld == "" {
				assert.Empty(t, conflicts)
				return
			}
			require.Len(t, conflicts, 1)
			assert.Equal(t, api.ConflictReasonGuarded, conflicts[0].Reason)
			assert.Equal(t, api.ResolvedPath(tc.withheld), yamlkit.CanonicalMutationPath(conflicts[0].Path))
		})
	}
}

// TestGuardInsideAListWithNoMergeKey: a write that adds an element at a guarded position, or
// replaces a list holding a guarded value, is withheld whole, and nothing else the source changed.
func TestGuardInsideAListWithNoMergeKey(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	route := func(host string) string {
		return "  - match: Host(`" + host + "`)\n    kind: Rule\n    services:\n    - name: " + host + "\n"
	}
	ingress := func(priority int, routes ...string) string {
		out := fmt.Sprintf("apiVersion: traefik.io/v1alpha1\nkind: IngressRoute\nmetadata:\n  name: web\n"+
			"  namespace: ns\nspec:\n  priority: %d\n", priority)
		if len(routes) > 0 {
			out += "  routes:\n" + strings.Join(routes, "")
		}
		return out
	}
	a, b := route("a"), route("b")
	for _, tc := range []struct {
		name                       string
		base, downstream, upstream string
		guarded                    api.ResolvedPath
		clearance                  api.Clearance
		want                       []string // the services the routes name, in order
		withheld                   bool
	}{
		{name: "appended element", base: ingress(1, a), downstream: ingress(1, a), upstream: ingress(7, a, b),
			guarded: "spec.routes.1.match", want: []string{"a"}, withheld: true},
		{name: "new list", base: ingress(1), downstream: ingress(1), upstream: ingress(7, a),
			guarded: "spec.routes.0.match", withheld: true},
		{name: "list over the target's own", base: ingress(1), downstream: ingress(1, a), upstream: ingress(7, b),
			guarded: "spec.routes.0.match", want: []string{"a"}, withheld: true},
		{name: "list that keeps the guarded value", base: ingress(1), downstream: ingress(1, a),
			upstream: ingress(7, a, b), guarded: "spec.routes.0.match", want: []string{"a", "b"}},
		{name: "element inserted ahead of the guarded one", base: ingress(1, a), downstream: ingress(1, a),
			upstream: ingress(7, b, a), guarded: "spec.routes.0.match", want: []string{"b", "a"}},
		{name: "field the element does not have", base: ingress(1, a), downstream: ingress(1, a),
			upstream: ingress(7, a, b), guarded: "spec.routes.1.middlewares", want: []string{"a", "b"}},
		{name: "cleared", base: ingress(1, a), downstream: ingress(1, a), upstream: ingress(7, a, b),
			guarded: "spec.routes.1.match", want: []string{"a", "b"},
			clearance: api.Clearance{{
				Key: "Override", Operator: api.ClearanceOperatorIn, Values: []string{"Upstream"},
			}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patch, err := yamlkit.ComputeMutations(parseCorpus(t, tc.base), parseCorpus(t, tc.upstream), 1, provider)
			require.NoError(t, err)
			table := guardTable(map[api.ResolvedPath]map[string]string{tc.guarded: {"Override": "Upstream"}})
			table[0].Resource = api.ResourceInfo{
				ResourceType:             "traefik.io/v1alpha1/IngressRoute",
				ResourceName:             "ns/web",
				ResourceNameWithoutScope: "web",
			}
			merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, tc.downstream), nil, patch, nil,
				&yamlkit.GuardFilter{Annotations: table, Clearance: tc.clearance}, provider, nil)
			require.NoError(t, err)
			var got []string
			for _, element := range merged[0].Path("spec.routes").Children() {
				got = append(got, fmt.Sprintf("%v", element.Path("services.0.name").Data()))
			}
			assert.Equal(t, tc.want, got)
			assert.Equal(t, 7, merged[0].Path("spec.priority").Data(), "unrelated changes land")
			if !tc.withheld {
				assert.Empty(t, conflicts)
				return
			}
			require.Len(t, conflicts, 1)
			assert.Equal(t, api.ConflictReasonGuarded, conflicts[0].Reason)
		})
	}
}

// TestGuardAtTheResourceLevelWithholdsEveryPathInIt is the guard half of
// TestProtection_ResourceLevelProtectedSkipsResource: the empty-path entry is the coarsest
// statement there is, and every path in the resource inherits it.
//
// It is also the entry a change stamps when it writes a resource as a whole, so what it
// covers afterwards is worth stating rather than inferring from GuardsForPath alone.
func TestGuardAtTheResourceLevelWithholdsEveryPathInIt(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	base := baseDep().String()
	upstream := func() string {
		d := baseDep()
		d.Replicas = 7
		d.Containers = strings.Replace(oneContainer, "nginx:1.19", "nginx:1.21", 1)
		return d.String()
	}()

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	guards := &yamlkit.GuardFilter{
		Annotations: resourceGuardTable(map[string]string{"policy-exception": "pinned"}),
	}
	merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, base), nil, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, 2, merged[0].Path("spec.replicas").Data(),
		"a path with no entry of its own inherits the resource's guard")
	assert.Equal(t, "nginx:1.19", merged[0].Path("spec.template.spec.containers.0.image").Data())
	require.NotEmpty(t, conflicts)
	for _, conflict := range conflicts {
		assert.Equal(t, api.ConflictReasonGuarded, conflict.Reason)
	}

	// Clearing the resource's reason clears every path under it, there being one reason.
	guards.Clearance = api.Clearance{{
		Key: "policy-exception", Operator: api.ClearanceOperatorIn, Values: []string{"pinned"},
	}}
	merged, conflicts, err = yamlkit.PatchMutationsGuarded(parseCorpus(t, base), nil, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, 7, merged[0].Path("spec.replicas").Data())
	assert.Equal(t, "nginx:1.21", merged[0].Path("spec.template.spec.containers.0.image").Data())
	assert.Empty(t, conflicts)
}

// TestGuardAtTheResourceLevelHoldsTheResource: a guard on the resource as a whole holds the
// resource itself, not only the paths in it. The upstream deleting it does not delete it here,
// and a resource the downstream deleted and guarded is not added back. Cleared, both land.
func TestGuardAtTheResourceLevelHoldsTheResource(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	deployment := baseDep().String()
	serviceAccount := "apiVersion: v1\nkind: ServiceAccount\nmetadata:\n  name: web\n  namespace: ns\n"
	both := deployment + "---\n" + serviceAccount
	guards := func() *yamlkit.GuardFilter {
		table := resourceGuardTable(map[string]string{api.GuardKeyOverride: api.GuardOverrideUpstream})
		table[0].Resource = api.ResourceInfo{ResourceType: "v1/ServiceAccount", ResourceName: "ns/web", ResourceNameWithoutScope: "web"}
		return &yamlkit.GuardFilter{Annotations: table}
	}
	serviceAccounts := func(docs gaby.Container) int {
		n := 0
		for _, doc := range docs {
			if doc.Path("kind").Data() == "ServiceAccount" {
				n++
			}
		}
		return n
	}

	// The upstream deletes the ServiceAccount the downstream holds.
	deletion, err := yamlkit.ComputeMutations(parseCorpus(t, both), parseCorpus(t, deployment), 1, provider)
	require.NoError(t, err)
	merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, both), nil, deletion, nil, guards(), provider, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, serviceAccounts(merged), "a guarded resource is not deleted")
	require.Len(t, conflicts, 1)
	assert.Equal(t, api.ConflictReasonGuarded, conflicts[0].Reason)
	assert.Equal(t, api.GuardKeyOverride, conflicts[0].Guard.Key)

	// The upstream adds a ServiceAccount the downstream deleted and holds deleted.
	addition, err := yamlkit.ComputeMutations(parseCorpus(t, deployment), parseCorpus(t, both), 1, provider)
	require.NoError(t, err)
	merged, conflicts, err = yamlkit.PatchMutationsGuarded(parseCorpus(t, deployment), nil, addition, nil, guards(), provider, nil)
	require.NoError(t, err)
	assert.Equal(t, 0, serviceAccounts(merged), "a resource held deleted is not added back")
	require.Len(t, conflicts, 1)
	assert.Equal(t, api.ConflictReasonGuarded, conflicts[0].Reason)

	// Cleared for the guard, both land.
	cleared := guards()
	cleared.Clearance = api.Clearance{{Key: api.GuardKeyOverride, Operator: api.ClearanceOperatorExists}}
	merged, conflicts, err = yamlkit.PatchMutationsGuarded(parseCorpus(t, both), nil, deletion, nil, cleared, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, 0, serviceAccounts(merged))
	assert.Empty(t, conflicts)
	merged, conflicts, err = yamlkit.PatchMutationsGuarded(parseCorpus(t, deployment), nil, addition, nil, cleared, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, serviceAccounts(merged))
	assert.Empty(t, conflicts)

	// A replacement with what the resource already is writes nothing, and is not withheld.
	replacement := api.ResourceMutationList{{
		Resource: api.ResourceInfo{ResourceType: "v1/ServiceAccount", ResourceName: "ns/web", ResourceNameWithoutScope: "web"},
		ResourceMutationInfo: api.MutationInfo{MutationType: api.MutationTypeReplace, Index: 1,
			Value: parseCorpus(t, both)[1].String()},
	}}
	merged, conflicts, err = yamlkit.PatchMutationsGuarded(parseCorpus(t, both), nil, replacement, nil, guards(), provider, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, serviceAccounts(merged))
	assert.Empty(t, conflicts, "a replacement that changes nothing is not a guarded change")
	replacement[0].ResourceMutationInfo.Value = strings.Replace(serviceAccount, "name: web\n", "name: web\n  labels:\n    team: other\n", 1)
	_, conflicts, err = yamlkit.PatchMutationsGuarded(parseCorpus(t, both), nil, replacement, nil, guards(), provider, nil)
	require.NoError(t, err)
	require.Len(t, conflicts, 1, "one that changes the resource is")
	assert.Equal(t, api.ConflictReasonGuarded, conflicts[0].Reason)
}

// TestNearestGuardDecidesTheValueUnderTheFilter states through a merge what
// TestGuardsForPathNearestWinsOnTheSameKey states about the lookup: an ancestor and a path
// naming the same key are one statement about one class of reason, and the nearer one is
// the more specific. A clearance written for the ancestor's value must not, therefore,
// clear the path -- which is the whole point of a value distinguishing cases within a class.
func TestNearestGuardDecidesTheValueUnderTheFilter(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	base := baseDep().String()
	upstream := func() string {
		d := baseDep()
		d.Containers = strings.Replace(oneContainer, "nginx:1.19", "nginx:1.21", 1)
		return d.String()
	}()

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 1, provider)
	require.NoError(t, err)

	guards := &yamlkit.GuardFilter{
		Annotations: guardTable(map[api.ResolvedPath]map[string]string{
			"spec.template.spec":                            {"owner": "platform"},
			"spec.template.spec.containers.?name=app.image": {"owner": "transform-link"},
		}),
		// Cleared for the subtree's owner, not the image's.
		Clearance: api.Clearance{{
			Key: "owner", Operator: api.ClearanceOperatorIn, Values: []string{"platform"},
		}},
	}
	merged, conflicts, err := yamlkit.PatchMutationsGuarded(parseCorpus(t, base), nil, patch, nil,
		guards, provider, nil)
	require.NoError(t, err)
	assert.Equal(t, "nginx:1.19", merged[0].Path("spec.template.spec.containers.0.image").Data(),
		"the nearer guard decides, so a clearance for the ancestor's value does not cover it")
	require.Len(t, conflicts, 1)
	require.NotNil(t, conflicts[0].Guard)
	assert.Equal(t, "transform-link", conflicts[0].Guard.Value,
		"and the report names the reason that actually stopped the write")
}

// ---------------------------------------------------------------------------
// Properties
// ---------------------------------------------------------------------------

// TestMergeIdempotenceAndDisjointCommutativity checks the two properties that need more
// than one merge to state: replaying a patch that has already been applied changes
// nothing, and two upstream changes that touch disjoint paths produce the same result in
// either order.
func TestMergeCommutativityForDisjointChanges(t *testing.T) {
	base := baseDep().String()

	// Change A: the image. Change B: an added annotation. Disjoint paths.
	changeA := strings.Replace(base, "nginx:1.19", "nginx:1.21", 1)
	changeB := strings.Replace(base, "metadata:\n  name: web\n  namespace: ns\n",
		"metadata:\n  name: web\n  namespace: ns\n  annotations:\n    owner: platform\n", 1)

	provider := k8skit.NewK8sResourceProvider()
	baseDocs := parseCorpus(t, base)
	patchA, err := yamlkit.ComputeMutations(baseDocs, parseCorpus(t, changeA), 1, provider)
	require.NoError(t, err)
	patchB, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, changeB), 2, provider)
	require.NoError(t, err)

	applyBoth := func(first, second api.ResourceMutationList) string {
		target := parseCorpus(t, base)
		afterFirst, _, err := yamlkit.PatchMutations(target, nil, first, nil, provider, nil)
		require.NoError(t, err)
		afterSecond, _, err := yamlkit.PatchMutations(afterFirst, nil, second, nil, provider, nil)
		require.NoError(t, err)
		return afterSecond.String()
	}

	assert.Equal(t, applyBoth(patchA, patchB), applyBoth(patchB, patchA),
		"merging disjoint changes in either order must produce the same result")
}

// ---------------------------------------------------------------------------
// Harness
// ---------------------------------------------------------------------------

func runMergeCases(t *testing.T, cases []mergeCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { runMergeCase(t, c) })
	}
}

func runMergeCase(t *testing.T, c mergeCase) {
	t.Helper()
	provider := k8skit.NewK8sResourceProvider()

	patch, err := yamlkit.ComputeMutations(parseCorpus(t, c.base), parseCorpus(t, c.upstream), 1, provider)
	require.NoError(t, err, "computing the upstream patch")
	targetDiff, err := yamlkit.ComputeMutations(parseCorpus(t, c.base), parseCorpus(t, c.downstream), 2, provider)
	require.NoError(t, err, "computing the downstream diff")

	// Default merge: subtraction off, no stored protection, so the upstream change is
	// eligible everywhere and wins on any path both sides touched.
	merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, c.downstream), nil, patch, nil, provider, nil)
	require.NoError(t, err)
	assertWantedValues(t, "subtraction off", merged, c.want)
	assertConflictReasons(t, conflicts, c.wantConflicts)
	checkMergeProperties(t, "subtraction off", provider, patch, targetDiff,
		parseCorpus(t, c.upstream), parseCorpus(t, c.downstream), merged, conflicts,
		false, false)

	// Same merge with subtraction on: the downstream's differences from the base are
	// removed from the patch first, so the downstream wins on an overlapping path.
	mergedSub, conflictsSub, err := yamlkit.PatchMutations(parseCorpus(t, c.downstream), nil, patch, targetDiff, provider, nil)
	require.NoError(t, err)
	wantSub := map[string]string{}
	maps.Copy(wantSub, c.want)
	maps.Copy(wantSub, c.wantSubtracted)
	assertWantedValues(t, "subtraction on", mergedSub, wantSub)
	assertConflictReasons(t, conflictsSub, c.wantConflictsSubtracted)
	checkMergeProperties(t, "subtraction on", provider, patch, targetDiff,
		parseCorpus(t, c.upstream), parseCorpus(t, c.downstream), mergedSub, conflictsSub,
		true, false)
}

// pathsBelow reports whether paths holds any path strictly beneath path.
func pathsBelow(paths api.MutationMap, path api.ResolvedPath) bool {
	for candidate := range paths {
		if strings.HasPrefix(string(candidate), string(path)+".") {
			return true
		}
	}
	return false
}

// checkMergeProperties checks the invariants that must hold for every merge, whatever the
// case asserted.
//
// Both properties are checked only on stable paths — those with no bare numeric segment.
// A numeric segment is a position in a positional array, and a position means different
// things in the patch (where it indexes the source) and in the merged result (where the
// same array may have gained or lost elements), so comparing them here would be
// re-deriving the engine's own coordinate mapping and asserting it against itself. Cases
// covering positional arrays state their expected values explicitly instead.
func checkMergeProperties(t *testing.T, mode string, provider yamlkit.ResourceProvider,
	patch, targetDiff api.ResourceMutationList,
	upstream, downstream, merged gaby.Container, conflicts api.MutationConflictList,
	subtracted, skipIdempotence bool) {
	t.Helper()

	// Property: conservation. Every path the upstream change wanted is either applied or
	// reported. Nothing disappears quietly.
	for _, resourceMutation := range patch {
		if resourceMutation.ResourceMutationInfo.MutationType != api.MutationTypeUpdate {
			continue
		}
		for path, info := range resourceMutation.PathMutationMap {
			if !isStablePath(string(path)) {
				continue
			}
			if reportedInConflicts(conflicts, resourceMutation.Resource, path) {
				continue
			}
			// A mutation carrying a line-level Patch is applied as a sub-merge against
			// the target's own value, so the result deliberately differs from the
			// mutation's Value, which is only the fallback for when the sub-merge
			// cannot be applied. Conservation for those is that the path is still
			// there; what the sub-merge produced is the opaque-string cases' business.
			if info.Patch != "" {
				_, present := dataAtPath(t, provider, merged, resourceMutation.Resource,
					resourceMutation.AliasesWithoutScopes, path)
				assert.Truef(t, present,
					"[%s] conservation: the patch sub-merges %s but it is absent from the result", mode, path)
				continue
			}
			wanted, wantedFound := dataAtPath(t, provider, upstream, resourceMutation.Resource,
				resourceMutation.AliasesWithoutScopes, path)
			got, gotFound := dataAtPath(t, provider, merged, resourceMutation.Resource,
				resourceMutation.AliasesWithoutScopes, path)
			switch info.MutationType {
			case api.MutationTypeDelete:
				assert.Truef(t, !gotFound || holdsNoneOf(got, info.Value),
					"[%s] conservation: the patch deletes %s but it is still present and no conflict was reported",
					mode, path)
			default:
				if !assert.Truef(t, gotFound,
					"[%s] conservation: the patch sets %s but it is absent from the result and no conflict was reported",
					mode, path) {
					continue
				}
				if !wantedFound {
					continue
				}
				assert.Truef(t, dataContains(got, wanted),
					"[%s] conservation: the patch sets %s to %v but the result has %v and no conflict was reported",
					mode, path, wanted, got)
			}
		}
	}

	// Property: override preservation. A downstream change to a path the upstream change
	// did not touch always survives. (With subtraction on, a path the upstream change did
	// touch survives too, but that is the subtraction feature rather than an invariant.)
	for _, resourceMutation := range targetDiff {
		if resourceMutation.ResourceMutationInfo.MutationType != api.MutationTypeUpdate {
			continue
		}
		patchIndex := api.NewResourceMutationIndex(k8skit.NewK8sResourceProvider(), patch)
		patchResource, found := patchIndex.Find(resourceMutation.Resource, resourceMutation.AliasesWithoutScopes)
		// Compare on canonical paths: the index in an associative segment records where
		// the element sat on the side the path came from, and the two sides disagree
		// whenever one of them added or removed an earlier element.
		patchPaths := api.MutationMap{}
		var renames api.ArrayElementAliasMap
		if found {
			for patchPath, patchInfo := range patch[patchResource].PathMutationMap {
				patchPaths[yamlkit.CanonicalMutationPath(patchPath)] = patchInfo
			}
			renames = patch[patchResource].ArrayElementAliases
		}
		for path, info := range resourceMutation.PathMutationMap {
			if !isStablePath(string(path)) || info.MutationType == api.MutationTypeDelete {
				continue
			}
			if _, _, touched := api.FindAncestorPath(patchPaths, yamlkit.CanonicalMutationPath(path)); touched {
				continue
			}
			// A null is a removal written another way, and an upstream addition beneath a path
			// the downstream removed lands, so it is not an override the upstream left alone.
			if info.Value == "null\n" && pathsBelow(patchPaths, yamlkit.CanonicalMutationPath(path)) {
				continue
			}
			wanted, wantedFound := dataAtPath(t, provider, downstream, resourceMutation.Resource,
				resourceMutation.AliasesWithoutScopes, path)
			if !wantedFound {
				continue
			}
			got, gotFound := dataAtPath(t, provider, merged, resourceMutation.Resource,
				resourceMutation.AliasesWithoutScopes, renamedPath(path, renames))
			if !assert.Truef(t, gotFound,
				"[%s] override preservation: the downstream set %s and the upstream change did not touch it, but it is gone",
				mode, path) {
				continue
			}
			assert.Truef(t, dataContains(got, wanted),
				"[%s] override preservation: the downstream set %s to %v and the upstream change did not touch it, but the result has %v",
				mode, path, wanted, got)
		}
	}

	// Property: idempotence. Replaying the same patch onto the merged result is a no-op.
	// Only meaningful without subtraction: with it, the second pass has a different
	// subtrahend, which is a different merge rather than a repeat of this one.
	//
	// Positional-array element removals used to be exempt: the patch said "remove the
	// element at index N", the element at index N after the first application was a
	// different one, and nothing in the patch said which element was meant. The array
	// context an anchored segment carries is what says so now — an array that has lost an
	// element no longer has the length the patch was computed against, so the removal
	// finds nothing to remove rather than taking whatever moved up into place.
	if !subtracted && !skipIdempotence {
		again, _, err := yamlkit.PatchMutations(reparse(t, merged), nil, patch, nil, provider, nil)
		require.NoError(t, err)
		assert.Equalf(t, merged.String(), again.String(),
			"[%s] idempotence: replaying the patch changed the result", mode)
	}
}

// ---------------------------------------------------------------------------
// Harness helpers
// ---------------------------------------------------------------------------

func parseCorpus(t *testing.T, data string) gaby.Container {
	t.Helper()
	parsed, err := gaby.ParseAll([]byte(data))
	require.NoError(t, err)
	return parsed
}

func reparse(t *testing.T, docs gaby.Container) gaby.Container {
	t.Helper()
	return parseCorpus(t, docs.String())
}

// isStablePath reports whether every segment of the path identifies its element by name or
// by merge key rather than by position. A bare numeric segment is a position; so is an
// anchored segment, which names an element of a positional array by the content it had in
// the merge base — good enough to find the element while patching, not good enough to
// resolve against a merged result the way these properties would need to.
func isStablePath(path string) bool {
	for segment := range strings.SplitSeq(path, ".") {
		if _, err := strconv.Atoi(segment); err == nil {
			return false
		}
		if strings.HasPrefix(segment, "?~") {
			return false
		}
	}
	return true
}

// docForResource finds the document holding the given resource, the way the engine does:
// the type has to agree, and the name is tried in full, then without its scope, then
// against the aliases the mutation carries. A variant that moved its resources to another
// namespace or renamed them still resolves — and two resources of different types sharing
// a name do not get confused for each other, which is ordinary in Kubernetes (a Deployment
// and its Service).
func docForResource(t *testing.T, provider yamlkit.ResourceProvider, docs gaby.Container,
	resource api.ResourceInfo, aliases map[api.ResourceName]struct{}) *gaby.YamlDoc {
	t.Helper()
	names := map[api.ResourceName]struct{}{
		resource.ResourceName: {},
	}
	if resource.ResourceNameWithoutScope != "" {
		names[resource.ResourceNameWithoutScope] = struct{}{}
	}
	for alias := range aliases {
		names[alias] = struct{}{}
	}
	for _, doc := range docs {
		info, err := yamlkit.GetResourceInfo(doc, provider)
		require.NoError(t, err)
		if !provider.ResourceTypesAreSimilar(info.ResourceType, resource.ResourceType) {
			continue
		}
		if _, found := names[info.ResourceName]; found {
			return doc
		}
		if info.ResourceNameWithoutScope != "" {
			if _, found := names[info.ResourceNameWithoutScope]; found {
				return doc
			}
		}
	}
	return nil
}

// holdsNoneOf reports whether got, what is left at a path a Delete removed, holds nothing the
// Delete recorded removing. A map or a keyed list is removed entry by entry, so what a target
// added to one is left: the Delete is applied when no key it recorded is left, below the maps
// it recorded, and no element equal to one it recorded. An empty map or list it recorded is left
// only if the target has filled it.
func holdsNoneOf(got any, deleted string) bool {
	if deleted == "" {
		return false
	}
	recorded, err := gaby.ParseYAML([]byte(deleted))
	if err != nil {
		return false
	}
	// A null holds nothing: it is a removal written another way.
	if got == nil {
		return true
	}
	return holdsNoneOfData(yamlkit.StripCommentKeys(got), yamlkit.StripCommentKeys(recorded.Data()))
}

func holdsNoneOfData(got, recorded any) bool {
	switch recordedValue := recorded.(type) {
	case map[string]any:
		gotMap, ok := got.(map[string]any)
		if !ok || len(recordedValue) == 0 && len(gotMap) == 0 {
			return false
		}
		for key, value := range recordedValue {
			if gotValue, present := gotMap[key]; present && !holdsNoneOfData(gotValue, value) {
				return false
			}
		}
		return true
	case []any:
		gotList, ok := got.([]any)
		if !ok || len(recordedValue) == 0 && len(gotList) == 0 {
			return false
		}
		for _, element := range recordedValue {
			for _, gotElement := range gotList {
				if reflect.DeepEqual(element, gotElement) {
					return false
				}
			}
		}
		return true
	}
	return false
}

// dataAtPath returns the decoded value at a resolved path of a resource, and whether the
// path exists.
// renamedPath returns path with each element the patch renames named by its new merge-key
// value, which is where a change to the element is found once the patch is applied.
func renamedPath(path api.ResolvedPath, renames api.ArrayElementAliasMap) api.ResolvedPath {
	if len(renames) == 0 {
		return path
	}
	segments := gaby.DotPathToSlice(string(path))
	for i, segment := range segments {
		if !strings.HasPrefix(segment, "?") {
			continue
		}
		arrayPath := yamlkit.CanonicalMutationPath(api.ResolvedPath(yamlkit.JoinPathSegments(slices.Clone(segments[:i]))))
		for renamedArray, aliases := range renames {
			if yamlkit.CanonicalMutationPath(renamedArray) != arrayPath {
				continue
			}
			pairs, indexText, _ := strings.Cut(strings.TrimPrefix(segment, "?"), ";@")
			var keys, values []string
			for _, pair := range strings.Split(pairs, ",") {
				key, value, _ := strings.Cut(pair, "=")
				keys = append(keys, key)
				values = append(values, value)
			}
			if renamed, found := aliases[strings.Join(values, ",")]; found {
				index, _ := strconv.Atoi(indexText)
				segments[i] = yamlkit.AssociativePathSegment(keys, strings.SplitN(renamed, ",", len(keys)), index)
			}
		}
	}
	return api.ResolvedPath(yamlkit.JoinPathSegments(segments))
}

func dataAtPath(t *testing.T, provider yamlkit.ResourceProvider, docs gaby.Container,
	resource api.ResourceInfo, aliases map[api.ResourceName]struct{}, path api.ResolvedPath) (any, bool) {
	t.Helper()
	doc := docForResource(t, provider, docs, resource, aliases)
	if doc == nil {
		return nil, false
	}
	resolved, ok := yamlkit.ResolveAssociativeSegments(doc, string(path))
	if !ok {
		return nil, false
	}
	node := doc.Path(resolved)
	if node == nil {
		return nil, false
	}
	return node.Data(), true
}

// dataContains reports whether got holds everything want holds: a mapping must have every
// key want has, recursively; sequences and scalars must be equal.
//
// Containment rather than equality is the right test for both properties below, because a
// merge may legitimately leave more at a path than either side put there. Two variants that
// each add an annotation both end up in the merged map, so neither "the patch's value is
// what is there now" nor "the target's value is what is there now" is true, while "both are
// still there" is exactly what we mean by conserving a change and preserving an override.
// A null holds nothing, so a map or list holds everything it does.
func dataContains(got, want any) bool {
	if want == nil {
		switch got.(type) {
		case map[string]any, []any:
			return true
		}
	}
	wantMap, wantIsMap := want.(map[string]any)
	if !wantIsMap {
		return reflect.DeepEqual(got, want)
	}
	gotMap, gotIsMap := got.(map[string]any)
	if !gotIsMap {
		return false
	}
	for key, wantValue := range wantMap {
		gotValue, present := gotMap[key]
		if !present || !dataContains(gotValue, wantValue) {
			return false
		}
	}
	return true
}

// reportedInConflicts reports whether the conflict list mentions the path or an ancestor of
// it for the resource — either is a report that the patch did not fully land there.
func reportedInConflicts(conflicts api.MutationConflictList, resource api.ResourceInfo, path api.ResolvedPath) bool {
	for _, conflict := range conflicts {
		if conflict.Resource.ResourceName != resource.ResourceName {
			continue
		}
		if conflict.Path == "" || conflict.Path == path {
			return true
		}
		if strings.HasPrefix(string(path), string(conflict.Path)+".") {
			return true
		}
	}
	return false
}

func assertWantedValues(t *testing.T, mode string, merged gaby.Container, want map[string]string) {
	t.Helper()
	require.NotEmpty(t, merged)
	for path, wanted := range want {
		node := merged[0].Path(path)
		if wanted == absent {
			assert.Nilf(t, node, "[%s] expected %s to be absent, found %v", mode, path, node)
			continue
		}
		if !assert.NotNilf(t, node, "[%s] expected %s to be present", mode, path) {
			continue
		}
		assert.Equalf(t, wanted, strings.TrimSpace(fmt.Sprintf("%v", node.Data())),
			"[%s] value at %s", mode, path)
		assertIndexesAreLists(t, mode, merged[0], path)
	}
}

// assertIndexesAreLists checks that each numeric segment of path indexes a list. A path
// resolves through a map whose key is "0" as it does through a list's first element, so a
// merge that built a map where a list belongs would otherwise pass.
func assertIndexesAreLists(t *testing.T, mode string, doc *gaby.YamlDoc, path string) {
	t.Helper()
	segments := gaby.DotPathToSlice(path)
	for i, segment := range segments {
		if _, err := strconv.Atoi(segment); err != nil {
			continue
		}
		parent := doc
		if i > 0 {
			parent = doc.Path(yamlkit.JoinPathSegments(slices.Clone(segments[:i])))
		}
		if parent != nil {
			assert.Truef(t, parent.IsArray(), "[%s] %s indexes a map, not a list, in %s", mode, segment, path)
		}
	}
}

func assertConflictReasons(t *testing.T, conflicts api.MutationConflictList, want []api.ConflictReason) {
	t.Helper()
	if len(want) == 0 {
		return
	}
	got := map[api.ConflictReason]bool{}
	for _, conflict := range conflicts {
		got[conflict.Reason] = true
	}
	for _, reason := range want {
		assert.Truef(t, got[reason], "expected a %s conflict, got %v", reason, conflicts)
	}
}

// TestMergeWithheldKeyedAddLeavesNoList holds that an element the target's protection withholds
// leaves nothing behind where the target has no list: the list is created only for an element
// that is written. The downstream removed the base's volumes and protected the path, and the next
// upstream revision adds a volume.
func TestMergeWithheldKeyedAddLeavesNoList(t *testing.T) {
	provider := k8skit.NewK8sResourceProvider()
	withVolumes := func(volumes string) string {
		d := baseDep()
		d.PodExtra = "      volumes:\n" + volumes
		return d.String()
	}
	base := withVolumes("      - name: cache\n        emptyDir: {}\n")
	upstream := withVolumes("      - name: cache\n        emptyDir: {}\n      - name: new\n        emptyDir: {}\n")
	downstream := baseDep().String()

	protection, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, downstream), 1, provider)
	require.NoError(t, err)
	for i := range protection {
		for path, info := range protection[i].PathMutationMap {
			info.Protected = true
			protection[i].PathMutationMap[path] = info
		}
	}
	patch, err := yamlkit.ComputeMutations(parseCorpus(t, base), parseCorpus(t, upstream), 2, provider)
	require.NoError(t, err)
	merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, downstream), protection, patch, nil, provider, nil)
	require.NoError(t, err)
	assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonProtectedPath})
	assert.Nil(t, merged[0].Path("spec.template.spec.volumes"), "a withheld element leaves no list behind")
}

// TestMergeReplayLeavesAPositionalArrayAlone covers replaying a patch onto a result that already
// has it, for arrays with no merge key. The patch names each element by its content before the
// change, and the change is what stops the element matching, so each of these used to put the
// change, or the element, somewhere a second time.
func TestMergeReplayLeavesAPositionalArrayAlone(t *testing.T) {
	widget := func(items string) string {
		return "apiVersion: example.com/v1\nkind: Widget\nmetadata:\n  name: w\n  namespace: ns\nspec:\n  items:\n" + items
	}
	cases := []struct {
		name, base, upstream, downstream, want string
	}{
		{
			// The insertion lands at the end of the shorter array, not at the index it names.
			name:       "element appended past the end of an array the target shortened",
			base:       widget("  - a\n  - b\n"),
			upstream:   widget("  - a\n  - b\n  - c\n"),
			downstream: widget("  - b\n"),
			want:       "[b c]",
		},
		{
			// Once the second v is changed, the first still matches its digest.
			name:       "one of two duplicate elements changed",
			base:       widget("  - v\n  - v\n  - q\n"),
			upstream:   widget("  - v\n  - l\n  - q\n"),
			downstream: widget("  - v\n  - v\n  - q\n"),
			want:       "[v l q]",
		},
		{
			// Once changed, the flag matches nothing, and the array is the length the patch
			// recorded, so its old index held --flag-2.
			name:       "bare flag the target moved, changed",
			base:       widget("  - --flag-0\n  - --flag-1\n  - --flag-2\n"),
			upstream:   widget("  - --flag-0=23\n  - --flag-1\n  - --flag-2\n"),
			downstream: widget("  - --flag-2\n  - --flag-0\n  - --flag-1\n"),
			want:       "[--flag-2 --flag-0=23 --flag-1]",
		},
		{
			// A removal and an insertion aligned as renames along the list: once applied, the
			// second element has the third's old content, and the third's anchor matches it.
			// Whether the replay finds it first depends on the order the paths' digests sort in,
			// so these are the names it was found with.
			name:       "renames along the list",
			base:       widget("  - {name: user-0, role: viewer}\n  - {name: user-1, role: viewer}\n  - {name: user-2, role: viewer}\n"),
			upstream:   widget("  - {name: user-0, role: viewer}\n  - {name: user-2, role: viewer}\n  - {name: new-595, role: viewer}\n"),
			downstream: widget("  - {name: user-0, role: viewer}\n  - {name: user-1, role: viewer}\n  - {name: user-2, role: viewer}\n"),
			want:       "[map[name:user-0 role:viewer] map[name:user-2 role:viewer] map[name:new-595 role:viewer]]",
		},
		{
			// An element removed and another inserted leave the array at the length the
			// removal recorded, and the target edited the element beside the one removed, so
			// nothing around the removal's index says the array has moved.
			name:       "element removed and another inserted beside one the target edited",
			base:       widget("  - --flag-0\n  - --flag-1\n  - --flag-2\n"),
			upstream:   widget("  - --flag-1\n  - --added\n  - --flag-2\n"),
			downstream: widget("  - --flag-0\n  - --flag-1=4\n  - --flag-2\n"),
			want:       "[--flag-1=4 --added --flag-2]",
		},
	}
	provider := k8skit.NewK8sResourceProvider()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			patch, err := yamlkit.ComputeMutations(parseCorpus(t, c.base), parseCorpus(t, c.upstream), 1, provider)
			require.NoError(t, err)
			merged, _, err := yamlkit.PatchMutations(parseCorpus(t, c.downstream), nil, patch, nil, provider, nil)
			require.NoError(t, err)
			assert.Equal(t, c.want, fmt.Sprintf("%v", merged[0].Path("spec.items").Data()))

			again, _, err := yamlkit.PatchMutations(reparse(t, merged), nil, patch, nil, provider, nil)
			require.NoError(t, err)
			assert.Equal(t, merged.String(), again.String(), "replaying the patch changes nothing")
		})
	}
}

// TestMergeWritesAPositionalEditBesideACoincidence holds first merges into a positional array
// where the target already has, elsewhere, what a replay would find there: an element holding the
// value a field edit writes, or the shape a removal and an insertion leave. A first merge has to
// apply the patch, so none of it can be taken as evidence that it was applied.
func TestMergeWritesAPositionalEditBesideACoincidence(t *testing.T) {
	widget := func(items string) string {
		return "apiVersion: example.com/v1\nkind: Widget\nmetadata:\n  name: w\n  namespace: ns\nspec:\n  items:\n" + items
	}
	cases := []struct {
		name, base, upstream, downstream, want string
		wantConflict                           bool
	}{
		{
			// The target edited alice, so her index is trusted only for the array's length, and
			// bob already has the role the upstream gives alice.
			name:       "a sibling already holds the field value",
			base:       widget("  - {n: alice, r: viewer}\n  - {n: bob, r: viewer}\n"),
			upstream:   widget("  - {n: alice, r: admin}\n  - {n: bob, r: viewer}\n"),
			downstream: widget("  - {n: alice, r: viewer, t: x}\n  - {n: bob, r: admin}\n"),
			want:       "[map[n:alice r:admin t:x] map[n:bob r:admin]]",
		},
		{
			name:       "a sibling already holds the field value, with every neighbor edited",
			base:       widget("  - {n: alice, r: viewer}\n  - {n: bob, r: viewer}\n  - {n: carol, r: viewer}\n"),
			upstream:   widget("  - {n: alice, r: viewer}\n  - {n: bob, r: admin}\n  - {n: carol, r: viewer}\n"),
			downstream: widget("  - {n: alice, r: admin}\n  - {n: bob, r: viewer, t: x}\n  - {n: carol, r: viewer, t: y}\n"),
			want:       "[map[n:alice r:admin] map[n:bob r:admin t:x] map[n:carol r:viewer t:y]]",
		},
		{
			// The whole element the upstream writes is already in the target, beside the element at
			// its index. Writing it there would make a duplicate, so it is reported instead.
			name:         "the whole element is already elsewhere",
			base:         widget("  - --f0\n  - --f1\n  - --f2\n"),
			upstream:     widget("  - --f0=1\n  - --f1\n  - --f2\n"),
			downstream:   widget("  - --g\n  - --f0=1\n  - --h\n"),
			want:         "[--g --f0=1 --h]",
			wantConflict: true,
		},
		{
			// The target made the same insertion and removed another element, so the array has the
			// shape the patch gives it, but still holds the element the patch removes.
			name:       "the array has the patch's shape but the removed element is there",
			base:       widget("  - a\n  - b\n  - c\n"),
			upstream:   widget("  - x\n  - a\n  - c\n"),
			downstream: widget("  - x\n  - a\n  - b\n"),
			want:       "[x a]",
		},
	}
	provider := k8skit.NewK8sResourceProvider()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			patch, err := yamlkit.ComputeMutations(parseCorpus(t, c.base), parseCorpus(t, c.upstream), 1, provider)
			require.NoError(t, err)
			merged, conflicts, err := yamlkit.PatchMutations(parseCorpus(t, c.downstream), nil, patch, nil, provider, nil)
			require.NoError(t, err)
			assert.Equal(t, c.want, fmt.Sprintf("%v", merged[0].Path("spec.items").Data()))
			if c.wantConflict {
				assertConflictReasons(t, conflicts, []api.ConflictReason{api.ConflictReasonUnresolvedPath})
			} else {
				assert.Empty(t, conflicts)
			}
		})
	}
}
