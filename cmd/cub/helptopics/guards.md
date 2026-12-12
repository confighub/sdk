## Guards and Conflicts

A guard holds a value against a merge or a change that would overwrite it. Hold a value against
the next merge from upstream by recording the Override guard on the paths the change writes
(Override=External on a unit with no upstream unit):

```
cub function set --space $SPACE --where "Slug = 'mydeployment'" --guard Override=Upstream --change-desc "Prod owns its replica count" set-replicas 5
```

`--guard KEY=VALUE` records a guard on the paths a change writes, and repeats. A later change,
this one included, must be cleared for it before overwriting those paths: `--clearance` says
what a change is cleared for, as `KEY`, `KEY=VALUE[;VALUE...]`, `KEY!=VALUE[;VALUE...]`, or
`!KEY` to refuse any path carrying `KEY`, and repeats. A change that is not a merge is cleared for
Override guards without it, and a merge for none; each command's help says which it is. A
clearance given replaces that, and `--clearance ''` clears nothing. A guard is retired with
`cub unit set-guard --remove-guard`.

A write that a guard stands in the way of still succeeds, and withholds that part of its change
as a Conflict on the Unit. cub prints what a write withheld, and after the wait for Triggers what
the Link resolves it set off withheld, with the command that applies them; with `-o json`, read
`Conflicts` on the units instead. `link create` copying links (`--reverse`,
`--from-downstream-where`, `--dest-space`) and `link update --reverse` cannot tell what was
withheld after them: check `cub unit list --where "Conflicts IS NOT NULL"` afterwards.

`cub unit conflicts` and `cub variant conflicts` show what is outstanding, and apply or dismiss
it. Applying a withheld change over a guard is the user's decision.

More: `cub unit set-guard --help`, `cub unit conflicts --help`, `cub variant conflicts --help`;
docs `guide/variants.md`, `background/concepts/mutation-sources.md`.
