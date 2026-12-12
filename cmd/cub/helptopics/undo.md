## Undoing changes

Take back a change and keep what came after, back out a ChangeOrder, or restore one Unit to an
earlier revision, previewing each first:

```bash
cub variant revert ChangeSet:web-base/tls-rollout --dry-run -o mutations
cub unit revert --space web-dev backend HeadRevisionNum --dry-run -o mutations
cub variant demote web/dev --change-order web-base/bump-image --dry-run
cub unit restore --space web-dev backend Tag:release-2 --dry-run -o mutations
```

A unit created since v0.2.16 begins with an empty revision 1, so its first configuration is
revision 2; `cub revision list` shows which.

More: `cub unit revert --help`, `cub unit restore --help`, `cub variant revert --help`,
`cub variant demote --help`; docs `guide/changes.md`, `guide/promotion.md`, `guide/releases.md`.
