// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"log/slog"

	"github.com/cockroachdb/errors"
	"github.com/google/cel-go/cel"
	"github.com/labstack/echo/v4"

	"github.com/confighub/sdk/core/configkit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/third_party/gaby"
	"github.com/confighub/sdk/core/workerapi"
)

// ToolchainProvider combines the ConfigConverter and ResourceProvider interfaces.
// All built-in resource providers (k8skit, cubkit, etc.) implement both.
type ToolchainProvider interface {
	configkit.ConfigConverter
	yamlkit.ResourceProvider
	GetToolchainType() workerapi.ToolchainType
}

// FunctionRegistry defines the interface for registering functions.
// This allows decoupling internal packages from the concrete FunctionHandler implementation.
type FunctionRegistry interface {
	RegisterFunction(functionName string, registration *FunctionRegistration) error
	GetHandlerImplementation(functionName string) FunctionImplementation
	GetPathRegistry() api.AttributeNameToResourceTypeToPathToVisitorInfoType
	GetAttributes() []api.AttributeName
	GetConverter() configkit.ConfigConverter
	GetResourceProvider() yamlkit.ResourceProvider
}

type FunctionHandler struct {
	functionMap      map[string]*FunctionRegistration
	converter        configkit.ConfigConverter
	resourceProvider yamlkit.ResourceProvider
}

// Ensure FunctionHandler implements FunctionRegistry
var _ FunctionRegistry = (*FunctionHandler)(nil)

// NewFunctionHandler creates a new FunctionHandler with the given provider.
// The provider supplies the converter and resource provider, and the
// compute-mutations function is automatically registered.
func NewFunctionHandler(provider ToolchainProvider) *FunctionHandler {
	fh := &FunctionHandler{}
	fh.functionMap = make(map[string]*FunctionRegistration)
	fh.converter = provider
	fh.resourceProvider = provider
	fh.registerComputeMutations()
	return fh
}

func (fh *FunctionHandler) GetHandlerImplementation(functionName string) FunctionImplementation {
	registration, ok := fh.functionMap[functionName]
	if !ok {
		return nil
	}
	return registration.Function
}

func (fh *FunctionHandler) GetConverter() configkit.ConfigConverter {
	return fh.converter
}

func (fh *FunctionHandler) GetResourceProvider() yamlkit.ResourceProvider {
	return fh.resourceProvider
}

func (fh *FunctionHandler) Invoke(c echo.Context) error {
	var functionInvocation api.FunctionInvocationRequest
	err := c.Bind(&functionInvocation)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest,
			errors.Wrap(err, "bad function invocation request"))
	}

	resp, err := fh.InvokeCore(c.Request().Context(), &functionInvocation)
	if err != nil {
		return echo.NewHTTPError(http.StatusBadRequest,
			errors.Wrap(err, "functions couldn't execute on provided data"))
	}

	return c.JSON(http.StatusOK, resp) //nolint:wrapcheck // basic return
}

