// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"github.com/confighub/sdk/core/cubapi"
	"github.com/confighub/sdk/core/ocibundle"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/confighub/sdk/core/workerapi"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

type variantUploadOptions struct {
	component    string
	variant      string
	stage        string
	environment  string
	region       string
	layer        string
	owner        string
	spacePattern string
	space        string
	sourceName   string
	// backingUnitSpace is where the backing Units of the bundle's Space and Component documents go.
	backingUnitSpace string
	namespace        string
	createNamespace  bool
	target           string
	labels           []string
	annotations      []string
	spaceLabels      []string
	changeDesc       string
	changeWorkflow   string
	tag              string
	subgroup         string
	dryRun           bool
	replace          bool
	yes              bool
	clientPull       bool
	noClusterApp     bool

	// The old names of --unit-label and --unit-annotation, kept as deprecated aliases.
	deprecatedLabels      []string
	deprecatedAnnotations []string
}

var variantUploadArgs variantUploadOptions

var variantUploadCmd = &cobra.Command{
	Use:   "upload [flags] <file|dir|oci://ref|-> [<file|dir|oci://ref> ...]",
	Short: "Upload rendered Kubernetes resources into a Space as Units",
	Long: `Upload already-rendered Kubernetes manifests into a ConfigHub Space.

The input is a stream of rendered resources — from the installer, "kustomize build",
or "helm template" — supplied as files, directories (walked for .yaml, .yml, .json,
.env, .properties, .toml, and .ini files, and README.md), "-" for
stdin, or an "oci://" reference to a manifest bundle. This command does not render
anything; it ingests what you give it.

An oci:// input is pulled by the server, which records the digest it read on the Space.
The bundle is a standard OCI image artifact (a tar or tar+gzip layer of configuration
files, as "cub release publish" and Flux produce, or individual file layers as "oras
push" produces). The pull is anonymous, so the bundle has to be public. An oci:// input
pulled by the server must be the only input. With --client-pull, cub pulls it instead,
for a registry this machine can reach and the server cannot, such as one on a private
network; it can then be combined with other inputs.

The server does the work: it splits the bundle into resources and makes the Space's
Units, Links, and Invocations match it. Every resource becomes its own Unit, named
after the resource rather than the file it came from — a workload keeps its bare name
("backend"), and everything else takes its kind as a suffix ("backend-service").

Uploading is create-or-update, always. The first upload and every later one go through
the same path, so there is no separate "re-upload" mode and nothing to remember between
runs:

  create      the resource is new, so a Unit is created for it.
  update      the source changed since it last wrote that Unit, so the new content is
              3-way merged into it. Changes made in ConfigHub since — a set- function,
              a hand edit, a needs/provides binding — survive, and anything the merge
              had to withhold is reported as a conflict. With --replace, the Unit is
              written with the file's content instead, whether or not the source
              changed, and changes made in ConfigHub are overwritten unless they are
              guarded.
  unchanged   the source has not changed, so nothing is written.
  empty       the resource is gone from the bundle, so the Unit's data is emptied.
  revive      an emptied resource is back, so the whole resource is applied to the
              same Unit.
  adopt       a Unit that already held exactly this resource is taken over, keeping
              its UnitID, its slug, and its history.

Nothing is ever deleted. A resource the bundle no longer contains empties its Unit
instead, so the Unit keeps its identity, its links, and its history, and the next
Release withdraws the object from the cluster. On a cluster wired with "cub cluster up"
or "cub cluster attach" with Argo CD or Flux, it is withdrawn only when the deployment's
Argo CD Application or Flux Kustomization has prune: given by "cub cluster up --prune",
"cub cluster attach --prune" or "cub variant create --prune". Without it, the object
stays running. Sveltos always withdraws it. Emptying is what "--yes" confirms:
without it, an upload whose plan empties Units asks first.

Ownership is a label. Every Unit, Link, and Invocation an upload writes is labeled
with its source name (--source-name, defaulting to --component), and a Unit belonging
to another source, or to no source, is never written or emptied — so one Space can
hold several sources and hand-written Units side by side.

A rendered Secret with values in data or stringData is never uploaded: apply it
out-of-band. One with neither, as charts create for a controller to fill in on the
cluster, is uploaded like any other resource. An AppConfig ConfigMap (carrying the
confighub.com/toolchain annotation) is expanded into an AppConfig data Unit holding the
file and a Unit for the ConfigMap. A mutable one holding the file under one key becomes a
ConfigMap Unit of its own, without that key, and an Insert link that writes the AppConfig
Unit's file to the key; the link guards the key with Link=Insert, so another change to it
has to be cleared for that. An immutable one, or one rendered as key-value pairs, is
rendered into a placeholder Unit by a render-configmap Invocation and an Upsert link,
which guards what it renders with Link=Upsert. Uploading again to a Space where an
earlier upload rendered a mutable file ConfigMap moves it to an Insert link: the Upsert
link and the Invocation are archived, the placeholder Unit is kept, and the response
reports each step. A file
holding application configuration rather than Kubernetes resources — a .properties,
.env, .toml, or .ini file, or YAML or JSON with no apiVersion and kind — becomes one
unreleasable AppConfig Unit, named by its configHub.configName or else by its path
(config/app.properties becomes config-app). A YAML file mixing the two is refused.
A README.md becomes an unreleasable AppConfig/Text Unit named README.md, which the UI
shows as the Variant's Readme.

A pod template that uses mutable ConfigMaps from the bundle gets a hash annotation for
each, hash.confighub.com/<configmap>, which is filled with that ConfigMap's hash so the
pods roll when it changes. The annotation starts empty, and the upload creates a
TransformPaths link from the workload's Unit to the ConfigMap's, beside the
Needs/Provides one, that hashes the ConfigMap's data and binaryData with get-hash and
writes the annotation. Variants get copies of the link, so each variant's annotation
follows its own ConfigMap. A ConfigMap rendered immutable gets none, since its name
changes with its content, and an annotation the source already fills is left alone. The
annotations are added by the set-configmap-hash-annotations function, which can be run
on workloads that weren't uploaded too. For immutable renderings the upload creates a prune-configmaps Trigger,
labeled Pack: configmaps, in a Space that runs its own Triggers and doesn't already run
one. A Space selecting its Triggers from elsewhere is told it is missing instead.

Links between Units are inferred from references, label selectors, and custom-resource
→ CRD relationships. Because ConfigHub does not break dependency cycles, any cycle in
the inferred links is broken — the weakest edge is dropped (a selector before a
reference; a cross-scope reference before a same-namespace one) — and reported.

The Space is created if missing, in the Component --component names, and stamped with
the well-known labels from --variant, --stage, --environment, --region, and --layer, and
any other labels given with --space-label. --component is required; --variant defaults
to "base", since an upload normally seeds the base that variants are created from. The
Space slug comes from --space-pattern (a Go template over .Labels), or from --space to
set it explicitly. --unit-label and --unit-annotation set labels and annotations on
every written Unit.

When the upload creates the Space and --target is a cub-cluster target (one "cub cluster up"
or "cub cluster attach" made), it also adds the Unit that deploys the Space to the cluster's
apps space, as "cub variant create --target" does: an Argo CD Application, a Sveltos
ClusterProfile, or a Flux OCIRepository and Kustomization. An upload into a Space that already
exists adds none. Use --no-cluster-app to skip it.

A Space is a Variant of one Component. An upload into a Space that is already a Variant
of a different Component is refused, dry run included, rather than moving the Space; to
move it on purpose, run "cub space update --patch <space> --component <component>" first.

--owner sets the Owner label of the Component, not of the Space, once the upload has
succeeded. A Component's owner is its own Owner label, or else the Owner label all of
its Spaces share. When the Component already has a different owner, the upload is
refused before anything is written, and the error gives the
"cub component update --patch <component> --label Owner=<owner>" command that changes
it. When it has the same owner, the Component's label is written only if it is missing.
An owner the server would refuse, for its value or for your permissions, is also refused
before anything is written. With --dry-run, --owner is checked and the label it would set
is printed.

--namespace is the release namespace, as in "helm template -n": where namespaced
resources that name no namespace, and cluster-scoped resources, belong. It has no
default. Charts write the namespace into places set-namespace cannot reach — ConfigMap
data, flags, annotations, webhook references — so render with the real namespace rather
than substituting one afterwards. --create-namespace synthesizes the Namespace resource
when the bundle lacks it; it is off by default, because a bare Namespace has none of the
pod-security labels, NetworkPolicy, ResourceQuota, or LimitRange that make a namespace
usable, and the platform normally provisions those together.

The writes are recorded in a ChangeSet, so an entire upload can be rolled back with the
"cub unit restore Before:ChangeSet:<slug>" command printed at the end.

The writes take the options a unit update does, and every Unit write of the upload carries
them: creates, merges, revivals, adoptions, and empties. --clearance names the guarded
reasons the writes are cleared for, and a guarded path it does not cover is withheld and
reported as a conflict; --subgroup is recorded on each write's mutations. --tag marks the
revision each Unit the upload writes is left at, created Units included, and leaves Units it
does not change untagged. An upload with a Unit to write that the tag already marks is
refused before anything is written.

Once the upload is written, it waits for the Triggers of the Units it wrote to finish, as
other commands that write Units do, and reports the ValidationErrors and ValidationWarnings
they found; a release published after it then bundles what the Triggers checked. The server
closes the upload's changeset once the Triggers and link resolves that follow its writes have
finished, and when that takes longer than the upload waits for them, this command waits for
the close too, within --timeout. Pass --wait=false to return as soon as the upload is written.

Use --dry-run to see what would be created, updated, emptied, revived, or adopted
without changing anything. Add -o mutations to see what the upload changes, or would change,
in each Unit, path by path with the values on both sides.

Examples:
` + "```" + `
  # Upload a kustomize build into a derived Space slug "web-base".
  kustomize build overlays/base | cub variant upload --component web --variant base - \
    --change-desc "Upload the web base"

  # Into an explicit Space, bound to a target.
  cub variant upload --component web --variant prod --space web-prod \
    --target web-prod/cluster ./rendered/ --change-desc "Upload the rendered web manifests"

  # Helm output, rendered with the real namespace and uploaded into it.
  helm template myapp ./chart -n myapp | cub variant upload \
    --component myapp --variant prod --environment Prod --namespace myapp - \
    --change-desc "Upload myapp for prod"

  # Seed a base from a published OCI manifest bundle.
  cub variant upload --component cubbychat --variant base \
    oci://ghcr.io/confighub/configs/cubbychat --change-desc "Upload cubbychat 1.0"

  # Upload a newer bundle. Changed Units are merged, preserving edits made in
  # ConfigHub since; resources the bundle dropped have their Units emptied.
  cub variant upload --component cubbychat --variant base --yes \
    oci://ghcr.io/confighub/configs/cubbychat:v2 --change-desc "Upload cubbychat 2.0"

  # Pull from a registry only this machine can reach.
  cub variant upload --client-pull --component web --variant base \
    oci://registry.internal:5000/configs/web:1.2.0 --change-desc "Upload web 1.2.0"

  # Upload a release, tagging what it writes and taking guarded paths owned by the
  # platform team.
  cub variant upload --component cubbychat --variant base --yes \
    --tag cubbychat-base/v2 --clearance owner=platform \
    oci://ghcr.io/confighub/configs/cubbychat:v2 --change-desc "Upload cubbychat 2.0"

  # Preview that upload first, with the values it would change.
  cub variant upload --dry-run -o mutations --component cubbychat --variant base \
    oci://ghcr.io/confighub/configs/cubbychat:v2
` + "```" + `
`,
	Args: cobra.MinimumNArgs(1),
	RunE: variantUploadCmdRun,
}

