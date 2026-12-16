# Function executor

In ConfigHub, code is separate from configuration data. The code reads and/or writes configuration data.

A Function is an executable piece of code that operates on Config Units.

There are 3 types of Functions: Readonly, Mutating and Validating. A Readonly Function extracts specific pieces of data from a Config Unit and returns them. For example it may extract the container image URI from a Unit containing a Kubernetes Deployment. A Mutating function takes Config Units as input, makes changes to them and writes and returns the mutated Units. For example, a Mutating function may update the image of a Deployment. A Validating function takes Config Units as input and returns simple pass/fail for each Unit.

Functions most commonly run synchronously, hermetically, and idempotently, with no side effects. But it is possible for functions to interact with external systems. The main constraint is that functions are expected to return synchronously and therefore must complete without long delays.

The intent is that, like command-line tools and other API-based automation, ConfigHub functions should be reusable across teams, organizations, and use cases. They should be composable and interoperable.

Many kinds of configuration data, such as Kubernetes resources and cloud resources serialized in some Infrastructure as Code format, have well defined, stable schemas, like APIs. Such data is well suited to be operated on by stable functions. Kustomize operates on Kubernetes resources based on the same principle.

Functions are currently implemented for a number of configuration formats, including Kubernetes/YAML, AppConfig/Properties, AppConfig/YAML, AppConfig/TOML, AppConfig/INI, AppConfig/JSON, AppConfig/Env, AppConfig/Text, and ConfigHub/YAML. See the [Configuration formats](#configuration-formats-other-than-kubernetesyaml) section for more details.

## Authoring functions

Currently the function executor is written in Go, and all of the functions we've written have been written in Go.

We provide a Go library, called ConfigKit, to assist with authoring functions using common patterns. The library is here:

- https://github.com/confighub/sdk/tree/main/configkit

That library is built upon another Go library that provides traversal of and access to YAML configuration elements, here:

- https://github.com/confighub/sdk/tree/main/third_party/gaby

YAML paths in gaby and yamlkit are dot-separated, including for array indices. For example:

```
spec.template.spec.containers.0.image
```

Use `yamlkit.EscapeDotsInPathSegment` to escape map keys, such as Kubernetes annotations, which may have dots in them and `gaby.DotPathToSlice` to split a path into path segments to traverse them with gaby. Dots are escaped with `~1`. Functions you are likely to use include:

- YamlDoc.ExistsP(path string): Returns true if the specified path exists within the YAML document. Path segments containing dots must be escaped when in this form.
- YamlDoc.Path(path string): Returns the YAML document at the specified path if it exists.
- YamlDoc.SetP(value any, path string): Sets the value at the specified path, creating intermediate objects as necessary.
- YamlDoc.DeleteP(path string): Deletes the element at the specified path.
- YamlDoc.ChildrenMap(): Returns a map of YAML documents if the YAML document is an object.
- YamlDoc.Children(): Returns a slice of YAML documents if the YAML document is an array or object.
- YamlDoc.Data(): Returns the parsed data value. Useful for getting primitive leaf values.
- YamlDoc.Bytes(): Marshals the YAML document.
- ParseYAML(): Unmarshals a YAML document into a YamlDoc.

gaby is layered on top of the [kustomize kyaml library](https://github.com/kubernetes-sigs/kustomize/tree/master/kyaml), so it preserves field order and comments.

The Kubernetes API and cloud APIs contain a number of associative lists, such as container lists and environment variable lists, where the keys identifying the array elements are map elements of the array element, such as `name`. yamlkit has a function for resolving associative paths to array index syntax, `ResolveAssociativePaths`. The syntax for an associative list path lookup is `.?<map key>:<parameter name>=<map value>`, as in `spec.template.spec.containers.?name:container-name=%s.image` (using a Sprintf placeholder). The `:<parameter name>` is optional, but is used to match corresponding values.

`ResolveAssociativePaths` also supports wildcards. `*` is the simplest form of wildcard. As with associative matches, matched segments may be bound to parameter names. The syntax is `.*?<map key>:<getter parameter name>`, as in `spec.template.spec.containers.*?name:container-name`. When the value substituted into an associative list lookup is `*`, `ResolveAssociativePaths` automatically converts the path expression into the wildcard form.

The wildcard form also accepts an optional `=<value>` filter that restricts matches to children whose `<map key>` field equals `<value>`. The syntax is `.*?<map key>=<value>` or `.*?<map key>:<getter parameter name>=<value>`. For example, `subjects.*?kind=ServiceAccount.namespace` matches the `namespace` field on every `subjects[]` element whose `kind` is `ServiceAccount` — useful for upserting RBAC `RoleBinding`/`ClusterRoleBinding` subjects while leaving `Group` and `User` subjects untouched. The filter value is compared by string equality (with default `%v` formatting for non-string scalars).

`ResolveAssociativePaths` can also bind map keys to parameters, using `.@<map key>:<parameter name>`, for a specific key, or `.*@:<parameter name>` for any key.

`ResolveAssociativePaths` supports path existence checking using the `.|` syntax. When a path segment is prefixed with `|`, the path resolution requires that the preceding path exists up to that point, but allows the current segment to be created if it doesn't exist. For example, `spec.template.spec.containers.0.|securityContext` will resolve if the `containers.0` path exists, regardless of whether `securityContext` exists. This is useful for conditional operations where you want to ensure a parent structure exists before creating or modifying child elements.

`ResolveAssociativePaths` supports direct index references with `.?<key>=@<index>`, which selects the array element at the given index regardless of the key value. For example, `spec.template.spec.containers.?name=@0.image` resolves to `spec.template.spec.containers.0.image`.

#### Strategic merge paths

The mutation system (`ComputeMutations`, `PatchMutations`) uses merge semantics similar to [strategic merge patch](https://itnext.io/kubernetes-strategic-merge-patch-4bdd19b48789) for Kubernetes resources. When computing mutations for arrays that have a merge key (such as containers matched by `name`, env vars matched by `name`, ports matched by `containerPort`), elements are matched by merge key value rather than by positional index.

These paths are encoded with both the merge key value and the positional index using the syntax `.?<key>=<value>;@<index>`. For example:

```
spec.template.spec.containers.?name=nginx;@0.env.?name=DATABASE_URL;@1.value
```

This means "the container named `nginx` (currently at index 0), its env var named `DATABASE_URL` (currently at index 1), the `value` field". `ResolveAssociativePaths` resolves these paths by trying the key=value match first, then falling back to the positional index if the key is not found.

`ResolveAssociativeSegments` resolves `?key=value;@index` paths against a document, converting them to numeric-only paths suitable for gaby operations. `StripAssociativeSegments` extracts just the numeric indices without consulting a document.

The merge keys for Kubernetes resource types are defined in `k8skit.MergeKeyForPath`. The `ResourceProvider` interface includes a `MergeKeyForPath(resourceType, path)` method that returns the merge key field name for a given array path, or false if the array is not associative.

### Resource traversal

Kubernetes resources are currently stored in Units as lists of YAML documents. Kubernetes functions mostly work the same as functions on any arbitrary YAML. k8skit implements an interface to enable extracting the resource type and name from each document, `K8sResourceProvider`.

https://github.com/confighub/sdk/tree/main/configkit/k8skit

The resource type is in the format group/version/kind. The resource name is in the format namespace/name, where the namespace segment is empty if the namespace isn't present, including in the case of cluster-scoped resources.

The yamlkit function VisitResources iterates over resources in a unit.

An example of a function that iterates over resources is ResourceToDocMap:

```
// ResourceToDocMap returns a map of all resources in the provided list of parsed YAML
// documents to their document index.
func ResourceToDocMap(parsedData gaby.Container, resourceProvider ResourceProvider) (resourceMap ResourceInfoToDocMap, err error) {
	resourceMap = make(ResourceInfoToDocMap)
	if len(parsedData) == 0 {
		return resourceMap, nil
	}
	visitor := func(_ *gaby.YamlDoc, _ any, index int, resourceInfo *api.ResourceInfo) (any, []error) {
		resourceMap[*resourceInfo] = index
		return nil, []error{}
	}
	_, err = VisitResources(parsedData, nil, resourceProvider, visitor)
	return resourceMap, err
}
```

### Path traversal

As in Kustomize, many mutating and readonly functions operate on specific paths in specific Kubernetes resource types. We're working on making the definition of paths dynamically extensible.

yamlkit provides a set of visitor functions to make these path traversals straightforward. VisitPathsDoc is the main path visitor function. There are some more specific convenience functions layered on top of them: UpdatePathsFunction, UpdatePathsValue, GetPaths, GetPathsAnyType, UpdateStringPathsFunction, UpdateStringPaths, GetStringPaths, etc.

Here's the code for `set-string-path`, which sets a string value at the specified YAML path:

```
func GenericFnSetStringPath(resourceProvider yamlkit.ResourceProvider, _ *api.FunctionContext, parsedData gaby.Container, args []api.FunctionArgument, upsert bool) (gaby.Container, any, error) {
	// The argument value types should be verified before this function is called
	resourceType := args[0].Value.(string)
	unresolvedPath := args[1].Value.(string)
	value := args[2].Value.(string)

	resourceTypeToPaths := GetVisitorMapForPath(resourceProvider, api.ResourceType(resourceType), api.UnresolvedPath(unresolvedPath))
	err := yamlkit.UpdateStringPaths(parsedData, resourceTypeToPaths, []any{}, resourceProvider, value, upsert)
	return parsedData, nil, err
}
```

### Path registry

A number of functions are as simple as just registering the right YAML paths for the visitor functions. You could use a function like `set-int-path` and specify the YAML path as a function argument, but if you operate on the same path(s) frequently, it can be worthwhile to define a function so that your users don't need to type or remember the paths.

`generic.RegisterPathSetterAndGetter` will create setter and getter functions corresponding to a set of paths.

As an example, here's the code for `set-replicas`:

```
	minValue := 0
	replicasParameters := []api.FunctionParameter{
		{
			ParameterName:    "replicas",
			Required:         true,
			Description:      "Number of replicas of workload controllers",
			DataType:         api.DataTypeInt,
			Example:          "3",
			ValueConstraints: api.ValueConstraints{Min: &minValue},
		},
	}
	generic.RegisterPathSetterAndGetter(fh, "replicas", replicasParameters,
		" the replicas for workload controllers", attributeNameReplicas, k8skit.K8sResourceProvider, true, false)
```

There's a path registry that associates a set of paths and path metadata with a named attribute used to identify that set of semantically related paths. `attributeNameReplicas` is currently defined to have the value `"replicas"`.

Paths are typically only relevant to specific resource types. Here's how the types are currently defined for which `attributeNameReplicas` is applicable:

```
var replicatedControllerResourceTypes = []api.ResourceType{
	api.ResourceType("apps/v1/Deployment"),
	api.ResourceType("apps/v1/ReplicaSet"),
	api.ResourceType("apps/v1/StatefulSet"),
}
```

The paths are registered before the function executor server is started, like this:

```
	replicasGetterFunctionInvocation := &api.FunctionInvocation{
		FunctionName: "get-replicas",
		// Arguments will be added during traversal
	}
	replicasSetterFunctionInvocation := &api.FunctionInvocation{
		FunctionName: "set-replicas",
		// Arguments will be added during traversal
	}

	for _, resourceType := range replicatedControllerResourceTypes {
		attributePath := api.UnresolvedPath("spec.replicas")
		pathInfos := api.PathToVisitorInfoType{
			attributePath: {
				Path:          attributePath,
				AttributeName: attributeNameReplicas,
				DataType:      api.DataTypeInt,
			},
		}
		yamlkit.RegisterPathsByAttributeName(
			k8skit.K8sResourceProvider,
			attributeNameReplicas,
			resourceType,
			pathInfos,
			replicasGetterFunctionInvocation,
			replicasSetterFunctionInvocation,
		)
	}
```

In the future we expect to provide a way to define these sets of paths dynamically.

## Registering functions

The functions in this module are built into ConfigHub. A function of your own is an [external function](https://docs.confighub.com/guide/external-functions/): you register it with an executor in a program you build and run, which connects to ConfigHub as a Worker.

There's a complete example here:
https://github.com/confighub/examples/tree/main/custom-workers/hello-world-function

```
	executor.RegisterFunction(workerapi.ToolchainKubernetesYAML, handler.FunctionRegistration{
		FunctionSignature: GetHelloWorldFunctionSignature(),
		Function:          HelloWorldFunction,
	})
...
func GetHelloWorldFunctionSignature() api.FunctionSignature {
	return api.FunctionSignature{
		FunctionName: "hello-world",
		Parameters: []api.FunctionParameter{
			{
				ParameterName: "greeting",
				Description:   "The greeting message to add to the configuration",
				Required:      true,
				DataType:      api.DataTypeString,
				Example:       "Hello from ConfigHub!",
			},
		},
		RequiredParameters: 1,
		VarArgs:            false, // This function doesn't accept variable arguments
		OutputInfo: &api.FunctionOutput{
			ResultName:  "modified-config",
			Description: "Configuration with greeting annotation added",
			OutputType:  api.OutputTypeYAML,
		},
		Mutating:              true,  // This function modifies the configuration
		Validating:            false, // This function doesn't validate (return pass/fail)
		Hermetic:              true,  // This function doesn't call external systems
		Idempotent:            true,  // Running this function multiple times has the same effect
		Description:           "Adds a greeting message as an annotation to the first Kubernetes resource",
		FunctionType:          api.FunctionTypeCustom,
		AffectedResourceTypes: []api.ResourceType{api.ResourceTypeAny}, // Works on any resource type
	}
}
```

There are many more examples here:
https://github.com/confighub/sdk/tree/main/function-impl/kubernetes

Function names, parameter names, and result names are expected to be in `kabob-case`, for consistency with the CLI.

This is the FunctionSignature type, defined as part of the [function API](https://github.com/confighub/sdk/tree/main/core/function/api):

```
// FunctionSignature specifies the parameter names and values, required and optional parameters,
// OutputType, kind of function (mutating/readonly or validating), and description of the function.
type FunctionSignature struct {
	FunctionName          string              `description:"Name of the function in kabob-case"`
	Parameters            []FunctionParameter `description:"Function parameters, in order"`
	RequiredParameters    int                 `description:"Number of required parameters"`
	VarArgs               bool                `description:"Last parameter may be repeated"`
	OutputInfo            *FunctionOutput     `description:"Output description"`
	Mutating              bool                `description:"May change the configuration data"`
	Validating            bool                `description:"Returns ValidationResult"`
	Hermetic              bool                `description:"Does not call other systems"`
	Idempotent            bool                `description:"Will return the same result if invoked again"`
	Description           string              `description:"Description of the function"`
	FunctionType          FunctionType        `swaggertype:"string" description:"Implementation pattern of the function: PathVisitor or Custom"`
	AttributeName         AttributeName       `json:",omitempty" swaggertype:"string" description:"Attribute corresponding to registered paths, if a path visitor; optional"`
	AffectedResourceTypes []ResourceType      `json:",omitempty" description:"Resource types the function applies to; * if all"`
}

// FunctionParameter specifies the parameter name, description, required vs optional, data type, and example.
type FunctionParameter struct {
	ParameterName string   `description:"Name of the parameter in kabob-case"`
	Description   string   `description:"Description of the parameter"`
	Required      bool     `description:"Whether the parameter is required"`
	DataType      DataType `swaggertype:"string" description:"Data type of the parameter"`
	Example       string   `json:",omitempty" description:"Example value"`
	DefaultValue  string   `json:",omitempty" description:"The value the function uses when the argument is omitted, when that is one fixed value"`
	ValueConstraints
}

// ValueConstraints specifies constraints on a parameter's value.
type ValueConstraints struct {
	Regexp     string             `json:",omitempty" description:"Regular expression matching valid values; applies to string parameters"`
	Min        *int               `json:",omitempty" description:"Minimum allowed value; applies to int parameters"`
	Max        *int               `json:",omitempty" description:"Maximum allowed value; applies to int parameters"`
	EnumValues []string           `json:",omitempty" description:"List of valid enum values; applies to enum parameters"`
	Schema     *jsonschema.Schema `json:",omitempty" description:"JSON schema (for embedded JSON values)"`
}

// FunctionOutput specifies the name and description of the result and its OutputType.
type FunctionOutput struct {
	ResultName  string             `description:"Name of the result in kabob-case"`
	Description string             `description:"Description of the result"`
	OutputType  OutputType         `swaggertype:"string" description:"Data type of the JSON embedded in the output"`
	Schema      *jsonschema.Schema `json:",omitempty" description:"JSON schema of the output type"`
}
```

Parameter types may be scalar types, some JSON types defined in the [function API](https://github.com/confighub/sdk/tree/main/core/function/api), YAML, and selected other well defined types. The type enables proper decoding and validation by the handler. Rather than pass int and bool parameter values as the corresponding JSON types, the CLI passes them as strings and the function executor handler knows it should convert them prior to invoking the functions. A list is passed as one comma-separated string and declared `DataTypeCSV`, which `api.ParseStringArrayCSV` reads; `DataTypeStringArray` is for a list in structured form.

An optional parameter whose omission means one fixed value declares it as `DefaultValue`, which must be a valid argument for the parameter. Like an argument, it is a string whatever the parameter's type: an int default is `"10"`, a bool `"false"`. A default that depends on the configuration or its context, such as every check or the Kubernetes version of the Unit's Target, is described in `Description` instead.

A validating function's `Description` is what a person reads when the function fails their configuration, so it starts with what the function fails ("Fails a container image the image filter does not allow: ...") and ends with how to fix it ("Fix: use an allowed image."). The `Issues` it returns name the field each finding is about, as a failed attribute's path where it has one, with an `Identifier` naming the check or kind of error.

```
const (
	DataTypeNone                 = DataType("")
	DataTypeString               = DataType("string")
	DataTypeInt                  = DataType("int")
	DataTypeBool                 = DataType("bool")
	DataTypeEnum                 = DataType("enum")
	DataTypeCSV                  = DataType("CSV")
	DataTypeAttributeValueList   = DataType("AttributeValueList")
	DataTypePatchMap             = DataType("PatchMap")
	DataTypeJSON                 = DataType("JSON")
	DataTypeYAML                 = DataType("YAML")
	DataTypeProperties           = DataType("Properties")
	DataTypeTOML                 = DataType("TOML")
	DataTypeINI                  = DataType("INI")
	DataTypeEnv                  = DataType("Env")
	DataTypeHCL                  = DataType("HCL")
	DataTypeCEL                  = DataType("CEL")
	DataTypeResourceMutationList = DataType("ResourceMutationList")
	DataTypeResourceList         = DataType("ResourceList")
)
```

Outputs, on the other hand, are expected to be embedded JSON. Several well known types are defined in the function API. Some of these are also supported as parameter types above.

```
const (
	OutputTypeValidationResult     = OutputType("ValidationResult")
	OutputTypeValidationResultList = OutputType("ValidationResultList")
	OutputTypeAttributeValueList   = OutputType("AttributeValueList")
	OutputTypeResourceInfoList     = OutputType("ResourceInfoList")
	OutputTypeResourceList         = OutputType("ResourceList")
	OutputTypePatchMap             = OutputType("PatchMap")
	OutputTypeCustomJSON           = OutputType("JSON")
	OutputTypeYAML                 = OutputType("YAML")
	OutputTypeOpaque               = OutputType("Opaque")
	OutputTypeResourceMutationList = OutputType("ResourceMutationList")
)
```

## The function API

The function API was mentioned several times:
https://github.com/confighub/sdk/tree/main/core/function/api

The invocation request is currently:

```
type FunctionInvocationRequest struct {
	FunctionContext
	ConfigData          []byte                 `swaggertype:"string" format:"byte" description:"Configuration data of the Unit to operate on"`
	NumFilters          int                    `description:"Number of validating functions to treat as filters: stop, but don't report errors"`
	StopOnError         bool                   `description:"If true, stop executing functions on the first error"`
	WhereResource       string                 `json:",omitempty" description:"If non-empty, restrict which resources functions operate on using path expressions"`
	FunctionInvocations FunctionInvocationList `description:"List of functions to invoke and their arguments"`
}

type FunctionInvocation struct {
	FunctionName string             `description:"Function name"`
	Arguments    []FunctionArgument `description:"Function arguments"`
}

type FunctionArgument struct {
	ParameterName string `json:",omitempty" description:"Name of parameter corresponding to this argument; optional: if not specified, expected to be in order"`
	Value         any    `description:"Argument value; must be a Scalar type, currently string, int, or bool"`
	// DataType is not needed here because it's in the function signature
	Evaluator string `json:",omitempty" description:"Evaluate the provided Value with the specified Evaluator; supported values: template, cel"`
}
```

The `WhereResource` field filters which resources within a Unit the functions operate on. See [Resource filtering with WhereResource](#resource-filtering-with-whereresource) below.

The FunctionContext contains the UnitID, SpaceID, etc.

The response generated by the handler is currently:

```
type FunctionIDs struct {
	OrganizationID uuid.UUID `description:"ID of the Unit's Organization"`
	SpaceID        uuid.UUID `description:"ID of the Unit's Space"`
	UnitID         uuid.UUID `description:"ID of the Unit the configuration data is associated with"`
	RevisionID     uuid.UUID `description:"ID of the Revision the configuration data is associated with"`
}

type FunctionInvocationSuccessResponse struct {
	ConfigData []byte                `swaggertype:"string" format:"byte" description:"The resulting configuration data, potentially mutated"`
	Outputs    map[OutputType][]byte `description:"Map of output types to their corresponding output data as embedded JSON"`
	Mutations  ResourceMutationList  `description:"List of mutations in the same order as the resources in ConfigData"`
	Mutators   []int                 `description:"List of function invocation indices that resulted in mutations"`
}

// A FunctionInvocationResponse is returned by the function executor in response to a
// FunctionInvocationRequest. It contains the potentially modified configuration data,
// any output produced by read-only and/or validation functions, whether the function
// sequence executed successfully, and any error messages returned.
// Output of compatible OutputTypes is combined, and otherwise the first output is
// returned. For instance, multiple AttributeValueLists will be appended
// together, and multiple ResourceInfoLists will be appended together.
type FunctionInvocationResponse struct {
	FunctionIDs
	FunctionInvocationSuccessResponse
	Success       bool     `description:"True if all functions executed successfully"`
	ErrorMessages []string `description:"Error messages from function execution; will be empty if Success is true"`
}
```

The response `Outputs` field is a map from `OutputType` to the corresponding output data as embedded JSON. Multiple outputs of compatible types (e.g., `AttributeValueList`, `ResourceInfoList`, `ValidationResultList`) are combined automatically.

Functions just need to return the configuration data and output of the right format, and the handler takes care of the rest.

### Configuration besides the Unit: OtherData

A function that reads configuration other than the Unit it runs on is passed it as `OtherData`, by
key, rather than as an argument holding a whole document. It lists the keys it reads in its
signature's `OtherDataExpected`, and reads each from `FunctionImplementationArguments.ParsedOtherData`,
parsed as `ParsedData` is. A key is letters, digits, `-` and `_`, at most 64 of them;
`RegisterFunction` refuses others. The caller says where the data under each key comes from:

- **Another revision of the same Unit**, keyed by its revision specifier: `LastReleasedRevisionNum`
  or `HeadRevisionNum`. `vet-immutable` compares against one. A function is passed the revisions it
  lists in `OtherDataExpected`; a Unit that has no such revision yet, such as one never released,
  is passed nothing under it, and the function decides what that means. A one-off request can name
  another revision instead, with `other_data_source` (`cub function do --other-data-source`),
  optionally prefixed with `Before:`.
- **Another Unit**, under a key the function reads it by. `vet-jsonschema-from-unit` reads the JSON
  Schema it validates against from `schema`, and `vet-validating-admission-policy` reads
  ValidatingAdmissionPolicies from `policy`. A Trigger or Invocation names the Units in its
  `OtherUnitIDs`, `cub` with `--other-unit key=unit`, and the function invocation APIs with
  `other_data_source=Unit:<key>:<unit-id>`. Nothing is passed under such a key unless the caller
  names a Unit, so a function that needs one fails without it.

Each function is passed exactly what its own Trigger or Invocation names, or what the request names
for the functions it carries, so two Triggers can pass different Units under one key, and a
function never sees what another one was passed.

A Unit of another toolchain than the one the function runs on is sent already converted to YAML,
and listed in the request's `OtherDataToolchainTypes`, since a handler can convert only its own
toolchain's data. `fctl do --other-data key=file` passes a file under a key, for testing.

### Resource filtering with WhereResource

The `WhereResource` field on `FunctionInvocationRequest` restricts which resources within a Unit's configuration data a function operates on. It accepts relational expressions that are evaluated per-resource.

Two kinds of paths are supported:

1. **ConfigHub metadata paths** — these reference resource metadata extracted by the `ResourceProvider`:
   - `ConfigHub.ResourceName` — fully qualified resource name (e.g., `default/my-app` for Kubernetes)
   - `ConfigHub.ResourceNameWithoutScope` — resource name without namespace/scope
   - `ConfigHub.ResourceType` — fully qualified resource type (e.g., `apps/v1/Deployment`)
   - `ConfigHub.ResourceCategory` — resource category (e.g., `Resource`, `AppConfig`)

2. **Resource field paths** — these reference fields within the YAML document itself (e.g., `kind`, `spec.replicas`, `metadata.namespace`). The value is looked up from the resource's YAML document using `yamlkit.YamlSafePathGetValueAnyType`.

Multiple expressions can be combined with `AND`. Examples:

```
--where-resource "ConfigHub.ResourceType = 'apps/v1/Deployment'"
--where-resource "ConfigHub.ResourceType = 'apps/v1/Deployment' AND metadata.namespace = 'production'"
--where-resource "spec.replicas > 1"
```

The `WhereResource` string is parsed and validated by `api.ParseAndValidateWhereResource`, which returns the parsed `[]*VisitorRelationalExpression` slice. The handler stores it on the `FunctionOptions.WhereResourceExpressions` field passed to functions via `FunctionImplementationArguments.Options`, and it's used by visitor functions such as `yamlkit.VisitResourcesFiltered` to skip non-matching resources.

## Local testing

To test your functions locally, there's a simple CLI, fctl:
https://github.com/confighub/sdk/tree/main/cmd/fctl

For example:

```
fctl do deployment.yaml "MyDeploymentUnit" set-replicas 5
fctl do --where-resource "ConfigHub.ResourceType = 'apps/v1/Deployment'" all-in-one.yaml "MyUnit" get-resources
```

And a test script that exercises all of the currently implemented functions:
https://github.com/confighub/sdk/blob/main/cmd/fctl/manual-test.sh

That set of tests can be run with `make manual-test`.

Any new functions added to the SDK should have at least one test case added. Correctness is currently verified manually by reviewing the output. The output is then captured in the `golden-output` subdirectory for comparison with test runs. The golden outputs can be updated by `DIR=golden-output make manual-test`. The `diff` commands only report mismatches by default, but `QUIET=no make manual-test` will cause them to output any diffs. In addition to new test cases, test-data changes, and function behavioral changes, the addition of new functions, paths, and/or output structure fields require the golden outputs to be updated.

## Configuration formats other than Kubernetes/YAML

The following configuration formats are supported, identified by their ToolchainType:

- Kubernetes/YAML (`ToolchainKubernetesYAML`)
- AppConfig/Properties — Java Properties files (`ToolchainAppConfigProperties`)
- AppConfig/YAML — plain YAML application configuration (`ToolchainAppConfigYAML`)
- AppConfig/TOML (`ToolchainAppConfigTOML`)
- AppConfig/INI (`ToolchainAppConfigINI`)
- AppConfig/JSON (`ToolchainAppConfigJSON`)
- AppConfig/Env — env files with KEY=value lines (`ToolchainAppConfigEnv`)
- AppConfig/Text — plain text files stored as arrays of line objects (`ToolchainAppConfigText`)
- ConfigHub/YAML — internal ConfigHub YAML format (`ToolchainConfigHubYAML`)

### NativeToYAML / YAMLToNative conversion

All configuration formats implement the `configkit.ConfigConverter` interface:

```go
type ConfigConverter interface {
    NativeToYAML(data []byte) ([]byte, error)
    YAMLToNative(yamlData []byte) ([]byte, error)
    DataType() api.DataType
}
```

`NativeToYAML` converts from the native format to YAML so that the `yamlkit` and `gaby` libraries can traverse and manipulate the configuration data, and so that a set of common / standard functions can be implemented generically for all formats. `YAMLToNative` converts back. These functions are here:

https://github.com/confighub/sdk/tree/main/function-impl/generic

For non-YAML formats (TOML, INI, Properties, Env, JSON, HCL), `NativeToYAML` parses the native format and produces YAML. For YAML-native formats (AppConfig/YAML, ConfigHub/YAML, Kubernetes/YAML), the data is already YAML, and `NativeToYAML` returns it as it is (see the comments below).

A converter that can read its native form as documents without producing YAML text implements `configkit.NativeParser` as well, and is read that way by the function handler and by `configkit.ParseNative`, which every reader of a Unit's data in its own toolchain uses. A Unit passed as OtherData to a function of another toolchain is still sent converted to YAML text, which that function's handler parses. JSON's does: `ParseNative` gives the nodes `NativeToYAML` would have rendered, without rendering them as YAML text and parsing that, which for a large JSON document is most of what reading it costs. Its strings are left without a style, so rendering quotes those YAML would read as another type, as `NativeToYAML`'s rendering does.

### Comment preservation

Comments are preserved across a function's changes. Functions are given them as YAML comments, on the nodes: YAML's where the parser puts them, and the other formats' where their converters put them. A comment is named by a `$comment$` path, which mutations, patches and blame use, and which the query form, and JSON, which has no comments, hold as special `$comment$` map keys.

#### Comment key syntax

A comment key is a sibling map entry beside the data key it is associated with. The key format is `$comment$TYPE$TARGET` where:

- `TYPE` is `head` (comment lines above), `line` (inline comment on same line), or `foot` (comment lines below)
- `TARGET` is the name of the data key the comment is attached to (empty for the containing object/document itself)

For example, given this TOML:

```toml
# Database settings
[database]
host = "localhost"  # primary host
port = 5432
```

The YAML intermediate representation contains:

```yaml
$comment$head$database: Database settings
database:
  $comment$line$host: primary host
  host: localhost
  port: 5432
```

The `$comment$` prefix is defined in `yamlkit.CommentKeyPrefix`. Utility functions for building, parsing, and manipulating comment keys are in `public/core/configkit/yamlkit/comments.go`.

#### How each format handles comments

**Non-YAML formats** (TOML, INI, Properties, Env): `NativeToYAML` extracts comments from the raw source (using format-specific parsers), strips them from parsed values where necessary (e.g., inline comments in Env and Properties files), and merges them into the data structure as `$comment$` keys, which it then turns into the YAML comments they name (`gaby.YamlDoc.InjectCommentsFromKeys()`), so functions see the comments as they would in YAML. A file of comments alone keeps them as keys: as comments, they would leave an empty document, which is no document, and a function could not add a value to it. `YAMLToNative` turns the comments back into `$comment$` keys (`gaby.YamlDoc.ExtractCommentsToQueryKeys()`, which also gives a sequence element's own comments, and the document's foot comment, a key), encodes the clean data in the native format, and then post-processes the output to re-insert comments at the correct positions with matching indentation. A `$comment$` key it is given, as a value recorded before the comments were given as YAML comments may hold, is written as the comment it names too. The format-specific comment logic lives in `comments.go` files within each configkit package (e.g., `public/configkit/tomlkit/comments.go`).

**YAML-native formats** (AppConfig/YAML, ConfigHub/YAML, Kubernetes/YAML): `NativeToYAML` returns the data as it is, and functions read comments where the parser puts them, on `yaml.Node` objects as `HeadComment`, `LineComment`, and `FootComment` fields (via the kyaml library). A comment's path still names it as a comment key would, and reads and writes the node: a mapping entry's comments are `<parent>.$comment$TYPE$KEY`, and a sequence element's own comments, which have no key to sit beside, are `<element>.$comment$TYPE$`. `gaby.YamlDoc.ChildrenWithComments` lists a mapping's node comments as the comment keys that name them, so documents of either form are compared alike. The comment lines above a document's leading `---` are the document's own comment, kept beside the document (`gaby.YamlDoc.GetDocComment`) and named `$comment$head$` at its root. A comment after all of a document's content, set apart from its last entry by a blank line, is the document's foot comment, named `$comment$foot$` at its root; one right after the last entry is that entry's foot comment. `YAMLToNative` turns any `$comment$` keys it is given, as values recorded when YAML was converted to keys may hold, into node comments (`gaby.YamlDoc.InjectCommentsFromKeys()`).

The query form of a document, the JSON that `where` filters search, holds comments as `$comment$` keys whatever the format: `gaby.YamlDoc.ExtractCommentsToQueryKeys()` converts YAML's node comments to keys, including an element mapping's own comments, as `$comment$TYPE$` keys inside it.

#### Impact on functions

Functions that read comments use `gaby.YamlDoc.GetCommentKeys(path)` to read the comments of a given data path, from `$comment$` sibling keys or from the nodes. Functions that write comments use `gaby.YamlDoc.SetCommentKey(path, type, text)`, which writes a comment key where the document holds one and the node comment otherwise. `delete-path` automatically deletes a data path's comments (via `gaby.YamlDoc.DeleteCommentKeysForPath`).

Schema validation functions (`vet-jsonschema`, `vet-schemas`) strip `$comment$` keys before validation using `gaby.YamlDoc.MarshalJSONWithoutCommentKeys()` or `gaby.YamlDoc.BytesWithoutCommentKeys()`, so that comment keys don't cause spurious validation failures.

The `$comment$` key syntax is allowed in the path regex (`pathMapSegmentRegexpString` in `public/core/function/api/query.go`), which permits `$` as a start character and `:` as a continuation character.

### ResourceProvider and registration

Converters are registered with a `ResourceProvider`, which may be implemented using the same receiver type, as done for Kubernetes:

```
	generic.RegisterStandardFunctions(fh, k8skit.K8sResourceProvider, k8skit.K8sResourceProvider)
```

The `ResourceProvider` interface is used to interact with configuration element metadata, such as resource categories, types, and names. The `ResourceCategory` identifies what kind of configuration element it is. Kubernetes only contains elements of category `api.ResourceCategoryResource`. Java Properties only contains elements of category `api.ResourceCategoryAppConfig`.
