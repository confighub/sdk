## Drafts

Draft a change without locking the Space, review it, and land it as one ChangeSet:

```bash
cub draft create web-base memory --where "Slug = 'backend'" --change-desc "Draft a backend memory change"
cub function set --space web-base-draft-memory --unit backend --dry-run -o mutations set-replicas 3
cub draft diff web-base/memory
cub draft land web-base/memory --dry-run
```

More: `cub draft --help`; docs `guide/changes.md`.
