## Publishing

Approve the units in a space, recording an Attestation that a change workflow can require, then
preview what a Release would ship, show it to the user, publish it, and read what it shipped:

```bash
cub variant approve web-dev
cub release publish web-dev --dry-run --include-changes
cub release publish web-dev
cub release changes web-dev
```

A Release bundles the Units of the Space that are not `Unreleasable` for its release Target. A
published Release is not yet a healthy rollout: `cub release get` shows its live status, when
something reports it.

More: `cub release --help`, `cub target --help`, `cub cluster --help`; docs `guide/releases.md`,
`guide/gitops.md`, `background/concepts/liveresources.md`.