func (fh *FunctionHandler) InvokeCore(ctx context.Context, functionInvocation *api.FunctionInvocationRequest) (*api.FunctionInvocationResponse, error) {
	functionContext := functionInvocation.FunctionContext
	logger := loggerFrom(ctx)

	// If functionContext.PreviousDataHash is set, it may not match the current ConfigData because
	// the data could have been modified by prior function executions, so don't overwrite it.
	if functionContext.PreviousDataHash == "" {
		functionContext.PreviousDataHash = api.HashConfigDataSHA256(functionInvocation.ConfigData)
	}

	// serializedData is the data functions are given, as text that parse reads. YAML is the data as
	// sent, and functions read its comments on the nodes. A converter that reads its native form
	// directly, as JSON's does, is given the data as sent too, which saves rendering it as YAML and
	// parsing that. The others' data is converted to YAML. After a change it is the text render
	// rendered the documents to: the native form, for a converter that reads it directly and
	// renders documents in it directly too, and otherwise YAML.
	var serializedData []byte
	parse := gaby.ParseAll
	render := func(docs gaby.Container) ([]byte, error) { return docs.Bytes(), nil }
	renderedParse := gaby.ParseAll
	// native is whether serializedData is in the native form after a change as well as before it,
	// so that it is what the caller is sent without converting it.
	native := false
	// rendering is serializedData's documents rendered, once it is known. Text a mutating function's
	// documents were rendered to is its own rendering; the data as sent need not be, since text
	// that renders differently from how it is written -- another indentation, plain text that
	// rendering quotes, JSON -- reads as the same documents.
	var rendering []byte
	// parsedData is serializedData parsed, as each function is given it. It is parsed when the
	// first function needs it and then reused: a function that does not mutate is given a copy,
	// which costs a fraction of a parse, so the next function finds the documents as they were.
	// The last function, and every mutating one, is given the documents themselves, after which
	// they are stale and are parsed again from serializedData if anything needs them, unless a
	// mutating function changed nothing and the copy made before it is used instead. Every
	// function therefore sees exactly what parsing serializedData before it would give: the same
	// documents, node styles included, which a copy preserves and parsing them in some other way
	// would not.
	var parsedData gaby.Container
	stale := true
	if parser, ok := fh.GetConverter().(configkit.NativeParser); ok {
		serializedData = []byte(functionInvocation.ConfigData)
		parse = parser.ParseNative
		if treeConverter, ok := fh.GetConverter().(configkit.TreeConverter); ok {
			render = treeConverter.TreeToNative
			renderedParse = parser.ParseNative
			native = true
		}
		// Read now, so that data that does not read is reported as converting it was.
		var err error
		parsedData, err = parse(serializedData)
		if err != nil {
			return nil, err
		}
		stale = false
	} else {
		var err error
		serializedData, err = fh.GetConverter().NativeToYAML([]byte(functionInvocation.ConfigData))
		if err != nil {
			return nil, err
		}
	}

	// Parse and validate the request-level WhereResource filter. Per-invocation
	// WhereResource is parsed lazily inside the loop and AND-combined with
	// these expressions to form each function's FunctionOptions. Parsed
	// per-invocation expressions are cached by string so repeated values do
	// not pay the parse cost more than once per request.
	requestWhereExpressions, err := api.ParseAndValidateWhereResource(functionInvocation.WhereResource)
	if err != nil {
		return nil, err
	}
	requestFunctionOptions := api.NewFunctionOptions()
	requestFunctionOptions.WhereResourceExpressions = requestWhereExpressions
	invocationWhereCache := map[string][]*api.VisitorRelationalExpression{}

	// Pre-scan: verify functions exist and check if any need OtherData
	needsOtherData := false
	for _, invocation := range functionInvocation.FunctionInvocations {
		f, existed := fh.functionMap[invocation.FunctionName]
		if existed && (len(f.OtherDataExpected) > 0 || f.OtherDataAnyKey) {
			needsOtherData = true
			break
		}
	}

	// Parse OtherData once before the loop if any function needs it
	var parsedOtherData map[api.OtherDataSource]gaby.Container
	if needsOtherData && len(functionInvocation.OtherData) > 0 {
		parsedOtherData = make(map[api.OtherDataSource]gaby.Container, len(functionInvocation.OtherData))
		for source, data := range functionInvocation.OtherData {
			// Data from a Unit of another toolchain has been converted to YAML by the sender,
			// since this handler can read only its own toolchain's.
			if _, converted := functionInvocation.OtherDataToolchainTypes[source]; converted {
				parsed, err := gaby.ParseAll([]byte(data))
				if err != nil {
					return nil, errors.Wrapf(err, "failed to parse OtherData[%s]", source)
				}
				parsedOtherData[source] = parsed
				continue
			}
			parsed, err := configkit.ParseNative(fh.GetConverter(), []byte(data))
			if err != nil {
				return nil, errors.Wrapf(err, "failed to read OtherData[%s]", source)
			}
			parsedOtherData[source] = parsed
		}
	}

	// Errors below are not wrapped here. They need to be wrapped at origin, if necessary.
	// The reason is so that we can return detailed error messages.
	success := true
	numFilters := functionInvocation.NumFilters
	messages := []string{}
	hasMutations := false
	mutations := []api.ResourceMutation{}
	mutators := []int{}
	outputs := make(map[api.OutputType]any)
	var invocationOutputs []map[api.OutputType]any
	if functionInvocation.OutputsPerInvocation {
		invocationOutputs = make([]map[api.OutputType]any, len(functionInvocation.FunctionInvocations))
	}
	for functionIndex, invocation := range functionInvocation.FunctionInvocations {
		f, existed := fh.functionMap[invocation.FunctionName]
		if !existed {
			invocationInfo := fmt.Sprintf("invoke %s: function does not exist", invocation.FunctionName)
			logger.Info(invocationInfo)
			messages = append(messages, invocationInfo)
			success = false
			if functionInvocation.StopOnError {
				break
			}
			continue
		}

		// A reducer reads the rows of a group, which only a reduce passes, and a function that reads
		// configuration data has none to read in a reduce.
		if f.TakesRows() != (len(functionInvocation.Rows) > 0) {
			invocationInfo := fmt.Sprintf("invoke %s: ", invocation.FunctionName)
			if f.TakesRows() {
				invocationInfo += "the function reduces the rows of a group, so it can only be invoked as a reducer"
			} else {
				invocationInfo += "the function reads configuration data, so it cannot be invoked as a reducer"
			}
			logger.Info(invocationInfo)
			messages = append(messages, invocationInfo)
			success = false
			if functionInvocation.StopOnError {
				break
			}
			continue
		}

		// A filter is any function returning a ValidationResult, validating or not: where-filter
		// answers whether the data matches, which is not a judgment of it.
		isFilter := numFilters > 0 && f.OutputInfo != nil && f.OutputInfo.OutputType == api.OutputTypeValidationResult
		if isFilter {
			numFilters--
		}

		invocationInfo := fmt.Sprintf("invoke %s", invocation.FunctionName)
		if logger.Enabled(ctx, slog.LevelDebug) {
			// TODO: Decide whether sensitive Arguments should be supported
			for _, arg := range invocation.Arguments {
				// Note: Values can be quite large, such as for compute-mutations and patch-mutations
				valueStr := fmt.Sprintf(" %v", arg.Value)
				const maxValueLogLength = 1024
				if len(valueStr) > maxValueLogLength {
					// Truncate. This will break parsing of JSON or YAML, but it seems better than just a digest or length.
					valueStr = valueStr[:maxValueLogLength] + "..."
				}
				invocationInfo += valueStr
			}
		}

		// Validation names positional arguments and converts their values in place, and the
		// Arguments backing array belongs to the caller. An in-process caller may hand the same
		// list to many concurrent invocations -- the server's where_data search does, one per
		// Unit -- so writing into it would be those goroutines writing the same memory.
		invocation.Arguments = slices.Clone(invocation.Arguments)
		arguments, validationErr := ValidateAndBuildArguments(fh.GetResourceProvider(), &functionInvocation.FunctionContext, &invocation, &f.FunctionSignature)
		if validationErr != nil {
			invocationInfo += ": " + validationErr.Error()
			logger.Info(invocationInfo)
			messages = append(messages, validationErr.Error())
			success = false
			if functionInvocation.StopOnError {
				break
			} else {
				continue
			}
		}

		var newParsedData gaby.Container
		var functionOutput any
		var err error
		if stale {
			parsedData, err = parse(serializedData)
			if err != nil {
				return nil, errors.Wrap(err, "configuration data parsing error")
			}
			stale = false
		}
		functionData := parsedData
		isLast := functionIndex == len(functionInvocation.FunctionInvocations)-1
		if !f.Mutating && !isLast {
			functionData = parsedData.DeepCopy()
		}
		// Combine request-level + per-invocation WhereResource (AND).
		// Empty per-invocation falls through to the request-level expressions
		// directly without a slice allocation. Each function gets its own options, since
		// some set fields on them (the needs/provides getters set IncludeDetails), which
		// would otherwise carry over to the functions after them.
		requestOptionsCopy := *requestFunctionOptions
		invocationFunctionOptions := &requestOptionsCopy
		if invocation.WhereResource != "" {
			invocationExpressions, cached := invocationWhereCache[invocation.WhereResource]
			if !cached {
				var parseErr error
				invocationExpressions, parseErr = api.ParseAndValidateWhereResource(invocation.WhereResource)
				if parseErr != nil {
					invocationInfo += ": " + parseErr.Error()
					logger.Info(invocationInfo)
					messages = append(messages, parseErr.Error())
					success = false
					if functionInvocation.StopOnError {
						break
					}
					continue
				}
				invocationWhereCache[invocation.WhereResource] = invocationExpressions
			}
			combined := make([]*api.VisitorRelationalExpression, 0, len(requestWhereExpressions)+len(invocationExpressions))
			combined = append(combined, requestWhereExpressions...)
			combined = append(combined, invocationExpressions...)
			invocationFunctionOptions = api.NewFunctionOptions()
			invocationFunctionOptions.WhereResourceExpressions = combined
		}

		inputDocuments := len(functionData)
		if f.Mutating || isLast {
			// It is given the documents themselves and may change them.
			stale = true
		}
		// A mutating function's changes are computed against the documents it was given, which
		// a copy keeps for a fraction of the cost of parsing them again.
		var previousData gaby.Container
		if f.Mutating {
			previousData = functionData.DeepCopy()
		}
		newParsedData, functionOutput, err = f.Function(FunctionImplementationArguments{
			FunctionContext:  &functionContext,
			Options:          invocationFunctionOptions,
			ParsedData:       functionData,
			ParsedOtherData:  parsedOtherData,
			OtherDataOrigins: functionInvocation.OtherDataOrigins,
			Arguments:        arguments,
			Rows:             functionInvocation.Rows,
			GroupKey:         functionInvocation.GroupKey,
		})
		if err == nil && f.Mutating && len(newParsedData) > 1 && len(newParsedData) > inputDocuments &&
			!workerapi.ToolchainHoldsSeveralDocuments(fh.resourceProvider.GetToolchainType()) {
			// A Unit of this toolchain holds one document, so such a result fails the function and
			// the documents it was given are kept: converted back, the others would be lost. Data
			// that holds several already is left to functions that add none.
			err = fmt.Errorf("the result has %d documents, but %s data holds one",
				len(newParsedData), fh.resourceProvider.GetToolchainType())
			newParsedData = previousData
		}
		if err == nil && isFilter {
			validationResult, ok := functionOutput.(api.ValidationResult)
			if !ok {
				err = errors.New("filter functions must return type ValidationResult")
			} else if !validationResult.Passed {
				invocationInfo += ": " + "did not pass"
				logger.Info(invocationInfo)
				break
			}
		}
		if err != nil {
			invocationInfo += ": " + err.Error()
			logger.Info(invocationInfo)
			messages = append(messages, err.Error())
			success = false
			if functionInvocation.StopOnError {
				break
			}
		} else {
			invocationInfo += ": succeeded"
			logger.Info(invocationInfo)
		}

		// Data with no documents, such as a Unit that is only comments, renders as nothing.
		// Rendering it would delete the comments when the function found nothing to change.
		if f.Mutating && !(inputDocuments == 0 && len(newParsedData) == 0) && previousData.Same(newParsedData) {
			// Documents the same as before in every field rendering reads render the same text,
			// so nothing changed, and neither side has to be rendered to tell. The copy kept
			// before the function is then what the next function is given, without parsing again.
			parsedData = previousData
			stale = false
		} else if f.Mutating && !(inputDocuments == 0 && len(newParsedData) == 0) {
			newSerializedData, err := render(newParsedData)
			if err != nil {
				return nil, err
			}
			changed := !bytes.Equal(serializedData, newSerializedData)
			if changed && !bytes.Equal(serializedData, rendering) {
				// Text that is not its own rendering differs from any rendering, so the documents
				// are compared by their renderings, the previous one rendered once.
				if rendering == nil {
					if rendering, err = render(previousData); err != nil {
						return nil, err
					}
				}
				changed = !bytes.Equal(rendering, newSerializedData)
			}
			if changed {
				// Mutations see all resources, whatever the function was limited to.
				newMutations, err := yamlkit.ComputeMutations(previousData, newParsedData, int64(functionIndex), fh.resourceProvider)
				if err != nil {
					// TODO: It would be helpful to return the current configuration.
					return nil, errors.Wrap(err, "unable to compute mutations")
				}
				var hasNewMutations bool
				mutations, hasNewMutations = yamlkit.AddMutations(fh.resourceProvider, mutations, newMutations)
				hasMutations = hasMutations || hasNewMutations
				mutators = append(mutators, functionIndex)
				serializedData = newSerializedData
				parse = renderedParse
				rendering = newSerializedData
			}
		}

		if functionOutput != nil && f.OutputInfo != nil && invocationOutputs != nil {
			// Combined on its own, so its entries are labeled as they would be in outputs.
			invocationOutputs[functionIndex], messages = api.CombineOutputs(
				f.FunctionName,
				functionContext.InstanceString(),
				f.OutputInfo.OutputType,
				make(map[api.OutputType]any, 1),
				functionOutput,
				functionIndex,
				messages,
			)
		} else if functionOutput != nil && f.OutputInfo != nil {
			outputs, messages = api.CombineOutputs(
				f.FunctionName,
				functionContext.InstanceString(),
				f.OutputInfo.OutputType,
				outputs,
				functionOutput,
				functionIndex,
				messages,
			)
		}
	}

	var resp api.FunctionInvocationResponse
	resp.OrganizationID = functionInvocation.FunctionContext.OrganizationID
	resp.SpaceID = functionInvocation.FunctionContext.SpaceID
	resp.SpaceSlug = functionInvocation.FunctionContext.SpaceSlug
	resp.UnitID = functionInvocation.FunctionContext.UnitID
	resp.UnitSlug = functionInvocation.FunctionContext.UnitSlug
	resp.RevisionID = functionInvocation.FunctionContext.RevisionID
	resp.TargetID = functionInvocation.FunctionContext.TargetID

	// Convert back to the original format only when a function actually changed the
	// document. mutators is appended to exactly when a mutating function produced YAML
	// differing from what it was given, so an empty mutators covers both the invocation
	// that could not have changed the data -- a filter, a getter, a validator -- and the
	// mutating one that found nothing to do. Those are the same answer to the caller:
	// what you sent is current. Saying so with the hash costs a SHA256 rather than a
	// re-serialization of the whole document, which for a large CRD is the expensive half.
	sentHash := api.HashConfigDataSHA256(functionInvocation.ConfigData)
	if len(mutators) == 0 {
		resp.DataHash = sentHash
	} else {
		// The text the last change was rendered to, converted unless it is in the native form.
		nativeData := serializedData
		if !native {
			var err error
			nativeData, err = fh.GetConverter().YAMLToNative(serializedData)
			// TODO: Handle this better
			if err != nil {
				return nil, err
			}
		}
		resp.DataHash = api.HashConfigDataSHA256(string(nativeData))
		// A mutation that lands on the bytes already there -- a fleet-wide set-replicas
		// where most Units hold the value -- is still nothing for the caller to carry.
		if resp.DataHash != sentHash {
			resp.ConfigData = string(nativeData)
		}
	}

	var encodedOutputs map[api.OutputType][]byte
	encodedOutputs, messages = encodeOutputs(outputs, messages)
	resp.Outputs = encodedOutputs
	if invocationOutputs != nil {
		resp.InvocationOutputs = make([]map[api.OutputType][]byte, len(invocationOutputs))
		for i, invocationOutput := range invocationOutputs {
			if invocationOutput != nil {
				resp.InvocationOutputs[i], messages = encodeOutputs(invocationOutput, messages)
			}
		}
	}
	resp.Success = success
	resp.HasNewMutations = hasMutations
	resp.Mutations = mutations
	resp.Mutators = mutators
	resp.ErrorMessages = messages
	return &resp, nil
}