func init() {
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.component, "component", "", "slug of the Component the Space is a Variant of, created if it does not exist (required)")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.variant, "variant", "base", "value for the well-known \"Variant\" Space label")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.stage, "stage", "", "value for the well-known \"Stage\" Space label (e.g. Canary)")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.environment, "environment", "", "value for the well-known \"Environment\" Space label (e.g. Prod)")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.region, "region", "", "value for the well-known \"Region\" Space label (e.g. us-east1)")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.layer, "layer", "", "value for the well-known \"Layer\" Space label (e.g. App)")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.owner, "owner", "", "set the \"Owner\" label on the Component, not on the Space; refused when the Component already has a different owner (e.g. Engineering)")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.spacePattern, "space-pattern", "template:{{.Component.Slug}}-{{.Labels.Variant}}", "Go template (prefix 'template:') for the Space slug, evaluated over .Component and .Labels")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.space, "space", "", "explicit Space slug; overrides --space-pattern")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.backingUnitSpace, "backing-unit-space", "", "space, by slug, for the backing Units of the bundle's Space and Component documents, which are in no space of their own; required with either")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.sourceName, "source-name", "", "ownership name for the Units, Links, and Invocations this upload writes; defaults to --component")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.namespace, "namespace", "", "the release namespace: where namespaced resources that name no namespace, and cluster-scoped resources, belong")
	variantUploadCmd.Flags().BoolVar(&variantUploadArgs.createNamespace, "create-namespace", false, "synthesize the release Namespace resource if the bundle does not contain it and it is not built in (default, kube-system, ...)")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.target, "target", "", "the Space's release Target, which its releases publish its releasable Units for, in <target-slug> or <space-slug>/<target-slug> form")
	variantUploadCmd.Flags().StringSliceVar(&variantUploadArgs.spaceLabels, "space-label", nil, "label key=value to set on the Space (repeatable); it may not name a label another flag sets, such as Component")
	variantUploadCmd.Flags().StringSliceVar(&variantUploadArgs.labels, "unit-label", nil, "label key=value to set on every written Unit (repeatable)")
	variantUploadCmd.Flags().StringSliceVar(&variantUploadArgs.annotations, "unit-annotation", nil, "annotation key=value to set on every written Unit (repeatable)")
	variantUploadCmd.Flags().StringSliceVar(&variantUploadArgs.deprecatedLabels, "label", nil, "label key=value to set on every written Unit (repeatable)")
	variantUploadCmd.Flags().StringSliceVar(&variantUploadArgs.deprecatedAnnotations, "annotation", nil, "annotation key=value to set on every written Unit (repeatable)")
	_ = variantUploadCmd.Flags().MarkDeprecated("label", "use --unit-label")
	_ = variantUploadCmd.Flags().MarkDeprecated("annotation", "use --unit-annotation")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.changeDesc, "change-desc", "", "change description recorded on each written Unit")
	requireForAgents(variantUploadCmd, "change-desc")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.changeWorkflow, "change-workflow", "", "ChangeWorkflow (slug, space/slug, or UUID) governing the changeset the upload records its writes in, which a space whose Component requires one needs; a governed changeset is left open, since closing it is gated")
	addMergeClearanceFlag(variantUploadCmd)
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.tag, "tag", "", "tag (slug, space/slug, or UUID) to put on the revision each Unit the upload writes is left at")
	variantUploadCmd.Flags().StringVar(&variantUploadArgs.subgroup, "subgroup", "", "category recorded on the mutations of each Unit write of the upload: alphanumeric, at most 64 characters")
	variantUploadCmd.Flags().BoolVar(&variantUploadArgs.replace, "replace", false, "write each file's content into its Unit instead of merging it; changes made in ConfigHub are overwritten unless guarded, and entity documents are still merged")
	variantUploadCmd.Flags().BoolVar(&variantUploadArgs.dryRun, "dry-run", false, "report what the upload would create, update, empty, revive, or adopt, and exit without changing anything")
	variantUploadCmd.Flags().BoolVar(&variantUploadArgs.yes, "yes", false, "do not ask for confirmation when the upload would empty Units")
	variantUploadCmd.Flags().BoolVar(&variantUploadArgs.clientPull, "client-pull", false, "pull oci:// inputs on this machine rather than having the server pull them, for a registry the server cannot reach")
	variantUploadCmd.Flags().BoolVar(&variantUploadArgs.noClusterApp, "no-cluster-app", false, "skip adding the Argo CD Application, Sveltos ClusterProfile, or Flux OCIRepository and Kustomization, when the upload creates its Space with a cub-cluster --target")
	variantUploadCmd.Flags().StringVarP(&outputFormat, "output", "o", "",
		"output format: mutations, to show what the upload changes, or would change, in each Unit, path by path with the values on both sides")
	enableWaitFlag(variantUploadCmd)
	variantCmd.AddCommand(variantUploadCmd)
	groupFlags(variantUploadCmd, "space", "owner", "environment", "region", "stage", "layer", "space-label", "space-pattern")
	groupFlags(variantUploadCmd, "units", "unit-annotation", "unit-label")
}

