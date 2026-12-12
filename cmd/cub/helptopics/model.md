## What ConfigHub is

ConfigHub is a system of record for configuration. It stores fully rendered configuration, such as
Kubernetes YAML, as versioned data rather than as templates, and changes it with functions that
read, set and validate values in place. Every change is a Revision with a description and a diff.
Configuration is delivered by publishing a Release, an immutable OCI bundle that a GitOps
controller such as Argo CD or Flux pulls; ConfigHub holds no credentials for your clusters.

- **Structure.** A **Component** is a piece of software. Its **variants** are **Spaces** that name
  it by `ComponentID` and carry a `Variant` label: usually a **base**, which nothing is released
  from, and downstream variants such as `dev` and `prod`, cloned from it. A Space holds **Units**,
  each one versioned piece of configuration, by default one Kubernetes resource. Every change to a
  Unit is a **Revision**. **Links** relate Units: an upgrade Link is how a downstream Unit follows
  its upstream, and needs/provides Links fill in values one Unit takes from another.
- **Changing configuration.** **Functions** read (`cub function get`), change (`cub function set`)
  and validate (`cub function vet`) configuration in place. A **Trigger** runs a function on every
  change to the Units it applies to; a validating Trigger that fails records a **ValidationError**,
  which blocks publishing the Unit, and also promoting it or closing its ChangeSet when a workflow
  requires validation. **Guards** hold values a merge or a change must not overwrite; what they
  withhold is recorded on the Unit as a **Conflict**.
- **Grouping and governing changes.** A **ChangeSet** groups edits to many Units into one change
  that can be reviewed, reverted and released together. A **ChangeOrder** carries a change from a
  base through its variants, Stage by Stage, under a **ChangeWorkflow** whose gates say what must
  hold first. An approval is an **Attestation** recorded against Revisions; a **ReviewComment**
  comments on one. A **Tag** marks a set of Revisions; ChangeSets and ChangeOrders record their
  boundaries as Tags.
- **Delivery.** A **Target** is where a Space's configuration is delivered. **`cub release publish`**
  bundles the Units of a Space that are not `Unreleasable` for its release Target as a **Release**, which the
  controller pulls from the Space's OCI repository, which `cub space get` shows. A Release's live
  status reports what the controller did with it, when something reports it. A Release has no
  description of its own: `cub release changes` lists what one ships, with the descriptions
  recorded on its Revisions, ChangeSets and ChangeOrders, and `cub release publish --dry-run
  --include-changes` lists what a publish would ship.
- **Identity and automation.** A **ServiceAccount** is an identity for something that is not a
  person: a pipeline, an agent, or the controller pulling Releases. A **Channel** carries events,
  commands and external function invocations to whatever claims it. People are given access
  through **Groups**, which the identity provider manages; `cub group add` puts a service account in
  one. Each write, refused ones included, is recorded as an **AuditEvent**: who made it, under
  what grant, to what, and when (`cub audit list`, `cub audit report`).
- **ConfigHub's own configuration.** Triggers, Filters, Views, Links, Targets, Spaces, Components
  and other entities can each be backed by a hidden Unit holding the entity as a YAML document, so
  they get Revisions, diffs and validation too. `cub apply` creates and updates entities from such
  documents.

More: `cub <entity> explain`; docs `background/config-as-data.md`, `background/architecture.md`,
`background/entities/`, `background/concepts/variant.md`.
