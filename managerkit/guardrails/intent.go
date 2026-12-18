// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package guardrails

// Intents: the annotation IntentAnnotation(intent) on a resource says what the resource is
// for, in a word the rules understand, rather than which rules to skip. An intent can except a
// resource from every rule whose best practice it trades away -- a workload run for the least
// cost has one replica and requests nothing, so the rules asking for replicas, requests and
// limits skip it -- and can opt a resource into a rule that checks only the resources declaring
// it, as the rule that a ServiceMonitor scrapes a Service checks only those Prometheus scrapes.
// A check says which intents it honors; the intents themselves are the well-known ones below.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/confighub/sdk/cliutil"
	"github.com/confighub/sdk/core/configkit/yamlkit"
	"github.com/confighub/sdk/core/cubapi"

	"github.com/confighub/sdk/managerkit"
	"github.com/confighub/sdk/managerkit/write"
)

// IntentAnnotationPrefix starts the annotation that declares an intent of a resource:
// IntentAnnotation(intent). Its value is free text, conventionally why; only its presence counts.
const IntentAnnotationPrefix = "intent.guardrails.confighub.com/"

// IntentAnnotation is the annotation that declares intent on a resource.
func IntentAnnotation(intent string) string {
	return IntentAnnotationPrefix + intent
}

// IntentMinimizeCost is the intent of a workload run at the least cost, at the expense of its
// availability.
const IntentMinimizeCost = "minimize-cost"

// IntentPrometheus is the intent of a resource whose metrics Prometheus scrapes.
const IntentPrometheus = "prometheus"

// Intent is a well-known intent: a reason a resource is configured as it is, which the rules
// honoring it understand.
type Intent struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// wellKnownIntents are the intents checks may honor, sorted by name.
var wellKnownIntents = []Intent{
	{Name: IntentMinimizeCost, Description: "The workload trades availability for cost: it deliberately runs as few as one replica, without resource requests or limits, a PodDisruptionBudget or spread across nodes, so it is excepted from the rules asking for them."},
	{Name: IntentPrometheus, Description: "Prometheus scrapes the resource's metrics, so it is checked by the rules about collecting them, which check no other resource."},
}

// WellKnownIntents are the intents checks may honor, sorted by name.
func WellKnownIntents() []Intent { return slices.Clone(wellKnownIntents) }

// LookupIntent finds a well-known intent by name.
func LookupIntent(name string) (Intent, bool) {
	i := slices.IndexFunc(wellKnownIntents, func(in Intent) bool { return in.Name == name })
	if i < 0 {
		return Intent{}, false
	}
	return wellKnownIntents[i], true
}

func intentNames() []string {
	names := make([]string, len(wellKnownIntents))
	for i, in := range wellKnownIntents {
		names[i] = in.Name
	}
	return names
}

// checkIntent checks that name is a well-known intent.
func checkIntent(name string) error {
	if _, ok := LookupIntent(name); !ok {
		return fmt.Errorf("unknown intent %q: want one of %s", name, strings.Join(intentNames(), ", "))
	}
	return nil
}

// intentWhereResource is the WhereResource clause selecting the resources that declare intent,
// or, when declared is false, those that do not.
func intentWhereResource(intent string, declared bool) string {
	clause := "metadata.annotations." + yamlkit.EscapeDotsInPathSegment(IntentAnnotation(intent))
	if declared {
		return clause + " IS NOT NULL"
	}
	return clause + " IS NULL"
}

// validateIntents checks the intents a check or rule named what honors: each well known, and
// none both excepting and opting in.
func validateIntents(what string, except []string, optIn string) error {
	for _, intent := range except {
		if err := checkIntent(intent); err != nil {
			return fmt.Errorf("%s: ExceptIntents: %w", what, err)
		}
	}
	if optIn == "" {
		return nil
	}
	if err := checkIntent(optIn); err != nil {
		return fmt.Errorf("%s: OptInIntent: %w", what, err)
	}
	if slices.Contains(except, optIn) {
		return fmt.Errorf("%s: intent %s both excepts a resource and opts it in", what, optIn)
	}
	return nil
}

// IntentRules are the rules of packs that honor one intent.
type IntentRules struct {
	Intent
	// Excepts are the rules that skip a resource declaring the intent.
	Excepts []string `json:"excepts"`
	// OptsInto are the rules that check only the resources declaring the intent.
	OptsInto []string `json:"optsInto"`
}