// variantUploadReservedLabels are the Space labels upload sets through a flag of its own, each
// mapped to that flag, which --space-label may not name.
var variantUploadReservedLabels = map[string]string{
	"Component":   "--component",
	"Variant":     "--variant",
	"Stage":       "--stage",
	"Environment": "--environment",
	"Region":      "--region",
	"Layer":       "--layer",
	"Owner":       "--owner, which sets it on the Component",
}

func variantUploadCmdRun(cmd *cobra.Command, args []string) error {
	a := &variantUploadArgs
	if kind := effectiveOutput().Kind; kind != OutputDefault && kind != OutputMutations {
		return fmt.Errorf("cub variant upload supports only -o mutations")
	}
	if a.component == "" && !strings.Contains(a.variant, "/") {
		return fmt.Errorf("--component is required, or name it in --variant as <component>/<variant>")
	}
	qualifier, variantName, err := qualifiedVariant(a.component, a.variant)
	if err != nil {
		return err
	}
	a.component, a.variant = qualifier, variantName

	a.labels = append(a.labels, a.deprecatedLabels...)
	a.annotations = append(a.annotations, a.deprecatedAnnotations...)
	if err := checkSpaceLabelFlags(a.spaceLabels, variantUploadReservedLabels); err != nil {
		return err
	}

	labels, err := uploadSpaceLabels(a)
	if err != nil {
		return err
	}
	owner, err := checkUploadOwner(a.component, a.owner)
	if err != nil {
		return err
	}

	component := goclientnew.UploadComponentRequest{
		Name:             a.component,
		SourceName:       a.sourceName,
		Namespace:        a.namespace,
		CreateNamespace:  a.createNamespace,
		Space:            a.space,
		BackingUnitSpace: a.backingUnitSpace,
	}
	if component.UnitLabels, err = keyValueMap(a.labels, "--unit-label"); err != nil {
		return err
	}
	if component.UnitAnnotations, err = keyValueMap(a.annotations, "--unit-annotation"); err != nil {
		return err
	}

	// The target is resolved here because a bare slug is scoped to the Space this
	// upload writes to, which the client is the one that knows how to name.
	if a.target != "" {
		spaceSlug := a.space
		if spaceSlug == "" {
			spaceComponent, componentErr := uploadComponent(a.component)
			if componentErr != nil {
				return componentErr
			}
			if spaceSlug, err = renderSpacePattern(a.spacePattern, spaceComponent, labels); err != nil {
				return err
			}
			spaceSlug = makeSlug(spaceSlug)
		}
		id, resolveErr := resolveUploadTarget(spaceSlug, a.target)
		if resolveErr != nil {
			return resolveErr
		}
		targetID, parseErr := uuid.Parse(id)
		if parseErr != nil {
			return fmt.Errorf("target %q resolved to an unparseable ID %q: %w", a.target, id, parseErr)
		}
		component.TargetID = &targetID
	}

	req := goclientnew.UploadRequest{
		Components:        []goclientnew.UploadComponentRequest{component},
		SpaceLabels:       labels,
		SpacePattern:      strings.TrimPrefix(a.spacePattern, "template:"),
		ChangeDescription: a.changeDesc,
		Subgroup:          a.subgroup,
		Replace:           a.replace,
		Source: &goclientnew.UploadSourceInfo{
			Ref:           uploadSourceDescription(args),
			Client:        "cub",
			ClientVersion: Version,
		},
	}
	if a.changeWorkflow != "" {
		changeWorkflowID, err := resolveChangeWorkflowID(a.changeWorkflow)
		if err != nil {
			return fmt.Errorf("failed to resolve --change-workflow: %w", err)
		}
		req.ChangeWorkflowID = &changeWorkflowID
	}
	if len(changeClearance) > 0 {
		clearance, clearanceErr := parseClearanceSpecs(changeClearance)
		if clearanceErr != nil {
			return clearanceErr
		}
		req.Clearance = &clearance
	}
	if a.tag != "" {
		tagID, tagErr := resolveTagID(a.tag)
		if tagErr != nil {
			return fmt.Errorf("failed to get tag: %w", tagErr)
		}
		req.TagID = &tagID
	}
	serverPull, err := uploadServerPull(args, a.clientPull)
	if err != nil {
		return err
	}
	usedStdin := false
	if serverPull {
		req.Source.Pull = true
	} else {
		files, digest, stdin, collectErr := collectUploadFiles(args)
		if collectErr != nil {
			return collectErr
		}
		if len(files) == 0 {
			return fmt.Errorf("no configuration files found in the input")
		}
		req.Files = files
		req.Source.Digest = digest
		usedStdin = stdin
	}

	// Emptying a Unit withdraws what it deployed, so an upload that would empty
	// anything is confirmed first. The plan comes from a dry run, which is the
	// same code path the apply takes, so what is confirmed is what happens.
	if !a.dryRun && !a.yes {
		preview, previewErr := cubapi.Upload(ctx, cubClient, req, true)
		if previewErr != nil {
			return previewErr
		}
		if err := confirmUploadEmpties(preview, usedStdin); err != nil {
			return err
		}
		// The upload writes the bundle that was confirmed, even if the tag has
		// moved since the preview pulled it.
		if serverPull {
			req.Source.Digest = preview.SourceDigest
		}
	}

	var with []func(*goclientnew.UploadParams)
	if shouldDisplayMutations() {
		with = append(with, cubapi.WithUploadDiff)
	}
	result, err := cubapi.Upload(ctx, cubClient, req, a.dryRun, with...)
	if err != nil {
		return err
	}
	if serverPull && result.SourceDigest != "" {
		tprint("Pulled %s (%s)", req.Source.Ref, result.SourceDigest)
	}
	reportUploadResult(result)
	displayUploadConflicts(result, a.dryRun)
	if shouldDisplayMutations() {
		displayUploadDiffs(result)
	}
	if a.dryRun {
		owner.reportDryRun()
		return nil
	}
	reportUploadRevert(result)
	if component.TargetID != nil && !a.noClusterApp {
		if err := createUploadClusterApp(cmd.OutOrStdout(), result, *component.TargetID); err != nil {
			return err
		}
	}
	if err := owner.apply(); err != nil {
		return err
	}
	if wait {
		if err := awaitUploadTriggers(result); err != nil {
			return err
		}
		awaitUploadChangeSetsClosed(result)
	}
	return nil
}

