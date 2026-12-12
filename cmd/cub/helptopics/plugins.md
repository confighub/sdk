## Plugins

The `cub` CLI supports third-party plugins. Plugins are standalone executables placed in `~/.confighub/plugins/` and are invoked as regular subcommands.

### Plugin formats

1. **Single executable**: `~/.confighub/plugins/<name>` — a single file (binary, shell script, etc.)
2. **Directory plugin**: `~/.confighub/plugins/<name>/main` — a directory containing a `main` entry point plus any supporting files

### Plugin resolution

`cub <name> [args...]` looks up the plugin by exact name in the plugin directory. cub's own global flags (`--context`, `--debug`) are cub's wherever they appear on the line, before or after the plugin name, exactly as for a built-in command; they select the context and debug mode the plugin inherits and are not passed on. Every other argument and flag is passed through to the plugin unchanged, and everything after a bare `--` is passed through even if it looks like one of cub's flags. A plugin therefore cannot define its own `--context` or `--debug`.

### Environment variables

Plugins receive context via environment variables:

- `CUB_PLUGIN=1` — signals the process was launched as a plugin
- `CUB_CONFIG` — config directory path (`~/.confighub`)
- `CUB_CONTEXT` — active context name
- `CUB_SERVER` — server URL from active context
- `CUB_TOKEN` — access token (if authenticated)

### Managing plugins

Install, list, upgrade and uninstall plugins:

```
cub plugin install confighub/cub-helm
cub plugin list
cub plugin upgrade <name>
cub plugin uninstall <name>
```
