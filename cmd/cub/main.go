// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/confighub/installer/pkg/installer"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var rootCmd = &cobra.Command{
	Use:   "cub",
	Short: "ConfigHub CLI",
	Long:  getSimpleHelp(),
}

// Global context flag
var globalContextFlag string

// The root's persistent flags are registered at init rather than in main so
// that splitPluginArgs, which reads them to learn what to carry over to a
// plugin invocation, sees the same set under test as it does in the binary.
func init() {
	rootCmd.PersistentFlags().BoolVar(&debug, "debug", false, "Debug output")
	rootCmd.PersistentFlags().StringVar(&globalContextFlag, "context", "", "The context to use for this command")
}

// What can select the context a command runs against, named as `cub context
// list` prints it in its SELECTED column.
const (
	contextSourceConfig = "config.yaml"
	contextSourceEnv    = "CUB_CONTEXT"
	contextSourceFlag   = "--context"
)

// activeContextOverrideSource is the source that overrode the active context for
// this invocation (contextSourceFlag or contextSourceEnv), or is empty when the
// persisted current context is in effect. Set by applyContextOverride and read by
// the context display commands so the override is never invisible.
var activeContextOverrideSource string

// contextSelector is a source that named a context for this invocation, paired
// with the context it named.
type contextSelector struct {
	Source  string // contextSourceFlag, contextSourceEnv or contextSourceConfig
	Context string
}

// activeContextSelectors lists every source that named a context for this
// invocation, highest precedence first, so the display commands can show all of
// them and mark the one that won. Recorded by applyContextOverride before it
// rewrites $CUB_CONTEXT for child processes, which would otherwise erase what
// the environment originally asked for.
var activeContextSelectors []contextSelector

// recordContextSelectors collects the sources that named a context, highest
// precedence first: the --context flag, then $CUB_CONTEXT, then the current
// context config.yaml records. The first entry is the one in effect.
func recordContextSelectors() {
	activeContextSelectors = nil
	if globalContextFlag != "" {
		activeContextSelectors = append(activeContextSelectors,
			contextSelector{contextSourceFlag, globalContextFlag})
	}
	if env := os.Getenv(contextSourceEnv); env != "" {
		activeContextSelectors = append(activeContextSelectors,
			contextSelector{contextSourceEnv, env})
	}
	if stored := contextManager.CurrentContextName(); stored != "" {
		activeContextSelectors = append(activeContextSelectors,
			contextSelector{contextSourceConfig, stored})
	}
}

// contextSelectionSummary describes what selected the context in effect, naming
// the sources it outranked and what they asked for, so a --context flag or a
// $CUB_CONTEXT that lost is never invisible. It is empty when nothing named a
// context, which means there is none to run against.
func contextSelectionSummary() string {
	if len(activeContextSelectors) == 0 {
		return ""
	}
	var outranked []string
	for _, sel := range activeContextSelectors[1:] {
		verb := "selects"
		if sel.Source == contextSourceConfig {
			verb = "records"
		}
		outranked = append(outranked, fmt.Sprintf("%s %s %q", sel.Source, verb, sel.Context))
	}
	summary := contextSourcePhrase(activeContextSelectors[0].Source)
	if len(outranked) > 0 {
		summary += " (" + strings.Join(outranked, "; ") + ")"
	}
	return summary
}

// contextSourcePhrase spells a source out for prose, where the bare name of a
// flag or an environment variable reads as a fragment.
func contextSourcePhrase(source string) string {
	switch source {
	case contextSourceFlag:
		return "--context flag"
	case contextSourceEnv:
		return "CUB_CONTEXT environment variable"
	default:
		return source
	}
}

// resolveContextOverride determines the context override for this invocation and
// its source, from the selectors recorded by recordContextSelectors. An empty
// name means no override (the persisted current context is used).
func resolveContextOverride() (name, source string) {
	if len(activeContextSelectors) == 0 || activeContextSelectors[0].Source == contextSourceConfig {
		return "", ""
	}
	return activeContextSelectors[0].Context, activeContextSelectors[0].Source
}