// intentRules are the rules of packs honoring each well-known intent, in the order of
// WellKnownIntents.
func intentRules(packs []Pack) []IntentRules {
	out := make([]IntentRules, len(wellKnownIntents))
	for i, in := range wellKnownIntents {
		out[i] = IntentRules{Intent: in, Excepts: []string{}, OptsInto: []string{}}
	}
	add := func(list *[]string, rule string) {
		if !slices.Contains(*list, rule) {
			*list = append(*list, rule)
		}
	}
	for _, p := range packs {
		for _, r := range p.Rules {
			for i := range out {
				if slices.Contains(r.ExceptIntents, out[i].Name) {
					add(&out[i].Excepts, r.Slug)
				}
				if r.OptInIntent == out[i].Name {
					add(&out[i].OptsInto, r.Slug)
				}
			}
		}
		for _, c := range p.Checks {
			for i := range out {
				if slices.Contains(c.ExceptIntents, out[i].Name) {
					add(&out[i].Excepts, c.Rule)
				}
				if c.OptInIntent == out[i].Name {
					add(&out[i].OptsInto, c.Rule)
				}
			}
		}
	}
	for i := range out {
		slices.Sort(out[i].Excepts)
		slices.Sort(out[i].OptsInto)
	}
	return out
}

// intentHelp lists the well-known intents for the help: what each means, and the rules of
// packs honoring it.
func intentHelp(packs []Pack) string {
	var b strings.Builder
	for _, ir := range intentRules(packs) {
		fmt.Fprintf(&b, "  %s\n%s\n", ir.Name, indentWrap(ir.Description, "      "))
		if len(ir.Excepts) > 0 {
			fmt.Fprintf(&b, "%s\n", indentWrap("excepts from: "+strings.Join(ir.Excepts, ", "), "      "))
		}
		if len(ir.OptsInto) > 0 {
			fmt.Fprintf(&b, "%s\n", indentWrap("opts into: "+strings.Join(ir.OptsInto, ", "), "      "))
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// indentWrap wraps text to fit a terminal, each line indented.
func indentWrap(text, indent string) string {
	var lines []string
	line := indent
	for _, w := range strings.Fields(text) {
		if len(line)+1+len(w) > 80 && line != indent {
			lines = append(lines, line)
			line = indent
		}
		if line != indent {
			line += " "
		}
		line += w
	}
	return strings.Join(append(lines, line), "\n")
}

// DeclaredIntent is one resource declaring one intent.
type DeclaredIntent struct {
	Intent       string `json:"intent"`
	Space        string `json:"space"`
	Unit         string `json:"unit"`
	ResourceType string `json:"resourceType"`
	ResourceName string `json:"resourceName"`
	Reason       string `json:"reason"`
}

// Resource names the resource as --resource takes it.
func (d DeclaredIntent) Resource() string { return resourceRef(d.ResourceType, d.ResourceName) }

// IntentReport is what `intent list` prints.
type IntentReport struct {
	// Intents are the intents listed, with the rules honoring each.
	Intents []IntentRules `json:"intents"`
	// Resources are the resources declaring them.
	Resources []DeclaredIntent `json:"resources"`
	Total     int              `json:"total"`
	// ByIntent counts the resources declaring each intent listed, including those none declares.
	ByIntent map[string]int `json:"byIntent"`
	// Filter is the Unit scope the intents were read under.
	Filter string `json:"filter,omitempty"`
}

// ListIntents finds the resources declaring each of intents, in the Units where selects; an
// empty where means every Unit the caller can view.
func ListIntents(ctx context.Context, client *cubapi.Client, intents []string, where string) ([]DeclaredIntent, error) {
	keys := make([]string, len(intents))
	for i, intent := range intents {
		keys[i] = IntentAnnotation(intent)
	}
	found, err := listAnnotated(ctx, client, keys, where)
	if err != nil {
		return nil, err
	}
	out := make([]DeclaredIntent, len(found))
	for i, a := range found {
		out[i] = DeclaredIntent{Intent: intents[a.key], Space: a.space, Unit: a.unit,
			ResourceType: a.resourceType, ResourceName: a.resourceName, Reason: a.value}
	}
	return out, nil
}

// IntentCmd is `guardrails intent`: declare an intent of a resource, remove one, or list them,
// with the rules of packs that honor each.
func IntentCmd(preflight Preflight, packs ...Pack) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "intent",
		Short: "Declare what a resource is for, so the guardrail rules honoring it apply or not",
		Long: `intent manages the annotations that declare what a resource is for:

  ` + IntentAnnotationPrefix + `<intent>: <why>

An exception skips one rule. An intent says something about the resource that
several rules understand: it excepts the resource from each rule whose best
practice it trades away, and opts it into each rule that checks only the
resources declaring it. Only the annotation's presence counts; its value
records why. The well-known intents, and the rules honoring each:

` + intentHelp(packs) + `

A check separated into a rule of its own with 'update --separate' keeps the
intents it honors, though the rule it came from is the one named above.

An intent is part of the resource's configuration: adding or removing one is a
change to its Unit, written with --change-desc (--dry-run previews it), and
released like any other.`,
	}
	cmd.AddCommand(intentAddCmd(preflight), intentRemoveCmd(preflight), intentListCmd(preflight, packs))
	return cmd
}

func intentAddCmd(preflight Preflight) *cobra.Command {
	var output, intent, reason, resource string
	var commit write.CommitFlags
	cmd := &cobra.Command{
		Use:   "add <space>/<unit> --intent <intent> [--reason <why>]",
		Short: "Declare an intent of a resource",
		Long: `add annotates a resource ` + IntentAnnotationPrefix + `<intent>, with --reason
as the value, or "true" without one. Adding an intent that is already there
replaces its value.

Name the resource with --resource when the Unit holds more than one, as for
'exception add'. --guard records a reason on the annotation, so a later change
has to be cleared for it before overwriting it.

Intents: ` + strings.Join(intentNames(), ", "),
		Example: "  intent add dev/web --intent " + IntentMinimizeCost + " --reason \"dev runs one cheap replica\"\n" +
			"  intent add prod/web --resource v1/Service/shop/web --intent " + IntentPrometheus + " --change-desc \"…\"",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if intent == "" {
				return fmt.Errorf("--intent is required: one of %s", strings.Join(intentNames(), ", "))
			}
			if err := checkIntent(intent); err != nil {
				return err
			}
			value := strings.TrimSpace(reason)
			if value == "" {
				value = "true"
			}
			change, err := commit.Change(fmt.Sprintf("declare %s intent %s", args[0], intent))
			if err != nil {
				return err
			}
			client, err := preflight(cmd.Context())
			if err != nil {
				return err
			}
			ref, all, err := unitResources(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			chosen, err := pickResources(args[0], all, resource)
			if err != nil {
				return err
			}
			fns, err := setAnnotation(chosen, IntentAnnotation(intent), value)
			if err != nil {
				return err
			}
			res, err := cubapi.InvokeFunctions(cmd.Context(), client, fns, ref.Selector(), change)
			if err != nil {
				return err
			}
			return write.ReportMutations(cmd, client, "intent add", ref.SpaceSlug, change.DryRun(), output, res)
		},
	}
	managerkit.AddOutputFlag(cmd, &output)
	cmd.Flags().StringVar(&intent, "intent", "", "the intent to declare (required): "+strings.Join(intentNames(), ", "))
	cmd.Flags().StringVar(&reason, "reason", "", "why, recorded as the annotation's value; \"true\" when empty")
	cmd.Flags().StringVar(&resource, "resource", "", "the resource, as <type>/[<namespace>/]<name>, such as apps/v1/Deployment/shop/web; required when the Unit holds more than one")
	commit.Bind(cmd)
	return cmd
}

func intentRemoveCmd(preflight Preflight) *cobra.Command {
	var output, intent, resource string
	var commit write.CommitFlags
	cmd := &cobra.Command{
		Use:   "remove <space>/<unit> --intent <intent>",
		Short: "Remove an intent from a resource",
		Long: `remove deletes the ` + IntentAnnotationPrefix + `<intent> annotation. Without
--resource, it removes the intent from every resource in the Unit declaring it.
An intent added with --guard is removed with --clearance for that guard.`,
		Example: "  intent remove dev/web --intent " + IntentMinimizeCost + " --change-desc \"web needs two replicas now\"",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if intent == "" {
				return fmt.Errorf("--intent is required: one of %s", strings.Join(intentNames(), ", "))
			}
			if err := checkIntent(intent); err != nil {
				return err
			}
			change, err := commit.Change(fmt.Sprintf("remove the intent %s from %s", intent, args[0]))
			if err != nil {
				return err
			}
			client, err := preflight(cmd.Context())
			if err != nil {
				return err
			}
			ref, all, err := unitResources(cmd.Context(), client, args[0])
			if err != nil {
				return err
			}
			key := IntentAnnotation(intent)
			var declaring []unitResource
			for _, r := range all {
				if _, ok := r.annotations[key]; ok {
					declaring = append(declaring, r)
				}
			}
			if len(declaring) == 0 {
				return fmt.Errorf("no resource in %s declares the intent %s", args[0], intent)
			}
			chosen := declaring
			if resource != "" {
				if chosen, err = matchResource(all, resource); err != nil {
					return fmt.Errorf("%s: %w", args[0], err)
				}
				if _, ok := chosen[0].annotations[key]; !ok {
					return fmt.Errorf("%s in %s does not declare the intent %s", chosen[0].ref(), args[0], intent)
				}
			}
			fns, err := deleteAnnotation(chosen, key)
			if err != nil {
				return err
			}
			res, err := cubapi.InvokeFunctions(cmd.Context(), client, fns, ref.Selector(), change)
			if err != nil {
				return err
			}
			return write.ReportMutations(cmd, client, "intent remove", ref.SpaceSlug, change.DryRun(), output, res)
		},
	}
	managerkit.AddOutputFlag(cmd, &output)
	cmd.Flags().StringVar(&intent, "intent", "", "the intent to remove (required): "+strings.Join(intentNames(), ", "))
	cmd.Flags().StringVar(&resource, "resource", "", "only this resource, as <type>/[<namespace>/]<name>, such as apps/v1/Deployment/shop/web")
	commit.Bind(cmd)
	return cmd
}

