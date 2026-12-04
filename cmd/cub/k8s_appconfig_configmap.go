// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"os"
	"slices"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/cubapi"
	"github.com/confighub/sdk/core/function/api"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/confighub/sdk/core/workerapi"
	"github.com/confighub/sdk/managerkit/configmaps"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

var k8sAppConfigConfigMapArgs struct {
	slug          string
	mutable       bool
	asKeyValue    bool
	namespaceUnit string
	changeSet     string
}

var k8sAppConfigConfigMapCmd = &cobra.Command{
	Use:   "configmap <appconfig-unit>",
	Short: "Create a Kubernetes/YAML unit holding a ConfigMap rendered from an AppConfig unit",
	Long: getCommandHelp(`Create a Kubernetes/YAML unit holding a ConfigMap rendered from an AppConfig unit, and keep
it rendered whenever the AppConfig unit changes, as an upload does for a ConfigMap annotated
with confighub.com/toolchain.

configmap creates, in the AppConfig unit's space:

  1. A render-configmap invocation, <unit>-render, that renders the AppConfig unit's file as
     a ConfigMap holding it under one data key, named by the file's configHub.configName or
     else by the unit's slug with the toolchain's extension. An invocation in the space that
     does the same, by its hash, is used instead, whatever its slug.
  2. An empty Kubernetes/YAML unit, <unit>-rendered unless --slug names it, that the
     ConfigMap is rendered into. This is the unit that is released; the AppConfig unit is
     never released itself.
  3. An Upsert link from that unit to the AppConfig unit, which runs the invocation on the
     AppConfig unit's content and writes the ConfigMap it renders. It guards what it writes
     with Link=Upsert and is cleared for that guard, so another change to the ConfigMap, such
     as an upgrade from the unit's upstream, has to be cleared for Link=Upsert.

The ConfigMap is immutable by default: its name is the AppConfig unit's slug followed by a
hash of the file, so each change to the file renders a ConfigMap under a new name, and the
workloads that use it roll onto it. A workload refers to it by the named placeholder
confighubplaceholder<slug>, its dashes and dots replaced by underscores, which a
NeedsProvides link from the workload's unit to the rendered unit fills with the current name
(cub link create). An immutable ConfigMap needs the prune-configmaps trigger, which removes
old renderings: configmap creates it, labeled Pack: configmaps, in a space that runs its own
triggers and runs none with that function already, and warns when the space selects its
triggers from elsewhere and none of them runs it.

With --mutable the ConfigMap keeps the AppConfig unit's slug as its name and is updated in
place; workloads refer to it by that name, and its confighub.com/Hash annotation changes
with the file. --as-key-value renders an AppConfig/Env unit as one data key per variable,
for envFrom, rather than as one file.

The ConfigMap's namespace is the placeholder confighubplaceholder. --namespace-unit links the
rendered unit to the unit holding the Namespace with a NeedsProvides link, cleared for
Link=Upsert, which fills it in; without it, create such a link yourself, or set it with a
link from another unit that provides it.

--changeset creates the rendered unit in a ChangeSet, which has to be open, so that the
ConfigMap the link renders into it, and the namespace a link fills in, are recorded there. A
component that requires change tracking needs it. The invocation, the links and the trigger
are not revisions of a unit, and are not in the ChangeSet.

--dry-run checks everything the command would create without creating any of it: the
invocation, the rendered unit and the trigger are created by the server and rolled back, with
every check their creation makes, and the links, which need the rendered unit to exist, are
reported.

An AppConfig unit that an Upsert link renders already is refused.

Examples:
`+"```"+`
  # Render app-config as an immutable ConfigMap into app-config-rendered, in namespace ns's unit
  cub k8s appconfig configmap --space app app-config --namespace-unit ns

  # Render it as a mutable ConfigMap, into a unit named app-config-cm
  cub k8s appconfig configmap app/app-config --mutable --slug app-config-cm

  # Render an .env file as one data key per variable, for envFrom
  cub k8s appconfig configmap --space app app-env --as-key-value --namespace-unit ns

  # See what rendering app-config in ChangeSet app-config-cm would create
  cub k8s appconfig configmap --space app app-config --changeset app-config-cm --dry-run
`+"```"+`
`, `Use this to deploy an AppConfig unit created on its own, or extracted from a ConfigMap
that is no longer wanted, as a ConfigMap. To undo, delete the link and the rendered unit, and
the invocation unless another link runs it.`),
	Args:    cobra.ExactArgs(1),
	PreRunE: spacePreRunE,
	RunE:    k8sAppConfigConfigMapCmdRun,
}

