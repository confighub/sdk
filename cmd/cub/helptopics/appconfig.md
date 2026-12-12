## Application configuration files

`cub k8s appconfig extract` works on Units, not a cluster: it moves the files a ConfigMap
holds in its data into AppConfig Units of their own, and links the ConfigMap's
Unit to each with an Insert Link that writes the file back into its data key. The rest of
the ConfigMap, its labels included, is left as it is, and the data key is guarded with
`Link=Insert`, so an upgrade from upstream no longer overwrites it. Data that is guarded
already needs `--clearance` for its guards, and a ConfigMap of variables
(`confighub.com/ConfigMapFormat: KeyValue`) is refused.

```
# Move a Grafana dashboard's JSON out of its ConfigMap into an AppConfig/JSON Unit
cub k8s appconfig extract --space $SPACE dashboard-my-app
```

`cub k8s appconfig configmap` deploys an AppConfig Unit as a ConfigMap, as an upload does for
a ConfigMap annotated with `confighub.com/toolchain`. By default the ConfigMap is mutable,
named after the AppConfig Unit: it creates a Kubernetes/YAML Unit, `<unit>-rendered`, holding
the ConfigMap with the file in one data key, and an Insert Link from it to the AppConfig Unit
that writes the file into that key whenever the AppConfig Unit changes, guarded with
`Link=Insert`. With `--immutable` the ConfigMap is named with a hash of its content: it creates
a `render-configmap` Invocation, an empty Unit and an Upsert Link that renders the ConfigMap
into it, guarded with `Link=Upsert`, and the `prune-configmaps` Trigger in a Space that runs its
own Triggers and lacks one. `--as-key-value` renders an `.env` file as one data key per
variable, with an Invocation and an Upsert Link. `--namespace-unit` links the ConfigMap's Unit
to the Unit holding its Namespace, `--changeset` creates it in an open ChangeSet, and
`--dry-run` reports what it would create.

Both commands give each workload using a mutable ConfigMap a hash Link: a TransformPaths Link
from the workload's Unit to the ConfigMap's Unit that fills a `hash.confighub.com/<configmap>`
annotation on its pod templates with the ConfigMap's hash, so that a change to the file rolls
its pods. A workload is found by a NeedsProvides Link from its Unit to the ConfigMap's Unit;
for one linked later, run `cub k8s appconfig configmap` on the AppConfig Unit again, which
adds the hash Links of the workloads it finds and changes nothing else.

```
# Keep an AppConfig Unit in a ConfigMap in the namespace the ns Unit holds
cub k8s appconfig configmap --space $SPACE app-config --namespace-unit ns

# After linking the workloads to app-config-rendered, give them hash Links
cub k8s appconfig configmap --space $SPACE app-config
```

More: `cub k8s appconfig --help`; docs `guide/app-config.md`.
