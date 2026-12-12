## Kubernetes

`cub k8s get` and `cub k8s types` read the Kubernetes resources held in Units, naming
resource types the way kubectl does. They report configuration, not live cluster state.

```
# List resources of a type, in a space or across the fleet
cub k8s get deploy --space $SPACE
cub k8s get netpol --target prod-use2/prod-use2-oci
cub k8s get deploy,sts --space "*"

# Everything except CustomResourceDefinitions
cub k8s get all --space $SPACE

# Describe resources, like "kubectl describe"
cub k8s get deploy my-app --space $SPACE --show detail

# Print the stored YAML
cub k8s get cm my-config --space $SPACE --show data --quiet

# Which resource types exist, and how widely they are used
cub k8s types --space "*"
```

Resource-level conditions go in `--where-resource`, Unit-level ones in `--where`; the two
are independent and combine:

```
cub k8s get deploy --space "*" --where-resource "spec.replicas > 1" --where "Labels.Tier = 'Backend'"
```

`cub k8s source`, `cub k8s refresh`, and `cub k8s collect` are the other half of the group:
they talk to a Kubernetes cluster directly. The kubeconfig is loaded with the usual precedence
(`--kubeconfig` flag, then `KUBECONFIG`, then `~/.kube/config`), and `--kube-context`
selects the context.

```
# Trace a live resource back to its ConfigHub Unit
cub k8s source deployment my-app --namespace my-namespace

# Bring a resource's cluster-side changes back into its Unit
cub k8s refresh deployment my-app --namespace my-namespace --dry-run

# Collect cluster facts (version, CRDs, storage/ingress classes) onto a Target
cub k8s collect --space $SPACE --kube-context kind-kind my-target

# Preview the facts without updating anything
cub k8s collect --kube-context kind-kind --dry-run
```

`cub k8s refresh` finds the Unit from the ConfigHub annotations on the live resource, strips
everything that is cluster state rather than configuration, diffs what is left against the
Unit's `LastReleasedRevisionNum` — the revision last published in a Release — and patches
just that difference onto the Unit's head. Only the named resource is touched, and guarded
paths, such as an `Override` guard on a value set on purpose, are reported as conflicts rather
than overwritten unless `--clearance` covers the guard.

`cub k8s collect` stores the facts in the Target's `Facts` map under `Cluster.*` keys, which
can then be used in `where` queries and parameter expansion.

More: `cub k8s --help`, `cub cluster --help`, `cub help appconfig`.
