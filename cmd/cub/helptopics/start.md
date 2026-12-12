## Getting started

`cub` is the command-line tool for using ConfigHub. To sign in, run `cub auth login`, which signs
in through a browser.

`cub auth status` contacts the server to verify the access token, and exits non-zero if it is
missing, or expired and cannot be renewed, in which case run `cub auth login` again. Every command
renews an expired session by itself when it can: from the refresh token a browser sign-in stored,
or from the key a service account logs in with. `cub context get` reports a local token status but
does not contact the server.

A context names a server, an organization and a user. A command says which space it means with
`--space`, or by naming the entity as `<space>/<slug>`; lists and bulk operations span the
organization unless `--space` narrows them.

An agent can have an identity of its own instead of a person's: a service account, which logs in
with a key and renews from it without a browser (see `cub serviceaccount --help` and
`cub auth login --help`).

`cub inbox list` shows what waits for your review, longest wait first. Run it at the start of a
task.

### Shell completion

`cub completion zsh` (or `bash`, `fish`, `powershell`) prints a completion script; `cub completion zsh --help` says where to install it. With it loaded, the tab key completes commands, flags, and the entities a command names: spaces first, as `prod/`, then the entities in that space, as `prod/frontend`. With `--space` on the line, the slugs in that space complete directly. Completion asks the server, so it needs a logged-in context, and it gives up quietly after a few seconds if the server does not answer.

More: `cub auth --help`, `cub context --help`, `cub help commands`.