func intentListCmd(preflight Preflight, packs []Pack) *cobra.Command {
	var output, only string
	var filter cliutil.QueryFlags
	cmd := &cobra.Command{
		Use:   "list [<space>/<unit>]",
		Short: "List the resources declaring intents, and the rules honoring each intent",
		Long: `list reports every resource declaring a well-known intent, with the reason its
annotation records, and, for each intent, the rules that skip the resources
declaring it and those that check only them.

Scope it to one Unit by naming it, or to a set of Units with --where and the
label shorthands. --intent narrows it to some intents.`,
		Example: "  intent list -o table\n  intent list --environment prod --intent " + IntentMinimizeCost + " -o table",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			listed, err := parseIntents(only)
			if err != nil {
				return err
			}
			client, err := preflight(cmd.Context())
			if err != nil {
				return err
			}
			where, err := filter.Predicate()
			if err != nil {
				return err
			}
			if len(args) == 1 {
				ref, err := write.ParseUnitRef(cmd.Context(), client, args[0])
				if err != nil {
					return err
				}
				w := cubapi.Where{}.SpaceID(ref.SpaceID).Slug(ref.UnitSlug).And(where)
				if err := w.Err(); err != nil {
					return err
				}
				where = w.String()
			}
			declared, err := ListIntents(cmd.Context(), client, listed, where)
			if err != nil {
				return err
			}
			rep := intentReport(declared, listed, intentRules(packs), where)
			if done, err := managerkit.Render(cmd.OutOrStdout(), output, rep); done || err != nil {
				return err
			}
			printIntents(cmd, rep)
			return nil
		},
	}
	managerkit.AddOutputFlag(cmd, &output)
	filter.BindWhere(cmd)
	filter.BindSpaceLabels(cmd)
	managerkit.BindComponentResolver(cmd, &filter, preflight)
	cmd.Flags().StringVar(&only, "intent", "", "only these intents, comma-separated")
	return cmd
}

