// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"fmt"

	"github.com/confighub/sdk/core/cubapi"
	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

var linkListCmd = &cobra.Command{
	Use:   "list",
	Short: "List links",
	Long: `List links you have access to in a space or across all spaces. The output includes each link's slug and space, its From and To units and the To unit's space, its update type, whether it updates automatically and is stale, and its merge pointers.

Examples:
` + "```" + `
  # List all links in a space
  cub link list --space my-space

  # List links across all spaces
  cub link list --where "DisplayName = 'app-to-db'"

  # List links with custom JQ filter
  cub link list --space my-space --quiet -o jq=".[].Slug"

  # List links to a specific unit
  cub link list --space my-space --where "ToUnitID = 'c871ca3a-d9ca-4eeb-a576-79c3b5a2ca97'"

  # List links from a specific unit
  cub link list --space my-space --where "FromUnitID = 'c871ca3a-d9ca-4eeb-a576-79c3b5a2ca97'"

  # List cross-space links across all spaces
  cub link list --where "ToSpaceID != SpaceID"

  # List the links that are behind their upstream unit and do not update themselves
  cub link list --where "Stale = true AND AutoUpdate = false"

  # List the links that carry a named attribute
  cub link list --where "Bindings.*.AttributeName = 'image'"

  # List the transform links that write a path
  cub link list --where "DownstreamPaths.*.Path LIKE 'spec.replicas%'"

  # List the links that stamp a guard on what they write
  cub link list --where "Guards.owner = 'transform-link'"

  # List links without headers for scripting
  cub link list --space my-space --no-headers

  # List only link names
  cub link list --space my-space --no-headers -o name

  # List links in JSON format
  cub link list --space my-space -o json
` + "```" + `
`,
	Args:        cobra.ExactArgs(0),
	RunE:        linkListCmdRun,
	Annotations: map[string]string{"OrgLevel": ""},
}

// Default columns to display when no custom columns are specified
var defaultLinkColumns = []string{"Link.Slug", "Space.Slug", "FromUnit.Slug", "ToUnit.Slug", "ToSpace.Slug", "Link.UpdateType", "Link.AutoUpdate", "Link.Stale", "Link.UpstreamLinkID", "Link.UpstreamLastMergedRevisionNum", "Link.DownstreamLastMergedRevisionNum"}

// linkListInclude is the Include parameter for link list queries.
const linkListInclude = "SpaceID,FromUnitID,ToUnitID,ToSpaceID"

// linkBaseSelectFields are the fields always returned by link list queries.
var linkBaseSelectFields = []string{"Slug", "LinkID", "SpaceID", "OrganizationID"}

// Link-specific aliases
var linkAliases = map[string]string{
	"Name": "Link.Slug",
	"ID":   "Link.LinkID",
}

// Link custom column dependencies
var linkCustomColumnDependencies = map[string][]string{}

func init() {
	addStandardListFlags(linkListCmd)
	enableArchivedFlag(linkListCmd)
	enableWherePermissionFlag(linkListCmd)
	enableListPagingFlags(linkListCmd)
	enableViewFlag(linkListCmd)
	linkCmd.AddCommand(linkListCmd)
}

func linkListCmdRun(cmd *cobra.Command, args []string) error {
	filterID, err := parseFilterFlag(filter)
	if err != nil {
		return err
	}

	links, err := apiListLinks(selectedSpaceID, where, selectFields, filterID)
	if err != nil {
		return err
	}

	displayListResults(links, getLinkSlug, displayLinkList)
	return nil
}

func getLinkSlug(extendedLink *goclientnew.ExtendedLink) string {
	space := ""
	if extendedLink.Space != nil {
		space = extendedLink.Space.Slug
	}
	return prefixedSlug(space, extendedLink.Link.Slug)
}

func displayLinkList(extendedLinks []*goclientnew.ExtendedLink) {
	if displayRequestedColumns(extendedLinks, linkAliases, nil) {
		return
	}
	wide := effectiveOutput().Kind == OutputWide
	table := tableView()
	if !noheader {
		header := []string{"Name", "Space", "From-Unit", "To-Unit", "To-Space", "Update-Type", "Auto-Update", "Stale"}
		if wide {
			header = append(header, "Upstream-Merged-Rev", "Downstream-Merged-Rev", "Upstream-Link-ID")
		}
		table.SetHeader(withArchivedSlugHeader(header))
	}
	for _, extendedLink := range extendedLinks {
		link := extendedLink.Link
		space := ""
		if extendedLink.Space != nil {
			space = extendedLink.Space.Slug
		}
		fromUnitSlug := ""
		if extendedLink.FromUnit != nil {
			fromUnitSlug = extendedLink.FromUnit.Slug
		}
		toUnitSlug := ""
		if extendedLink.ToUnit != nil {
			toUnitSlug = extendedLink.ToUnit.Slug
		}
		toSpaceSlug := ""
		if extendedLink.ToSpace != nil {
			toSpaceSlug = extendedLink.ToSpace.Slug
		} else if link.ToSpaceID.String() == selectedSpaceID {
			toSpaceSlug = selectedSpaceSlug
		}
		autoUpdate := ""
		if link.AutoUpdate {
			autoUpdate = "true"
		}
		stale := ""
		if link.Stale {
			stale = "true"
		}
		row := []string{
			link.Slug,
			space,
			fromUnitSlug,
			toUnitSlug,
			toSpaceSlug,
			link.UpdateType,
			autoUpdate,
			stale,
		}
		if wide {
			upstreamLinkID := ""
			if link.UpstreamLinkID != nil {
				upstreamLinkID = link.UpstreamLinkID.String()
			}
			row = append(row,
				fmt.Sprintf("%d", link.UpstreamLastMergedRevisionNum),
				fmt.Sprintf("%d", link.DownstreamLastMergedRevisionNum),
				upstreamLinkID,
			)
		}
		table.Append(withArchivedSlug(row, link.Labels))
	}
	table.Render()
}

// apiListLinks lists links via the org-level endpoint, scoped to a single space
// by a SpaceID clause unless spaceID is "*" (list across all spaces).
func apiListLinks(spaceID string, whereFilter string, selectParam string, filterParam string) ([]*goclientnew.ExtendedLink, error) {
	where := cubapi.NewWhere(whereFilter)
	if spaceID != "*" {
		where = where.SpaceID(goclientnew.UUID(uuid.MustParse(spaceID)))
	}
	return apiListAllLinks(where, selectParam, filterParam)
}

func apiListAllLinks(where cubapi.Where, selectParam string, filterParam string) ([]*goclientnew.ExtendedLink, error) {
	selectValue := handleSelectParameter(selectParam, selectFields, func() string {
		return buildSelectList("Link", listColumnsFor("cub link list"), linkListInclude, defaultLinkColumns, linkAliases, linkCustomColumnDependencies, linkBaseSelectFields)
	})
	return cubapi.ListLinks(ctx, cubClient, where, cubapi.ListOpts{
		Limit:           listLimit,
		OrderBy:         listOrderBy,
		Select:          cubapi.SelectFields(selectValue),
		Include:         linkListInclude,
		Filter:          filterParam,
		Contains:        contains,
		WherePermission: wherePermission,
		IncludeHidden:   includeHidden,
		View:            listViewFor("cub link list"),
	})
}