func encodeOutputs(outputs map[api.OutputType]any, messages []string) (map[api.OutputType][]byte, []string) {
	encodedOutputs := make(map[api.OutputType][]byte)
	for outputType, output := range outputs {
		if output != nil {
			encodedOutput, err := json.Marshal(output)
			if err != nil {
				messages = append(messages, fmt.Sprintf("failed to encode output for type %s: %v", outputType, err))
			} else {
				encodedOutputs[outputType] = encodedOutput
			}
		}
	}
	return encodedOutputs, messages
}

func validateIntArg(i int, constraints api.ValueConstraints) bool {
	if constraints.Min != nil {
		if i < *constraints.Min {
			return false
		}
	}
	if constraints.Max != nil {
		if i > *constraints.Max {
			return false
		}
	}
	return true
}

func intConstraintString(constraints api.ValueConstraints) string {
	var min, max string
	if constraints.Min != nil {
		min = fmt.Sprintf("%d", *constraints.Min)
	}
	if constraints.Max != nil {
		max = fmt.Sprintf("%d", *constraints.Max)
	}
	return fmt.Sprintf("[%s,%s]", min, max)
}

// templateScope is the dual-injection scope for argument-value templates: the
// per-Unit FunctionContext (promoted fields, e.g. {{.UnitSlug}}) plus a
// caller-supplied params map ({{.Params.name}}). Mirrors the scope used for
// TransformPaths links in internal/views/transform_paths.go.
type templateScope struct {
	*api.FunctionContext
	Params map[string]any
}

