## --timeout and --fail-on-timeout

A command that writes units waits for the Triggers that run on them, up to `--timeout`, 2m by
default, as a duration such as `30s` or `2m`. The changes are saved whether or not the Triggers
finish in time. When they do not, the command names each unit as `space/unit`, with its
revision, and exits 0.

`--fail-on-timeout` makes it exit 4 instead, also when it cannot read a unit to tell. Use it in a
script whose next step needs the Triggers' results. Do not make the changes again: they were
saved. `cub help exit-codes` says what to do next.
