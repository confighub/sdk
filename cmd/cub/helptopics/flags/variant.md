## --variant and --component

`--variant` names the space a command works in by what it is rather than by its slug: as
`<component>/<variant>`, the space that names that Component and whose `Variant` label is
`<variant>`, or as `<variant>` alone with `--component <component>`. It is the same scope as
`--space`, and the two cannot be combined. `cub unit list --variant web/prod` lists the units of
the web Component's prod variant whatever its space is called.
