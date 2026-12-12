// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/spf13/cobra"
)

var spaceListCmd = &cobra.Command{
	Use:   "list",
	Short: "List spaces",
	Long:  getSpaceListHelp(),
	RunE:  spaceListCmdRun,
}

func getSpaceListHelp() string {
	baseHelp := `List spaces you have access to in this organization. The output includes slugs, the Component, the standard space labels, and the number of units. Use --output=wide to also show the counts of links, tags, changesets, change orders, change workflows, filters, views, invocations, triggers, targets, attributes, and channels.

Examples:
` + "```" + `
  # List all spaces with headers
  cub space list

  # List spaces with all summary counts
  cub space list --output=wide

  # List spaces with custom JQ filter
  cub space list -o jq='.[].Space.Slug'

  # List spaces matching a specific criteria
  cub space list --where "Labels.Environment = 'prod'"

  # List the spaces that are Variants of a Component
  cub space list --component my-app

  # List a Component's production spaces in one region
  cub space list --component my-app --environment prod --region us-east1

  # List spaces without headers for scripting
  cub space list --no-headers

  # List spaces in JSON format
  cub space list -o json
 ` + "```" + `
`

	return baseHelp
}

// Default columns to display when no custom columns are specified
var defaultSpaceColumns = []string{"Space.Slug", "Space.ComponentID", "Space.Labels", "Space.WhereTrigger", "TotalUnitCount", "TotalLinkCount", "TotalFilterCount", "TotalViewCount", "TotalTagCount", "TotalChangeSetCount", "TotalChangeOrderCount", "TotalChangeWorkflowCount", "TotalInvocationCount", "TriggerCountByEventType", "TotalTargetCount", "TotalAttributeCount", "TotalChannelCount"}

// spaceBaseSelectFields are the fields always returned by space list queries,
// regardless of the requested columns.
var spaceBaseSelectFields = []string{"Slug", "SpaceID", "OrganizationID"}

// Space-specific aliases
var spaceAliases = map[string]string{
	"Name": "Space.Slug",
	"ID":   "Space.SpaceID",
}

// Space custom column dependencies (e.g. Environment comes from Labels.Environment)
var spaceCustomColumnDependencies = func() map[string][]string {
	deps := make(map[string][]string, len(standardSpaceLabels)+1)
	deps["Component"] = []string{"ComponentID"}
	for _, label := range standardSpaceLabels {
		deps[label] = []string{"Labels"}
	}
	return deps
}()

// spaceCustomColumns are the columns the default table computes rather than reads: the
// Component's slug, a standard label by its bare name, and the two counts the server
// returns as a map.
var spaceCustomColumns = func() map[string]func(any) string {
	cols := make(map[string]func(any) string, len(standardSpaceLabels)+3)
	cols["Component"] = func(obj any) string {
		if extendedSpace, ok := obj.(*goclientnew.ExtendedSpace); ok {
			return spaceComponentSlug(extendedSpace)
		}
		return ""
	}
	for _, label := range standardSpaceLabels {
		cols[label] = func(obj any) string {
			if extendedSpace, ok := obj.(*goclientnew.ExtendedSpace); ok && extendedSpace.Space != nil {
				return extendedSpace.Space.Labels[label]
			}
			return ""
		}
	}
	cols["TriggerCountByEventType"] = func(obj any) string {
		if extendedSpace, ok := obj.(*goclientnew.ExtendedSpace); ok {
			return fmt.Sprintf("%d", totalCountMap(extendedSpace.TriggerCountByEventType))
		}
		return ""
	}
	return cols
}()

var spaceListArgs struct {
	component   string
	spaceLabels standardLabelFlagValues
}

func init() {
	addStandardListFlags(spaceListCmd)
	enableArchivedFlag(spaceListCmd)
	enableWherePermissionFlag(spaceListCmd)
	spaceListCmd.Flags().StringVar(&spaceListArgs.component, "component", "", "only list Spaces that are Variants of the Component with this slug; ANDed with --where")
	spaceListArgs.spaceLabels = addStandardLabelFilterFlags(spaceListCmd, "Space", standardSpaceLabels)
	enableListPagingFlags(spaceListCmd)
	enableViewFlag(spaceListCmd)
	spaceCmd.AddCommand(spaceListCmd)
}

func spaceListCmdRun(cmd *cobra.Command, args []string) error {
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}
	if err := spaceListArgs.spaceLabels.qualifyVariant(&spaceListArgs.component); err != nil {
		return err
	}
	effectiveWhere := addEqualityToWhereClause(where, "Component.Slug", spaceListArgs.component)
	effectiveWhere = spaceListArgs.spaceLabels.addToWhereClause(effectiveWhere)
	extendedSpaces, err := apiListExtendedSpaces(effectiveWhere, selectFields, filterID, true)
	if err != nil {
		return err
	}
	displayListResults(extendedSpaces, getExtendedSpaceSlug, displayExtendedSpaceList)
	return nil
}

// addEqualityToWhereClause AND's an attribute = 'value' constraint into an
// existing where clause. An empty value returns the clause unchanged so the flag
// supplying it can be left unset.
func addEqualityToWhereClause(whereClause, attribute, value string) string {
	if value == "" {
		return whereClause
	}
	constraint := fmt.Sprintf("%s = '%s'", attribute, value)
	if whereClause == "" {
		return constraint
	}
	return fmt.Sprintf("%s AND %s", whereClause, constraint)
}

