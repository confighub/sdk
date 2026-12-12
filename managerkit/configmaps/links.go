// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package configmaps

import (
	"github.com/confighub/sdk/core/configkit/yamlkit"
	api "github.com/confighub/sdk/core/function/api"
)

// The Links that keep a mutable ConfigMap up to date and roll the workloads using it, which
// `cub variant upload` and `cub k8s appconfig` both create. They are described here once, in the
// API's own types, so that the two build the same Links.

// InsertUpdateType is the UpdateType of the Link that writes an AppConfig Unit's file into a data
// key of a ConfigMap, and the value of the Link guard it states on that key.
const InsertUpdateType = "Insert"

// InsertLinkSuffix ends the slug of an Insert Link, after the name a Link between the same two
// Units would be generated, so that it never takes the slug of another Link between them, such as
// the Upsert Link that rendered the ConfigMap before.
const InsertLinkSuffix = "-insert"

// DataKeyPath is the path of a ConfigMap's data key. A dot in the key is escaped, as it is in
// every path ConfigHub stores, since the dot separates the segments.
func DataKeyPath(key string) string {
	return "data." + yamlkit.EscapeDotsInPathSegment(key)
}

// InsertBinding is the one binding of an Insert Link: the AppConfig Unit's data, as its native
// text, written to the data key of the ConfigMap.
func InsertBinding(configMap api.ResourceInfo, key string) api.Binding {
	return api.Binding{
		NeededResource: api.ResourceInfo{ResourceType: configMap.ResourceType, ResourceName: configMap.ResourceName},
		NeededPath:     api.ResolvedPath(DataKeyPath(key)),
		DataType:       api.DataTypeString,
	}
}

// InsertGuards is the guard an Insert Link states on the data key it writes, and that the key
// carries, so that another writer, an upgrade from the ConfigMap Unit's upstream above all, has to
// be cleared for it before overwriting the file.
func InsertGuards() api.GuardStamp {
	return api.GuardStamp{api.GuardKeyLink: InsertUpdateType}
}

// InsertClearance is the clearance of an Insert Link: what it is cleared for besides, and its own
// guard, which its next write needs.
func InsertClearance(clearance api.Clearance) api.Clearance {
	return api.ClearanceAdmitting(clearance, api.GuardKeyLink, InsertUpdateType)
}

// HashLinkUpdateType is the UpdateType of a hash Link.
const HashLinkUpdateType = "TransformPaths"

// HashLinkSuffix ends the slug of a hash Link, after the name a Link between the same two Units
// would be generated, which the NeedsProvides Link between them has.
const HashLinkSuffix = "-hash"

// HashLinkGetter is the name the ConfigMap's hash is bound to in a hash Link's expressions.
const HashLinkGetter = "configMapHash"

// HashLinkGetterInvocation is what a hash Link runs on the ConfigMap's Unit: get-hash of its data
// and binaryData, the hash set-hash would store on it.
func HashLinkGetterInvocation() api.FunctionInvocation {
	return api.FunctionInvocation{
		FunctionName: "get-hash",
		Arguments: []api.FunctionArgument{
			{ParameterName: "path", Value: "data"},
			{ParameterName: "path", Value: "binaryData"},
		},
	}
}

// HashLinkExpression is the expression a hash Link writes to each hash annotation, evaluated with
// api.EvaluatorTemplate, with HashLinkGetter its one parameter.
const HashLinkExpression = "{{.Params." + HashLinkGetter + "}}"
