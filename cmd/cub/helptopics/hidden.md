## Hidden and archived entities

A hidden entity is left out of lists and bulk operations without being deleted or changed
otherwise: getting it by name works, and Triggers keep running on a hidden Unit. It is hidden when
its `HiddenReason` is set, a name such as `Retired`. ConfigHub hides the ConfigHub/YAML Units that
hold the configuration of other entities with the reason `BackingUnit`, and a delete with
`--archive` hides an entity with the reason `Archived`, which no client sets itself.

```
cub unit update --space $SPACE --patch old-cache --hidden-reason Retired
cub unit update --space $SPACE --patch old-cache --hidden-reason -
```

To select hidden entities in a list or a bulk operation:

- **`--include-hidden=<reasons>`** selects those hidden for the reasons given, comma-separated,
  as in `--include-hidden=BackingUnit`. With no value, or `*`, it selects those hidden for any
  reason but Archived; archived ones are selected only when the reasons name Archived, as in
  `--include-hidden='*,Archived'`.
- **A `--where` naming entities by `Slug` or `ID`** lists them whether hidden or not, but a bulk
  operation acts on archived ones only when `--include-hidden` names Archived. A `--where` naming
  `HiddenReason` selects hidden entities too.
- **`--archived`**, on a list, lists only archived entities, with the slug each had before it
  was archived: the same as `--include-hidden=Archived --where "HiddenReason = 'Archived'"`,
  ANDed with any `--where`. An archived entity is named `id<uuid>` until it is unarchived.

```
cub unit list --space $SPACE --include-hidden=BackingUnit
cub unit list --space $SPACE --archived
cub unit unarchive --space $SPACE --where "Labels.ArchivedSlug = 'old-cache'"
```

Commands that clone units, such as `cub variant create` and `cub variant promote`, take
`--include-hidden` to clone hidden units too; their help says how.

More: `cub unit delete --help` for `--archive`, `cub unit unarchive --help`; docs
`background/concepts/hidden.md`, `background/concepts/deleting.md`.