// awaitUploadChangeSetsClosed waits, within the wait for Triggers, for the server to close each
// ChangeSet the upload left open because the Triggers and Link resolves that follow its writes had
// not finished. Until it closes, a write to one of its Units has to name it, so a script that writes
// them next would be refused.
func awaitUploadChangeSetsClosed(result *goclientnew.UploadResult) {
	for _, c := range result.Components {
		for _, s := range c.Spaces {
			if !s.ChangeSetOpen || s.ChangeSetOpenReason != "Unsettled" || s.ChangeSetID == nil {
				continue
			}
			ref := s.ChangeSetID.String()
			closed := false
			for {
				cs, err := cubapi.ResolveChangeSet(ctx, cubClient, cubapi.RefFromID(*s.ChangeSetID), cubapi.ResolveOpts{})
				if err == nil && cs.ChangeSet != nil {
					ref = cs.ChangeSet.Slug
					if cs.ChangeSet.State == "Closed" {
						closed = true
						break
					}
				}
				remaining := time.Until(triggersWaitDeadline())
				if remaining <= 0 {
					break
				}
				time.Sleep(min(2*pollIntervalMax, remaining))
			}
			if closed {
				if showProgress() {
					tprint("Changeset %s closed once the triggers and link resolves that follow the upload finished.", ref)
				}
				continue
			}
			tprint("Changeset %s is still open: the server closes it once the triggers and link resolves that follow the upload have finished.", ref)
			tprint("Until then, a write to its units has to name it.")
		}
	}
}

