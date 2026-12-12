## Tracing a value

Where a value came from, followed upstream through merges and Links, and everything recorded
about one field:

```bash
cub unit blame --space web-dev backend --path image
cub variant blame web/dev
cub unit path --space web-dev backend REF
```

To find out who did something to an entity, rather than who set a value, read the audit events.
An organization admin reads all of them; anyone else reads only their own:

```bash
cub audit list
cub audit report UserActivity --user jane@example.com --since 2026-11-01T00:00:00Z --until 2026-12-01T00:00:00Z
```

More: `cub unit blame --help`, `cub unit path --help`, `cub audit --help`; docs `guide/blame.md`,
`guide/audit.md`.