func init() {
	addSpaceFlags(k8sAppConfigConfigMapCmd)
	enableOptionalSpace(k8sAppConfigConfigMapCmd)
	enableQuietFlag(k8sAppConfigConfigMapCmd)
	enableDryRunFlag(k8sAppConfigConfigMapCmd)
	flags := k8sAppConfigConfigMapCmd.Flags()
	flags.StringVar(&k8sAppConfigConfigMapArgs.slug, "slug", "", "slug of the Kubernetes/YAML unit the ConfigMap is rendered into; <unit>-rendered by default")
	flags.BoolVar(&k8sAppConfigConfigMapArgs.mutable, "mutable", false, "render a ConfigMap named after the AppConfig unit and updated in place, rather than an immutable one whose name has a hash of its content")
	flags.BoolVar(&k8sAppConfigConfigMapArgs.asKeyValue, "as-key-value", false, "render an AppConfig/Env unit as one data key per variable, for envFrom, rather than as one file")
	flags.StringVar(&k8sAppConfigConfigMapArgs.namespaceUnit, "namespace-unit", "", "unit holding the Namespace the ConfigMap belongs in, as <slug> or <space>/<slug>, which a NeedsProvides link from the rendered unit fills its namespace from")
	flags.StringVar(&k8sAppConfigConfigMapArgs.changeSet, "changeset", "", "changeset to create the rendered unit in, as <slug> or <space>/<slug>, which records the ConfigMap rendered into it; it has to be open")
	k8sAppConfigCmd.AddCommand(k8sAppConfigConfigMapCmd)
}

// renderFunction is the function that renders an AppConfig unit as a ConfigMap.
const renderFunction = "render-configmap"

// renderUpdateType is the UpdateType of the link that writes the rendered ConfigMap, and the value
// of the Link guard it states.
const renderUpdateType = "Upsert"