// awaitUploadTriggers waits for the Triggers of the Units the upload wrote to finish. A Link the
// upload made or changed re-runs the Triggers of the Unit it is from, so that Unit is waited for
// too, even when its data is unchanged.
func awaitUploadTriggers(result *goclientnew.UploadResult) error {
	var written []unitToAwait
	for _, c := range result.Components {
		for _, s := range c.Spaces {
			if s.SpaceID == nil {
				continue
			}
			linkedFrom := map[string]bool{}
			for _, l := range s.Links {
				if l.Error == nil && (l.Action == "Create" || l.Action == "Update") {
					linkedFrom[l.FromUnit] = true
				}
			}
			for _, u := range s.Units {
				if u.Error == nil && u.UnitID != nil && (u.Action != "Unchanged" || linkedFrom[u.Slug]) {
					written = append(written, unitToAwait{unitID: *u.UnitID, spaceID: *s.SpaceID, revisionNum: u.HeadRevisionNum})
				}
			}
		}
	}
	awaitUnitsTriggers(written)
	return nil
}

// createUploadClusterApp adds the Unit that deploys each Space the upload created
// to its cluster's apps Space, when the target is a cub-cluster target, as "cub
// variant create --target" does. Only a created Space gets one, so a later upload
// into it does not try to create the Unit again.
func createUploadClusterApp(out io.Writer, result *goclientnew.UploadResult, targetID uuid.UUID) error {
	var target *goclientnew.Target
	for _, c := range result.Components {
		for _, s := range c.Spaces {
			if s.Action != "Create" || s.SpaceID == nil {
				continue
			}
			if target == nil {
				var err error
				if target, err = resolveTargetCore(targetID.String(), "", "*"); err != nil {
					return err
				}
			}
			space := &goclientnew.Space{SpaceID: *s.SpaceID, Slug: s.SpaceSlug}
			if _, err := createVariantClusterApp(out, target, space, targetID, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// uploadSpaceLabels are the labels the upload stamps on its Space: the Variant label, the
// well-known labels with flags of their own, and --space-label. The owner is not one of them,
// since --owner belongs to the Component.
func uploadSpaceLabels(a *variantUploadOptions) (map[string]string, error) {
	labels := map[string]string{
		"Variant": a.variant,
	}
	for _, kv := range a.spaceLabels {
		key, value, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, fmt.Errorf("--space-label must be key=value: %s", kv)
		}
		labels[key] = value
	}
	for flag, value := range map[string]string{
		"Stage": a.stage, "Environment": a.environment, "Region": a.region, "Layer": a.layer,
	} {
		if value != "" {
			labels[flag] = value
		}
	}
	return labels, nil
}

// uploadOwner is what --owner does to the upload's Component, decided before the upload.
type uploadOwner struct {
	componentSlug string
	owner         string
	// set is whether the Component's Owner label is written.
	set bool
}

// checkUploadOwner checks --owner against the Component before anything is written. A
// Component the upload has yet to create has no owner, so --owner passes and is set on it
// afterwards. The write --owner needs is tried as a dry run too, a create with the label for a
// missing Component and a patch for an existing one, so a value or a permission the server
// refuses stops the upload before it starts.
func checkUploadOwner(componentSlug, owner string) (*uploadOwner, error) {
	result := &uploadOwner{componentSlug: componentSlug, owner: owner}
	if owner == "" {
		return result, nil
	}
	if err := validateOwnerValue(owner); err != nil {
		return nil, err
	}
	entity, err := resolveComponent(componentSlug, "*")
	if err != nil {
		if !cubapi.IsNotFoundError(err) {
			return nil, err
		}
		if err := dryRunCreateComponentOwner(componentSlug, owner); err != nil {
			return nil, fmt.Errorf("--owner cannot create component %s with the Owner label: %w", componentSlug, err)
		}
		result.set = true
		return result, nil
	}
	if result.set, err = checkComponentOwner(entity.Component, owner); err != nil {
		return nil, err
	}
	if result.set {
		if err := applyComponentOwner(entity.Component.ComponentID, owner, true); err != nil {
			return nil, fmt.Errorf("--owner cannot set the Owner label of component %s: %w", componentSlug, err)
		}
	}
	return result, nil
}

// reportDryRun prints what --owner would do.
func (o *uploadOwner) reportDryRun() {
	switch {
	case o.owner == "":
	case o.set:
		tprint("Would set the Owner label of component %s to %q.", o.componentSlug, o.owner)
	default:
		tprint("Component %s already has owner %q.", o.componentSlug, o.owner)
	}
}

// apply writes the Component's Owner label after a successful upload, which has created the
// Component if it was missing.
func (o *uploadOwner) apply() error {
	if !o.set {
		return nil
	}
	wrote, err := writeComponentOwner(o.componentSlug, o.owner)
	if err != nil {
		return componentOwnerNotSet("the uploaded variant", o.componentSlug, o.owner, err)
	}
	if wrote {
		tprint("Set the Owner label of component %s to %q", o.componentSlug, o.owner)
	}
	return nil
}

// uploadServerPull reports whether the server pulls the upload's input: an
// oci:// input does unless clientPull is set. The server takes either one
// reference or files, so a reference it pulls cannot be combined with other inputs.
func uploadServerPull(inputs []string, clientPull bool) (bool, error) {
	if clientPull {
		return false, nil
	}
	hasRef := false
	for _, in := range inputs {
		if ocibundle.IsRef(in) {
			hasRef = true
		}
	}
	if !hasRef {
		return false, nil
	}
	if len(inputs) > 1 {
		return false, fmt.Errorf("an oci:// input is pulled by the server and must be the only input; " +
			"pass --client-pull to pull it on this machine and combine it with other inputs")
	}
	return true, nil
}

// maxUploadSourceDescription bounds the source string recorded for the upload so
// a long input list can't push the resulting change description past the
// server's LastChangeDescription limit.
const maxUploadSourceDescription = 512

// uploadSourceRef renders one input the way the user named it — an oci:// ref or
// a path rather than the temp directory it is extracted into, "stdin" for "-"
// (matching what "unit create" records for stdin input).
func uploadSourceRef(input string) string {
	if input == "-" {
		return "stdin"
	}
	return input
}

// uploadSourceDescription renders the upload's inputs the way the user named
// them, joined into the single string recorded as the upload's source.
func uploadSourceDescription(inputs []string) string {
	parts := make([]string, 0, len(inputs))
	for _, in := range inputs {
		parts = append(parts, uploadSourceRef(in))
	}
	return truncateWithEllipsis(strings.Join(parts, ", "), maxUploadSourceDescription)
}

// collectUploadFiles reads every input into memory as bundle files. The server
// splits them into resources, so the client only has to name each file the way
// the bundle's author did. It also reports the resolved digest of an oci:// input
// and whether stdin was consumed.
func collectUploadFiles(inputs []string) (files []goclientnew.UploadRequestFile, digest string, usedStdin bool, err error) {
	add := func(path, content string) {
		files = append(files, goclientnew.UploadRequestFile{Path: path, Content: content})
	}

	for _, in := range inputs {
		switch {
		case in == "-":
			data, readErr := io.ReadAll(os.Stdin)
			if readErr != nil {
				return nil, "", usedStdin, fmt.Errorf("read stdin: %w", readErr)
			}
			usedStdin = true
			add("stdin.yaml", string(data))

		case ocibundle.IsRef(in):
			// Local registry credentials are deliberately not used: ghcr.io denies
			// (403) a request presenting an expired or revoked credential even for a
			// public package, so an expired local login would break, differently on
			// every machine, pulls that work with no credentials.
			bundle, pullErr := ocibundle.Pull(ctx, in, "", ocibundle.Options{
				UserAgent:         "cub/" + Version,
				PlainHTTPLoopback: true,
				Include:           isUploadFile,
			})
			if pullErr != nil {
				return nil, "", usedStdin, pullErr
			}
			tprint("Pulled %s (%s)", in, bundle.Digest)
			digest = bundle.Digest
			for _, f := range bundle.Files {
				add(f.Path, string(f.Content))
			}

		default:
			info, statErr := os.Stat(in)
			if statErr != nil {
				return nil, "", usedStdin, statErr
			}
			if info.IsDir() {
				if walkErr := walkUploadDir(in, add); walkErr != nil {
					return nil, "", usedStdin, walkErr
				}
				continue
			}
			data, readErr := os.ReadFile(in)
			if readErr != nil {
				return nil, "", usedStdin, readErr
			}
			// The bundle names its own files, so a path that escapes the bundle,
			// or names an absolute location, is not sent.
			add(filepath.Base(in), string(data))
		}
	}
	return files, digest, usedStdin, nil
}

// walkUploadDir adds every configuration file under dir, named relative to dir so the
// paths read as the bundle's own layout rather than as wherever it was unpacked.
func walkUploadDir(dir string, add func(path, content string)) error {
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !isUploadFile(path) {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			rel = filepath.Base(path)
		}
		add(filepath.ToSlash(rel), string(data))
		return nil
	})
}

// readmeFile is uploaded as an AppConfig/Text Unit of the same name, which the UI
// shows as the Variant's Readme.
const readmeFile = "README.md"

// isUploadFile reports whether a file is one the server classifies: YAML or JSON,
// an AppConfig format's extension, or a README.md. Text is the exception, as it
// is on the server: ".txt" is too common in a directory to send every such file,
// and a README is the one Text file a bundle names on purpose. Anything else in
// a directory is skipped rather than sent.
func isUploadFile(path string) bool {
	if filepath.Base(path) == readmeFile {
		return true
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".yml" {
		return true
	}
	for toolchain, toolchainExt := range workerapi.AppConfigFileExtensions {
		if ext == toolchainExt && toolchain != workerapi.ToolchainAppConfigText {
			return true
		}
	}
	return false
}

// keyValueMap parses repeated key=value flags into a map.
func keyValueMap(values []string, flag string) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(values))
	for _, kv := range values {
		key, value, ok := strings.Cut(kv, "=")
		if !ok {
			return nil, fmt.Errorf("%s must be key=value: %s", flag, kv)
		}
		out[key] = value
	}
	return out, nil
}

