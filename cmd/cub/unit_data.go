// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package main

func init() {
	newUnitBlobCmd(
		"data",
		"Data",
		"Show the config data of a unit",
		`Display the configuration data of a unit, as text.

Use --output-file / -O to write the data to a file instead of stdout, and
-o yq=<expr> to print part of YAML configuration (Kubernetes/YAML,
AppConfig/YAML and ConfigHub/YAML units): the expression is evaluated on it.

With --where, reads every unit the clause selects in one request rather than one
per unit, and prints the endpoint's rows -- identity, DataHash, DataSize and the
document -- as JSON, because a stream of concatenated documents cannot say which
unit each came from. Scoped to --space when it is given. -o applies to those
rows, except -o yq=<expr>, which is evaluated on each selected unit with YAML
configuration and printed under a comment naming the unit.

To read values, run a get function rather than printing whole units: one such as
get-container-image or get-replicas, or get-yq on the resources --where-resource
selects, as in
cub function get --space my-space --where-resource "ConfigHub.ResourceType = 'v1/ConfigMap'" get-yq '.data'
A get function reads every unit --where selects, across Spaces with --space '*',
and labels each answer with its unit.
"cub help change-config" shows more.

To find the resources holding a value -- a label, an image, a setting -- across
Units and Spaces, ask 'cub resource list' rather than reading each Unit's data:
it matches in one request, as in
cub resource list --where "Data.metadata.labels.app = 'web'". Examples:

  cub unit data --space my-space my-unit
  cub unit data --space my-space my-unit -o yq='select(.kind == "Deployment") | .spec.replicas'
  cub unit data --space '*' --where "Slug = 'web'" -o yq='select(.kind == "Deployment") | .spec.replicas'
  cub unit data --space my-space --where "Slug LIKE 'app-%'"
  cub unit data --where "Labels.Tier = 'backend'" -o jq='.[].Slug'`,
		legacyFilenameAlias,
	)
}
