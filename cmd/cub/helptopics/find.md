## Finding things

`--where` selects entities by their attributes, and `--where-data` selects units by their
configuration. `cub <entity> explain --where` lists the attributes an entity's expressions can
name; the syntax of both is in the documentation:
https://docs.confighub.com/markdown/background/concepts/filters.md.

```
# Units with a label, cloned units, units never released, and units with unreleased changes
cub unit list --space $SPACE --where "Labels.tier = 'Backend'"
cub unit list --space $SPACE --where 'UpstreamRevisionNum > 0'
cub unit list --space $SPACE --where 'LastReleasedRevisionNum = 0'
cub unit list --space $SPACE --where 'HeadRevisionNum > LastReleasedRevisionNum AND TargetID IS NOT NULL'

# Units created after a time, and units by name: a prefix, any case, a regex, and not a prefix
cub unit list --space $SPACE --where "CreatedAt > '2025-02-18T23:16:34'"
cub unit list --space $SPACE --where "Slug LIKE 'test%'"
cub unit list --space $SPACE --where "Slug ILIKE '%backend%'"
cub unit list --space $SPACE --where "Slug ~ '^app-[0-9]+$'"
cub unit list --space $SPACE --where "Slug !~~ 'temp%'"

# Text in any searchable field, alone or with a --where
cub unit list --space $SPACE --contains "backend"
cub unit list --space $SPACE --where "CreatedAt > '2025-01-01'" --contains "api"
```

Find the resources holding a value, across every Space, in one request rather than reading each
Unit's data in turn:

```
cub resource list --where "Data.metadata.labels.app = 'web'"
cub resource list --where "ResourceType = 'v1/Secret' AND Space.Labels.Environment = 'prod'"
```

Get the units with more than one replica in a space:

```
cub function get --space $SPACE where-filter apps/v1/Deployment 'spec.replicas > 1' --quiet --show output -o jq='. as $e | .Output[] | select(.Passed == true) | {space: $e.SpaceSlug, unit: $e.UnitSlug}'
```

More: `cub help kubernetes` for `cub k8s get`, `cub resource list --help`.
