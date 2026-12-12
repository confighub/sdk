// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/confighub/sdk/configkit/k8skit"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/cubapi"
	"github.com/confighub/sdk/core/function/api"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/confighub/sdk/core/third_party/gaby"
	"github.com/confighub/sdk/core/workerapi"
	"github.com/confighub/sdk/managerkit/configmaps"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

var k8sAppConfigConfigMapArgs struct {
	slug          string
	immutable     bool
	mutable       bool
	asKeyValue    bool
	namespaceUnit string
	changeSet     string
}

var k8sAppConfigConfigMapCmd = &cobra.Command{
	Use:   "configmap <appconfig-unit>",
	Short: "Create a Kubernetes/YAML unit holding a ConfigMap kept up to date from an AppConfig unit",
	Long: `Create a Kubernetes/YAML unit holding a ConfigMap that carries an AppConfig unit's file, and
keep the ConfigMap up to date whenever the AppConfig unit changes, as an upload does for a
ConfigMap annotated with confighub.com/toolchain.

By default the ConfigMap is mutable: it is updated in place, and the workloads using it roll
when it changes. configmap creates, in the AppConfig unit's space:

  1. A Kubernetes/YAML unit, <unit>-rendered unless --slug names it, holding a ConfigMap named
     after the AppConfig unit's slug, which workloads refer to by that name, with the file
     under one data key, named by the file's configHub.configName or else by the unit's slug
     with the toolchain's extension. This is the unit that is released; the AppConfig unit is
     never released itself.
  2. An Insert link from that unit to the AppConfig unit, which writes the file, as the
     AppConfig unit holds it, into the data key whenever it changes. The key is guarded with
     Link=Insert, which the link is cleared for, so another change to it, such as an upgrade
     from the unit's upstream, has to be cleared for Link=Insert.
  3. For each workload using the ConfigMap, a hash.confighub.com/<configmap> annotation on its
     pod templates, set with set-configmap-hash-annotations, and a hash link, a TransformPaths
     link from the workload's unit to the ConfigMap's unit that fills it with the ConfigMap's
     hash, so that a change to the file rolls the workload's pods. A workload is found by a
     NeedsProvides link from its unit to the ConfigMap's unit that fills the ConfigMap's name.
     A new ConfigMap unit has none: create one (cub link create), then run configmap on the
     AppConfig unit again, which adds the hash links of the workloads it finds and changes
     nothing else.

With --immutable, the ConfigMap's name is the AppConfig unit's slug followed by a hash of the
file, so each change to the file renders a ConfigMap under a new name, and the workloads that
use it roll onto it. configmap then creates a render-configmap invocation, <unit>-render (or an
invocation in the space that does the same, whatever its slug), an empty unit the ConfigMap is
rendered into, and an Upsert link from it to the AppConfig unit that runs the invocation and
guards what it writes with Link=Upsert. A workload refers to an immutable ConfigMap by the
named placeholder confighubplaceholder<slug>, its dashes and dots replaced by underscores,
which a NeedsProvides link from the workload's unit to the rendered unit fills with the current
name (cub link create). An immutable ConfigMap needs the prune-configmaps trigger, which
removes old renderings: configmap creates it, labeled Pack: configmaps, in a space that runs
its own triggers and runs none with that function already, and warns when the space selects
its triggers from elsewhere and none of them runs it.

--as-key-value renders an AppConfig/Env unit as one data key per variable, for envFrom, rather
than as one file, with the invocation and the Upsert link --immutable uses. It is mutable
unless --immutable is given as well, and then gets hash links as the default does.

The ConfigMap's namespace is the placeholder confighubplaceholder. --namespace-unit links the
ConfigMap's unit to the unit holding the Namespace with a NeedsProvides link, which fills it
in; without it, create such a link yourself, or set it with a link from another unit that
provides it.

--changeset creates the ConfigMap's unit in a ChangeSet, which has to be open, so that its
content, and the namespace a link fills in, are recorded there. A component that requires
change tracking needs it. The invocation, the links and the trigger are not revisions of a
unit, and are not in the ChangeSet.

--dry-run checks the units, the invocation and the trigger the command would create without
creating any of them: the server creates them and rolls them back, with every check their
creation makes. The links, which need the units to exist, are reported.

An AppConfig unit that an Insert link, or an Upsert link rendering a mutable ConfigMap,
writes already gets the hash links of the workloads found using that ConfigMap, and nothing
else. One rendered as an immutable ConfigMap is refused.

To undo it, delete the links and the ConfigMap's unit, and the invocation unless another link
runs it.

Examples:
` + "```" + `
  # Keep app-config in a ConfigMap in app-config-rendered, in namespace ns's unit
  cub k8s appconfig configmap --space app app-config --namespace-unit ns

  # Add the hash links of the workloads linked to app-config's ConfigMap since
  cub k8s appconfig configmap --space app app-config

  # Render it as an immutable ConfigMap, into a unit named app-config-cm
  cub k8s appconfig configmap app/app-config --immutable --slug app-config-cm

  # Render an .env file as one data key per variable, for envFrom
  cub k8s appconfig configmap --space app app-env --as-key-value --namespace-unit ns

  # See what keeping app-config in a ConfigMap in ChangeSet app-config-cm would create
  cub k8s appconfig configmap --space app app-config --changeset app-config-cm --dry-run
` + "```" + `
`,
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
	flags.StringVar(&k8sAppConfigConfigMapArgs.slug, "slug", "", "slug of the Kubernetes/YAML unit holding the ConfigMap; <unit>-rendered by default")
	flags.BoolVar(&k8sAppConfigConfigMapArgs.immutable, "immutable", false, "render an immutable ConfigMap whose name has a hash of its content, with an invocation and an Upsert link, rather than a mutable one named after the AppConfig unit and updated in place")
	flags.BoolVar(&k8sAppConfigConfigMapArgs.mutable, "mutable", false, "the ConfigMap is mutable unless --immutable is given")
	_ = flags.MarkHidden("mutable")
	flags.BoolVar(&k8sAppConfigConfigMapArgs.asKeyValue, "as-key-value", false, "render an AppConfig/Env unit as one data key per variable, for envFrom, rather than as one file")
	flags.StringVar(&k8sAppConfigConfigMapArgs.namespaceUnit, "namespace-unit", "", "unit holding the Namespace the ConfigMap belongs in, as <slug> or <space>/<slug>, which a NeedsProvides link from the ConfigMap's unit fills its namespace from")
	flags.StringVar(&k8sAppConfigConfigMapArgs.changeSet, "changeset", "", "changeset to create the ConfigMap's unit in, as <slug> or <space>/<slug>, which records its content; it has to be open")
	k8sAppConfigCmd.AddCommand(k8sAppConfigConfigMapCmd)
}