// confirmUploadEmpties asks before an upload withdraws anything. The Units are
// emptied rather than deleted, but their resources leave the cluster on the next
// Release, which is the part worth confirming.
func confirmUploadEmpties(preview *goclientnew.UploadResult, usedStdin bool) error {
	var emptied []string
	for _, c := range preview.Components {
		for _, s := range c.Spaces {
			for _, u := range s.Units {
				if u.Action == "Empty" {
					emptied = append(emptied, u.Slug)
				}
			}
		}
	}
	// The bundle arrived on stdin, so there is no console left to ask on.
	noConsole := ""
	if usedStdin {
		noConsole = "the bundle was read from stdin, so there is no input left to confirm on"
	} else if IsAgent {
		noConsole = noPromptReason()
	}
	return confirmEmpties(emptied, "the bundle", noConsole)
}

// confirmEmpties lists the Units an upload would empty, as what no longer has
// their resources, and asks before going ahead. noConsole, when set, says why
// there is no one to ask, and refuses.
func confirmEmpties(emptied []string, what, noConsole string) error {
	if len(emptied) == 0 {
		return nil
	}

	tprint("This upload empties %d Unit(s) whose resources are no longer in %s:", len(emptied), what)
	for _, slug := range emptied {
		tprint("  - %s", slug)
	}
	tprint("Their resources are withdrawn from the cluster by the next Release. Nothing is deleted.")

	if noConsole != "" {
		return cubapi.Refused(cubapi.RefusedBySafeguard, fmt.Errorf("refusing to empty %d Unit(s): %s; pass --yes", len(emptied), noConsole))
	}
	tprint("")
	fmt.Print("Continue? [y/N]: ")
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return fmt.Errorf("read confirmation: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return nil
	default:
		return fmt.Errorf("cancelled")
	}
}

