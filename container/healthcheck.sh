#!/bin/sh
# Liveness probe for the mcp-commands container image: the HTTP listener
# must answer. Any HTTP response counts as alive — an authenticated server
# answers 401, a TLS server answers a plain-HTTP probe with 400 — so the
# probe needs no credentials and never runs a tool.
#
# It probes MCP_COMMANDS_HOST/MCP_COMMANDS_PORT with the entrypoint's
# defaults (a wildcard bind is probed on loopback). A port set only in a
# --config file is invisible here: set MCP_COMMANDS_PORT to match, or
# override the HEALTHCHECK. Port 0 (stdio) has no listener, so the probe
# falls back to checking that tool discovery succeeds.
set -eu

# shellcheck source=container/mcp-commands-defaults.sh
. "$(dirname "$0")/mcp-commands-defaults.sh"

host="${MCP_COMMANDS_HOST:-$default_host}"
port="${MCP_COMMANDS_PORT:-$default_port}"

if [ "$port" = 0 ]; then
	exec "$bin" --dir "${MCP_COMMANDS_DIR:-$default_dir}" --scripts "${MCP_COMMANDS_SCRIPTS:-$default_scripts}" --list-tools >/dev/null
fi

case "$host" in
	"" | 0.0.0.0 | :: | "[::]") host=127.0.0.1 ;;
	\[*) ;;
	*:*) host="[$host]" ;;
esac

# busybox wget -S prints the status line ("  HTTP/1.1 401 Unauthorized") to
# stderr and exits non-zero on any non-2xx status, so the status line, not
# the exit code, is the liveness signal.
wget -S -O /dev/null -T 3 "http://$host:$port/" 2>&1 | grep -q 'HTTP/'
