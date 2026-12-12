## Packages

Install a package into a Space: cub pulls it, asks for what its flags do not answer, renders it, and
uploads it. A bare name is a package ConfigHub publishes, at its newest release unless a version is
given. Installing again re-enters the Space's earlier install, so it upgrades:

```
cub package install k8sbot --space k8sbot-base --select argocd --namespace confighubbot
cub package install k8sbot:v0.2.13 --space k8sbot-base
```

Each install keeps an installer record in its Space. List the installs in the organization, or show
what one installed: its package, components, inputs and dependencies:

```
cub package list
cub package show --space k8sbot-base
```

More: `cub package --help`.
