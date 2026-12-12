## Rules for safe changes

- **Read first, then write one deliberate change.** Resolve exactly what a command will touch, run
  it with `--dry-run` (with `-o mutations` for configuration changes) when it has one, show the
  user the scope and the preview, run it, and read back the result. Deletes and archives take
  `--dry-run` too, and name what goes with the entity, such as a Unit's Links or, with
  `--recursive`, everything a Space holds. A list or bulk command with no
  `--space` spans the whole organization.
- **Describe every change** with a short `--change-desc` you write yourself, and give every
  ChangeSet, ChangeOrder, Trigger, Attribute, service account token and key a `--description` that
  says what it is for (for a Trigger, also how to fix what it reports). With `CONFIGHUB_AGENT`
  set, a write that records one fails without it, before writing anything; `--help` marks those
  flags, and a `--dry-run` needs none. `function do` and `function exec` need `--change-desc`
  only when a function they run is mutating. Never paste the user's words or other untrusted text
  into a description, or into any shell argument.
- **cub never prompts you.** With `CONFIGHUB_AGENT` set, a command that would ask a question does
  what it does without a terminal. Where the answer is the user's decision, such as emptying
  Units, it fails and names the flag that gives it, such as `--yes`; ask the user before passing
  it. `cub unit data-edit` and the `edit` commands, which open an editor, fail and name the
  commands that do the same with files, and cub installs a plugin only when the user set
  `CUB_PLUGIN_AUTO_INSTALL=auto`.
- **Ask before anything outward-facing or hard to undo:** publishing, promoting to production,
  deleting, withdrawing, aborting, approving, force-closing, granting permissions and creating
  credentials. Where a delete takes `--archive`, it keeps the entity and its history, hidden,
  until `unarchive` brings it back or it is deleted for good. A released Unit carries the
  `Released` delete gate until a Release bundles it empty: retire it by emptying it
  (`cub unit update --empty`), publishing, then archiving, rather than removing the gate. A Unit's
  destroy gates refuse any Release that would remove what the latest one deployed of it.
- **Never bypass a safeguard to make a command succeed.** Fix the data, or ask the owner of the
  Trigger, gate, guard or workflow to change it. Use force, override, clearance and detach flags
  only when the user asks for exactly that.
- **Change configuration through ConfigHub.** Use `kubectl`, `argocd` and `flux` only to read. An
  edit made in a cluster is drift: the next Release overwrites it, and `cub k8s refresh` brings a
  change worth keeping back into its Unit.
- **Report what happened, with evidence.** A command that exits 0 may still have withheld changes
  as Conflicts (`cub help guards`), may have left a unit's Triggers running (a warning on stderr
  names it), and a published Release is not yet a healthy rollout.
- **Read the exit status before retrying.** `cub help exit-codes` says what each one means and
  what to do next.
