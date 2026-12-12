## Looking things up

ConfigHub changes quickly, so check how the installed version behaves:

- `cub <command> --help`: run it on the exact command you are about to use. Flags, defaults and
  arguments change between releases.
- `cub <entity> explain [Field.Path]`: the fields of an entity, from the API's schema. The field
  names are the ones `-o json`, `-o jq=...`, `--select` and `--where` use.
- `cub <entity> explain --where [Attribute]`: the attributes a `--where` on that entity accepts,
  with their types and how each is written, as in `Labels.<key>` or `UpstreamUnit.<attribute>`.
- `cub function list --space SPACE --toolchain Kubernetes/YAML` and
  `cub function explain FUNCTION --space SPACE`: what functions exist, and their parameters.
- The documentation as raw markdown: `https://docs.confighub.com/markdown/index.md` lists every
  page, `https://docs.confighub.com/markdown/sitemap.json` lists them with titles, and each page is
  at `https://docs.confighub.com/markdown/<path>.md`. `background/` explains concepts and entities;
  `guide/` explains how to do things.

When help and the docs disagree, the installed `cub`'s help describes what it accepts, and the
server's error messages describe what it allows.

More: `cub help commands`, `cub help find`.