// renderFunction is the function that renders an AppConfig unit as a ConfigMap.
const renderFunction = "render-configmap"

// renderUpdateType is the UpdateType of the link that writes the rendered ConfigMap, and the value
// of the Link guard it states.
const renderUpdateType = "Upsert"

func k8sAppConfigConfigMapCmdRun(_ *cobra.Command, args []string) error {
	opts := k8sAppConfigConfigMapArgs
	if opts.mutable && opts.immutable {
		return fmt.Errorf("--mutable and --immutable contradict each other; the ConfigMap is mutable unless --immutable is given")
	}
	appConfigUnit, err := resolveUnit(args[0], selectedSpaceID, "*")
	if err != nil {
		return err
	}
	unit := appConfigUnit.Unit
	toolchain := workerapi.ToolchainType(unit.ToolchainType)
	if !workerapi.IsAppConfigToolchain(toolchain) {
		return fmt.Errorf("unit %s is %s; configmap keeps AppConfig units in ConfigMaps", unit.Slug, unit.ToolchainType)
	}
	if opts.asKeyValue && toolchain != workerapi.ToolchainAppConfigEnv {
		return fmt.Errorf("--as-key-value renders the variables of an %s unit, and unit %s is %s",
			workerapi.ToolchainAppConfigEnv, unit.Slug, unit.ToolchainType)
	}

	// A unit kept in a mutable ConfigMap already gets the hash links of the workloads found since,
	// which is what running the command again is for.
	done, err := ensureExistingConfigMapHashLinks(unit)
	if done || err != nil {
		return err
	}

	renderedSlug := opts.slug
	if renderedSlug == "" {
		renderedSlug = unit.Slug + "-rendered"
	}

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
	if err := checkRenderedSlugFree(unit.SpaceID, renderedSlug); err != nil {
		return err
	}
	if !opts.immutable && !opts.asKeyValue {
		return insertIntoConfigMap(unit, renderedSlug, changeSetID, namespaceUnit)
	}
	return renderIntoConfigMap(unit, renderedSlug, changeSetID, namespaceUnit, opts.immutable, opts.asKeyValue)
}