func getExtendedSpaceSlug(extendedSpace *goclientnew.ExtendedSpace) string {
	return extendedSpace.Space.Slug
}

// spaceComponentSlug is the slug of the Space's included Component, empty for a
// Space in no Component.
func spaceComponentSlug(extendedSpace *goclientnew.ExtendedSpace) string {
	if extendedSpace.Component != nil {
		return extendedSpace.Component.Slug
	}
	return ""
}

// wideSpaceCountColumns are the count columns shown only with --output=wide.
// #Units is always shown, so it isn't listed here.
var wideSpaceCountColumns = []string{"#Links", "#Tags", "#ChangeSets", "#ChangeOrders", "#ChangeWorkflows", "#Filters", "#Views", "#Invocations", "#Triggers", "#Targets", "#Attributes", "#Channels"}

func wideSpaceCounts(extendedSpace *goclientnew.ExtendedSpace) []string {
	return []string{
		fmt.Sprintf("%d", extendedSpace.TotalLinkCount),
		fmt.Sprintf("%d", extendedSpace.TotalTagCount),
		fmt.Sprintf("%d", extendedSpace.TotalChangeSetCount),
		fmt.Sprintf("%d", extendedSpace.TotalChangeOrderCount),
		fmt.Sprintf("%d", extendedSpace.TotalChangeWorkflowCount),
		fmt.Sprintf("%d", extendedSpace.TotalFilterCount),
		fmt.Sprintf("%d", extendedSpace.TotalViewCount),
		fmt.Sprintf("%d", extendedSpace.TotalInvocationCount),
		fmt.Sprintf("%d", totalCountMap(extendedSpace.TriggerCountByEventType)),
		fmt.Sprintf("%d", extendedSpace.TotalTargetCount),
		fmt.Sprintf("%d", extendedSpace.TotalAttributeCount),
		fmt.Sprintf("%d", extendedSpace.TotalChannelCount),
	}
}

func displayExtendedSpaceList(extendedSpaces []*goclientnew.ExtendedSpace) {
	if displayRequestedColumns(extendedSpaces, spaceAliases, spaceCustomColumns) {
		return
	}
	wide := effectiveOutput().Kind == OutputWide
	table := tableView()
	if !noheader {
		header := append([]string{"Name", "Component"}, standardSpaceLabels...)
		header = append(header, "#Units")
		if wide {
			header = append(header, wideSpaceCountColumns...)
		}
		table.SetHeader(withArchivedSlugHeader(header))
	}
	for _, extendedSpace := range extendedSpaces {
		row := []string{extendedSpace.Space.Slug, spaceComponentSlug(extendedSpace)}
		for _, label := range standardSpaceLabels {
			row = append(row, extendedSpace.Space.Labels[label])
		}
		row = append(row, fmt.Sprintf("%d", extendedSpace.TotalUnitCount))
		if wide {
			row = append(row, wideSpaceCounts(extendedSpace)...)
		}
		table.Append(withArchivedSlug(row, extendedSpace.Space.Labels))
	}
	table.Render()
}

// apiListSpaces lists spaces and returns just their core records, delegating to
// apiListExtendedSpaces.
func apiListSpaces(whereFilter string, selectParam string) ([]*goclientnew.Space, error) {
	extendedSpaces, err := apiListExtendedSpaces(whereFilter, selectParam, "", false)
	if err != nil {
		return nil, err
	}
	spaces := make([]*goclientnew.Space, 0, len(extendedSpaces))
	for _, extendedSpace := range extendedSpaces {
		if extendedSpace.Space != nil {
			spaces = append(spaces, extendedSpace.Space)
		}
	}
	return spaces, nil
}

// apiListExtendedSpaces lists spaces. When summary is true the per-space counts
// (units, links, targets, triggers, …) are computed and returned, and each
// Space's Component is included, as displayed by the space list command; callers
// that only need the core Space records pass false to avoid that work.
func apiListExtendedSpaces(whereFilter string, selectParam string, filterParam string, summary bool) ([]*goclientnew.ExtendedSpace, error) {
	selectValue := handleSelectParameter(selectParam, selectFields, func() string {
		return buildSelectList("Space", listColumnsFor("cub space list"), "", defaultSpaceColumns, spaceAliases, spaceCustomColumnDependencies, spaceBaseSelectFields)
	})
	var with []func(*goclientnew.ListSpacesParams)
	include := ""
	if summary {
		with = append(with, func(p *goclientnew.ListSpacesParams) {
			s := true
			p.Summary = &s
		})
		include = "ComponentID"
	}
	return cubapi.ListSpaces(ctx, cubClient, cubapi.NewWhere(whereFilter), cubapi.ListOpts{
		Limit:           listLimit,
		OrderBy:         listOrderBy,
		Select:          cubapi.SelectFields(selectValue),
		Include:         include,
		Filter:          filterParam,
		Contains:        contains,
		WherePermission: wherePermission,
		IncludeHidden:   includeHidden,
		View:            listViewFor("cub space list"),
	}, with...)
}