func k8sAppConfigConfigMapCmdRun(_ *cobra.Command, args []string) error {
	opts := k8sAppConfigConfigMapArgs
	appConfigUnit, err := resolveUnit(args[0], selectedSpaceID, "*")
	if err != nil {
		return err
	}
	unit := appConfigUnit.Unit
	toolchain := workerapi.ToolchainType(unit.ToolchainType)
	if !workerapi.IsAppConfigToolchain(toolchain) {
		return fmt.Errorf("unit %s is %s; configmap renders AppConfig units", unit.Slug, unit.ToolchainType)
	}
	if opts.asKeyValue && toolchain != workerapi.ToolchainAppConfigEnv {
		return fmt.Errorf("--as-key-value renders the variables of an %s unit, and unit %s is %s",
			workerapi.ToolchainAppConfigEnv, unit.Slug, unit.ToolchainType)
	}
	renderedSlug := opts.slug
	if renderedSlug == "" {
		renderedSlug = unit.Slug + "-rendered"
	}
	invocationSlug := unit.Slug + "-render"

	var namespaceUnit *goclientnew.Unit
	if opts.namespaceUnit != "" {
		resolved, err := resolveUnit(opts.namespaceUnit, unit.SpaceID.String(), "*")
		if err != nil {
			return fmt.Errorf("--namespace-unit: %w", err)
		}
		namespaceUnit = resolved.Unit
		if namespaceUnit.ToolchainType != string(workerapi.ToolchainKubernetesYAML) {
			return fmt.Errorf("--namespace-unit %s is %s, and the Namespace is in a %s unit",
				opts.namespaceUnit, namespaceUnit.ToolchainType, workerapi.ToolchainKubernetesYAML)
		}
	}

	changeSetID, err := resolveOptionalChangeSetID(opts.changeSet, unit.SpaceID.String())
	if err != nil {
		return err
	}

	// Refused before anything is written, so that a second run, or a unit an upload renders,
	// does not get a second ConfigMap.
	if err := checkNotRendered(unit); err != nil {
		return err
	}
	if err := checkRenderedSlugFree(unit.SpaceID, renderedSlug); err != nil {
		return err
	}
	// The rendered unit's creation is checked by the server before the invocation is created, so
	// that a unit it would refuse -- in a closed ChangeSet, or without one where the component
	// requires change tracking -- leaves nothing behind.
	if !dryRun {
		if _, err := createRenderedUnit(unit, renderedSlug, changeSetID, true); err != nil {
			return fmt.Errorf("unit %s could not be created, so nothing was created: %w", renderedSlug, err)
		}
	}
	renderArgs := renderConfigMapArguments(!opts.mutable, opts.asKeyValue)
	invocation, created, err := ensureRenderInvocation(unit, invocationSlug, renderArgs)
	if err != nil {
		return err
	}
	if created && !quiet {
		tprint("%s invocation %s, which runs %s", createdVerb(), invocation.Slug, describeInvocation(renderArgs))
	}

	rendered, err := createRenderedUnit(unit, renderedSlug, changeSetID, dryRun)
	if err != nil {
		if dryRun {
			return fmt.Errorf("unit %s could not be created: %w", renderedSlug, err)
		}
		return fmt.Errorf("invocation %s is in place, but unit %s was not created: %w", invocation.Slug, renderedSlug, err)
	}
	if !quiet {
		inChangeSet := ""
		if changeSetID != nil {
			inChangeSet = " in changeset " + opts.changeSet
		}
		tprint("%s unit %s%s, which the ConfigMap is rendered into", createdVerb(), rendered.Slug, inChangeSet)
	}
	if dryRun {
		// The links need the rendered unit, which a dry run does not leave behind.
		if !quiet {
			tprint("Would create an %s link from unit %s to unit %s, which renders the ConfigMap with invocation %s",
				renderUpdateType, rendered.Slug, unit.Slug, invocation.Slug)
			if namespaceUnit != nil {
				tprint("Would create a NeedsProvides link from unit %s to unit %s, which fills the ConfigMap's namespace",
					rendered.Slug, namespaceUnit.Slug)
			}
		}
		if !opts.mutable {
			if err := ensurePruneTrigger(unit.SpaceID); err != nil {
				return fmt.Errorf("the prune-configmaps trigger could not be created: %w", err)
			}
		}
		return nil
	}
	link, err := createRenderLink(rendered, unit, invocation)
	if err != nil {
		return fmt.Errorf("invocation %s and unit %s were created, but the link rendering %s into it was not: %w",
			invocation.Slug, rendered.Slug, unit.Slug, err)
	}
	if !quiet {
		tprint("Created link %s, which renders unit %s into unit %s with invocation %s", link.Slug, unit.Slug, rendered.Slug, invocation.Slug)
	}
	if namespaceUnit != nil {
		nsLink, err := createRenderedNamespaceLink(rendered, namespaceUnit)
		if err != nil {
			return fmt.Errorf("unit %s renders %s, but the link filling its namespace from unit %s was not created: %w",
				rendered.Slug, unit.Slug, namespaceUnit.Slug, err)
		}
		if !quiet {
			tprint("Created link %s, which fills the ConfigMap's namespace from unit %s", nsLink.Slug, namespaceUnit.Slug)
		}
	} else if !quiet {
		fmt.Fprintf(os.Stderr, "Note: the ConfigMap's namespace is the placeholder %s; fill it with a NeedsProvides link "+
			"from unit %s to the unit holding the Namespace (cub link create --clearance Link=%s), or pass --namespace-unit.\n",
			yamlkit.PlaceHolderBlockApplyString, rendered.Slug, renderUpdateType)
	}
	if !opts.mutable {
		if err := ensurePruneTrigger(unit.SpaceID); err != nil {
			return fmt.Errorf("unit %s renders %s, but the prune-configmaps trigger that removes old renderings was not created: %w",
				rendered.Slug, unit.Slug, err)
		}
	}
	if !quiet {
		name := k8skit.K8sNormalizeName(unit.Slug)
		if opts.mutable {
			tprint("Workloads refer to the ConfigMap as %s", name)
		} else {
			tprint("Workloads refer to the ConfigMap as %s, which a NeedsProvides link from their unit to unit %s fills with the current rendering",
				yamlkit.NamedPlaceholderFor(name), rendered.Slug)
		}
	}
	return nil
}

// createdVerb says what the command did to an entity it creates, or with --dry-run would do.
func createdVerb() string {
	if dryRun {
		return "Would create"
	}
	return "Created"
}

// checkNotRendered refuses an AppConfig unit that an Upsert link already renders.
func checkNotRendered(unit *goclientnew.Unit) error {
	links, err := cubapi.ListLinks(ctx, cubClient, cubapi.Where{}.Eq("ToUnitID", unit.UnitID.String()).Eq("UpdateType", renderUpdateType),
		cubapi.ListOpts{Include: "FromUnitID", Select: "LinkID,Slug,FromUnitID", IncludeHidden: "*"})
	if err != nil {
		return err
	}
	if len(links) == 0 {
		return nil
	}
	from := links[0].Link.FromUnitID.String()
	if links[0].FromUnit != nil {
		from = links[0].FromUnit.Slug
	}
	return fmt.Errorf("unit %s is rendered already, into unit %s by link %s, so nothing was created", unit.Slug, from, links[0].Link.Slug)
}