// Rendered with text/template, not html/template: the output is an argument value that
// becomes configuration data, never markup. html/template would contextually escape it,
// turning a quote in a parameter value into &#34; and silently corrupting the resulting
// configuration. TransformPaths link templates render the same kind of value with
// text/template for the same reason.
func evaluateTemplate(resourceProvider yamlkit.ResourceProvider, functionContext *api.FunctionContext, params map[string]any, valueTemplate string) (string, error) {
	f := template.FuncMap{}
	if resourceProvider != nil {
		f["normalizeName"] = resourceProvider.NormalizeName
	}
	f["toUpper"] = strings.ToUpper
	f["toLower"] = strings.ToLower
	f["toUpper"] = strings.ToUpper
	f["trimSpace"] = strings.TrimSpace
	f["trimSuffix"] = strings.TrimSuffix
	f["trimPrefix"] = strings.TrimPrefix
	// missingkey=error makes a referenced-but-unsupplied parameter (.Params.x)
	// a hard error rather than rendering "<no value>". FunctionContext fields are
	// struct fields and are unaffected.
	tmpl, err := template.New("value").Option("missingkey=error").Funcs(f).Parse(valueTemplate)
	if err != nil {
		return "", errors.Wrap(err, fmt.Sprintf("couldn't parse template %s", valueTemplate))
	}
	var out bytes.Buffer
	err = tmpl.Execute(&out, templateScope{FunctionContext: functionContext, Params: params})
	if err != nil {
		return "", errors.Wrap(err, fmt.Sprintf("couldn't evaluate template %s", valueTemplate))
	}
	return out.String(), nil
}

