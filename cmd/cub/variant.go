// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

import (
	"github.com/confighub/sdk/core/cubapi"
	"github.com/spf13/cobra"
)

// AnnotationUpstreamSpaceID is the Space annotation "cub variant create" stamps
// on a new variant space, recording the UUID of the upstream space it was cloned
// from. "cub variant promote" reads it to find the space to promote from when
// the space's UpstreamSpaceID is not set.
const AnnotationUpstreamSpaceID = cubapi.AnnotationUpstreamSpaceID

// variantCmd is inherently multi-space: it reads from an upstream space and
// writes to a freshly created downstream space. It therefore does NOT use the
// standard spacePreRunE (which settles a single space). It only needs
// globalPreRun to initialize the API client.
var variantCmd = &cobra.Command{
	Use:               "variant",
	Short:             "Variant commands",
	Long:              getVariantCommandGroupHelp(),
	PersistentPreRunE: globalPreRun,
}

func getVariantCommandGroupHelp() string {
	baseHelp := `The variant subcommands create and manage variants of a space.

A variant is a clone of an upstream space (and its units) into a new downstream space,
customized for a different environment, region, tenant, or experiment. The clone is linked
to the upstream so it can later be upgraded as the upstream changes.

A variant is named as <component>/<variant> wherever these commands take one: the space naming
that Component whose Variant label is <variant>. Its space slug or ID is accepted as well.

Creating a variant clones a whole space and its units in one step, as 'cub space create' and
'cub unit create' do in bulk mode. The cloned space selects the Triggers the upstream space
selects -- its own Triggers, when it selects none -- and copies its Permissions; its delete
gates are not copied. To customize units as they are cloned, define PostClone Triggers in the
upstream space, or select them with its WhereTrigger or TriggerFilterID, and they run during
the clone. Trigger arguments can name space metadata in Go templates, such as
"template:{{.SpaceLabels.Region}}". Make any further changes after cloning.`

	return baseHelp
}

func init() {
	rootCmd.AddCommand(variantCmd)
}
