## --where

`--where` selects the entities a list or a bulk operation works on with an expression over their
attributes, such as `Slug LIKE 'app-%'`. Comparisons are joined with AND. Strings are compared
with `=`, `!=`, `<`, `>`, `<=` and `>=`; matched with `LIKE`, `NOT LIKE` and `ILIKE`, which take
`%` and `_` as wildcards; and matched with the POSIX regular expression operators `~`, `~*`, `!~`
and `!~*`. An attribute of a related entity is named with its prefix, as in
`UpstreamUnit.Slug = 'base'`; when the reference is a list, a `*` segment matches any element, as
in `FromLink.*.Slug = 'upgrade-app'`.

```
cub unit list --space $SPACE --where "Slug LIKE 'app-%'"
cub unit list --space $SPACE --where "DisplayName ILIKE '%backend%'"
cub unit list --space $SPACE --where "Slug ~ '^[a-z]+-[0-9]+$'"
```

`cub <entity> explain --where` lists the attributes an entity's expressions can name, and
`cub <entity> explain --where <attribute>` describes one. Hidden entities are left out unless
`--include-hidden` names them (`cub help hidden`). `cub help find` has more examples; the syntax
in full is in the documentation:
https://docs.confighub.com/markdown/background/concepts/filters.md.