// reportUploadResult prints what the upload did, or would do.
func reportUploadResult(result *goclientnew.UploadResult) {
	if result.DryRun {
		tprint("Dry run: nothing was written.")
	}
	for _, c := range result.Components {
		for _, s := range c.Spaces {
			tprint("Space %s (%s)", s.SpaceSlug, s.Action)
			unchanged := 0
			for _, u := range s.Units {
				if u.Error != nil {
					tprint("  %-9s %s: %s", "FAILED", u.Slug, errString(u.Error))
					continue
				}
				// Written, or left as it was, but its rendering is not set up.
				if u.RenderingError != nil {
					tprint("  %-9s %s: %s", u.Action, u.Slug, errString(u.RenderingError))
					continue
				}
				if u.Action == "Unchanged" {
					unchanged++
					continue
				}
				tprint("  %-9s %s", u.Action, u.Slug)
			}
			if unchanged > 0 {
				tprint("  %-9s %d Unit(s)", "Unchanged", unchanged)
			}
			for _, l := range s.Links {
				if l.Error != nil {
					tprint("  link FAILED %s -> %s: %s", l.FromUnit, l.ToUnit, errString(l.Error))
					continue
				}
				switch l.Action {
				case "Create":
					tprint("  linked    %s -> %s (%s)", l.FromUnit, l.ToUnit, l.Reason)
				case "Update":
					tprint("  updated   link %s -> %s (%s)", l.FromUnit, l.ToUnit, l.Reason)
				case "Archive":
					tprint("  archived  link %s -> %s (%s)", l.FromUnit, l.ToUnit, l.Reason)
				}
			}
			for _, inv := range s.Invocations {
				switch {
				case inv.Error != nil:
					tprint("  invocation FAILED %s: %s", inv.Slug, errString(inv.Error))
				case inv.Action == "Archive":
					tprint("  archived  invocation %s", inv.Slug)
				}
			}
			var missing []goclientnew.UploadTriggerResult
			for _, t := range s.Triggers {
				switch {
				case t.Error != nil:
					tprint("  trigger FAILED %s: %s", t.Slug, errString(t.Error))
				case t.Action == "Create":
					tprint("  trigger   %s (%s)", t.Slug, t.Function)
				case t.Action == "Update":
					tprint("  updated   trigger %s (%s)", t.Slug, t.Function)
				case t.Action == "Missing":
					missing = append(missing, t)
				}
			}
			if len(missing) > 0 {
				tprint("")
				tprint("Note: Space %s selects its Triggers from elsewhere, and none of them runs these", s.SpaceSlug)
				tprint("functions, which the uploaded configuration needs. Install them where the Space selects")
				tprint("Triggers from, as Mutation Triggers on Kubernetes/YAML:")
				for _, t := range missing {
					tprint("  - %s (%s)", t.Function, t.Slug)
				}
			}
			if len(s.Duplicates) > 0 {
				tprint("")
				tprint("Warning: these resources are also defined by other Units deployed to the same place,")
				tprint("which would fight over them. Decide which component owns each one:")
				for _, d := range s.Duplicates {
					others := make([]string, 0, len(d.Others))
					for _, o := range d.Others {
						others = append(others, o.SpaceSlug+"/"+o.UnitSlug)
					}
					tprint("  - %s (%s): also %s", d.Slug, d.Resource, strings.Join(others, ", "))
				}
			}
		}

		for _, b := range c.BrokenLinks {
			tprint("broke %s link %s -> %s to resolve cycle: %s",
				b.Kind, b.From, b.To, strings.Join(b.Cycle, " -> "))
		}
		if len(c.SkippedSecrets) > 0 {
			tprint("")
			tprint("Note: %d Secret(s) were NOT uploaded. Apply them out-of-band:", len(c.SkippedSecrets))
			for _, s := range c.SkippedSecrets {
				tprint("  - %s", s)
			}
		}
		if c.NamespaceCollision != nil {
			tprint("")
			tprint("Note: --create-namespace was given, but the bundle already carries Namespace %q,",
				c.NamespaceCollision.Namespace)
			tprint("so none was synthesized. The bundle's own Namespace is the one uploaded.")
		}
		if len(c.UnmatchedReferences) > 0 {
			tprint("")
			tprint("Note: the following references didn't resolve to any uploaded Unit (expected when the")
			tprint("target lives in the cluster, e.g. a Secret created out-of-band):")
			for _, u := range c.UnmatchedReferences {
				tprint("  - %s -> %s %q", u.FromUnit, u.TargetType, u.TargetName)
			}
		}
	}
}

