// Copyright (C) ConfigHub, Inc.
// SPDX-License-Identifier: MIT

// Finding by Hash (find_by_hash.go) answers whether an Invocation, Filter or Trigger like one a
// caller describes already exists. The server gives each a Hash of the fields that decide what it
// does -- not its Slug, DisplayName, Labels or Space -- so two with one Hash do the same thing. A
// description is hashed by creating it with dry_run, which runs the server's own computation and
// writes nothing. Then the entities with that Hash are listed.
//
// A Trigger's Hash covers the Hash of the Invocation it runs, not the Invocation's ID, so Triggers
// running identical Invocations from different Spaces have one Hash.
//
// Each Find takes an optional Space. Given one, it searches that Space; given none, every Space the
// caller can view. A Trigger is found for a Space as the Space selects its Triggers: with its
// WhereTrigger and TriggerFilterID, or, when it has neither, from the Triggers in it.
//
// Hidden entities are not found, as a list leaves them out, with one exception that follows the
// server: a Space with neither WhereTrigger nor TriggerFilterID runs each Trigger in it but an
// archived one, so a Trigger hidden for another reason is found there.
package cubapi

import (
	"context"
	"fmt"

	goclientnew "github.com/confighub/sdk/core/openapi/goclient-new"
	"github.com/google/uuid"
)

// hashProbeSlug is the Slug a description is dry-run created with to hash it. A Slug is no part of
// a Hash, and one no entity has keeps a description named after an existing entity from being
// refused as a duplicate.
func hashProbeSlug() string {
	return "hash-" + uuid.NewString()
}

// InvocationHash is the Hash the server gives invocation, computed by creating it in
// invocation.SpaceID with dry_run, which writes nothing. The caller needs permission to create an
// Invocation in that Space.
func InvocationHash(ctx context.Context, c *Client, invocation goclientnew.Invocation) (string, error) {
	invocation.Slug = hashProbeSlug()
	res, err := c.API.CreateInvocationWithResponse(ctx, invocation.SpaceID, &goclientnew.CreateInvocationParams{DryRun: dryRun(true)}, invocation)
	if IsAPIError(err, res) {
		return "", InterpretErrorGeneric(err, res)
	}
	return hashOf("Invocation", res.JSON200, func(i *goclientnew.Invocation) string { return i.Hash })
}

// FilterHash is the Hash the server gives filter, computed by creating it in filter.SpaceID with
// dry_run, which writes nothing. The caller needs permission to create a Filter in that Space.
func FilterHash(ctx context.Context, c *Client, filter goclientnew.Filter) (string, error) {
	filter.Slug = hashProbeSlug()
	res, err := c.API.CreateFilterWithResponse(ctx, filter.SpaceID, &goclientnew.CreateFilterParams{DryRun: dryRun(true)}, filter)
	if IsAPIError(err, res) {
		return "", InterpretErrorGeneric(err, res)
	}
	return hashOf("Filter", res.JSON200, func(f *goclientnew.Filter) string { return f.Hash })
}

// TriggerHash is the Hash the server gives trigger, computed by creating it in trigger.SpaceID with
// dry_run, which writes nothing. The caller needs permission to create a Trigger in that Space, and
// to use the Invocation it runs, if it runs one.
func TriggerHash(ctx context.Context, c *Client, trigger goclientnew.Trigger) (string, error) {
	trigger.Slug = hashProbeSlug()
	res, err := c.API.CreateTriggerWithResponse(ctx, trigger.SpaceID, &goclientnew.CreateTriggerParams{DryRun: dryRun(true)}, trigger)
	if IsAPIError(err, res) {
		return "", InterpretErrorGeneric(err, res)
	}
	return hashOf("Trigger", res.JSON200, func(t *goclientnew.Trigger) string { return t.Hash })
}

// hashOf is the Hash of the entity a dry-run create returned.
func hashOf[Entity any](entityType string, entity *Entity, hash func(*Entity) string) (string, error) {
	if entity == nil || hash(entity) == "" {
		return "", fmt.Errorf("cubapi: the dry-run create of a %s returned no Hash", entityType)
	}
	return hash(entity), nil
}

// FindInvocations lists the Invocations that do what invocation describes: those with its Hash (see
// [InvocationHash]), in space if it is given, or in every Space the caller can view.
func FindInvocations(ctx context.Context, c *Client, invocation goclientnew.Invocation, space *goclientnew.UUID) ([]*goclientnew.Invocation, error) {
	hash, err := InvocationHash(ctx, c, invocation)
	if err != nil {
		return nil, err
	}
	return FindInvocationsByHash(ctx, c, hash, space)
}

// FindInvocationsByHash lists the Invocations whose Hash is hash, in space if it is given, or in
// every Space the caller can view, ordered by ID.
func FindInvocationsByHash(ctx context.Context, c *Client, hash string, space *goclientnew.UUID) ([]*goclientnew.Invocation, error) {
	where, err := hashWhere(hash, space)
	if err != nil {
		return nil, err
	}
	found, err := ListInvocations(ctx, c, where, ListOpts{})
	if err != nil {
		return nil, err
	}
	return entitiesOf(found, func(e *goclientnew.ExtendedInvocation) *goclientnew.Invocation { return e.Invocation }), nil
}

