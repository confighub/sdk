## --prior-revisions

With `--change-order`, a unit may not have merged as far as the change order's start on its
source, typically because a link in the source's space, such as a TransformPaths link, wrote
revisions after the unit last merged. `--prior-revisions` says what to do with those revisions:

- **Include** merges them first, as revisions that do not carry the change order, and puts the
  start tag after them.
- **Skip** merges only the change order's range, as though the unit had already merged as far as
  its start; those revisions do not arrive later.
- **Error** refuses, naming the unit, the link, and the revisions.
- **All** merges them as Include does. On `cub variant promote` it also marks every unit the change
  does not change at its head, so the next promotion brings it up to this space.
- **Defer** merges only the change order's range and leaves those revisions pending, to be taken
  or skipped later, with the link's merge pointer where it was and the range marked merged above
  it.

It defaults to the change order's PriorRevisions, which `cub changeorder create --prior-revisions`
sets, and which also decides how the change order marks the units its change does not change.
Include, Skip, Error and Defer mark such a unit where its followers have it, or where it is
released when that is later, so promoting the change does not move it. All marks every such unit
at its head, so promoting the change brings every unit up to the space it takes from. It is fixed
once the change order is created.

`cub release publish --prior-revisions` is a different setting: what a release of the change
order does with a unit's revisions from before the change.