// TODO: Add built-in functions, as with templates
func evaluateCEL(resourceProvider yamlkit.ResourceProvider, functionContext *api.FunctionContext, params map[string]any, valueExpression string) (string, error) {
	env, err := cel.NewEnv(
		cel.Variable("functionContext", cel.DynType),
		cel.Variable("params", cel.DynType),
	)
	if err != nil {
		return "", errors.Wrap(err, "failed to create CEL environment")
	}
	expr, issues := env.Compile(valueExpression)
	if issues != nil {
		return "", fmt.Errorf("failed to compile expression %s: %v", valueExpression, issues)
	}
	if !expr.OutputType().IsExactType(cel.StringType) {
		return "", fmt.Errorf("expression %s does not evaluate to a string", valueExpression)
	}
	program, err := env.Program(expr)
	if err != nil {
		return "", errors.Wrap(err, fmt.Sprintf("failed to create program for expression %s", valueExpression))
	}
	functionContextData, err := json.Marshal(functionContext)
	if err != nil {
		return "", errors.Wrap(err, "failed to marshal function context")
	}
	var functionContextMap map[string]any
	err = json.Unmarshal(functionContextData, &functionContextMap)
	if err != nil {
		return "", errors.Wrap(err, "failed to unmarshal function context")
	}
	obj := map[string]any{
		"functionContext": functionContextMap,
		"params":          params,
	}
	val, _, err := program.Eval(obj)
	if err != nil {
		return "", errors.Wrap(err, fmt.Sprintf("failed to evaluate program for expression %s", valueExpression))
	}
	nativeVal := val.Value()
	stringVal, ok := nativeVal.(string)
	if !ok {
		return "", fmt.Errorf("failed to convert result of expression %v to string", val.Value())
	}
	return stringVal, nil
}

