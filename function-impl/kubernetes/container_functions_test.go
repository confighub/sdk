// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package kubernetes

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/function/handler"
	"github.com/confighub/sdk/core/third_party/gaby"
)

var fakeContext api.FunctionContext = api.FunctionContext{
	UnitSlug: "MyK8sUnit",
	NotLive:  true,
}

func stringArgsToFunctionArgs(stringArgs []string) []api.FunctionArgument {
	args := make([]api.FunctionArgument, len(stringArgs))
	for i, stringArg := range stringArgs {
		args[i].Value = stringArg
	}
	return args
}

func TestK8sFnSetImage(t *testing.T) {
	// Define test cases for each supported resource
	testCases := []struct {
		name          string
		yamlFixture   string
		args          []string
		expectedImage string
	}{
		{
			name: "Deployment apps/v1",
			yamlFixture: `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: example-deployment
spec:
  replicas: 3
  selector:
    matchLabels:
      app: example
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: example-container
        image: nginx:1.14.2
`,
			args:          []string{"example-container", "nginx:1.15.0"},
			expectedImage: "nginx:1.15.0",
		},
		{
			name: "ReplicaSet apps/v1",
			yamlFixture: `
apiVersion: apps/v1
kind: ReplicaSet
metadata:
  name: example-replicaset
spec:
  replicas: 3
  selector:
    matchLabels:
      app: example
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: example-container
        image: nginx:1.14.2
`,
			args:          []string{"example-container", "nginx:1.16.0"},
			expectedImage: "nginx:1.16.0",
		},
		{
			name: "DaemonSet apps/v1",
			yamlFixture: `
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: example-daemonset
spec:
  selector:
    matchLabels:
      app: example
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: example-container
        image: nginx:1.14.2
`,
			args:          []string{"example-container", "nginx:1.17.0"},
			expectedImage: "nginx:1.17.0",
		},
		{
			name: "StatefulSet apps/v1",
			yamlFixture: `
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: example-statefulset
spec:
  serviceName: "example-service"
  replicas: 3
  selector:
    matchLabels:
      app: example
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: example-container
        image: nginx:1.14.2
`,
			args:          []string{"example-container", "nginx:1.18.0"},
			expectedImage: "nginx:1.18.0",
		},
		{
			name: "Job batch/v1",
			yamlFixture: `
apiVersion: batch/v1
kind: Job
metadata:
  name: example-job
spec:
  template:
    spec:
      containers:
      - name: example-container
        image: nginx:1.14.2
      restartPolicy: Never
`,
			args:          []string{"example-container", "nginx:1.19.0"},
			expectedImage: "nginx:1.19.0",
		},
		{
			name: "CronJob batch/v1",
			yamlFixture: `
apiVersion: batch/v1
kind: CronJob
metadata:
  name: example-cronjob
spec:
  schedule: "*/1 * * * *"
  jobTemplate:
    spec:
      template:
        spec:
          containers:
          - name: example-container
            image: nginx:1.14.2
          restartPolicy: OnFailure
`,
			args:          []string{"example-container", "nginx:1.20.0"},
			expectedImage: "nginx:1.20.0",
		},
		{
			name: "CronJob batch/v1",
			yamlFixture: `
apiVersion: batch/v1
kind: CronJob
metadata:
  name: example-cronjob
spec:
  schedule: "*/1 * * * *"
  jobTemplate:
    spec:
      template:
        spec:
          containers:
          - name: example-container
            image: nginx:1.14.2
          restartPolicy: OnFailure
`,
			args:          []string{"example-container", "nginx:1.21.0"},
			expectedImage: "nginx:1.21.0",
		},
		{
			name: "Pod core/v1",
			yamlFixture: `
apiVersion: v1
kind: Pod
metadata:
  name: example-pod
spec:
  containers:
  - name: example-container
    image: nginx:1.14.2
`,
			args:          []string{"example-container", "nginx:1.14.2"},
			expectedImage: "nginx:1.14.2",
		},
		{
			name: "Deployment apps/v1",
			yamlFixture: `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: example-deployment
spec:
  replicas: 2
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: example-container
        image: nginx:1.14.2
`,
			args:          []string{"example-container", "nginx:1.22.0"},
			expectedImage: "nginx:1.22.0",
		},
		{
			name: "ReplicaSet apps/v1",
			yamlFixture: `
apiVersion: apps/v1
kind: ReplicaSet
metadata:
  name: example-replicaset
spec:
  replicas: 3
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: example-container
        image: nginx:1.14.2
`,
			args:          []string{"example-container", "nginx:1.23.0"},
			expectedImage: "nginx:1.23.0",
		},
		{
			name: "DaemonSet apps/v1",
			yamlFixture: `
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: example-daemonset
spec:
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: example-container
        image: nginx:1.14.2
`,
			args:          []string{"example-container", "nginx:1.24.0"},
			expectedImage: "nginx:1.24.0",
		},
		{
			name: "Deployment apps/v1",
			yamlFixture: `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: example-deployment
spec:
  replicas: 2
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: example-container
        image: nginx:1.14.2
`,
			args:          []string{"example-container", "nginx:1.25.0"},
			expectedImage: "nginx:1.25.0",
		},
		{
			name: "Deployment apps/v1",
			yamlFixture: `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: example-deployment
spec:
  replicas: 2
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: example-container
        image: nginx:1.14.2
`,
			args:          []string{"example-container", "nginx:1.14.2"},
			expectedImage: "nginx:1.14.2",
		},
		{
			name: "StatefulSet apps/v1",
			yamlFixture: `
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: example-statefulset
spec:
  serviceName: "example-service"
  replicas: 3
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: example-container
        image: nginx:1.14.2
`,
			args:          []string{"example-container", "nginx:1.26.0"},
			expectedImage: "nginx:1.26.0",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			docs, err := gaby.ParseAll([]byte(tc.yamlFixture))
			assert.NoError(t, err)

			newYaml, _, err := testFunctionHandler.GetHandlerImplementation("set-container-image")(handler.FunctionImplementationArguments{FunctionContext: &fakeContext, ParsedData: docs, Arguments: stringArgsToFunctionArgs(tc.args)})
			assert.NoError(t, err)
			assert.Contains(t, newYaml.String(), tc.expectedImage)
		})
	}
}

