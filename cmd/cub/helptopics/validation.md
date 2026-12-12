## Validation

A Trigger runs a function on every change to the Units it applies to; a validating Trigger that
fails records a ValidationError on the Unit, which blocks publishing it.

Create a trigger that validates that all Kubernetes Deployments have more than one replica:

```
cub trigger create --space $SPACE --verbose --description "Deployments need more than one replica; raise spec.replicas" replicated Mutation "Kubernetes/YAML" vet-cel 'r.kind != "Deployment" || r.spec.replicas > 1'
```

Create a trigger to ensure that no placeholder values remain before a unit is published:

```
cub trigger create --space $SPACE --description "No placeholder values; set each one the error names" complete Mutation "Kubernetes/YAML" vet-placeholders
```

Create a trigger that checks every resource against its Kubernetes schema:

```
cub trigger create --space $SPACE --description "Resources match their Kubernetes schemas; fix the fields the error names" schemas Mutation "Kubernetes/YAML" vet-schemas
```

Find units with validation errors, and get all validation errors of the units with a specific
one, which is named `<space>/<trigger>/<function>`:

```
cub unit list --space $SPACE --where 'LEN(ValidationErrors) > 0'
cub unit list --space $SPACE --where "ValidationErrors.$SPACE/complete/vet-placeholders = true" -o jq='.[].Unit.ValidationErrors'
```

More: `cub trigger --help`, `cub filter --help`, and for Kubernetes guardrail packs the
`cub-manage` plugin (`cub plugin install confighub/cub-manage`); docs
`guide/validation-and-policies.md`, `background/concepts/gates.md`.
