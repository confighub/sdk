## Commands

The `cub` CLI follows the pattern of:

```
cub <entity/area> <verb> [<flags>] [<arguments>]
```

For example:

```
cub unit create --space prod-eu deployment deployment.yaml
```

An entity that lives in a space is named by its slug, by `<space>/<slug>`, or by its UUID, and every command accepts all three wherever it takes a reference: positional arguments, and flags such as `--target`, `--unit`, `--filter` and `--with-unit`. A bare slug is looked up in the space `--space` names, and searched for across the organization when there is none, which is an error if more than one space holds it. `<space>/<slug>` names the space itself and wins over `--space`, so `cub unit get prod/frontend` reads the same unit whatever `--space` says. A UUID needs no space. Creating an entity always takes `--space`.

### Entities and areas

The entities are:

- `organization`, `organization-member`, `user`, `group`, `oauthclient`
- `space`, `component`, `unit`, `revision`, `mutation`, `link`, `tag`
- `trigger`, `filter`, `view`, `invocation`, `attribute`
- `changeset`, `changeorder`, `changeworkflow`, `attestation`, `review-comment`
- `target`, `release`, `resource`
- `serviceaccount`, `channel`, `command`, `commandrun`
- `audit`, the record of who did what, and `inbox`, what waits for your review

Other functional areas include:

- `auth`, `context`, `completion`, `version`, and `upgrade`, which replaces cub with its latest release
- `function`, which invokes functions
- `variant`, which works on the variants of a Component as a whole
- `draft`, which drafts a change to a Space in a Space of its own, then lands it
- `package`, which installs installer packages, such as `k8sbot`, into a Space
- `apply`, which creates and updates entities from YAML documents
- `k8s`, which reads the Kubernetes resources in Units and talks to clusters
- `cluster`, which wires a cluster to ConfigHub through Argo CD, Flux or Sveltos
- `plugin`, which installs and manages plugins such as `helm`
- `api`, for a request to an API endpoint no other command exposes

The standard entity verbs are `create`, `list`, `get`, `update` and `delete`; `explain`, which
describes the entity's fields from the API's schema; and `rename`, `move` (to another space),
`edit` (in an editor, as a YAML document) and `open` (in the web UI), where they apply. Some
entities, such as `user`, `revision`, and `mutation`, are read-only, and support `list`, `get`
and `explain`, and `data` for revisions.

The configuration of a unit or a revision is read with its own subcommand, which prints the data
as stored: `cub unit data <unit>`, which writes to a file with `-O <file>`, and
`cub revision data <unit> <revision-num>`, which writes to a file with `--filename <file>`.
To read a few values, use a get function instead (`cub help change-config`).

Workers were removed in v0.10.0, and with them the unit subcommands that applied, destroyed and
refreshed a Unit in a cluster or showed its live data, live state and bridge state. Configuration
reaches clusters only through Releases. Functions marked deprecated in `cub function list` have
replacements named in their descriptions.

More: `cub help lookup`, `cub help flags`, `cub help output`, `cub --help`.