func TestK8sFnSetImageReference(t *testing.T) {
	// Multi-doc YAML fixture
	yamlFixture := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: example-deployment
spec:
  replicas: 3
  selector:
    matchLabels:
      app: example
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      # This is the container we want to change the image for
      - name: example-container
        image: nginx:1.14.2
        ports:
        - containerPort: 80
`
	docs, err := gaby.ParseAll([]byte(yamlFixture))
	assert.NoError(t, err)

	newYaml, _, err := testFunctionHandler.GetHandlerImplementation("set-container-image-reference")(handler.FunctionImplementationArguments{FunctionContext: &fakeContext, ParsedData: docs, Arguments: stringArgsToFunctionArgs([]string{"example-container", ":1.15.0"})})
	assert.NoError(t, err)
	assert.Contains(t, newYaml.String(), "nginx:1.15.0")
}

func TestK8sFnSetImageUri(t *testing.T) {
	// Multi-doc YAML fixture
	yamlFixture := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: example-deployment
spec:
  replicas: 3
  selector:
    matchLabels:
      app: example
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      # This is the container we want to change the image for
      - name: example-container
        image: example.foo.bar:30100/nginx:1.14.2
        ports:
        - containerPort: 80
`
	docs, err := gaby.ParseAll([]byte(yamlFixture))
	assert.NoError(t, err)

	newYaml, _, err := testFunctionHandler.GetHandlerImplementation("set-container-repository-uri")(handler.FunctionImplementationArguments{FunctionContext: &fakeContext, ParsedData: docs, Arguments: stringArgsToFunctionArgs([]string{"example-container", "nginx-plus"})})
	assert.NoError(t, err)
	assert.Contains(t, newYaml.String(), "nginx-plus:1.14.2")
}