// ValidateAndBuildArguments validates function arguments and builds an in-order argument list.
// It returns the validated arguments or an error if validation fails.
//
// It rewrites invocation.Arguments in place, naming positional arguments and replacing each value
// with its evaluated and converted form, so the caller must own that slice's backing array.
func ValidateAndBuildArguments(resourceProvider yamlkit.ResourceProvider, functionContext *api.FunctionContext, invocation *api.FunctionInvocation, f *api.FunctionSignature) ([]api.FunctionArgument, error) {
	nargs := len(invocation.Arguments)
	if nargs < f.RequiredParameters {
		usage := fmt.Sprintf("insufficient arguments: got %d, expected %d:", nargs, f.RequiredParameters)
		for _, arg := range f.Parameters {
			usage += fmt.Sprintf(" %s (reqd: %v),", arg.ParameterName, arg.Required)
		}
		return nil, errors.New(usage)
	}

	varargsParameterName := ""
	if f.VarArgs {
		varargsParameterName = f.Parameters[len(f.Parameters)-1].ParameterName
	} else {
		if nargs > len(f.Parameters) {
			usage := fmt.Sprintf("too many arguments: got %d, expected %d:", nargs, len(f.Parameters))
			for _, arg := range f.Parameters {
				usage += fmt.Sprintf(" %s (reqd: %v),", arg.ParameterName, arg.Required)
			}
			return nil, errors.New(usage)
		}
	}

	parameterMap := map[string]int{}
	for i, parameter := range f.Parameters {
		parameterMap[parameter.ParameterName] = i
	}

	isInOrder := true
	mustBeInOrder := false
	argumentMap := map[string]int{}
	for i, arg := range invocation.Arguments {
		parameterIndex := i
		if f.VarArgs && parameterIndex >= len(f.Parameters) {
			parameterIndex = len(f.Parameters) - 1
		}
		// A suffix tells apart the repeated arguments of a variadic parameter where they are
		// stored; the function is given the parameter's own name.
		argumentName := api.ArgumentParameterName(arg.ParameterName)
		invocation.Arguments[i].ParameterName = argumentName
		if argumentName == "" {
			mustBeInOrder = true
			if isInOrder {
				parameterName := f.Parameters[parameterIndex].ParameterName
				_, present := argumentMap[parameterName]
				if present {
					if !f.VarArgs || parameterName != varargsParameterName {
						return nil, fmt.Errorf("argument %s is not a varargs parameter of function %s", parameterName, invocation.FunctionName)
					}
				} else {
					argumentName = parameterName
					invocation.Arguments[i].ParameterName = parameterName
					argumentMap[parameterName] = i
				}
			}
		} else {
			var ok bool
			parameterIndex, ok = parameterMap[argumentName]
			if !ok {
				return nil, fmt.Errorf("argument %s is not a valid parameter of function %s", arg.ParameterName, invocation.FunctionName)
			}
			if parameterIndex != i && (!f.VarArgs || i != len(f.Parameters)-1) {
				isInOrder = false
			}

			_, present := argumentMap[argumentName]
			if present {
				if f.VarArgs {
					if argumentName != varargsParameterName {
						return nil, fmt.Errorf("argument %s appears multiple times but is not the last argument of function %s", argumentName, invocation.FunctionName)
					}
				} else {
					return nil, fmt.Errorf("argument %s appears multiple times but function %s is not varargs", argumentName, invocation.FunctionName)
				}
			} else {
				argumentMap[argumentName] = i
			}
		}

		parameter := f.Parameters[parameterIndex]
		switch v := arg.Value.(type) {
		case string:
			if arg.Evaluator != "" {
				switch arg.Evaluator {
				case "template":
					renderedValue, err := evaluateTemplate(resourceProvider, functionContext, invocation.Params, v)
					if err != nil {
						return nil, errors.Wrap(err, fmt.Sprintf("cannot evaluate template for parameter %s", parameter.ParameterName))
					}
					v = renderedValue
				case "cel":
					renderedValue, err := evaluateCEL(resourceProvider, functionContext, invocation.Params, v)
					if err != nil {
						return nil, errors.Wrap(err, fmt.Sprintf("cannot evaluate CEL for parameter %s", parameter.ParameterName))
					}
					v = renderedValue
				default:
					return nil, errors.New("unsupported Evaluator " + arg.Evaluator)
				}
			}
			switch parameter.DataType {
			case api.DataTypeInt:
				converted, err := api.ConvertStringToDataType(v, api.DataTypeInt)
				if err != nil {
					return nil, fmt.Errorf("argument %s: %w", argumentName, err)
				}
				intVal := converted.(int)
				invocation.Arguments[i].Value = intVal
				if !validateIntArg(intVal, parameter.ValueConstraints) {
					return nil, fmt.Errorf("argument %s value %d is out of range %s", argumentName, intVal, intConstraintString(parameter.ValueConstraints))
				}
			case api.DataTypeBool:
				converted, err := api.ConvertStringToDataType(v, api.DataTypeBool)
				if err != nil {
					return nil, fmt.Errorf("argument %s: %w", argumentName, err)
				}
				invocation.Arguments[i].Value = converted.(bool)
			default:
				if !api.DataTypeIsSerializedAsString(parameter.DataType) {
					return nil, fmt.Errorf("argument %s data type %s is not of a string type", argumentName, parameter.DataType)
				} else {
					if parameter.ValueConstraints.Regexp != "" {
						r, err := regexp.Compile(parameter.ValueConstraints.Regexp)
						if err != nil {
							return nil, fmt.Errorf("validation regexp %s for argument %s is invalid", parameter.ValueConstraints.Regexp, argumentName)
						} else if !r.MatchString(v) {
							return nil, fmt.Errorf("value %s for argument %s failed to match %s", v, argumentName, parameter.ValueConstraints.Regexp)
						}
					} else if parameter.DataType == api.DataTypeEnum && len(parameter.ValueConstraints.EnumValues) > 0 {
						validValue := false
						for _, enumValue := range parameter.ValueConstraints.EnumValues {
							if v == enumValue {
								validValue = true
								break
							}
						}
						if !validValue {
							return nil, fmt.Errorf("value %s for argument %s is not in enum values %v", v, argumentName, parameter.ValueConstraints.EnumValues)
						}
					}
				}
				invocation.Arguments[i].Value = v
			}
		case float64:
			if parameter.DataType != api.DataTypeInt {
				return nil, fmt.Errorf("argument %s data type %s is not of type %s", argumentName, parameter.DataType, api.DataTypeInt)
			}
			invocation.Arguments[i].Value = int(v)
			if !validateIntArg(int(v), parameter.ValueConstraints) {
				return nil, fmt.Errorf("argument %s value %d is out of range %s", argumentName, int(v), intConstraintString(parameter.ValueConstraints))
			}
		case int:
			if parameter.DataType != api.DataTypeInt {
				return nil, fmt.Errorf("argument %s data type %s is not of type %s", argumentName, parameter.DataType, api.DataTypeInt)
			} else if !validateIntArg(v, parameter.ValueConstraints) {
				return nil, fmt.Errorf("argument %s value %d is out of range %s", argumentName, v, intConstraintString(parameter.ValueConstraints))
			}
		case bool:
			if parameter.DataType != api.DataTypeBool {
				return nil, fmt.Errorf("argument %s data type %s is not of type %s", argumentName, parameter.DataType, api.DataTypeBool)
			}
		default:
			return nil, fmt.Errorf("argument %s type %T is not of a supported type", argumentName, v)
		}
	}

	if !isInOrder {
		if mustBeInOrder {
			return nil, fmt.Errorf("mix of out-of-order named and unnamed arguments for function %s", invocation.FunctionName)
		}

		if f.RequiredParameters != len(f.Parameters) {
			for _, parameter := range f.Parameters {
				if parameter.Required {
					_, present := argumentMap[parameter.ParameterName]
					if !present {
						return nil, fmt.Errorf("missing required parameter %s for function %s", parameter.ParameterName, invocation.FunctionName)
					}
				}
			}
		}
	}

	var arguments []api.FunctionArgument
	if isInOrder {
		arguments = invocation.Arguments
	} else {
		for _, parameter := range f.Parameters {
			i, present := argumentMap[parameter.ParameterName]
			if present {
				arguments = append(arguments, invocation.Arguments[i])
			}
		}
		if f.VarArgs && len(arguments) < nargs {
			arguments = append(arguments, invocation.Arguments[len(arguments):]...)
		}
	}

	return arguments, nil
}