// applyContextOverride applies the resolved context override (if any) to the
// context manager, recording its source for display. A named-but-missing context
// is a hard error rather than a silent fallback, so commands never run against an
// unexpected context.
//
// The override is also exported as $CUB_CONTEXT so that child processes that
// run cub, such as plugins and the scripts they run, resolve the same context.
// A child is a fresh process that re-resolves the context from scratch.
// --context lives only in this process's memory, so without exporting it the
// child falls back to the persisted current context and silently operates
// somewhere else — which for a command that mixes a child's work with its own
// API calls means writing to two contexts at once. Exporting mirrors what
// --debug already does with $CONFIGHUB_DEBUG above.
//
// Only an actual override is exported. With none, parent and child both resolve
// the persisted current context and already agree.
func applyContextOverride() error {
	recordContextSelectors()
	name, source := resolveContextOverride()
	if name == "" {
		return nil
	}
	if err := contextManager.OverrideCurrentContext(name); err != nil {
		return fmt.Errorf("%s: %w", contextSourcePhrase(source), err)
	}
	activeContextOverrideSource = source
	// recordContextSelectors read $CUB_CONTEXT above, so the selectors keep what
	// the environment originally asked for even though this replaces it.
	if err := os.Setenv(contextSourceEnv, name); err != nil {
		return fmt.Errorf("export CUB_CONTEXT for child cub processes: %w", err)
	}
	return nil
}

// applyDebugFlag reconciles the --debug flag with $CONFIGHUB_DEBUG in both
// directions: the flag is exported so child cub processes and plugins inherit
// it, and an inherited variable turns the flag on.
func applyDebugFlag() error {
	if debug {
		return os.Setenv("CONFIGHUB_DEBUG", "1")
	}
	if os.Getenv("CONFIGHUB_DEBUG") == "1" {
		// Required for the new goclientnew.Client Debug mode
		fmt.Printf("cub Debug mode enabled. version: %s, buildDate: %s\n", BuildTag, BuildDate)
		debug = true
	}
	return nil
}

func globalPreRun(cmd *cobra.Command, args []string) error {
	runningCommandPath = cmd.CommandPath()
	if err := checkRequiredForAgents(cmd, args); err != nil {
		return err
	}
	if err := applyDebugFlag(); err != nil {
		return err
	}
	applyArchivedFlag()
	if err := applyContextOverride(); err != nil {
		return err
	}

	var err error
	cubClientNew, err = InitializeClient(contextManager.ActiveContext())
	if err != nil {
		return err
	}

	return nil
}

func main() {
	// Rendering an installer package (cub package install, and cub cluster up
	// installing k8sbot) runs kustomize, whose transform step re-executes this
	// binary; this is that run.
	installer.RunTransformerIfRequested()

	var err error
	// An empty directory means "work it out", which cubapi.DefaultConfigDir does
	// from CUB_CONFIG. Deciding it here as well only made the two disagree.
	contextManager, err = NewContextManagerWithDir("")
	if err != nil {
		failOnError(err)
	}
	// Add --help-overview flag
	var helpOverview bool
	rootCmd.Flags().BoolVar(&helpOverview, "help-overview", false, "Print every help topic, in order; cub help topics lists them")

	// Store original help function before overriding
	originalHelpFunc := rootCmd.HelpFunc()

	// Override the help function to handle --help-overview
	rootCmd.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		failOnError(unknownSubcommandError(cmd))
		if helpOverview {
			fmt.Print(getFormattedOverview())
			return
		}
		if group := requestedFlagGroup(cmd); group != "" {
			fmt.Print(flagGroupHelp(cmd, group))
			return
		}
		if IsAgent && !helpFull {
			printAgentHelp(cmd, args, originalHelpFunc)
			return
		}
		originalHelpFunc(cmd, args)
	})

	// This turns off printing Usage after an error
	rootCmd.SilenceUsage = true
	// We don't want root command to print errors. We'll do it ourselves.
	rootCmd.SilenceErrors = true

	rootCmd.PersistentPreRunE = globalPreRun

	// Include plugin command names in shell tab-completion (canonical names only).
	rootCmd.ValidArgsFunction = func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		var completions []string
		for _, p := range discoverPlugins() {
			for _, c := range p.Commands {
				if c.Entrypoint == "" || c.Name == "" {
					continue
				}
				if strings.HasPrefix(c.Name, toComplete) {
					completions = append(completions, c.Name)
				}
			}
		}
		return completions, cobra.ShellCompDirectiveNoFileComp
	}
	installReferenceCompletions(rootCmd)
	installCompletionCommand(rootCmd)

	rootCmd.SetArgs(expandHelpFull(os.Args[1:]))
	cmd, err := rootCmd.ExecuteC()
	if err != nil {
		// If the error is "unknown command" at the root level, try plugin resolution.
		if cmd == rootCmd && isUnknownCommandError(err) {
			pluginArgs, prepErr := preparePluginInvocation(os.Args[1:])
			if prepErr != nil {
				failOnError(prepErr)
			}
			found, pluginErr := handlePluginCommand(pluginArgs)
			if found {
				// The command resolved to a plugin but failed to exec — show why.
				failOnError(pluginErr)
			}
			// No installed plugin has the command; a known plugin may.
			if known, knownErr := handleKnownPluginCommand(pluginArgs); known {
				failOnError(knownErr)
			}
			// No such plugin command — show the original Cobra error.
			failOnError(err)
		}
		failOnError(err)
	}
	failOnError(pendingTriggersError())
}