func TestK8sFnSetImageRegistryByRegistry_EmptyPrepends(t *testing.T) {
	// Three containers: a bare image (no registry), a docker.io-implied path
	// (no registry host), and one that already carries a registry.
	yamlFixture := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: example-deployment
spec:
  template:
    spec:
      containers:
      - name: bare
        image: adservice
      - name: implied
        image: library/nginx:1.27
      - name: hasreg
        image: gcr.io/team/svc:v1
`
	docs, err := gaby.ParseAll([]byte(yamlFixture))
	assert.NoError(t, err)

	newYaml, _, err := testFunctionHandler.GetHandlerImplementation("set-image-registry-by-registry")(handler.FunctionImplementationArguments{
		FunctionContext: &fakeContext,
		ParsedData:      docs,
		Arguments:       stringArgsToFunctionArgs([]string{"", "us-central1-docker.pkg.dev/google-samples/microservices-demo"}),
	})
	assert.NoError(t, err)
	out := newYaml.String()
	// Registry prepended (with separator) to the images that had none.
	assert.Contains(t, out, "image: us-central1-docker.pkg.dev/google-samples/microservices-demo/adservice")
	assert.Contains(t, out, "image: us-central1-docker.pkg.dev/google-samples/microservices-demo/library/nginx:1.27")
	// An image that already had a registry is left untouched.
	assert.Contains(t, out, "image: gcr.io/team/svc:v1")
	assert.NotContains(t, out, "microservices-demo/gcr.io")
}

func TestK8sFnSetImageRegistryByRegistry_ContainerScope(t *testing.T) {
	// Two containers: only the named one should get the registry prepended.
	yamlFixture := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: cartservice
spec:
  template:
    spec:
      containers:
      - name: server
        image: cartservice
      - name: redis
        image: redis:alpine
`
	docs, err := gaby.ParseAll([]byte(yamlFixture))
	assert.NoError(t, err)

	newYaml, _, err := testFunctionHandler.GetHandlerImplementation("set-image-registry-by-registry")(handler.FunctionImplementationArguments{
		FunctionContext: &fakeContext,
		ParsedData:      docs,
		Arguments:       stringArgsToFunctionArgs([]string{"", "us-central1-docker.pkg.dev/google-samples/microservices-demo", "server"}),
	})
	assert.NoError(t, err)
	out := newYaml.String()
	assert.Contains(t, out, "image: us-central1-docker.pkg.dev/google-samples/microservices-demo/cartservice")
	// The non-"server" container (a third-party image) is untouched.
	assert.Contains(t, out, "image: redis:alpine")
	assert.NotContains(t, out, "microservices-demo/redis")
}

func TestK8sFnSetEnv(t *testing.T) {
	yamlTestFixture := `
apiVersion: v1
kind: Pod
metadata:
  name: test-pod
spec:
  containers:
  - name: test-container
    image: busybox
    env:
    - name: EXISTING_VAR
      value: existing_value
`

	// Parse the YAML
	configYaml, err := gaby.ParseAll([]byte(yamlTestFixture))
	assert.NoError(t, err)

	// Define arguments
	args := []string{"test-container", "NEW_VAR=new_value", "EXISTING_VAR="}

	// Call the function
	output, _, err := k8sFnSetEnv(testResourceProvider, nil, configYaml, stringArgsToFunctionArgs(args))
	assert.NoError(t, err)

	// Expected output
	expectedYaml := `apiVersion: v1
kind: Pod
metadata:
  name: test-pod
spec:
  containers:
    - image: busybox
      name: test-container
      env:
        - name: NEW_VAR
          value: new_value
`

	// Compare the output with expected YAML
	assert.YAMLEq(t, expectedYaml, output.String())
}