func (fh *FunctionHandler) ListCore() map[string]*FunctionRegistration {
	return fh.functionMap
}

func (fh *FunctionHandler) List(c echo.Context) error {
	// TODO: pagination
	return c.JSON(http.StatusOK, fh.functionMap) //nolint:wrapcheck // basic return
}

func (fh *FunctionHandler) ListPaths(c echo.Context) error {
	// TODO: pagination
	return c.JSON(http.StatusOK, fh.resourceProvider.GetPathRegistry()) //nolint:wrapcheck // basic return
}

func (fh *FunctionHandler) RegisterFunction(functionName string, registration *FunctionRegistration) error {
	// Allow registered functions to be cleared
	if registration == nil {
		delete(fh.functionMap, functionName)
		return nil
	}

	// Register a function
	numRequired := 0
	for _, parameter := range registration.Parameters {
		if parameter.Required {
			numRequired++
		}
	}
	registration.RequiredParameters = numRequired
	_, existing := fh.functionMap[functionName]
	if existing {
		return fmt.Errorf("function %s already registered", functionName)
	}
	if registration.InputType != api.DataTypeNone && !registration.TakesRows() {
		return fmt.Errorf("function %s: InputType is empty, for configuration data, or %s, for a reducer; got %s",
			functionName, api.DataTypeAttributeValueList, registration.InputType)
	}
	for _, key := range registration.OtherDataExpected {
		if err := api.ValidateOtherDataKey(string(key)); err != nil {
			return fmt.Errorf("function %s: %w", functionName, err)
		}
	}
	// A validating function returns a ValidationResult, but a function returning one need not
	// be validating: where-filter's says whether the data matches, not whether it is valid.
	if registration.Validating && (registration.OutputInfo == nil || registration.OutputInfo.OutputType != api.OutputTypeValidationResult) {
		outputType := "none"
		if registration.OutputInfo != nil {
			outputType = string(registration.OutputInfo.OutputType)
		}
		return fmt.Errorf("function %s: output type %s not valid for validating functions", functionName, outputType)
	}
	for _, part := range registration.Include {
		if err := api.ValidateFunctionContextPart(part); err != nil {
			return fmt.Errorf("function %s: %w", functionName, err)
		}
	}
	fh.functionMap[functionName] = registration
	return nil
}