// checkRenderedSlugFree refuses a slug a unit in the space already has, before anything is written.
func checkRenderedSlugFree(spaceID uuid.UUID, slug string) error {
	units, err := cubapi.ListUnits(ctx, cubClient, cubapi.Where{}.Eq("SpaceID", spaceID.String()).Eq("Slug", slug),
		cubapi.ListOpts{Select: "UnitID,Slug", IncludeHidden: "*"})
	if err != nil {
		return err
	}
	if len(units) > 0 {
		return fmt.Errorf("the space already has a unit %s, so nothing was created; name the unit to render into with --slug", slug)
	}
	return nil
}

// renderConfigMapArguments are the arguments of render-configmap: immutable always, as an upload
// gives it, and as-key-value when it is asked for.
func renderConfigMapArguments(immutable, asKeyValue bool) []api.FunctionArgument {
	args := []api.FunctionArgument{{ParameterName: "immutable", Value: immutable}}
	if asKeyValue {
		args = append(args, api.FunctionArgument{ParameterName: "as-key-value", Value: true})
	}
	return args
}

func describeInvocation(args []api.FunctionArgument) string {
	s := renderFunction
	for _, a := range args {
		s += fmt.Sprintf(" --%s=%v", a.ParameterName, a.Value)
	}
	return s
}

// ensureRenderInvocation returns an invocation in the AppConfig unit's space that runs
// render-configmap with args on its toolchain, creating one with the slug if there is none, and
// whether it created it. An invocation does the same as another with its Hash, so one rendering
// another AppConfig unit alike, or a leftover from an earlier rendering, is used; one with the
// slug is preferred. The slug taken by an invocation that does something else is refused, so that
// someone else's invocation is not taken for it.
func ensureRenderInvocation(unit *goclientnew.Unit, slug string, args []api.FunctionArgument) (*goclientnew.Invocation, bool, error) {
	var functionInvocations goclientnew.FunctionInvocationList
	if err := convertJSON(api.FunctionInvocationList{{FunctionName: renderFunction, Arguments: args}}, &functionInvocations); err != nil {
		return nil, false, err
	}
	invocation := goclientnew.Invocation{
		SpaceID:             unit.SpaceID,
		Slug:                slug,
		DisplayName:         slug,
		ToolchainType:       unit.ToolchainType,
		FunctionInvocations: &functionInvocations,
	}
	hash, err := cubapi.InvocationHash(ctx, cubClient, invocation)
	if err != nil {
		return nil, false, fmt.Errorf("checking invocation %s: %w", slug, err)
	}
	same, err := cubapi.FindInvocationsByHash(ctx, cubClient, hash, &unit.SpaceID)
	if err != nil {
		return nil, false, err
	}
	if len(same) > 0 {
		if i := slices.IndexFunc(same, func(i *goclientnew.Invocation) bool { return i.Slug == slug }); i >= 0 {
			return same[i], false, nil
		}
		return same[0], false, nil
	}
	// A hidden invocation is not found by its Hash, but holds its slug.
	taken, err := cubapi.ListInvocations(ctx, cubClient, cubapi.Where{}.SpaceID(unit.SpaceID).Eq("Slug", slug),
		cubapi.ListOpts{IncludeHidden: "*"})
	if err != nil {
		return nil, false, err
	}
	if len(taken) > 0 && taken[0].Invocation != nil {
		if taken[0].Invocation.Hash == hash {
			return taken[0].Invocation, false, nil
		}
		return nil, false, fmt.Errorf("the space already has an invocation %s that does not run %s on %s, so nothing was created",
			slug, describeInvocation(args), unit.ToolchainType)
	}
	res, err := cubClientNew.CreateInvocationWithResponse(ctx, unit.SpaceID, &goclientnew.CreateInvocationParams{DryRun: dryRunParam()}, invocation)
	if cubapi.IsAPIError(err, res) {
		return nil, false, fmt.Errorf("creating invocation %s: %w", slug, cubapi.InterpretErrorGeneric(err, res))
	}
	return res.JSON200, true, nil
}