// parseIntents is a comma-separated --intent, every well-known intent when it is empty.
func parseIntents(flag string) ([]string, error) {
	var out []string
	for _, in := range strings.Split(flag, ",") {
		if in = strings.TrimSpace(in); in == "" {
			continue
		}
		if err := checkIntent(in); err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	if len(out) == 0 {
		return intentNames(), nil
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// intentReport is the report of the resources declaring the intents listed, read under where,
// counted by intent, with the rules honoring each.
func intentReport(declared []DeclaredIntent, listed []string, rules []IntentRules, where string) IntentReport {
	rep := IntentReport{Intents: []IntentRules{}, Resources: declared, Total: len(declared), ByIntent: map[string]int{}, Filter: where}
	for _, ir := range rules {
		if slices.Contains(listed, ir.Name) {
			rep.Intents = append(rep.Intents, ir)
			rep.ByIntent[ir.Name] = 0
		}
	}
	for _, d := range declared {
		rep.ByIntent[d.Intent]++
	}
	return rep
}

func printIntents(cmd *cobra.Command, rep IntentReport) {
	out := cmd.OutOrStdout()
	if rep.Total == 0 {
		cliutil.Fprintln(out, "No resources declare these intents.")
	} else {
		tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "INTENT\tSPACE\tUNIT\tRESOURCE\tREASON")
		for _, d := range rep.Resources {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", d.Intent, d.Space, d.Unit, d.Resource(), cliutil.Dash(d.Reason))
		}
		_ = tw.Flush()
	}
	cliutil.Fprintln(out, "")
	for _, ir := range rep.Intents {
		line := fmt.Sprintf("%s: %d resource(s)", ir.Name, rep.ByIntent[ir.Name])
		if len(ir.Excepts) > 0 {
			line += "; excepted from " + strings.Join(ir.Excepts, ", ")
		}
		if len(ir.OptsInto) > 0 {
			line += "; checked by " + strings.Join(ir.OptsInto, ", ")
		}
		cliutil.Fprintln(out, line)
	}
}