// FunctionImplementationArguments bundles all inputs to a function implementation.
type FunctionImplementationArguments struct {
	FunctionContext *api.FunctionContext
	Options         *api.FunctionOptions
	ParsedData      gaby.Container
	ParsedOtherData map[api.OtherDataSource]gaby.Container
	// OtherDataOrigins says where each document of an OtherData entry assembled from several
	// Units came from, one per document of that entry in ParsedOtherData, in order.
	OtherDataOrigins map[api.OtherDataSource][]api.OtherDataOrigin
	Arguments        []api.FunctionArgument
	// Rows and GroupKey are what a reducer reads, the rows of one group of a reduce and the
	// group's key, in place of ParsedData, which is then empty.
	Rows     api.RowList
	GroupKey string
}

type FunctionImplementation func(args FunctionImplementationArguments) (gaby.Container, any, error)

type FunctionRegistration struct {
	api.FunctionSignature
	Function     FunctionImplementation `json:"-"` // implementation
	FunctionInit func() error           `json:"-"` // optional one-time initialization
}

// GetPathRegistry returns the path registry from the resource provider.
func (fh *FunctionHandler) GetPathRegistry() api.AttributeNameToResourceTypeToPathToVisitorInfoType {
	return fh.resourceProvider.GetPathRegistry()
}

// GetAttributes returns the list of registered attribute names from the path registry.
func (fh *FunctionHandler) GetAttributes() []api.AttributeName {
	pathRegistry := fh.resourceProvider.GetPathRegistry()
	attributes := make([]api.AttributeName, 0, len(pathRegistry))
	for attrName := range pathRegistry {
		attributes = append(attributes, attrName)
	}
	return attributes
}
