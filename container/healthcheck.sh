#!/bin/sh
# Liveness probe for the mcp-commands container image: the HTTP listener
# must answer. Any HTTP response counts as alive — an authenticated server
# answers 401, a TLS server answers a plain-HTTP probe with 400 — so the
# probe needs no credentials and never runs a tool.
#
# The probe targets the listener the server actually got: the entrypoint
# execs the binary, so PID 1's argv holds every flag it started with — the
# env-derived ones and explicit container args alike — and Go's flag package
# lets the last occurrence win. A wildcard bind is probed on loopback. What
# argv does not name falls back to MCP_COMMANDS_HOST/PORT and the image
# defaults; a port set only in a --config file is invisible here, so pass it
# as --port (or MCP_COMMANDS_PORT) too, or override the HEALTHCHECK. Port 0
# (stdio) has no listener, so the probe falls back to checking that tool
# discovery succeeds with the server's --config/--dir/--scripts.
set -eu

# shellcheck source=container/mcp-commands-defaults.sh
. "$(dirname "$0")/mcp-commands-defaults.sh"

host='' port='' dir='' scripts='' config=''
if [ -r "$pid1_cmdline" ]; then
	want=''
	while IFS= read -r arg; do
		if [ -n "$want" ]; then
			case "$want" in
				host) host=$arg ;;
				port) port=$arg ;;
				dir) dir=$arg ;;
				scripts) scripts=$arg ;;
				config) config=$arg ;;
			esac
			want=''
			continue
		fi
		case "$arg" in
			--host=* | -host=*) host=${arg#*=} ;;
			--port=* | -port=*) port=${arg#*=} ;;
			--dir=* | -dir=*) dir=${arg#*=} ;;
			--scripts=* | -scripts=*) scripts=${arg#*=} ;;
			--config=* | -config=*) config=${arg#*=} ;;
			--host | -host) want=host ;;
			--port | -port) want=port ;;
			--dir | -dir) want=dir ;;
			--scripts | -scripts) want=scripts ;;
			--config | -config) want=config ;;
		esac
	done <<ARGV
$(tr '\0' '\n' <"$pid1_cmdline")
ARGV
fi

host="${host:-${MCP_COMMANDS_HOST:-$default_host}}"
port="${port:-${MCP_COMMANDS_PORT:-$default_port}}"

if [ "$port" = 0 ]; then
	# Without --config the entrypoint always passes --dir/--scripts; with
	# it, the ones not given as flags come from the file.
	if [ -z "$config" ]; then
		dir="${dir:-${MCP_COMMANDS_DIR:-$default_dir}}"
		scripts="${scripts:-${MCP_COMMANDS_SCRIPTS:-$default_scripts}}"
	fi
	set --
	if [ -n "$config" ]; then set -- "$@" --config "$config"; fi
	if [ -n "$dir" ]; then set -- "$@" --dir "$dir"; fi
	if [ -n "$scripts" ]; then set -- "$@" --scripts "$scripts"; fi
	exec "$bin" "$@" --list-tools >/dev/null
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