// createRenderedUnit creates the empty Kubernetes/YAML unit the ConfigMap is rendered into, in the
// ChangeSet if one is named, or with dry, checks its creation and rolls it back. Its content is
// written only by the Upsert link, whose resolves are recorded in the ChangeSet open on it.
func createRenderedUnit(appConfigUnit *goclientnew.Unit, slug string, changeSetID *uuid.UUID, dry bool) (*goclientnew.Unit, error) {
	newUnit := goclientnew.Unit{
		SpaceID:               appConfigUnit.SpaceID,
		Slug:                  slug,
		DisplayName:           slug,
		ToolchainType:         string(workerapi.ToolchainKubernetesYAML),
		LastChangeDescription: "Rendered from " + appConfigUnit.Slug,
		ChangeSetID:           changeSetID,
	}
	res, err := cubClientNew.CreateUnitWithResponse(ctx, appConfigUnit.SpaceID, &goclientnew.CreateUnitParams{DryRun: &dry}, newUnit)
	if cubapi.IsAPIError(err, res) {
		return nil, cubapi.InterpretErrorGeneric(err, res)
	}
	return unitFromWrite(res.JSON200)
}

// renderClearance is the clearance for the guard the Upsert link states on what it renders.
func renderClearance() (*goclientnew.Clearance, error) {
	var clearance goclientnew.Clearance
	if err := convertJSON(api.ClearanceAdmitting(nil, api.GuardKeyLink, renderUpdateType), &clearance); err != nil {
		return nil, err
	}
	return &clearance, nil
}

// createRenderLink creates the Upsert link that renders the AppConfig unit into the rendered unit,
// stating the guard Link=Upsert on what it writes and cleared for it, which its own next write needs.
func createRenderLink(rendered, appConfigUnit *goclientnew.Unit, invocation *goclientnew.Invocation) (*goclientnew.Link, error) {
	clearance, err := renderClearance()
	if err != nil {
		return nil, err
	}
	guards := goclientnew.GuardStamp{api.GuardKeyLink: renderUpdateType}
	link := goclientnew.Link{
		SpaceID:               rendered.SpaceID,
		FromUnitID:            rendered.UnitID,
		ToSpaceID:             appConfigUnit.SpaceID,
		ToUnitID:              appConfigUnit.UnitID,
		UpdateType:            renderUpdateType,
		AutoUpdate:            true,
		TransformInvocationID: &invocation.InvocationID,
		Guards:                &guards,
		Clearance:             clearance,
	}
	res, err := cubClientNew.CreateLinkWithResponse(ctx, rendered.SpaceID, nil, link)
	if cubapi.IsAPIError(err, res) {
		return nil, cubapi.InterpretErrorGeneric(err, res)
	}
	return res.JSON200, nil
}

// createRenderedNamespaceLink creates the NeedsProvides link that fills the rendered ConfigMap's
// namespace. It writes into what the Upsert link guards, so it is cleared for that guard.
func createRenderedNamespaceLink(rendered, namespaceUnit *goclientnew.Unit) (*goclientnew.Link, error) {
	clearance, err := renderClearance()
	if err != nil {
		return nil, err
	}
	link := goclientnew.Link{
		SpaceID:    rendered.SpaceID,
		FromUnitID: rendered.UnitID,
		ToSpaceID:  namespaceUnit.SpaceID,
		ToUnitID:   namespaceUnit.UnitID,
		UpdateType: "NeedsProvides",
		AutoUpdate: true,
		Clearance:  clearance,
	}
	res, err := cubClientNew.CreateLinkWithResponse(ctx, rendered.SpaceID, nil, link)
	if cubapi.IsAPIError(err, res) {
		return nil, cubapi.InterpretErrorGeneric(err, res)
	}
	return res.JSON200, nil
}

