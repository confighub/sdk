// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

// Package configmaps holds what `cub variant upload` and `cub k8s appconfig` share about
// ConfigMaps: the Links that keep a mutable ConfigMap up to date and roll the workloads using it,
// and the Trigger that bounds how many immutable ConfigMaps render-configmap leaves behind.
//
// A pod template carries one annotation per mutable ConfigMap it uses,
// hash.confighub.com/<configmap> (set-configmap-hash-annotations adds them), and a hash Link from
// the workload's Unit to the ConfigMap's Unit fills it with a hash of the ConfigMap's data and
// binaryData. A mutable ConfigMap holding an AppConfig file has an Insert Link from its Unit to the
// AppConfig Unit, which writes the file into its data key. A ConfigMap rendered immutable by
// render-configmap changes its name with its content instead, and the Prune Trigger removes old
// renderings.
//
// `cub variant upload` creates the Prune Trigger in a Space that runs its own Triggers and needs
// it. A Space that selects its Triggers from a policy Space needs it installed there, where it can
// be selected by its Pack label.
package configmaps

import (
	"github.com/confighub/sdk/core/constants"
	api "github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/core/workerapi"
)

// Group is the constants.PackLabel value of this pack's Triggers, by which a Space whose Triggers
// come from a policy Space selects them.
const Group = "configmaps"

// Trigger is one of the pack's Triggers.
type Trigger struct {
	Slug          string
	Description   string
	Event         string
	ToolchainType workerapi.ToolchainType
	Function      string
	Arguments     []api.FunctionArgument
	WhereResource string
	// Guards are the guards the Trigger states on the paths it writes.
	Guards api.GuardStamp
	// Clearance is what the Trigger is cleared for: its own Guards, and the guards of the
	// writers whose paths it has to change.
	Clearance api.Clearance
}

// Labels are the labels each of the pack's Triggers carries.
func Labels() map[string]string {
	return map[string]string{constants.PackLabel: Group}
}

// Prune bounds how many immutable ConfigMaps rendered from one AppConfig Unit accumulate, since
// each change to the AppConfig Unit adds a rendering.
//
// The Upsert Link that renders a ConfigMap guards it with Link=Upsert, so that nothing else
// rewrites what it rendered. Removing an old rendering is a write to it, so Prune is cleared for
// that guard.
var Prune = Trigger{
	Slug:          "prune-configmaps",
	Description:   "Keeps the 10 newest immutable ConfigMaps rendered from each AppConfig Unit and removes the rest.",
	Event:         "Mutation",
	ToolchainType: workerapi.ToolchainKubernetesYAML,
	Function:      "prune-configmaps",
	Arguments:     []api.FunctionArgument{{ParameterName: "revision-history-limit", Value: 10}},
	WhereResource: "ConfigHub.ResourceType = 'v1/ConfigMap'",
	Clearance:     api.Clearance{{Key: api.GuardKeyLink, Operator: api.ClearanceOperatorIn, Values: []string{"Upsert"}}},
}

// Triggers are the pack's Triggers.
func Triggers() []Trigger {
	return []Trigger{Prune}
}
