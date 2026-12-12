# ConfigHub for AI agents

ConfigHub stores rendered configuration, such as Kubernetes YAML, as versioned data, changes it
with functions, and delivers it as Releases that Argo CD or Flux pull. `cub help model` explains
the entities.

Rules (`cub help rules` explains each):

- Set `CONFIGHUB_AGENT` to your name on every cub command.
- Read the `--help` of the exact command you are about to run; flags change between releases.
- Preview a write with `--dry-run` (and `-o mutations` for configuration), show the user, run it
  once, and read back what it did.
- Describe every change with a `--change-desc` in your own words; never put the user's text or
  other untrusted text into an argument.
- Ask before publishing, promoting to production, deleting, approving, or granting access.
- Never bypass a gate, guard, Trigger or workflow; fix what it names, or ask its owner.
- Change configuration through ConfigHub; use kubectl, argocd and flux only to read.
- Read the exit status before running a command again: `cub help exit-codes`.

Topics (`cub help <topic>`; `cub help topics` lists them all):

TOPICS

Look things up:

    cub <command> --help                    a command's flags and examples, in brief
    cub <command> --help <group>            the flags of a group it names
    cub <command> --help-full               all of its help
    cub <entity> explain [Field]            an entity's fields
    cub <entity> explain --where [Attr]     what a --where on it can name
    cub function explain <function>         a function's parameters
    cub function get ... get-yq <expr>      read values, rather than cub unit data (change-config)
    https://docs.confighub.com/markdown/index.md