// displayUploadConflicts prints what the upload could not apply to each Unit it wrote, or on a
// dry run would not.
func displayUploadConflicts(result *goclientnew.UploadResult, dryRun bool) {
	for _, c := range result.Components {
		for _, s := range c.Spaces {
			for i := range s.Units {
				if u := &s.Units[i]; u.Error == nil {
					displayWriteConflicts(s.SpaceSlug, u.Slug, u.Conflicts, dryRun)
				}
			}
		}
	}
}

// displayUploadDiffs prints what the upload changed, or on a dry run would change, in each Unit
// it wrote, from the Diff WithUploadDiff asked for.
func displayUploadDiffs(result *goclientnew.UploadResult) {
	for _, c := range result.Components {
		for _, s := range c.Spaces {
			for i := range s.Units {
				u := &s.Units[i]
				if u.Error != nil || u.Action == "Unchanged" {
					continue
				}
				tprintRaw("")
				displayUnitChanges(s.SpaceSlug+"/"+u.Slug, "upload", u.Diff)
			}
		}
	}
}

// reportUploadRevert prints how to roll back what an upload wrote to each Space:
// restoring the source's Units to before the upload's ChangeSet, which empties
// the Units it created and reverts the rest. A Space the upload did not write to
// has no ChangeSet.
func reportUploadRevert(result *goclientnew.UploadResult) {
	for _, c := range result.Components {
		for _, s := range c.Spaces {
			if s.ChangeSetID == nil {
				continue
			}
			ref := s.ChangeSetID.String()
			if cs, err := cubapi.ResolveChangeSet(ctx, cubClient, cubapi.RefFromID(*s.ChangeSetID), cubapi.ResolveOpts{}); err == nil && cs.ChangeSet != nil {
				ref = cs.ChangeSet.Slug
			}
			if s.ChangeSetOpen {
				tprint("")
				if s.ChangeSetOpenReason == "Unsettled" {
					tprint("Changeset %s was left open: the triggers and link resolves that follow the upload had not finished,", ref)
					tprint("and what they write belongs in it:")
					for _, unit := range s.ChangeSetUnsettled {
						tprint("  %s", unit)
					}
					tprint("The server closes it once they have.")
				} else {
					tprint("Changeset %s is governed by a ChangeWorkflow and was left open; close it with:", ref)
					tprint("  cub variant changeset close %s %s", s.SpaceSlug, ref)
				}
			}
			tprint("")
			tprint("Revert this upload of %s with:", s.SpaceSlug)
			tprint("  cub unit restore --space %s --where \"Labels.UploadSource = '%s'\" Before:ChangeSet:%s",
				s.SpaceSlug, c.SourceName, ref)
		}
	}
}

// errString renders a per-item error from the API response.
func errString(e *goclientnew.ResponseError) string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return "unknown error"
}

// uploadComponent is the Component the upload's Space is a Variant of: the one
// --component names, or, before the upload has created it, an unsaved one with
// that slug.
func uploadComponent(name string) (*goclientnew.Component, error) {
	entity, err := resolveComponent(name, "")
	if err != nil {
		if cubapi.IsNotFoundError(err) {
			return &goclientnew.Component{Slug: name}, nil
		}
		return nil, err
	}
	return entity.Component, nil
}

// renderSpacePattern evaluates a --space-pattern (optionally prefixed "template:")
// over the Space's Component and the well-known Space labels. The server renders
// the pattern itself; this is used only to scope a bare --target slug to the
// Space being written.
func renderSpacePattern(pattern string, component *goclientnew.Component, labels map[string]string) (string, error) {
	pattern = strings.TrimPrefix(pattern, "template:")
	t, err := template.New("space").Parse(pattern)
	if err != nil {
		return "", fmt.Errorf("invalid --space-pattern: %w", err)
	}
	var b strings.Builder
	data := struct {
		Component *goclientnew.Component
		Labels    map[string]string
	}{Component: component, Labels: labels}
	if err := t.Execute(&b, data); err != nil {
		return "", fmt.Errorf("evaluate --space-pattern: %w", err)
	}
	return strings.TrimSpace(b.String()), nil
}

// resolveUploadTarget resolves a --target ref to the TargetID UUID.
//
// A bare slug is scoped to the Space the upload writes to. A qualified ref or a
// UUID identifies the target on its own, so ParseRef handles both and the scope
// is left empty for them.
func resolveUploadTarget(unitSpace, targetRef string) (string, error) {
	spaceID := ""
	if !strings.Contains(targetRef, "/") {
		space, spaceErr := resolveSpace(unitSpace, "SpaceID,Slug")
		if spaceErr != nil {
			return "", spaceErr
		}
		spaceID = space.Space.SpaceID.String()
	}
	target, err := resolveTarget(targetRef, spaceID, "TargetID,Slug")
	if err != nil {
		return "", err
	}
	if target.Target == nil {
		return "", fmt.Errorf("target %q not found", targetRef)
	}
	return target.Target.TargetID.String(), nil
}
