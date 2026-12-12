## --change-order

On `cub variant promote`, `cub unit upgrade`, `cub unit resolve`, and `cub unit update` with
`--upgrade` or `--resolve`, `--change-order` names the change order to promote. It supplies both
ends of the range, so `--merge-end` and `--to` are not taken with it:

- A unit its source does not cover is passed over.
- A unit that has merged past where it starts takes what of the change its link has not merged.
- A unit that has not merged as far as its start is handled as `--prior-revisions` says
  (`cub help flags prior-revisions`).

On `cub variant promote`, a bare slug resolves in the upstream space of the space being promoted,
or otherwise in the selected space. Units the variant does not have yet are cloned at the change
order's start, then upgraded through it. Units created upstream after the change order was fixed
are outside it and are not cloned; `--verbose` lists them.

On `cub unit update --restore Before:ChangeOrder:<slug>`, it is the change order being undone.
The change order must have an AbortedReason, and the restore must name the same change order. The
revisions restored are marked with the change order's restore tag, a unit already carrying that
tag is passed over, and the merge pointers of the links that follow each restored unit are
advanced onto the restored revision. `cub variant demote` does that for a whole space.

`cub help promote` shows a governed rollout.