// ensurePruneTrigger has the space run the prune-configmaps trigger, as an upload of an immutable
// rendering does. A space that runs a Mutation trigger with the function, itself or through its
// invocation, has it. Otherwise a space
// that runs the triggers in it gets one created there, unless one with the slug is there already,
// which is someone's decision to leave as it is. A space selecting its triggers from elsewhere
// would not run one created in it, and its selection is for whoever manages it, so it is warned.
func ensurePruneTrigger(spaceID uuid.UUID) error {
	pack := configmaps.Prune
	res, err := cubClientNew.GetSpaceWithResponse(ctx, spaceID, nil)
	if cubapi.IsAPIError(err, res) {
		return cubapi.InterpretErrorGeneric(err, res)
	}
	space := res.JSON200.Space
	if len(space.TriggerIDs) > 0 {
		ids := make([]string, len(space.TriggerIDs))
		for i, id := range space.TriggerIDs {
			ids[i] = id.String()
		}
		// A Trigger runs the function itself, or through its Invocation, which the function is
		// matched in here.
		selected, err := cubapi.ListTriggers(ctx, cubClient, cubapi.Where{}.InStrings("TriggerID", ids).
			Eq("Event", pack.Event).Eq("ToolchainType", string(pack.ToolchainType)),
			cubapi.ListOpts{Include: "InvocationID"})
		if err != nil {
			return err
		}
		if slices.ContainsFunc(selected, func(t *goclientnew.ExtendedTrigger) bool {
			return !t.Trigger.Disabled && triggerRunsFunction(t, pack.Function)
		}) {
			return nil
		}
	}
	if !spaceRunsOwnTriggers(space) {
		fmt.Fprintf(os.Stderr, "Warning: space %s selects its triggers from elsewhere, and none of them runs %s, which removes "+
			"old immutable renderings. Install it where the space selects its triggers from, as a Mutation trigger on %s "+
			"labeled Pack: %s (cub trigger create %s %s %s --clearance Link=%s -- %s --revision-history-limit=10).\n",
			space.Slug, pack.Function, pack.ToolchainType, configmaps.Group, pack.Slug, pack.Event, pack.ToolchainType,
			renderUpdateType, pack.Function)
		return nil
	}
	existing, err := cubapi.ListTriggers(ctx, cubClient, cubapi.Where{}.Eq("SpaceID", spaceID.String()).Eq("Slug", pack.Slug),
		cubapi.ListOpts{Select: "TriggerID,Slug", IncludeHidden: "*"})
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		fmt.Fprintf(os.Stderr, "Warning: space %s has a trigger %s that does not run %s on its units, so old immutable "+
			"renderings are not removed.\n", space.Slug, pack.Slug, pack.Function)
		return nil
	}
	trigger, err := packTrigger(spaceID, pack)
	if err != nil {
		return err
	}
	created, err := cubClientNew.CreateTriggerWithResponse(ctx, spaceID, &goclientnew.CreateTriggerParams{DryRun: dryRunParam()}, *trigger)
	if cubapi.IsAPIError(err, created) {
		return cubapi.InterpretErrorGeneric(err, created)
	}
	if !quiet {
		tprint("%s trigger %s, which removes old renderings", createdVerb(), created.JSON200.Slug)
	}
	return nil
}

// triggerRunsFunction reports whether the trigger runs the function, itself or through the
// invocation it was listed with.
func triggerRunsFunction(t *goclientnew.ExtendedTrigger, function string) bool {
	if t.Trigger.FunctionName == function {
		return true
	}
	if t.Invocation == nil || t.Invocation.FunctionInvocations == nil {
		return false
	}
	return slices.ContainsFunc(*t.Invocation.FunctionInvocations, func(fi goclientnew.FunctionInvocation) bool {
		return fi.FunctionName == function
	})
}

// spaceRunsOwnTriggers reports whether the space runs the triggers in it: it selects none, or
// selects those in it by its ID.
func spaceRunsOwnTriggers(space *goclientnew.Space) bool {
	if space.TriggerFilterID != nil {
		return false
	}
	return space.WhereTrigger == "" || space.WhereTrigger == fmt.Sprintf("SpaceID = '%s'", space.SpaceID)
}

// packTrigger is the trigger of the configmaps pack, to create in the space.
func packTrigger(spaceID uuid.UUID, pack configmaps.Trigger) (*goclientnew.Trigger, error) {
	trigger := &goclientnew.Trigger{
		SpaceID:       spaceID,
		Slug:          pack.Slug,
		DisplayName:   pack.Slug,
		Description:   pack.Description,
		Event:         pack.Event,
		ToolchainType: string(pack.ToolchainType),
		FunctionName:  pack.Function,
		WhereResource: pack.WhereResource,
		Labels:        configmaps.Labels(),
	}
	if err := convertJSON(pack.Arguments, &trigger.Arguments); err != nil {
		return nil, err
	}
	if len(pack.Guards) > 0 {
		var guards goclientnew.GuardStamp
		if err := convertJSON(pack.Guards, &guards); err != nil {
			return nil, err
		}
		trigger.Guards = &guards
	}
	if len(pack.Clearance) > 0 {
		var clearance goclientnew.Clearance
		if err := convertJSON(pack.Clearance, &clearance); err != nil {
			return nil, err
		}
		trigger.Clearance = &clearance
	}
	return trigger, nil
}
