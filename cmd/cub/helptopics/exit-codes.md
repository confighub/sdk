## Exit status

| Status | Meaning | What to do next |
|---|---|---|
| 0 | The command did everything it was asked to | Continue. A warning on stderr names any unit whose Triggers were still running when the wait ran out, or that the wait could not read |
| 1 | The command failed | Read the error. Usually nothing was written, but a command that makes more than one request, such as `unit create` with configuration, can fail after an earlier one was saved. Check before running again a change that is not idempotent, such as an append |
| 3 | It succeeded on some entities and failed on others: a bulk operation, a function on several units, a promotion of several units or spaces | Do not run the whole command again, which would repeat what succeeded. The output names each failure; with `-o json`, each response's `Error` says why |
| 4 | Only with `--fail-on-timeout`: everything was written, but the Triggers of the units named had not finished, or the wait could not read the units | Do not write again. Wait for the Triggers, for example by reading the units until `awaiting/triggers` leaves their `ValidationErrors` |
| 5 | A conflict refused the request: what it names changed since it was read, already exists, is archived, or is in a state that has to pass first, such as units whose Triggers have not finished, a change set whose Triggers have not settled, or a plan that changed since its preview | Read the current state again, then decide. Running it again can succeed after a concurrent change, or once the Triggers finish, and cannot when the entity already exists or until it is unarchived |
| 6 | A safeguard refused the request: delete or destroy gates, validation errors, the gates and prerequisites of a promotion or a Release, entities that still reference what a delete would remove, a change set that holds the unit, required change tracking, a quota, or an upload that would empty units without `--yes` | Do not run it again unchanged, and do not get past the safeguard with a force, override, clearance or detach flag unless that is what was asked for. Fix what the error names, or ask whoever owns the safeguard |

The request refused with 5 or 6 wrote nothing. As with 1, a command that makes more than one request can have saved an earlier one.

Validation errors that Triggers leave on a unit do not change the exit status: they may come from an earlier change. They are printed after the wait, and are in each unit's `ValidationErrors`.
