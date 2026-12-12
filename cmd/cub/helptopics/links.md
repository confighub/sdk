## Links

Links relate Units: an upgrade Link is how a downstream Unit follows its upstream, and
needs/provides Links fill in values one Unit takes from another. Link an application unit to a
namespace unit:

```
cub link create --space $SPACE --verbose dep-to-ns mydeployment myns
```

More: `cub link --help`, `cub help guards`; docs `guide/dependencies.md`,
`background/concepts/needsprovides.md`.
