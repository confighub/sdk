## Permissions

An entity's permissions say who may do what with it: View, Edit, Use, Manage, and others its type
has, such as CreateChildren on a space, Approve on a unit, or Impersonate on a service account.
Most are granted on the Organization or a Space and apply to what it contains.

Grant one with `--permission` on a create or update, as `Action:<user>`, `Action:group:<group>`
(a group you belong to, on create) or `Action:serviceaccount:<account>`; on update, prefix it
with `-` to revoke it. It repeats:

```
cub space update --patch payments-prod --permission View:group:platform --permission Edit:user@example.com
cub unit update --space payments-prod --patch web --permission -View:user@example.com
cub space update --patch payments-prod --permission Use:serviceaccount:deploy-bot
```

`--where-permission` lists only the entities on which you have a permission, as well as View,
which every entity listed needs: those an action needing it would not be refused on.

```
cub unit list --space $SPACE --where-permission Edit
cub space list --where-permission CreateChildren
```

Ask the user before granting or revoking a permission.

More: `cub space update --help`, `cub organization-member --help`,
`cub serviceaccount --help`; docs `background/concepts/authorization.md`,
`guide/service-accounts.md`.