// isUnknownCommandError checks whether a Cobra error is an "unknown command" error.
func isUnknownCommandError(err error) bool {
	return strings.Contains(err.Error(), "unknown command")
}

// preparePluginInvocation applies cub's own flags for a plugin invocation and
// returns the arguments that belong to the plugin.
//
// Cobra never parses flags for a command it does not know: ExecuteC fails in
// Find, before ParseFlags runs, so when main reaches the plugin path --context
// and --debug are still unset and the persistent pre-run has not run. Parsing
// them here is what makes `cub --context staging demo up` reach staging, and it
// is the only place the root's flags are parsed on this path.
//
// The root's persistent flags are honored wherever they appear, before or after
// the plugin name, exactly as they are for a built-in command. That makes their
// names reserved: a plugin cannot define its own --context, which is the right
// outcome, since the flag should mean the same thing everywhere under cub.
func preparePluginInvocation(args []string) ([]string, error) {
	rootFlags, pluginArgs := splitPluginArgs(args)
	if err := rootCmd.PersistentFlags().Parse(rootFlags); err != nil {
		return nil, err
	}
	if err := applyDebugFlag(); err != nil {
		return nil, err
	}
	if err := applyContextOverride(); err != nil {
		return nil, err
	}
	return pluginArgs, nil
}

// splitPluginArgs separates the root's persistent flags from everything else.
// Which flags count is read from rootCmd.PersistentFlags, so a flag added there
// is carried over without a change here. Both spellings of a valued flag are
// recognized (--context x and --context=x), a flag with a shorthand by its
// shorthand too, and a bare -- ends the scan: it and everything after it belong
// to the plugin untouched.
func splitPluginArgs(args []string) (rootFlags, pluginArgs []string) {
	fs := rootCmd.PersistentFlags()
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pluginArgs = append(pluginArgs, args[i:]...)
			break
		}
		var flag *pflag.Flag
		hasValue := false
		switch {
		case strings.HasPrefix(arg, "--"):
			name := arg[2:]
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name, hasValue = name[:eq], true
			}
			flag = fs.Lookup(name)
		case strings.HasPrefix(arg, "-") && len(arg) == 2:
			flag = fs.ShorthandLookup(arg[1:])
		}
		if flag == nil {
			pluginArgs = append(pluginArgs, arg)
			continue
		}
		rootFlags = append(rootFlags, arg)
		if !hasValue && flag.NoOptDefVal == "" && i+1 < len(args) {
			i++
			rootFlags = append(rootFlags, args[i])
		}
	}
	return rootFlags, pluginArgs
}
