## Promoting changes

Change the base, carry the change to a variant, and check what it withheld:

```bash
cub function set --variant web/base --resource Deployment/backend --dry-run -o mutations set-replicas 3
cub variant promote web/dev --dry-run -o mutations
cub variant conflicts web/dev
```

`cub unit upgrade` merges the upstream's changes into one unit, or the units `--where` selects,
and can stop at a revision (`--to`) or take only some (`--revisions`):

```bash
cub unit upgrade --space web-dev backend --to Tag:release-2 --dry-run -o mutations
```

A governed rollout: a ChangeOrder promoted Stage by Stage, approved, and released. A fix made in
review moves the change's release tag to the fixed revisions before releasing:

```bash
cub variant promote --change-order web-base/bump-image --target-stage staging --dry-run -o mutations
cub variant approve --change-order web-base/bump-image --stage staging --dry-run
cub variant tag ChangeOrder:web-base/bump-image --move --stage staging
cub release publish --revision ChangeOrder:web-base/bump-image web-staging --dry-run
cub changeorder get --space web-base bump-image
```

More: `cub variant promote --help`, `cub unit upgrade --help`, `cub changeorder --help`, `cub changeworkflow --help`,
`cub variant approve --help`, `cub help publish`, `cub help guards`; docs `guide/promotion.md`,
`guide/advanced-merging.md`.
