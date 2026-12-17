// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

package cubapi

import (
	"context"
	"fmt"
	"strings"

	"github.com/cockroachdb/errors"
	"sigs.k8s.io/yaml"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
)

// ApplyRequest is a set of ConfigHub/YAML entity documents for [ApplyEntities] to apply in one
// Space, as one source.
type ApplyRequest struct {
	// Space is the slug of the Space the documents' entities are in.
	Space string
	// Source names the applier. It owns the backing Units it writes, and each apply merges onto
	// what it sent the time before, so a source keeps one name for as long as it describes the
	// same entities.
	Source string
	// Client names the tool applying, as an upload's source records it.
	Client string
	// Description is recorded on each backing Unit's write and on the ChangeSet the apply opens.
	Description string
	// Documents are the entities' documents, each a value that marshals to one with EntityType and
	// Slug, as `cub apply` takes them.
	Documents []any
	// DryRun reports what the apply would do, and writes nothing.
	DryRun bool
	// Diff asks for each entity's Diff.
	Diff bool
}

// AppliedEntity is what became of one document's entity, or on a dry run what would.
type AppliedEntity struct {
	goclientnew.UploadEntityResult
	// BackingUnitAction is what became of the entity's backing Unit, such as Adopt for one the
	// source writes for the first time.
	BackingUnitAction string
	// Diff is what the apply changed in the entity's backing Unit, or would change, path by path
	// with the values on both sides; set when the request asked for it. A Unit the apply leaves
	// as it is has none.
	Diff *goclientnew.ConfigDiff
}

// ApplyEntities applies entity documents, as `cub apply` does: each is merged into its entity's
// backing Unit, and the entity is then created or patched from the Unit. An entity without a
// backing Unit gets one first, made from the entity.
//
// The merge is the source's own changes since it last applied: a field the document changes is
// set, a field the source stated before and leaves out now is removed, and every other field is
// left as it is. So a change made to the entity in ConfigHub, such as an argument set by hand on a
// Trigger, survives the next apply unless that apply changes the same field, where a merge patch
// would replace a whole list. Lists of objects merge by their keys, such as a Trigger's Arguments
// by ParameterName. The first apply onto an entity no source has applied sets what it states and
// removes nothing.
//
// The upload is partial: an entity the source applied before that the documents leave out is left
// alone. It returns what became of each document's entity, and an error naming every entity not
// written, with the results.
func ApplyEntities(ctx context.Context, c *Client, req ApplyRequest) ([]AppliedEntity, error) {
	var bundle strings.Builder
	for i, doc := range req.Documents {
		data, err := yaml.Marshal(doc)
		if err != nil {
			return nil, errors.Wrapf(err, "cubapi: render document %d", i+1)
		}
		bundle.WriteString("---\n")
		bundle.Write(data)
	}
	var with []func(*goclientnew.UploadParams)
	if req.Diff {
		with = append(with, WithUploadDiff)
	}
	result, err := Upload(ctx, c, goclientnew.UploadRequest{
		Files:                []goclientnew.UploadRequestFile{{Path: req.Source + ".yaml", Content: bundle.String()}},
		Partial:              true,
		ChangeDescription:    req.Description,
		ChangeSetDescription: req.Description,
		Source:               &goclientnew.UploadSourceInfo{Ref: req.Source, Client: req.Client},
		Components:           []goclientnew.UploadComponentRequest{{Space: req.Space, SourceName: req.Source}},
	}, req.DryRun, with...)
	if err != nil {
		return nil, err
	}
	var entities []AppliedEntity
	var failures []string
	for _, component := range result.Components {
		for _, space := range component.Spaces {
			for _, unit := range space.Units {
				e := unit.Entity
				if e == nil {
					continue
				}
				applied := AppliedEntity{UploadEntityResult: *e, BackingUnitAction: unit.Action}
				if unit.Action != "Unchanged" {
					applied.Diff = unit.Diff
				}
				entities = append(entities, applied)
				name := e.EntityType + " " + e.Slug
				switch {
				case unit.Error != nil:
					failures = append(failures, fmt.Sprintf("%s: its backing Unit %s: %s", name, unit.Slug, errString(unit.Error)))
				case e.Error != nil:
					failures = append(failures, fmt.Sprintf("%s: %s", name, errString(e.Error)))
				case e.Action == "Pending" && !req.DryRun:
					failures = append(failures, fmt.Sprintf("%s: the Triggers of its backing Unit %s had not finished; apply again", name, unit.Slug))
				case e.Action == "Skipped":
					failures = append(failures, fmt.Sprintf("%s: an entity it names was not written", name))
				}
			}
		}
	}
	if len(entities) < len(req.Documents) {
		failures = append(failures, fmt.Sprintf("the server reported %d of the %d documents", len(entities), len(req.Documents)))
	}
	if len(failures) > 0 {
		return entities, fmt.Errorf("not applied: %s", strings.Join(failures, "; "))
	}
	return entities, nil
}
