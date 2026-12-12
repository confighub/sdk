## Entities as documents

Triggers, Filters, Views, Links, Targets, Spaces, Components and other entities can each be
backed by a hidden Unit holding the entity as a YAML document, so they get Revisions, diffs and
validation too. `cub apply` creates and updates entities from such documents:

```bash
cub apply --space platform -f platform/ --dry-run
```

More: `cub apply --help`; docs `background/concepts/backing-units.md`, `guide/backing-units.md`.
