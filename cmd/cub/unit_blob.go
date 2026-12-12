// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/confighub/sdk/configkit/yqkit"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/confighub/sdk/core/workerapi"
	"github.com/spf13/cobra"
)

// Shared flag state for the `cub unit <blob>` subcommands. Each command resets these
// globals at parse time; at run time exactly one command is dispatched.
var (
	unitBlobOutputFile string
	unitBlobDecode     bool
)

// newUnitBlobCmd builds one of the unit-blob subcommands.
//
//	section:     user-facing name ("data")
//	selectField: Unit struct field to select and read ("Data")
//	short, long: command help strings
//	legacyFlags: optional back-compat flag setup (e.g., the --filename alias on data)
func newUnitBlobCmd(section, selectField, short, long string, legacyFlags func(*cobra.Command)) *cobra.Command {
	cmd := &cobra.Command{
		Use:   section + " [<unit>]",
		Short: short,
		Long:  long,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if where != "" {
				if len(args) > 0 {
					return fmt.Errorf("name a unit or pass --where, not both")
				}
				return runUnitBlobBulk(section, selectField)
			}
			if len(args) == 0 {
				return fmt.Errorf("name a unit, or pass --where to read many")
			}
			return runUnitBlob(args[0], section, selectField)
		},
	}
	// One request for the whole selection rather than one per Unit, which is the reason the
	// bulk endpoint exists. The output is the endpoint's rows rather than a bare document: a
	// stream of concatenated documents has no way to say which Unit each came from. A
	// single-Unit read stays byte-exact, since its whole answer is the document, unless
	// -o yq=<expr> asks for part of it; with --where, -o yq is evaluated on each Unit's
	// configuration rather than on the rows.
	enableWhereFlag(cmd)
	addStandardDisplayFlags(cmd)
	cmd.Flags().StringVarP(&unitBlobOutputFile, "output-file", "O", "",
		fmt.Sprintf("Write %s to file instead of stdout", section))
	// Configuration data is text on the wire, so there is nothing left to decode. The flag
	// stays as a no-op so a script that passes it keeps working.
	cmd.Flags().BoolVarP(&unitBlobDecode, "decode", "d", true,
		fmt.Sprintf("Deprecated: %s is no longer base64-encoded", section))
	_ = cmd.Flags().MarkDeprecated("decode", section+" is no longer base64-encoded")
	if legacyFlags != nil {
		legacyFlags(cmd)
	}
	enableOptionalSpace(cmd)
	unitCmd.AddCommand(cmd)
	return cmd
}

// unitBlobField returns the value of a named blob field on a Unit. Returns "" if the field
// is unknown. The configuration is not part of the Unit, so it is read from its endpoint.
func unitBlobField(u *goclientnew.Unit, field string) (string, error) {
	if field == "Data" {
		return fetchUnitData(u.SpaceID, u.UnitID)
	}
	return "", nil
}

// runUnitBlob is the shared implementation for the blob subcommands. It resolves the Unit
// by slug and reads the blob from its own endpoint, so the metadata request carries only
// what it needs to identify the Unit -- the blob is not a field to select any more.
func runUnitBlob(unitSlugOrID, section, selectField string) error {
	spec := effectiveOutput()
	switch spec.Kind {
	case OutputDefault, OutputYQ:
	default:
		return fmt.Errorf("a single unit's %s is printed as it is stored, or with -o yq=<expr> evaluated on it; "+
			"the other formats apply to the rows --where reads", section)
	}
	unit, err := resolveUnit(unitSlugOrID, selectedSpaceID, "UnitID,SpaceID,Slug,ToolchainType")
	if err != nil {
		return fmt.Errorf("failed to get unit: %w", err)
	}

	// An empty document is an answer, not an error: every Unit starts empty, and emptying one
	// is how a resource it held is withdrawn.
	raw, err := unitBlobField(unit.Unit, selectField)
	if err != nil {
		return err
	}

	out := []byte(raw)
	if spec.Kind == OutputYQ {
		if !slices.Contains(yqToolchains, workerapi.ToolchainType(unit.Unit.ToolchainType)) {
			return fmt.Errorf("-o yq reads YAML configuration, and %s is %s; "+
				"to read part of it, run a get function such as get-path or get-attribute with cub function get",
				unitSlugOrID, unit.Unit.ToolchainType)
		}
		if out, err = evalYQOnConfig(raw, spec.Arg); err != nil {
			return err
		}
	}
	if unitBlobOutputFile != "" {
		if err := os.WriteFile(unitBlobOutputFile, out, 0o644); err != nil {
			return fmt.Errorf("failed to write %s to file: %w", section, err)
		}
		if !quiet {
			tprint("%s written to %s", section, unitBlobOutputFile)
		}
		return nil
	}
	tprintBytes(out)
	return nil
}

