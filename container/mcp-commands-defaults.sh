# shellcheck shell=sh
# shellcheck disable=SC2034 # consumed by the sourcing scripts
# Image defaults shared by entrypoint.sh and healthcheck.sh (sourced, not
# executed): one place to change the bind address, port, and directories.
# MCP_COMMANDS_BIN and MCP_COMMANDS_CMDLINE_FILE exist for the script tests
# (container_test.go); the image never sets them.
default_host=0.0.0.0
default_port=8080
default_dir=/work
default_scripts=/scripts
bin="${MCP_COMMANDS_BIN:-/usr/local/bin/mcp-commands}"
pid1_cmdline="${MCP_COMMANDS_CMDLINE_FILE:-/proc/1/cmdline}"
