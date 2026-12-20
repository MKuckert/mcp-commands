#!/bin/sh
# Entrypoint for the mcp-commands container image.
#
# Maps MCP_COMMANDS_* environment variables onto CLI flags, then execs the
# binary with those flags plus any extra args passed to the container
# (e.g. `docker run ... --disable-localhost-protection`).
#
# Auth, CORS, and logging are handled natively by the binary through its
# own env vars — no flags needed here:
#   MCP_COMMANDS_API_KEY, MCP_COMMANDS_ALLOWED_ORIGINS,
#   MCP_COMMANDS_ALLOW_ALL_ORIGINS, LOG_LEVEL
# The entrypoint's own MCP_COMMANDS_WATCH is parsed exactly like the
# binary's boolean env vars (parseBoolEnv): empty = off; 1, true, or yes
# (case-insensitive) = on; anything else is an error.
#
# --config: CLI flags beat the config file, so passing the image defaults
# (mcp-commands-defaults.sh) as flags would make those four file keys
# dead. When --config is among the container args, only the
# MCP_COMMANDS_HOST/PORT/DIR/SCRIPTS variables that are actually set become
# flags; everything else comes from the file.
set -eu

# shellcheck source=container/mcp-commands-defaults.sh
. "$(dirname "$0")/mcp-commands-defaults.sh"

has_config=false
for arg in "$@"; do
	case "$arg" in
		--config | --config=* | -config | -config=*) has_config=true ;;
	esac
done

if [ "$has_config" = true ]; then
	host="${MCP_COMMANDS_HOST:-}"
	port="${MCP_COMMANDS_PORT:-}"
	dir="${MCP_COMMANDS_DIR:-}"
	scripts="${MCP_COMMANDS_SCRIPTS:-}"
else
	host="${MCP_COMMANDS_HOST:-$default_host}"
	port="${MCP_COMMANDS_PORT:-$default_port}"
	dir="${MCP_COMMANDS_DIR:-$default_dir}"
	scripts="${MCP_COMMANDS_SCRIPTS:-$default_scripts}"
fi

watch=$(printf '%s' "${MCP_COMMANDS_WATCH:-}" | tr '[:upper:]' '[:lower:]')
case "$watch" in
	"") ;;
	1 | true | yes) watch=true ;;
	*) echo "MCP_COMMANDS_WATCH must be 1, true, or yes (case-insensitive), got \"${MCP_COMMANDS_WATCH}\"" >&2; exit 1 ;;
esac

# Prepended (in reverse) so explicit container args, which come later, win.
if [ -n "$scripts" ]; then set -- --scripts "$scripts" "$@"; fi
if [ -n "$dir" ]; then set -- --dir "$dir" "$@"; fi
if [ -n "$port" ]; then set -- --port "$port" "$@"; fi
if [ -n "$host" ]; then set -- --host "$host" "$@"; fi

if [ -n "${MCP_COMMANDS_TIMEOUT:-}" ]; then
	set -- "$@" --timeout "$MCP_COMMANDS_TIMEOUT"
fi

if [ "$watch" = "true" ]; then
	set -- "$@" --watch
fi

exec "$bin" "$@"
