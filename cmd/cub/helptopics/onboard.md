## Onboarding

A Component, its base from manifests, and a deployed variant. Each command has more options; read
its help before running it.

```bash
cub component create web
cub variant upload --component web --variant base --dry-run ./manifests
cub variant create dev web/base --target dev/target --namespace web --change-desc "Dev variant of web"
cub release publish web/dev --dry-run
```

`cub variant create` clones a whole space and its units into a new downstream variant space in
one step. The new space's `Variant` label is set to the variant name; other labels are inherited
from the upstream space, and `--stage`, `--environment`, and `--region` can add or change the
`Stage`, `Environment`, and `Region` labels. The slug defaults to `<component>-<variant>`, and
`--target` sets the new space's release Target.

A space can also be created on its own, as a variant of a Component, with the standard labels:

```
cub space create web-prod --component web --variant prod --environment Prod -o json
```

Create a unit from a configuration file, which waits for its triggers and resolve to run:

```
cub unit create --space $SPACE --verbose myunit config.yaml --change-desc "Initial configuration"
```

Clone a unit into another space, downstream of the original:

```
cub unit create --space $SPACE myclone --upstream-unit sample-deployment --upstream-space sample-space --change-desc "Clone of sample-deployment"
```

More: `cub variant upload --help`, `cub variant create --help`, `cub component --help`, and for
Helm charts the `cub-helm` plugin (`cub plugin install confighub/cub-helm`); docs
`guide/authoring-config.md`, `guide/variants.md`, `guide/environments.md`.