// yqToolchains are the toolchains whose configuration is YAML as stored, which -o yq reads.
// Other formats are converted to YAML only to run functions on them; their stored text is not
// YAML, so a yq expression would read it wrong or fail.
var yqToolchains = []workerapi.ToolchainType{
	workerapi.ToolchainKubernetesYAML,
	workerapi.ToolchainAppConfigYAML,
	workerapi.ToolchainConfigHubYAML,
}

// yqToolchainsWhere is the where term that selects Units -o yq can read.
func yqToolchainsWhere() string {
	quoted := make([]string, len(yqToolchains))
	for i, t := range yqToolchains {
		quoted[i] = "'" + string(t) + "'"
	}
	return "ToolchainType IN (" + strings.Join(quoted, ", ") + ")"
}

// evalYQOnConfig evaluates a yq expression on a Unit's YAML configuration.
func evalYQOnConfig(data, expr string) ([]byte, error) {
	result, err := yqkit.EvalYQExpression(expr, data)
	if err != nil {
		return nil, fmt.Errorf("-o yq: %w", err)
	}
	return []byte(result), nil
}

// printYQPerUnit evaluates a yq expression on each Unit's configuration and prints each answer
// under a comment naming its Unit, as one YAML stream.
func printYQPerUnit(rows []goclientnew.UnitData, expr string) error {
	for i, row := range rows {
		out, err := evalYQOnConfig(row.Data, expr)
		if err != nil {
			return fmt.Errorf("%s/%s: %w", row.SpaceSlug, row.Slug, err)
		}
		if i > 0 {
			fmt.Println("---")
		}
		fmt.Printf("# %s/%s\n", row.SpaceSlug, row.Slug)
		tprintBytes([]byte(strings.TrimRight(string(out), "\n") + "\n"))
	}
	return nil
}

// legacyFilenameAlias adds --filename as an alias for --output-file on the
// `cub unit data` subcommand. Retained because early docs referenced it.
func legacyFilenameAlias(cmd *cobra.Command) {
	cmd.Flags().StringVar(&unitBlobOutputFile, "filename", "", "Deprecated: use --output-file / -O")
	_ = cmd.Flags().MarkDeprecated("filename", "use --output-file / -O")
}

// runUnitBlobBulk reads one blob field for every Unit a where clause selects. Only the
// configuration has a bulk endpoint; a section without one says so rather than quietly
// falling back to a request per Unit.
func runUnitBlobBulk(section, selectField string) error {
	if selectField != "Data" {
		return fmt.Errorf("--where is not supported for %s", section)
	}
	if unitBlobOutputFile != "" {
		return fmt.Errorf("--output-file writes a single document; it does not apply with --where")
	}
	spec := effectiveOutput()
	clause := where
	if spec.Kind == OutputYQ {
		clause = where + " AND " + yqToolchainsWhere()
	}
	rows, err := searchUnitData(clause)
	if err != nil {
		return err
	}
	if spec.Kind == OutputYQ {
		return printYQPerUnit(rows, spec.Arg)
	}
	if renderPayload(rows) {
		return nil
	}
	displayJSON(rows)
	return nil
}