func TestK8sFnSetEnv_Duplicated(t *testing.T) {
	yamlTestFixture := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: acme-todo
  namespace: acme-todo-ns
  annotations:
    confighub.com/resolved-at: "2024-10-14T10:32:57-07:00"
spec:
  replicas: 1
  selector:
    matchLabels:
      app: acme-todo
  template:
    metadata:
      labels:
        app: acme-todo
    spec:
      containers:
      - name: acme-todo-api
        image: someurl:mytag
        ports:
        - containerPort: 8080
        env:
        - name: asdf
          value: sdddd
        - name: asdf
          value: sdddd2
      - name: acme-todo-frontend
        image: ghcr.io/confighubai/acme-todo/ui:main-44636a1
        ports:
        - containerPort: 80
        env:
        - name: PROXY_ADDRESS
          value: acme-todo-api:8080
      imagePullSecrets:
      - name: registry-secret
`
	configYaml, err := gaby.ParseAll([]byte(yamlTestFixture))
	if err != nil {
		t.Fatalf("Failed to parse YAML: %v", err)
	}

	// Define arguments
	args := []string{
		"acme-todo-frontend",
		"PROXY_ADDRESS=acme-todo-api:8080",
		"FOO=44111",
		"DDD=111",
	}

	// call the function
	output, _, err := k8sFnSetEnv(testResourceProvider, nil, configYaml, stringArgsToFunctionArgs(args))
	assert.NoError(t, err)

	// call the function again
	configYaml = output
	output, _, err = k8sFnSetEnv(testResourceProvider, nil, configYaml, stringArgsToFunctionArgs(args))
	assert.NoError(t, err)

	expectedYaml := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: acme-todo
  namespace: acme-todo-ns
  annotations:
    confighub.com/resolved-at: "2024-10-14T10:32:57-07:00"
spec:
  replicas: 1
  selector:
    matchLabels:
      app: acme-todo
  template:
    metadata:
      labels:
        app: acme-todo
    spec:
      containers:
      - name: acme-todo-api
        image: someurl:mytag
        ports:
        - containerPort: 8080
        env:
        - name: asdf
          value: sdddd
        - name: asdf
          value: sdddd2
      - name: acme-todo-frontend
        image: ghcr.io/confighubai/acme-todo/ui:main-44636a1
        ports:
        - containerPort: 80
        env:
        - name: PROXY_ADDRESS
          value: acme-todo-api:8080
        - name: FOO
          value: "44111"
        - name: DDD
          value: "111"
      imagePullSecrets:
      - name: registry-secret
`
	assert.YAMLEq(t, expectedYaml, output.String())
}

func makeFilterArg(t *testing.T, filter api.ValueFilter) []api.FunctionArgument {
	t.Helper()
	b, err := json.Marshal(filter)
	require.NoError(t, err)
	return []api.FunctionArgument{{Value: string(b)}}
}

func TestK8sFnVetImages(t *testing.T) {
	yamlFixture := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: example-deployment
spec:
  replicas: 2
  template:
    metadata:
      labels:
        app: example
    spec:
      containers:
      - name: app
        image: myregistry.com/myapp:v1.0
      - name: sidecar
        image: myregistry.com/sidecar:v2.0
`
	docs, err := gaby.ParseAll([]byte(yamlFixture))
	require.NoError(t, err)

	t.Run("all images allowed", func(t *testing.T) {
		args := makeFilterArg(t, api.ValueFilter{
			AllowStrings: map[string]bool{
				"myregistry.com/myapp:v1.0":   true,
				"myregistry.com/sidecar:v2.0": true,
			},
		})
		_, output, err := k8sFnVetImages(testResourceProvider, docs, args, nil)
		require.NoError(t, err)
		result := output.(api.ValidationResult)
		assert.True(t, result.Passed)
		assert.Empty(t, result.FailedAttributes)
	})

	t.Run("image not in allow list", func(t *testing.T) {
		args := makeFilterArg(t, api.ValueFilter{
			AllowStrings: map[string]bool{
				"myregistry.com/myapp:v1.0": true,
			},
		})
		_, output, err := k8sFnVetImages(testResourceProvider, docs, args, nil)
		require.NoError(t, err)
		result := output.(api.ValidationResult)
		assert.False(t, result.Passed)
		assert.Len(t, result.FailedAttributes, 1)
		assert.Equal(t, "myregistry.com/sidecar:v2.0", result.FailedAttributes[0].Value)
	})

	t.Run("image in deny list", func(t *testing.T) {
		args := makeFilterArg(t, api.ValueFilter{
			DenyStrings: map[string]bool{
				"myregistry.com/sidecar:v2.0": true,
			},
		})
		_, output, err := k8sFnVetImages(testResourceProvider, docs, args, nil)
		require.NoError(t, err)
		result := output.(api.ValidationResult)
		assert.False(t, result.Passed)
		assert.Len(t, result.FailedAttributes, 1)
		assert.Equal(t, "myregistry.com/sidecar:v2.0", result.FailedAttributes[0].Value)
	})

	t.Run("deny overrides allow", func(t *testing.T) {
		args := makeFilterArg(t, api.ValueFilter{
			AllowStrings: map[string]bool{
				"myregistry.com/myapp:v1.0":   true,
				"myregistry.com/sidecar:v2.0": true,
			},
			DenyStrings: map[string]bool{
				"myregistry.com/sidecar:v2.0": true,
			},
		})
		_, output, err := k8sFnVetImages(testResourceProvider, docs, args, nil)
		require.NoError(t, err)
		result := output.(api.ValidationResult)
		assert.False(t, result.Passed)
		assert.Len(t, result.FailedAttributes, 1)
		assert.Equal(t, "myregistry.com/sidecar:v2.0", result.FailedAttributes[0].Value)
	})

	t.Run("empty filter passes all", func(t *testing.T) {
		args := makeFilterArg(t, api.ValueFilter{})
		_, output, err := k8sFnVetImages(testResourceProvider, docs, args, nil)
		require.NoError(t, err)
		result := output.(api.ValidationResult)
		assert.True(t, result.Passed)
		assert.Empty(t, result.FailedAttributes)
	})

	t.Run("all images denied", func(t *testing.T) {
		args := makeFilterArg(t, api.ValueFilter{
			DenyStrings: map[string]bool{
				"myregistry.com/myapp:v1.0":   true,
				"myregistry.com/sidecar:v2.0": true,
			},
		})
		_, output, err := k8sFnVetImages(testResourceProvider, docs, args, nil)
		require.NoError(t, err)
		result := output.(api.ValidationResult)
		assert.False(t, result.Passed)
		assert.Len(t, result.FailedAttributes, 2)
	})
}

func TestK8sFnSetContainerFlag(t *testing.T) {
	yamlFixture := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: example-deployment
spec:
  template:
    spec:
      containers:
      - name: my-app
        image: my-app:latest
        args:
        - "--port=8080"
        - "--host=localhost"
        - "--debug"
`
	docs, err := gaby.ParseAll([]byte(yamlFixture))
	assert.NoError(t, err)

	newYaml, _, err := testFunctionHandler.GetHandlerImplementation("set-container-flag")(handler.FunctionImplementationArguments{
		FunctionContext: &fakeContext,
		ParsedData:      docs,
		Arguments:       stringArgsToFunctionArgs([]string{"my-app", "port", "9090"}),
	})
	assert.NoError(t, err)
	assert.Contains(t, newYaml.String(), "--port=9090")
	assert.Contains(t, newYaml.String(), "--host=localhost") // unchanged
}

