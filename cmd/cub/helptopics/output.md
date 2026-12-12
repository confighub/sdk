## Output

- `--debug`: Print API calls. Applies to all verbs.
- `--quiet`: Do not print default output. Applies to all verbs.
- `--verbose`: Print details of the returned entity, additive with default output. Applies to `create` and `update`.
- `-o, --output <format>`: Select an alternative output format (kubectl-style). Accepts one of:
  - `json` — payload as indented JSON
  - `yaml` — payload as YAML
  - `name` — slugs only (space-resident entities print as `<space-slug>/<slug>`)
  - `wide` — full default columns (list commands)
  - `jq=<expr>` — apply `jq` expression to the payload
  - `yq=<expr>` — apply `yq` expression to the payload
  - `custom-columns=<spec>` — projection spec (list commands with dynamic columns)
  - `mutations` — colored diff of the resource mutations; works with or without `--dry-run`
- `--show <section>`: Function commands only (`do`, `exec`, `vet`, `get`, `set`). Selects which sub-payload of a FunctionInvocationsResponse is the subject. Valid values: `output`, `values`, `data`. `cub k8s get` has its own `--show` (`list`, `detail`, `data`). `--show` and `-o` are orthogonal: `--show output -o json` renders the Outputs section as JSON.
- `-O, --output-file <path>`: Write raw payloads (such as `--show data` on function commands) to a file. Accepts `{space}`, `{unit}`, `{section}` placeholders for per-unit file paths. Parent directories are created as needed.
- `--no-headers`: Omit header lines on list output. Applies to `list`.
- `--columns <fields>`: Select columns to display on list commands that support dynamic columns. Comma-separated or repeated. Equivalent to `-o custom-columns=<spec>`.

### Reading structured output

- `get` and `list` wrap each entity with the entities related to it, so a field is at
  `-o jq='.Unit.Slug'`, and a list's rows are `-o jq='.[].Unit.Slug'`. Read `-o json` once before
  writing a jq expression; table column headings are not JSON keys.
- With `--show output` and `-o json`, a function command prints one object per Unit, holding its
  `SpaceSlug`, `UnitSlug` and `Output`: `-o jq='.Output[]'`, or
  `-o jq='. as $u | .Output[] | {unit: $u.UnitSlug, value: .Value}'` to keep the Unit's name.
- `-o mutations` shows what a change did, or with `--dry-run` what it would do, path by path.

### Deprecated output flags

These continue to work as aliases, and using one prints a one-line migration hint:

| Deprecated                                          | Replacement                      |
| --------------------------------------------------- | -------------------------------- |
| `--json`                                            | `-o json`                        |
| `--yaml`                                            | `-o yaml`                        |
| `--jq <expr>`                                       | `-o jq=<expr>`                   |
| `--yq <expr>`                                       | `-o yq=<expr>`                   |
| `--names`                                           | `-o name`                        |
| `--no-header` (singular)                            | `--no-headers`                   |
| `--display-mutations`                               | `-o mutations`                   |
| On `function do` / `exec`: `--output-only`          | `--show output`                  |
| On `function do` / `exec`: `--output-json`          | `--show output -o json`          |
| On `function do` / `exec`: `--output-jq <expr>`     | `--show output -o jq=<expr>`     |
| On `function do` / `exec`: `--output-values-only`   | `--show values`                  |
| On `function do` / `exec`: `--data-only`            | `--show data`                    |
| On `cub unit get`: `--data-only`                    | `cub unit data <unit>`           |
| On `cub revision get`: `--data-only`                | `cub revision data <unit> <rev>` |
