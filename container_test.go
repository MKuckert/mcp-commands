//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The container scripts (container/*.sh) run against stubs: MCP_COMMANDS_BIN
// points the scripts at a stub binary, and a stub wget on PATH stands in for
// busybox wget. Both record their arguments one per line in $STUB_LOG.

const stubScript = `#!/bin/sh
for a in "$@"; do printf '%s\n' "$a" >> "$STUB_LOG"; done
`

// runContainerScript runs container/<script> with a clean environment (only
// PATH, the stub hooks, and env) and returns the stub's recorded argv, the
// script's stderr, and its exit error.
func runContainerScript(t *testing.T, script string, env []string, args ...string) (argv []string, stderr string, err error) {
	t.Helper()
	tmp := t.TempDir()
	stubBin := filepath.Join(tmp, "mcp-commands")
	stubDir := filepath.Join(tmp, "path")
	logPath := filepath.Join(tmp, "stub.log")
	if err := os.Mkdir(stubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stubBin, []byte(stubScript), 0o755); err != nil {
		t.Fatal(err)
	}
	// The stub wget answers like busybox wget against an authenticated
	// server: status line on stderr, non-zero exit. WGET_SILENT simulates no
	// listener (no status line).
	wget := stubScript + `[ -n "${WGET_SILENT:-}" ] && exit 1
echo '  HTTP/1.1 401 Unauthorized' >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(stubDir, "wget"), []byte(wget), 0o755); err != nil {
		t.Fatal(err)
	}

	scriptPath, err := filepath.Abs(filepath.Join("container", script))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{scriptPath}, args...)...)
	cmd.Env = append([]string{
		"PATH=" + stubDir + ":/usr/bin:/bin",
		"MCP_COMMANDS_BIN=" + stubBin,
		"STUB_LOG=" + logPath,
	}, env...)
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	runErr := cmd.Run()

	data, readErr := os.ReadFile(logPath)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	if s := strings.TrimSuffix(string(data), "\n"); s != "" {
		argv = strings.Split(s, "\n")
	}
	return argv, errBuf.String(), runErr
}

func TestEntrypointFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		env  []string
		args []string
		want string
	}{
		{
			name: "image_defaults",
			want: "--host 0.0.0.0 --port 8080 --dir /work --scripts /scripts",
		},
		{
			name: "env_overrides_defaults",
			env:  []string{"MCP_COMMANDS_HOST=127.0.0.1", "MCP_COMMANDS_PORT=9000", "MCP_COMMANDS_DIR=/d", "MCP_COMMANDS_SCRIPTS=/s"},
			want: "--host 127.0.0.1 --port 9000 --dir /d --scripts /s",
		},
		{
			name: "container_args_come_last",
			args: []string{"--disable-localhost-protection"},
			want: "--host 0.0.0.0 --port 8080 --dir /work --scripts /scripts --disable-localhost-protection",
		},
		{
			// P6: with --config only the variables actually set become
			// flags, so the file's host/dir/scripts stay effective.
			name: "config_passes_only_set_vars",
			env:  []string{"MCP_COMMANDS_PORT=9000"},
			args: []string{"--config", "/etc/mcp.jsonc"},
			want: "--port 9000 --config /etc/mcp.jsonc",
		},
		{name: "config_equals_form", args: []string{"--config=/etc/mcp.jsonc"}, want: "--config=/etc/mcp.jsonc"},
		{name: "config_single_dash", args: []string{"-config", "/etc/mcp.jsonc"}, want: "-config /etc/mcp.jsonc"},
		{
			name: "timeout_appended",
			env:  []string{"MCP_COMMANDS_TIMEOUT=30s"},
			args: []string{"--config", "/c"},
			want: "--config /c --timeout 30s",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			argv, stderr, err := runContainerScript(t, "entrypoint.sh", tc.env, tc.args...)
			if err != nil {
				t.Fatalf("entrypoint failed: %v\n%s", err, stderr)
			}
			if got := strings.Join(argv, " "); got != tc.want {
				t.Errorf("binary argv = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestEntrypointWatch pins S4: MCP_COMMANDS_WATCH is parsed like the
// binary's parseBoolEnv — empty is off, 1/true/yes (any case) is on, and
// anything else is a startup error, never a silent "off".
func TestEntrypointWatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value     string
		wantWatch bool
		wantErr   bool
	}{
		{value: "", wantWatch: false},
		{value: "1", wantWatch: true},
		{value: "true", wantWatch: true},
		{value: "YES", wantWatch: true},
		{value: "True", wantWatch: true},
		{value: "0", wantErr: true},
		{value: "false", wantErr: true},
		{value: "on", wantErr: true},
	} {
		t.Run("value="+tc.value, func(t *testing.T) {
			t.Parallel()
			argv, stderr, err := runContainerScript(t, "entrypoint.sh", []string{"MCP_COMMANDS_WATCH=" + tc.value}, "--config", "/c")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("entrypoint succeeded with MCP_COMMANDS_WATCH=%q (argv %q), want an error", tc.value, argv)
				}
				if !strings.Contains(stderr, "MCP_COMMANDS_WATCH must be") || len(argv) != 0 {
					t.Errorf("stderr = %q, argv = %q; want the MCP_COMMANDS_WATCH error and no binary run", stderr, argv)
				}
				return
			}
			if err != nil {
				t.Fatalf("entrypoint failed: %v\n%s", err, stderr)
			}
			if got := strings.Contains(strings.Join(argv, " "), "--watch"); got != tc.wantWatch {
				t.Errorf("argv = %q, --watch present = %v, want %v", argv, got, tc.wantWatch)
			}
		})
	}
}

// TestHealthcheckProbe pins P7: the probe targets the configured listener
// (a wildcard bind on loopback, IPv6 hosts bracketed), any HTTP response is
// alive, no response is unhealthy, and port 0 (stdio) falls back to
// --list-tools through the binary.
func TestHealthcheckProbe(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		env     []string
		want    string // recorded argv (wget's URL is its last argument)
		wantErr bool
	}{
		{name: "defaults_probe_loopback", want: "http://127.0.0.1:8080/"},
		{name: "ipv6_wildcard_probes_loopback", env: []string{"MCP_COMMANDS_HOST=::"}, want: "http://127.0.0.1:8080/"},
		{name: "ipv6_host_bracketed", env: []string{"MCP_COMMANDS_HOST=::1", "MCP_COMMANDS_PORT=9000"}, want: "http://[::1]:9000/"},
		{name: "bracketed_host_kept", env: []string{"MCP_COMMANDS_HOST=[::1]"}, want: "http://[::1]:8080/"},
		{name: "named_host", env: []string{"MCP_COMMANDS_HOST=localhost"}, want: "http://localhost:8080/"},
		{name: "no_response_is_unhealthy", env: []string{"WGET_SILENT=1"}, want: "http://127.0.0.1:8080/", wantErr: true},
		{
			name: "stdio_lists_tools",
			env:  []string{"MCP_COMMANDS_PORT=0", "MCP_COMMANDS_SCRIPTS=/s"},
			want: "--dir /work --scripts /s --list-tools",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			argv, stderr, err := runContainerScript(t, "healthcheck.sh", tc.env)
			if (err != nil) != tc.wantErr {
				t.Fatalf("healthcheck err = %v, wantErr %v\n%s", err, tc.wantErr, stderr)
			}
			if len(argv) == 0 {
				t.Fatal("healthcheck ran neither wget nor the binary")
			}
			got := strings.Join(argv, " ")
			if strings.HasPrefix(tc.want, "http://") {
				got = argv[len(argv)-1]
			}
			if got != tc.want {
				t.Errorf("probe = %q, want %q", got, tc.want)
			}
		})
	}
}
