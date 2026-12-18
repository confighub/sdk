# managerkit

`github.com/confighub/sdk/managerkit` holds the shared parts of a manager tool: a command-line tool that manages one concern across a fleet of ConfigHub Units, such as namespaces, workload scheduling, autoscaling or observability. Each such tool knows its own concern -- which resources to read, which functions to run and what rules to enforce -- and gets the rest from this module: where shared policy lives, how a policy pack is installed and reported, how reusable edits are stored and applied, and how a write reports what it changed. Tools built this way have the same commands, flags and output, so an operator, or an agent, that has used one can use the next.

[cub-manage](https://github.com/confighub/cub-manage), a `cub` plugin that manages Kubernetes namespaces, RBAC, network policy, workloads, scheduling, autoscaling and observability as one command group each, is built on it.

## What it is not

Reading a fleet is [`core/cubapi`](https://pkg.go.dev/github.com/confighub/sdk/core/cubapi): `SnapshotLoader` joins a Unit query with a resource query, and `MemoizedClient` caches the reads. The generic command-line surface is [`cliutil`](https://pkg.go.dev/github.com/confighub/sdk/cliutil): `QueryFlags` and its Space-label shorthands, output parsing and tables. Rendering a ConfigDiff is [`cubutil/diffview`](https://pkg.go.dev/github.com/confighub/sdk/cubutil/diffview). What is in managerkit is a convention of manager tools rather than a ConfigHub primitive, which is why it is a module of its own.

## Packages

- **`managerkit`** -- `CommonSpace`, the Space (`common`) where manager tools keep what an organization shares: guardrail Triggers, the profile library, and the Attributes a validating function reads. One Space rather than one per tool, because a Space selects guardrails with one WhereTrigger naming one policy Space; every command that writes there takes a flag to put it elsewhere. Also `AddOutputFlag` and `Render`, the `-o/--output` flag every command has. And `BindComponentResolver`, which lets `--component` name a Component by slug in a command whose flags come from `cliutil.QueryFlags`. It defaults to a table, which an agent reads in a fraction of the JSON's tokens as a person does; a program passes `-o json`. `table`, `json`, `yaml`, `jq=<expr>` and `yq=<expr>` are accepted.
- **`managerkit/guardrails`** -- a tool's policy pack: a group of validating Triggers defined once in the policy Space and selected by the WhereTrigger of each Space, or Target, that opts into the group. A tool supplies a `Pack` of `Check`s, each with a control number of its own (`CH-NNNN`), a name, a default priority, the resource types it governs, and how it runs: a CEL list of failures over the resource `r`, run by `vet-cel`; a Pod Security Standards check; a ValidatingAdmissionPolicy from a library the pack adopts (`vap`), which install writes into the policy Space as a library Unit, replaced on every install, and a params Unit, created once with the library's defaults so a team's edits survive, both passed to `vet-validating-admission-policy`; or another validating function, which, if it runs several checks chosen by a `check` argument as `vet-correctness` does, takes the name the function knows the check by (`FunctionCheck`), so that the checks of one function share a rule. A finding carries its check's name as its Issue Identifier, or for a function's check, the `FunctionCheck`. Install groups the checks that name the same rule into one Trigger, whose `WhereResource` selects their resource types and whose `Controls` annotation records their control numbers, so a rule is not run on a Unit holding none of its types. Optional checks are added with `--check` or `--all`, and parameters with `--param <check>.<name>=<value>`; installing again keeps every check already installed. `guardrails update <rule> --separate <check>` moves a check into a rule of its own, to stage it ahead of the rest. `--policy-unit <space>/<unit>` installs a rule, named after the Unit, running a user's own ValidatingAdmissionPolicies from a Unit already in ConfigHub with `vet-validating-admission-policy`, so the policies checked before release are the ones enforced at admission; the Unit's bindings select the resources each policy sees. The package supplies `guardrails install` (`--dry-run` previews it, and a pack with rules for Targets needs `--where-target` to say which Targets to wire, `''` for none) and `guardrails status`, which, given a tool's `Framework`s (a standard's controls, each mapped to the upstream controls checks name in `Corresponds`), takes `--framework` to report each of the standard's controls: the checks covering it, the rule each runs in and its stage, and the controls no check covers; A check that needs more than the resource it checks declares `OtherData`: under a key, the resource types, and optionally a `WhereResource`, it reads from the other Units on the same cluster, which its rule's Trigger selects for each Space or Target with an `OtherUnitSelection` (`Space.ReleaseTargetID = EvaluatingSpace.ReleaseTargetID` for a rule applied to Spaces, `Space.ReleaseTargetID = EvaluatingTarget.TargetID` for one applied to Targets, unless the check names another `Where`), and which a cel check reads as `other.<key>`, with `selects`, `podLabels` and `namespaceLabels` to match selectors. A check across Units, such as that a binding's Role is on the cluster, can run at Release instead (`Event: EventRelease`; the checks of one rule run at one event): its rule's Trigger is then a Release Trigger, run once when a Space publishes a Release, over everything the Release bundles as `resources`, with its selections evaluated again at that moment, so Units released to the cluster since the Space last refreshed its Triggers are read. Such a rule marks no Unit: `guardrails status` counts its warnings in the latest Release of each Space, and an enforced one refuses the Release, which records nothing. `guardrails annotate`, which writes a tool's findings onto each Unit as an annotation the rule then checks, is the older way to decide with more than one resource. A resource is excepted from one rule by the annotation `exceptions.guardrails.confighub.com/<rule>`, whose value says why; a check that a resource excepted from another rule cannot pass names that rule in `ExceptFrom`, and its rule honors that rule's exceptions too; `guardrails exception` adds and removes them, and lists every resource excepted, with its reason. A resource can instead declare what it is for with an intent, the annotation `intent.guardrails.confighub.com/<intent>`, from the well-known intents the package defines (`WellKnownIntents`: `minimize-cost`, `prometheus`): a check's `ExceptIntents` skip the resources declaring one of those intents, and its `OptInIntent` makes it check only the resources declaring that intent; `guardrails intent` adds, removes and lists them, with the rules honoring each. Each rule's Trigger is created with a backing Unit, which keeps its revision history. Rules install as warnings and are made blocking with `cub trigger update <slug> --space <policy-space> --unwarn`, which a later install leaves in place. A Space that already selects Triggers its own way is reported and left alone. A Space selecting the Triggers in another Space, as a variant that `cub variant create` makes from a Space selecting its own does, and the variants made from it, is wired like a new Space when that Space holds none, and left alone when it holds some.
- **`managerkit/profiles`** -- a library of profiles: named, reusable edits stored as ConfigHub Invocations, each a function with preset arguments and optional parameters supplied at apply time. A profile that edits one kind of resource names it in `WhereResource`, which is stored with the profile, since a Unit can hold several resources and a function otherwise runs on all of them. A tool declares a `Library` of `Spec`s and gets `profile install`, `profile list` and `profile apply <profile> <space>/<unit>`, plus `fleet-edit --profile <slug>` to apply one profile to every Unit a filter selects; it refuses to run without one. Each profile's Invocation is created with a backing Unit, which keeps its revision history.
- **`managerkit/write`** -- the reporting half of a mutating command: `ParseUnitRef` for the `<space>/<unit>` argument, `Change` for the change description and dry run, and `ReportMutations`, which renders the function results per Unit, followed on a table by the diff of each Unit that changed or, on a dry run, would change, what the change withheld from each Unit (the paths whose guards it was not cleared for), and after a write the validation of each Unit it changed, once that Unit's Triggers finish, each finding marked new where the Revision before the write did not have it, and what the Link resolves the write set off withheld on the Unit after it (`AwaitValidation`, which waits as cub's own writes do, through `cubapi.AwaitWrittenUnits`). It ends with `ReleaseNote`: nothing reaches a Target until the Space is released. A command with a report of its own gets the same from `SummarizeWritten` and `ReportOutcome`.
- **`managerkit/configmaps`** -- what `cub variant upload` and `cub k8s appconfig` share about ConfigMaps. The hash Link (`HashLinkGetterInvocation`, `HashLinkExpression`, `HashLinkSuffix`) is a TransformPaths Link from a workload's Unit to a ConfigMap's Unit that runs `get-hash data binaryData` on the ConfigMap and writes the hash to each pod template's `hash.confighub.com/<configmap>` annotation, so the pods roll when the ConfigMap changes. The Insert Link (`InsertBinding`, `InsertGuards`, `InsertClearance`, `InsertLinkSuffix`) writes an AppConfig Unit's file, as its native text, into a data key of a mutable ConfigMap. `Prune` is the Mutation Trigger that runs `prune-configmaps` to bound the immutable ConfigMaps `render-configmap` leaves behind, labeled `Pack: configmaps` (`Labels`). `cub variant upload` creates it in a Space that runs its own Triggers; a tool installs it into a policy Space for the Spaces that select their Triggers from there.

## Example

A tool declares its pack and library and adds the commands they build to its own:

```go
package cli

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/confighub/sdk/core/cubapi"
	api "github.com/confighub/sdk/core/function/api"
	"github.com/confighub/sdk/managerkit/guardrails"
	"github.com/confighub/sdk/managerkit/profiles"
)

func preflight(ctx context.Context) (*cubapi.Client, error) {
	// Verify the ConfigHub session and return a client.
	return nil, nil
}

var pack = guardrails.Pack{
	Group: "scheduling",
	Checks: []guardrails.Check{{
		Control:       "CH-1199",
		Name:          "deployment-needs-node-selector",
		Rule:          "deployment-needs-node-selector",
		Description:   "Warns on a Deployment with no nodeSelector.",
		Engine:        guardrails.EngineCEL,
		Priority:      guardrails.PriorityMedium,
		ResourceTypes: []string{"apps/v1/Deployment"},
		Failures: "has(r.spec.template.spec.nodeSelector) ? [] : [{'ResourceName': r.metadata.name, " +
			"'ResourceType': 'apps/v1/Deployment', 'Path': 'spec.template.spec.nodeSelector', " +
			"'Detail': 'the pods have no nodeSelector'}]",
	}},
}

var library = profiles.Library{
	Tool:           "cub-manage",
	Noun:           "placement profile",
	Target:         "a workload",
	Preflight:      preflight,
	InvocationName: func() string { return "cub manage" },
	Profiles: []profiles.Spec{{
		Slug:        "node-pool",
		Description: "set-yq: pin to the node pool named by --param pool",
		Function:    "set-yq",
		Args: []api.FunctionArgument{
			profiles.Arg("yq-expression", `.spec.template.spec.nodeSelector.pool = $params.pool`),
			profiles.YQParamArg("pool"),
		},
		Params: []profiles.Param{{Name: "pool"}},
	}},
}

func addCommands(root *cobra.Command) {
	guardrailsCmd := &cobra.Command{Use: "guardrails", Short: "Install and inspect the scheduling policy pack"}
	guardrailsCmd.AddCommand(pack.InstallCmd(preflight), pack.StatusCmd(preflight))
	root.AddCommand(guardrailsCmd, library.Command())
}
```

The check's rule selects Deployments with `WhereResource`, so its failures are evaluated only on Deployments and need no kind test.
