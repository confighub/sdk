## Changing configuration

Functions read, change and validate configuration in place. They are grouped into three
verb-scoped commands that enforce the kind of function they invoke. Each one validates its
arguments against the cached function signatures (refreshed at login and by `cub function list`):

- `cub function vet` — validating functions (Validating=true) only
- `cub function get` — non-mutating functions (Mutating=false; includes plain readonly and validating)
- `cub function set` — mutating functions (Mutating=true) only

`cub function do` (and `cub function exec`) remain available as a mixed escape hatch that accepts
any kind. Prefer a verb: it catches a wrong-kind call before anything is written, and it scopes
what a role or agent is permitted to run. Each verb also supplies a missing prefix, so
`cub function set replicas 3` invokes `set-replicas`. `cub function list` and
`cub function explain <function>` say what functions exist and what parameters they take.

Set an image for the `nginx` container of a Kubernetes Deployment, previewing it first:

```
cub function set --space $SPACE --where "Slug = 'mydeployment'" --dry-run -o mutations set-container-image nginx nginx:mainline-otel
cub function set --space $SPACE --where "Slug = 'mydeployment'" --change-desc "Move nginx to mainline-otel" set-container-image nginx nginx:mainline-otel
```

Change one resource of a variant, found by its kind and name:

```
cub function set --variant web/base --resource Deployment/backend --dry-run -o mutations set-replicas 3
```

Read values with `cub function get`, not by printing whole Units with `cub unit data`. A get
function reads one attribute, such as a container's image or the replica count, from every Unit
selected; `cub function list --where "FunctionName LIKE 'get-%'"` lists them. For anything else,
`get-yq` runs a yq expression on the resources `--where-resource` selects:

```
cub function get --space $SPACE --show values get-container-image nginx
cub function get --space $SPACE --show values get-replicas
cub function get --space $SPACE --where-resource "ConfigHub.ResourceType = 'v1/ConfigMap'" get-yq '.data.LOG_LEVEL'
cub function get --space $SPACE --where-resource "ConfigHub.ResourceName = 'web/backend'" get-yq '.spec.template.spec.containers[] | select(.name == "api") | .resources'
```

`cub help find` finds the Units and resources that hold a value. Read a Unit's whole configuration
only to edit it as a file:

```
cub unit data --space web-dev backend -O backend.yaml
cub unit update --space web-dev backend backend.yaml --dry-run -o mutations
```

More: `cub function --help`, `cub unit update --help`, `cub changeset --help`,
`cub help drafts`, `cub help guards`; docs `guide/functions.md`, `guide/changes.md`,
`guide/unit-sets.md`.