// FindFilters lists the Filters that select what filter describes: those with its Hash (see
// [FilterHash]), in space if it is given, or in every Space the caller can view.
func FindFilters(ctx context.Context, c *Client, filter goclientnew.Filter, space *goclientnew.UUID) ([]*goclientnew.Filter, error) {
	hash, err := FilterHash(ctx, c, filter)
	if err != nil {
		return nil, err
	}
	return FindFiltersByHash(ctx, c, hash, space)
}

// FindFiltersByHash lists the Filters whose Hash is hash, in space if it is given, or in every Space
// the caller can view, ordered by ID.
func FindFiltersByHash(ctx context.Context, c *Client, hash string, space *goclientnew.UUID) ([]*goclientnew.Filter, error) {
	where, err := hashWhere(hash, space)
	if err != nil {
		return nil, err
	}
	found, err := ListFilters(ctx, c, where, ListOpts{})
	if err != nil {
		return nil, err
	}
	return entitiesOf(found, func(e *goclientnew.ExtendedFilter) *goclientnew.Filter { return e.Filter }), nil
}

// FindTriggers lists the Triggers that do what trigger describes: those with its Hash (see
// [TriggerHash]). Given space, it lists those the Space selects, as [FindTriggersByHash] does;
// given none, those in every Space the caller can view.
func FindTriggers(ctx context.Context, c *Client, trigger goclientnew.Trigger, space *goclientnew.UUID) ([]*goclientnew.Trigger, error) {
	hash, err := TriggerHash(ctx, c, trigger)
	if err != nil {
		return nil, err
	}
	return FindTriggersByHash(ctx, c, hash, space)
}

// FindTriggersByHash lists the Triggers whose Hash is hash, ordered by ID. Given space, it lists
// those the Space selects: the ones its WhereTrigger and TriggerFilterID select, wherever they
// are, or, when it has neither, the ones in it. Given none, it lists those in every Space the
// caller can view.
func FindTriggersByHash(ctx context.Context, c *Client, hash string, space *goclientnew.UUID) ([]*goclientnew.Trigger, error) {
	where, err := hashWhere(hash, nil)
	if err != nil {
		return nil, err
	}
	var opts ListOpts
	if space != nil {
		where, opts, err = spaceTriggerSelection(ctx, c, *space, where)
		if err != nil {
			return nil, err
		}
	}
	found, err := ListTriggers(ctx, c, where, opts)
	if err != nil {
		return nil, err
	}
	return entitiesOf(found, func(e *goclientnew.ExtendedTrigger) *goclientnew.Trigger { return e.Trigger }), nil
}

// spaceTriggerSelection narrows where to the Triggers the Space spaceID selects, as the server
// selects them: with its WhereTrigger and TriggerFilterID, which are AND-ed, or, when it has
// neither, the Triggers in it but archived ones.
func spaceTriggerSelection(ctx context.Context, c *Client, spaceID goclientnew.UUID, where Where) (Where, ListOpts, error) {
	spaces, err := ListSpaces(ctx, c, Where{}.SpaceID(spaceID), ListOpts{Select: "SpaceID,Slug,WhereTrigger,TriggerFilterID"})
	if err != nil {
		return where, ListOpts{}, err
	}
	if len(spaces) == 0 || spaces[0].Space == nil {
		return where, ListOpts{}, fmt.Errorf("cubapi: space %s not found", spaceID)
	}
	space := spaces[0].Space
	if space.WhereTrigger == "" && space.TriggerFilterID == nil {
		return where.SpaceID(spaceID), ListOpts{IncludeHidden: "*"}, nil
	}
	var opts ListOpts
	if space.TriggerFilterID != nil {
		opts.Filter = space.TriggerFilterID.String()
	}
	// A where expression has no OR, so AND-ing the Space's WhereTrigger with the Hash term needs no
	// parentheses.
	return where.And(space.WhereTrigger), opts, nil
}

// hashWhere selects the entities whose Hash is hash, in space if it is given.
func hashWhere(hash string, space *goclientnew.UUID) (Where, error) {
	if hash == "" {
		return Where{}, fmt.Errorf("cubapi: no Hash to find entities by")
	}
	where := Where{}.Eq("Hash", hash)
	if space != nil {
		where = where.SpaceID(*space)
	}
	return where, where.Err()
}

// entitiesOf is the core record of each Extended envelope that has one.
func entitiesOf[Extended any, Entity any](found []*Extended, entity func(*Extended) *Entity) []*Entity {
	entities := make([]*Entity, 0, len(found))
	for _, e := range found {
		if record := entity(e); record != nil {
			entities = append(entities, record)
		}
	}
	return entities
}
