## --set and --unset

`--set <path>=<value>` sets a field of the entity a command creates or updates, and
`--unset <path>` clears one, or removes the list element the path ends at. Both repeat.

- **A path** is field names separated by dots. A list element is addressed as `?<key>=<value>`,
  or by its position, as in `Stages.?Name=prod.WhereSpace`, and `--set` adds it when it is not
  there.
- **A value** in a list of plain values is separated from the next with `;`. An object, or a
  list of objects, is given as YAML or JSON. A reference to another entity is given as it is
  elsewhere: by slug, `<space>/<slug>` or ID.
- **With `--patch`**, a path can have no list element in it.

`cub <entity> explain` lists the fields.