func TestK8sFnSetContainerFlag_DottedName(t *testing.T) {
	yamlFixture := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: traefik
spec:
  template:
    spec:
      containers:
      - name: traefik
        image: traefik:v2.10
        args:
        - "--entryPoints.web.address=:8000/tcp"
        - "--entryPoints.websecure.address=:8443/tcp"
        - "--log.level=INFO"
        - "--providers.kubernetescrd"
`
	docs, err := gaby.ParseAll([]byte(yamlFixture))
	assert.NoError(t, err)

	newYaml, _, err := testFunctionHandler.GetHandlerImplementation("set-container-flag")(handler.FunctionImplementationArguments{
		FunctionContext: &fakeContext,
		ParsedData:      docs,
		Arguments:       stringArgsToFunctionArgs([]string{"traefik", "entryPoints.web.address", ":9000/tcp"}),
	})
	assert.NoError(t, err)
	assert.Contains(t, newYaml.String(), "--entryPoints.web.address=:9000/tcp")
	assert.Contains(t, newYaml.String(), "--entryPoints.websecure.address=:8443/tcp") // unchanged
	assert.Contains(t, newYaml.String(), "--log.level=INFO")                          // unchanged
}

// The evidence in #5085: set-container-image against an AutoscalingRunnerSet returned no error,
// no warning, and no change, because the visitor looked the type up in a table that named ten
// built-ins. The assertion that matters is that the old image is gone -- a function that does
// nothing still leaves the new image absent and the old one present.
func TestSetImageReachesACRDWorkload(t *testing.T) {
	const runnerSet = `
apiVersion: actions.github.com/v1alpha1
kind: AutoscalingRunnerSet
metadata:
  name: gha-runner-scale-set
spec:
  githubConfigUrl: https://github.com/example
  githubConfigSecret: gha-runner-app
  minRunners: 1
  template:
    spec:
      containers:
      - name: runner
        image: ghcr.io/actions/runner:2.320.0
`

	docs, err := gaby.ParseAll([]byte(runnerSet))
	require.NoError(t, err)

	newYaml, _, err := testFunctionHandler.GetHandlerImplementation("set-container-image")(handler.FunctionImplementationArguments{
		FunctionContext: &fakeContext,
		ParsedData:      docs,
		Arguments:       stringArgsToFunctionArgs([]string{"runner", "ghcr.io/actions/runner:2.999.0"}),
	})
	require.NoError(t, err)
	assert.Contains(t, newYaml.String(), "ghcr.io/actions/runner:2.999.0")
	assert.NotContains(t, newYaml.String(), "ghcr.io/actions/runner:2.320.0",
		"the old image is still there, so the function did nothing")
}

func TestK8sFnSetContainerResources(t *testing.T) {
	const deployment = `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
spec:
  template:
    spec:
      containers:
      - name: app
        resources:
          requests: {cpu: 500m, memory: 512Mi}
          limits: {cpu: "1", memory: 1Gi}
      - name: sidecar
        resources:
          requests: {cpu: 100m, memory: 64Mi}
          limits: {cpu: 120m}
      - name: numeric
        resources:
          requests: {cpu: 1}
          limits: {cpu: 1, memory: 1Gi}
`
	run := func(t *testing.T, container, operation, cpu, memory string, factor int, optional ...api.FunctionArgument) (requests, limits map[string]any) {
		t.Helper()
		docs, err := gaby.ParseAll([]byte(deployment))
		require.NoError(t, err)
		args := append([]api.FunctionArgument{
			{ParameterName: "container-name", Value: container},
			{ParameterName: "operation", Value: operation},
			{ParameterName: "cpu", Value: cpu},
			{ParameterName: "memory", Value: memory},
			{ParameterName: "limit-factor", Value: factor},
		}, optional...)
		out, _, err := testFunctionHandler.GetHandlerImplementation("set-container-resources")(handler.FunctionImplementationArguments{
			FunctionContext: &fakeContext,
			ParsedData:      docs,
			Arguments:       args,
		})
		require.NoError(t, err)
		var d struct {
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Name      string
							Resources struct{ Requests, Limits map[string]any }
						}
					}
				}
			}
		}
		require.NoError(t, yaml.Unmarshal([]byte(out.String()), &d))
		for _, c := range d.Spec.Template.Spec.Containers {
			if c.Name == container {
				return c.Resources.Requests, c.Resources.Limits
			}
		}
		t.Fatalf("no container %s", container)
		return nil, nil
	}

	t.Run("all sets the limits from the requests", func(t *testing.T) {
		requests, limits := run(t, "app", "all", "100m", "128Mi", 2)
		assert.Equal(t, map[string]any{"cpu": "100m", "memory": "128Mi"}, requests)
		assert.Equal(t, map[string]any{"cpu": "200m", "memory": "256Mi"}, limits)
	})
	t.Run("requests keeps the limits", func(t *testing.T) {
		requests, limits := run(t, "app", "requests", "100m", "128Mi", 2)
		assert.Equal(t, map[string]any{"cpu": "100m", "memory": "128Mi"}, requests)
		assert.Equal(t, map[string]any{"cpu": "1", "memory": "1Gi"}, limits)
	})
	t.Run("requests raises a limit below its new request, and adds none", func(t *testing.T) {
		requests, limits := run(t, "sidecar", "requests", "150m", "32Mi", 0)
		assert.Equal(t, map[string]any{"cpu": "150m", "memory": "32Mi"}, requests)
		assert.Equal(t, map[string]any{"cpu": "150m"}, limits)
	})
	t.Run("a limit floor raises a lower limit", func(t *testing.T) {
		_, limits := run(t, "app", "all", "100m", "128Mi", 2,
			api.FunctionArgument{ParameterName: "memory-limit-floor", Value: "355Mi"},
			api.FunctionArgument{ParameterName: "cpu-limit-floor", Value: "100m"})
		assert.Equal(t, map[string]any{"cpu": "200m", "memory": "355Mi"}, limits)
	})
	t.Run("quantities written as numbers are read", func(t *testing.T) {
		requests, limits := run(t, "numeric", "requests", "1500m", "128Mi", 0,
			api.FunctionArgument{ParameterName: "cpu-limit-floor", Value: "3"})
		assert.Equal(t, map[string]any{"cpu": "1500m", "memory": "128Mi"}, requests)
		assert.Equal(t, map[string]any{"cpu": "3", "memory": "1Gi"}, limits)

		requests, _ = run(t, "numeric", "cap", "2", "128Mi", 0)
		assert.Equal(t, "1", fmt.Sprint(requests["cpu"]))
	})
	t.Run("a limit floor adds no limit", func(t *testing.T) {
		_, limits := run(t, "sidecar", "requests", "100m", "32Mi", 0,
			api.FunctionArgument{ParameterName: "memory-limit-floor", Value: "355Mi"})
		assert.Equal(t, map[string]any{"cpu": "120m"}, limits)
	})
}

func TestSetContainerVolumeMountPath_SizeLimit(t *testing.T) {
	const deployment = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: backend
  namespace: acme
spec:
  template:
    spec:
      containers:
      - name: api
        volumeMounts:
        - name: ca-bundle
          mountPath: /etc/ssl/acme
      volumes:
      - name: ca-bundle
        configMap:
          name: ca-bundle
      - name: scratch
        emptyDir:
          medium: Memory
`
	caBundle := map[string]any{"name": "ca-bundle", "configMap": map[string]any{"name": "ca-bundle"}}
	scratch := map[string]any{"name": "scratch", "emptyDir": map[string]any{"medium": "Memory"}}
	tests := []struct {
		name                        string
		volume, path, source, limit any
		wantVolumes                 []any
		wantErr                     string
	}{
		{"new volume with a limit", "tmp", "/tmp", "emptyDir", "512Mi",
			[]any{caBundle, scratch, map[string]any{"name": "tmp", "emptyDir": map[string]any{"sizeLimit": "512Mi"}}}, ""},
		{"new volume without one", "tmp", "/tmp", "emptyDir", nil,
			[]any{caBundle, scratch, map[string]any{"name": "tmp", "emptyDir": map[string]any{}}}, ""},
		{"existing emptyDir keeps its medium", "scratch", "/scratch", nil, "1Gi",
			[]any{caBundle, map[string]any{"name": "scratch", "emptyDir": map[string]any{"medium": "Memory", "sizeLimit": "1Gi"}}}, ""},
		{"existing volume changed to an emptyDir", "ca-bundle", "/etc/ssl/acme", "emptyDir", "1Gi",
			[]any{map[string]any{"name": "ca-bundle", "emptyDir": map[string]any{"sizeLimit": "1Gi"}}, scratch}, ""},
		{"another source", "config", "/etc/config", "configMap", "1Gi", nil, "not to configMap"},
		{"existing volume with another source", "ca-bundle", "/etc/ssl/acme", nil, "1Gi", nil, "volume ca-bundle is not one"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			docs, err := gaby.ParseAll([]byte(deployment))
			require.NoError(t, err)
			args := []api.FunctionArgument{
				{ParameterName: "container-name", Value: "api"},
				{ParameterName: "volume-name", Value: tt.volume},
				{ParameterName: "volume-path", Value: tt.path},
			}
			// An optional argument that is not given is left out, so the ones after it move up.
			if tt.source != nil {
				args = append(args, api.FunctionArgument{ParameterName: "volume-source", Value: tt.source})
			}
			if tt.limit != nil {
				args = append(args, api.FunctionArgument{ParameterName: "size-limit", Value: tt.limit})
			}
			// The second run has to leave what the first wrote as it is.
			var first string
			for range 2 {
				docs, _, err = testFunctionHandler.GetHandlerImplementation("set-container-volume-mount-path")(handler.FunctionImplementationArguments{
					FunctionContext: &fakeContext,
					ParsedData:      docs,
					Arguments:       args,
				})
				if tt.wantErr != "" {
					require.ErrorContains(t, err, tt.wantErr)
					return
				}
				require.NoError(t, err)
				if first == "" {
					first = docs.String()
				}
			}
			assert.Equal(t, first, docs.String())
			var d struct {
				Spec struct {
					Template struct {
						Spec struct{ Volumes []any }
					}
				}
			}
			require.NoError(t, yaml.Unmarshal([]byte(docs.String()), &d))
			assert.Equal(t, tt.wantVolumes, d.Spec.Template.Spec.Volumes)
			assert.Contains(t, docs.String(), "mountPath: /etc/ssl/acme", "the container's other mount is kept")
		})
	}
}
