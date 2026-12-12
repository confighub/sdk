## --from-stdin

`--from-stdin` reads the entity's fields from standard input, as YAML or JSON. On create they are
merged with the command's arguments; on update, with the arguments and the entity as it is. A
field the entity does not have, or one only the server sets, is refused.
`cub <entity> explain` lists the fields.

```
echo '{"Description": "Rollout of the 2024 baseline"}' | cub changeorder update --space my-space --patch my-changeorder --from-stdin
```