// renderIntoConfigMap creates the render-configmap invocation, the unit it renders into and the
// Upsert link that runs it, and for an immutable ConfigMap the prune-configmaps trigger, or for a
// mutable one the hash links of the workloads found using it.
func renderIntoConfigMap(unit *goclientnew.Unit, renderedSlug string, changeSetID *uuid.UUID, namespaceUnit *goclientnew.Unit,
	immutable, asKeyValue bool) error {
	invocationSlug := unit.Slug + "-render"
	// The rendered unit's creation is checked by the server before the invocation is created, so
	// that a unit it would refuse -- in a closed ChangeSet, or without one where the component
	// requires change tracking -- leaves nothing behind.
	if !dryRun {
		if _, err := createRenderedUnit(unit, renderedSlug, changeSetID, true); err != nil {
			return fmt.Errorf("unit %s could not be created, so nothing was created: %w", renderedSlug, err)
		}
	}
	renderArgs := renderConfigMapArguments(immutable, asKeyValue)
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
		tprint("%s unit %s%s, which the ConfigMap is rendered into", createdVerb(), rendered.Slug, inChangeSet())
	}
	if dryRun {
		// The links need the rendered unit, which a dry run does not leave behind.
		if !quiet {
			tprint("Would create an %s link from unit %s to unit %s, which renders the ConfigMap with invocation %s",
				renderUpdateType, rendered.Slug, unit.Slug, invocation.Slug)
			reportNamespaceLink(rendered, namespaceUnit)
			if !immutable {
				reportHashLinks(rendered)
			}
		}
		if immutable {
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
	clearance, err := renderClearance()
	if err != nil {
		return err
	}
	if err := ensureNamespaceLink(rendered, unit, namespaceUnit, clearance, renderUpdateType); err != nil {
		return err
	}
	name := k8skit.K8sNormalizeName(unit.Slug)
	if immutable {
		if err := ensurePruneTrigger(unit.SpaceID); err != nil {
			return fmt.Errorf("unit %s renders %s, but the prune-configmaps trigger that removes old renderings was not created: %w",
				rendered.Slug, unit.Slug, err)
		}
		if !quiet {
			tprint("Workloads refer to the ConfigMap as %s, which a NeedsProvides link from their unit to unit %s fills with the current rendering",
				yamlkit.NamedPlaceholderFor(name), rendered.Slug)
		}
		return nil
	}
	if !quiet {
		tprint("Workloads refer to the ConfigMap as %s", name)
	}
	return ensureHashLinks(rendered, name, "", changeSetIDString(changeSetID))
}

// insertIntoConfigMap creates the unit holding the mutable ConfigMap, with the AppConfig unit's
// file in its data key, the Insert link that keeps the key up to date and its guard on the key,
// and the hash links of the workloads found using the ConfigMap.
func insertIntoConfigMap(unit *goclientnew.Unit, slug string, changeSetID *uuid.UUID, namespaceUnit *goclientnew.Unit) error {
	content, configMap, key, err := initialConfigMap(unit)
	if err != nil {
		return err
	}
	name := string(configMap.ResourceNameWithoutScope)
	created, err := createRenderedUnit(unit, slug, changeSetID, dryRun)
	if err != nil {
		if dryRun {
			return fmt.Errorf("unit %s could not be created: %w", slug, err)
		}
		return fmt.Errorf("unit %s could not be created, so nothing was created: %w", slug, err)
	}
	if !quiet {
		tprint("%s unit %s%s, holding ConfigMap %s with unit %s's file in data key %s", createdVerb(), created.Slug, inChangeSet(), name, unit.Slug, key)
	}
	if dryRun {
		if !quiet {
			tprint("Would create an %s link from unit %s to unit %s, which writes its file into data key %s, guarded with %s=%s",
				configmaps.InsertUpdateType, created.Slug, unit.Slug, key, api.GuardKeyLink, configmaps.InsertUpdateType)
			reportNamespaceLink(created, namespaceUnit)
			reportHashLinks(created)
		}
		return nil
	}
	params, err := unitDataParams(fmt.Sprintf("Keep unit %s's file in ConfigMap %s", unit.Slug, name), changeSetIDString(changeSetID))
	if err != nil {
		return err
	}
	if _, err := putUnitData(created.SpaceID, created.UnitID, content, params); err != nil {
		return fmt.Errorf("unit %s was created, but its ConfigMap could not be written: %w", created.Slug, err)
	}
	f := extractedFile{key: key, slug: unit.Slug, toolchain: workerapi.ToolchainType(unit.ToolchainType)}
	link, err := createExtractLink(created, unit, configMap, f, nil)
	if err != nil {
		return fmt.Errorf("unit %s holds ConfigMap %s, but the link writing unit %s's file into it was not created: %w",
			created.Slug, name, unit.Slug, err)
	}
	if !quiet {
		tprint("Created link %s, which writes unit %s's file into data key %s", link.Slug, unit.Slug, key)
	}
	// The link's first write changes nothing, since the key holds the file already, so it states
	// its guard on nothing; the key is guarded here instead.
	if err := guardExtractedKey(created, configMap, f, nil, changeSetID, ""); err != nil {
		return fmt.Errorf("link %s writes unit %s's file into data key %s, but the key could not be guarded with %s=%s: %w",
			link.Slug, unit.Slug, key, api.GuardKeyLink, configmaps.InsertUpdateType, err)
	}
	if err := ensureNamespaceLink(created, unit, namespaceUnit, nil, ""); err != nil {
		return err
	}
	if !quiet {
		tprint("Workloads refer to the ConfigMap as %s", name)
	}
	return ensureHashLinks(created, name, "", changeSetIDString(changeSetID))
}

// initialConfigMap is the first content of the unit holding a mutable ConfigMap for the AppConfig
// unit: the ConfigMap render-configmap --immutable=false renders from it, named as it names it,
// without what records a rendering, and with the file as the AppConfig unit holds it, which is
// what the Insert link writes, in its data key. It returns that content, the ConfigMap and the key.
func initialConfigMap(unit *goclientnew.Unit) (string, *api.ResourceInfo, string, error) {
	result, err := cubapi.InvokeFunction(ctx, cubClient, api.FunctionInvocation{
		FunctionName: renderFunction,
		Arguments:    renderConfigMapArguments(false, false),
	}, cubapi.Selector{
		Where:         fmt.Sprintf("UnitID = '%s'", unit.UnitID),
		ToolchainType: unit.ToolchainType,
	}, cubapi.Change{})
	if err != nil {
		return "", nil, "", fmt.Errorf("rendering unit %s: %w", unit.Slug, err)
	}
	if len(result.Outcomes) != 1 {
		return "", nil, "", fmt.Errorf("rendering unit %s returned %d results", unit.Slug, len(result.Outcomes))
	}
	if failed := result.Failed(); len(failed) > 0 {
		return "", nil, "", fmt.Errorf("rendering unit %s: %s", unit.Slug, failed[0].Error)
	}
	var payload api.YAMLPayload
	if output, ok := result.Outcomes[0].Outputs[string(api.OutputTypeYAML)]; ok {
		decoded, err := base64.StdEncoding.DecodeString(output)
		if err != nil {
			return "", nil, "", fmt.Errorf("rendering unit %s: %w", unit.Slug, err)
		}
		if err := json.Unmarshal(decoded, &payload); err != nil {
			return "", nil, "", fmt.Errorf("rendering unit %s: %w", unit.Slug, err)
		}
	}
	if payload.Payload == "" {
		return "", nil, "", fmt.Errorf("unit %s holds no file, so nothing was created", unit.Slug)
	}
	file, err := fetchUnitData(unit.SpaceID, unit.UnitID)
	if err != nil {
		return "", nil, "", err
	}
	return mutableConfigMap(payload.Payload, file)
}

// renderingAnnotations are the annotations render-configmap records a rendering with, which an
// authored ConfigMap does not carry.
var renderingAnnotations = []string{
	k8skit.ContextKeyPrefix + "UnitSlug",
	k8skit.ContextKeyPrefix + "SpaceID",
	k8skit.ContextKeyPrefix + "RevisionNum",
	k8skit.ContextKeyPrefix + "ResourceNameStableCore",
	k8skit.ContextKeyPrefix + "Hash",
	k8skit.ContextKeyPrefix + "RenderRevision",
}

// mutableConfigMap turns a ConfigMap render-configmap rendered as one file into the ConfigMap a
// unit holds for an Insert link to keep up to date: without the rendering's record, and with file
// in its one data key. It returns it, the ConfigMap and the key.
func mutableConfigMap(rendered, file string) (string, *api.ResourceInfo, string, error) {
	docs, err := gaby.ParseAll([]byte(rendered))
	if err != nil {
		return "", nil, "", fmt.Errorf("parsing the rendered ConfigMap: %w", err)
	}
	if len(docs) != 1 || docs[0] == nil {
		return "", nil, "", fmt.Errorf("the rendered ConfigMap is %d documents", len(docs))
	}
	doc := docs[0]
	info, err := yamlkit.GetResourceInfo(doc, k8skit.NewK8sResourceProvider())
	if err != nil {
		return "", nil, "", fmt.Errorf("the rendered ConfigMap: %w", err)
	}
	var keys []string
	if data, ok := doc.Path("data").Data().(map[string]any); ok {
		for key := range data {
			keys = append(keys, key)
		}
	}
	if len(keys) != 1 {
		return "", nil, "", fmt.Errorf("the rendered ConfigMap has %d data keys, rather than the one holding the file", len(keys))
	}
	paths := []string{"metadata.labels." + yamlkit.EscapeDotsInPathSegment(k8skit.ContextKeyPrefix+"UnitID")}
	for _, annotation := range renderingAnnotations {
		paths = append(paths, "metadata.annotations."+yamlkit.EscapeDotsInPathSegment(annotation))
	}
	for _, path := range paths {
		if doc.Path(path) != nil {
			if err := doc.DeleteP(path); err != nil {
				return "", nil, "", fmt.Errorf("removing %s from the rendered ConfigMap: %w", path, err)
			}
		}
	}
	for _, path := range []string{"metadata.labels", "metadata.annotations"} {
		if values, ok := doc.Path(path).Data().(map[string]any); ok && len(values) == 0 {
			if err := doc.DeleteP(path); err != nil {
				return "", nil, "", fmt.Errorf("removing %s from the rendered ConfigMap: %w", path, err)
			}
		}
	}
	if _, err := doc.SetP(file, configmaps.DataKeyPath(keys[0])); err != nil {
		return "", nil, "", fmt.Errorf("writing the file into data key %s: %w", keys[0], err)
	}
	return doc.String(), info, keys[0], nil
}

// inChangeSet says which ChangeSet a unit is created in, when one is named.
func inChangeSet() string {
	if k8sAppConfigConfigMapArgs.changeSet == "" {
		return ""
	}
	return " in changeset " + k8sAppConfigConfigMapArgs.changeSet
}

// reportNamespaceLink says, on a dry run, which link would fill the ConfigMap's namespace.
func reportNamespaceLink(configMapUnit, namespaceUnit *goclientnew.Unit) {
	if namespaceUnit != nil {
		tprint("Would create a NeedsProvides link from unit %s to unit %s, which fills the ConfigMap's namespace",
			configMapUnit.Slug, namespaceUnit.Slug)
	}
}

// reportHashLinks says, on a dry run, which hash links the command would create: none yet, since
// a workload is found by its link to the ConfigMap's unit, which does not exist before it.
func reportHashLinks(configMapUnit *goclientnew.Unit) {
	tprint("Would create no hash link yet: a workload using the ConfigMap is found by a NeedsProvides link from its unit to unit %s, "+
		"which is not created yet; link the workloads to it, then run the command again to add their hash links", configMapUnit.Slug)
}

// ensureNamespaceLink creates the NeedsProvides link that fills the ConfigMap's namespace from the
// namespace unit, cleared for clearance, or without one notes how to fill it.
func ensureNamespaceLink(configMapUnit, appConfigUnit, namespaceUnit *goclientnew.Unit, clearance *goclientnew.Clearance, guard string) error {
	if namespaceUnit == nil {
		if !quiet {
			clear := ""
			if guard != "" {
				clear = fmt.Sprintf(" --clearance %s=%s", api.GuardKeyLink, guard)
			}
			fmt.Fprintf(os.Stderr, "Note: the ConfigMap's namespace is the placeholder %s; fill it with a NeedsProvides link "+
				"from unit %s to the unit holding the Namespace (cub link create%s), or pass --namespace-unit.\n",
				yamlkit.PlaceHolderBlockApplyString, configMapUnit.Slug, clear)
		}
		return nil
	}
	nsLink, err := createRenderedNamespaceLink(configMapUnit, namespaceUnit, clearance)
	if err != nil {
		return fmt.Errorf("unit %s keeps unit %s's file, but the link filling its namespace from unit %s was not created: %w",
			configMapUnit.Slug, appConfigUnit.Slug, namespaceUnit.Slug, err)
	}
	if !quiet {
		tprint("Created link %s, which fills the ConfigMap's namespace from unit %s", nsLink.Slug, namespaceUnit.Slug)
	}
	return nil
}

// ensureExistingConfigMapHashLinks handles an AppConfig unit a link keeps in a ConfigMap already:
// one an Insert link writes, or an Upsert link renders as a mutable ConfigMap, gets the hash
// links of the workloads found using the ConfigMap, and one rendered as an immutable ConfigMap is
// refused. It reports whether the unit was kept in one.
func ensureExistingConfigMapHashLinks(unit *goclientnew.Unit) (bool, error) {
	links, err := cubapi.ListLinks(ctx, cubClient, cubapi.Where{}.Eq("ToUnitID", unit.UnitID.String()).
		InStrings("UpdateType", []string{renderUpdateType, configmaps.InsertUpdateType}),
		cubapi.ListOpts{Include: "FromUnitID"})
	if err != nil {
		return false, err
	}
	if len(links) == 0 {
		return false, nil
	}
	l := links[0]
	if l.FromUnit == nil {
		return true, fmt.Errorf("unit %s is kept in a ConfigMap already, by link %s, whose unit you cannot see", unit.Slug, l.Link.Slug)
	}
	name := ""
	if l.Link.UpdateType == configmaps.InsertUpdateType {
		if l.Link.ManualBindings != nil {
			for _, b := range *l.Link.ManualBindings {
				if b.NeededResource != nil && b.NeededResource.ResourceType == configMapResourceType {
					name = b.NeededResource.ResourceName
					if i := strings.LastIndex(name, "/"); i >= 0 {
						name = name[i+1:]
					}
				}
			}
		}
	} else {
		data, err := fetchUnitData(l.FromUnit.SpaceID, l.FromUnit.UnitID)
		if err != nil {
			return true, err
		}
		if immutable, _ := configMapIsImmutable(data); immutable {
			return true, fmt.Errorf("unit %s is rendered already, as an immutable ConfigMap into unit %s by link %s, so nothing was created",
				unit.Slug, l.FromUnit.Slug, l.Link.Slug)
		}
		configMap, _, _, err := findConfigMap(data, "")
		if err != nil {
			return true, fmt.Errorf("unit %s is rendered already, into unit %s by link %s, so nothing was created", unit.Slug, l.FromUnit.Slug, l.Link.Slug)
		}
		name = string(configMap.ResourceNameWithoutScope)
	}
	if name == "" {
		return true, fmt.Errorf("unit %s is written already, into unit %s by link %s, which names no ConfigMap", unit.Slug, l.FromUnit.Slug, l.Link.Slug)
	}
	if !quiet {
		tprint("Unit %s is kept in ConfigMap %s in unit %s already, by link %s", unit.Slug, name, l.FromUnit.Slug, l.Link.Slug)
	}
	return true, ensureHashLinks(l.FromUnit, name, "", "")
}

// configMapIsImmutable reports whether the ConfigMap in data is immutable.
func configMapIsImmutable(data string) (bool, error) {
	docs, err := gaby.ParseAll([]byte(data))
	if err != nil {
		return false, err
	}
	for _, doc := range docs {
		if doc == nil {
			continue
		}
		if kind, _ := doc.Path("kind").Data().(string); kind != "ConfigMap" {
			continue
		}
		if immutable, ok := doc.Path("immutable").Data().(bool); ok && immutable {
			return true, nil
		}
	}
	return false, nil
}

// createdVerb says what the command did to an entity it creates, or with --dry-run would do.
func createdVerb() string {
	if dryRun {
		return "Would create"
	}
	return "Created"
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

// renderConfigMapArguments are the arguments of render-configmap: immutable always, so that an
// immutable rendering's invocation is the one an upload creates, and as-key-value when it is asked
// for.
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

// createRenderedNamespaceLink creates the NeedsProvides link that fills the ConfigMap's namespace,
// cleared for clearance: for the guard of an Upsert link, which guards the whole ConfigMap it
// renders, the namespace included.
func createRenderedNamespaceLink(rendered, namespaceUnit *goclientnew.Unit, clearance *goclientnew.Clearance) (*goclientnew.Link, error) {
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
