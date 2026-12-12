## Common flags

### Selecting what a command works on

- `--space`: The space to operate in, by slug or UUID. Omitted, a list or bulk operation spans every space you can see, and a single entity is named as `<space>/<slug>`.
- `--variant`: The same scope as `--space`, named as `<component>/<variant>`, as in `cub unit list --variant web/prod`.
- `--resource`: On the function verbs, the one resource to operate on, as kubectl names it: `<kind>/<name>`, or `<kind>/<namespace>/<name>` when the name is held in several namespaces. `cub function set --variant web/base --resource Deployment/backend set-replicas 3` finds the unit holding that Deployment and runs on that resource alone. It is an error when it matches no resource or more than one.
- `--where`: An expression selecting the entities to list or to operate on, as in `--where "Labels.tier = 'Backend'"`. Applies to `list` and to all bulk operations. `cub help find` says where its syntax is, and has examples.
- `--include-hidden`: Also select hidden entities, such as the backing Units of other entities or archived ones. `cub help hidden` says how.
- `--contains`: Text to find, in any case, in any string or map field, such as `Slug`, `DisplayName` or `Labels`; ANDed with `--where`. Applies to `list`.
- `--filter`: Use a saved Filter entity in `<space>/<filter>` syntax to filter the operation.
- `--order-by`: Order the entities by the named fields, as comma-separated `ASC:Field`, `DESC:Field` or `Field` terms, such as `--order-by DESC:CreatedAt`. Entities with equal values are ordered by ID. Applies to `list`.
- `--limit`: Return at most this many entities. cub reads them from the server in pages of at most 1000, so the limit can be larger than that. With `--order-by`, it decides which entities are returned; without it, a list displayed newest first returns the newest. Applies to `list`.

### Input and operation

- `--label`: Add a label or list of labels, comma-separated, using key=value syntax. Applies to `create` and `update`.
- `--filename`: Read the JSON or YAML entity body from a file, URL, or standard input. Applies to `create` and `update`.
- `--patch`: Use the PATCH API rather than PUT (Update). Applies to `update`.
- `--dry-run`: Report what the command would write, and write nothing. The server makes the write, with every check it involves, and then rolls it back, so a dry run fails where the write would. Most commands that write take it: create and update, single and bulk, and commands such as `rename`, `move`, `apply`, `release publish`, `variant promote`, `variant upload` and the function verbs. Delete commands take it too. A few commands do not, such as `context delete` and `group remove`; each command's help lists its flags. A dry-run `unit create` with configuration tries only the create, since the configuration is written to the unit afterwards.
- `--wait`: Wait for asynchronous work a write starts, such as the Triggers that run after a change to a unit's configuration. The commands that start such work take it, most of them waiting by default; each one's help gives its default.
- `--timeout`, `--fail-on-timeout`: How long `--wait` waits for Triggers, 2m by default, and whether running out exits 4 rather than 0. The write is saved either way.
- `--set`: Set a field of the entity by its path, as in `Stages.?Name=prod.WhereSpace`.
- `--permission`, `--where-permission`: Grant permissions, and list what you may act on: `cub help permissions`.

`cub help flags <flag>` describes `--where`, `--space`, `--variant`, `--set`, `--timeout`,
`--from-stdin`, `--change-order` and `--prior-revisions` in full, and the flags commands share.
With `CONFIGHUB_AGENT` set, a command's `--help` describes its own flags, and names the shared
ones on one line, `Also:`, and the global ones on another, `Global:`.

More: `cub help output`, `cub help exit-codes`, `cub help hidden`, `cub help permissions`.
