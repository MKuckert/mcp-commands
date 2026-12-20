package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestArgumentsToCLIArgsValidatesKeys(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		args    map[string]any
		wantErr bool
	}{
		{
			name:    "empty_key",
			args:    map[string]any{"": "value"},
			wantErr: true,
		},
		{
			name:    "digit_leading_key",
			args:    map[string]any{"1flag": "value"},
			wantErr: true,
		},
		{
			name:    "space_in_key",
			args:    map[string]any{"bad key": "value"},
			wantErr: true,
		},
		{
			name:    "equals_in_key",
			args:    map[string]any{"bad=key": "value"},
			wantErr: true,
		},
		{
			name:    "leading_dash_key",
			args:    map[string]any{"-flag": "value"},
			wantErr: true,
		},
		{
			name:    "valid_single_char_key",
			args:    map[string]any{"v": "value"},
			wantErr: false,
		},
		{
			name:    "valid_multi_char_key",
			args:    map[string]any{"my-flag": "value", "foo_bar": "value"},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := argumentsToCLIArgs(tt.args)
			if tt.wantErr && err == nil {
				t.Fatal("expected error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
		})
	}
}

func TestArgumentsToCLIArgsBooleanAndNilHandling(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		args     map[string]any
		expected []string
		desc     string
	}{
		{
			name:     "boolean_true_emits_flag_only",
			args:     map[string]any{"flag": true},
			expected: []string{"--flag"},
			desc:     "true value → --flag with no value argument",
		},
		{
			name:     "boolean_false_omits_flag",
			args:     map[string]any{"flag": false},
			expected: []string{},
			desc:     "false value → flag omitted entirely",
		},
		{
			name:     "nil_value_omits_flag",
			args:     map[string]any{"flag": nil},
			expected: []string{},
			desc:     "nil value → flag omitted entirely (previously emitted as --flag \"\")",
		},
		{
			name:     "string_true_treated_as_plain_string",
			args:     map[string]any{"flag": "true"},
			expected: []string{"--flag", "true"},
			desc:     "string \"true\" still treated as plain string argument",
		},
		{
			name:     "string_false_treated_as_plain_string",
			args:     map[string]any{"flag": "false"},
			expected: []string{"--flag", "false"},
			desc:     "string \"false\" still treated as plain string argument",
		},
		{
			name:     "mixed_true_false_nil_and_strings",
			args:     map[string]any{"bool_true": true, "bool_false": false, "nil_val": nil, "str_val": "string", "num_val": 42},
			expected: []string{"--bool_true", "--num_val", "42", "--str_val", "string"},
			desc:     "mixed types: true emitted, false/nil omitted, strings/numbers pass through",
		},
		{
			name:     "numeric_values_still_work",
			args:     map[string]any{"count": 42, "ratio": 3.14},
			expected: []string{"--count", "42", "--ratio", "3.14"},
			desc:     "numeric types unaffected",
		},
		{
			name:     "slice_values_still_work",
			args:     map[string]any{"items": []string{"a", "b", "c"}},
			expected: []string{"--items", "a", "--items", "b", "--items", "c"},
			desc:     "slice types unaffected",
		},
		{
			name:     "byte_slice_not_expanded",
			args:     map[string]any{"raw": []byte("ab")},
			expected: []string{"--raw", "[97 98]"},
			desc:     "the Uint8 exemption: []byte is a single value (fmt.Sprint), never expanded byte-by-byte",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := argumentsToCLIArgs(tt.args)
			if err != nil {
				t.Fatalf("argumentsToCLIArgs failed: %v", err)
			}

			if len(got) != len(tt.expected) || (len(got) > 0 && !reflect.DeepEqual(got, tt.expected)) {
				t.Errorf("arguments = %v, want ordered pairs %v (test: %s)", got, tt.expected, tt.desc)
			}
		})
	}
}

func TestExecuteToolRejectsInvalidArgumentKeys(t *testing.T) {
	t.Parallel()
	scriptDir := t.TempDir()
	scriptPath := filepath.Join(scriptDir, "noop.sh")
	writeScript(t, scriptPath, "#!/bin/bash\necho noop\n")

	result, err := executeTool(context.Background(), testDiscardLogger, toolCall{tool: discoveredTool{Name: "tool", Path: scriptPath}, args: map[string]any{"1flag": "value"}}, toolRunSettings{dirAbs: scriptDir, globalTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("executeTool returned unexpected error: %v", err)
	}
	if result == nil || !result.IsError {
		t.Fatalf("expected IsError result for invalid argument key, got %#v", result)
	}
	if got := result.Content[0].(*mcp.TextContent).Text; !strings.Contains(got, "invalid argument key") {
		t.Fatalf("expected descriptive invalid-key error, got %q", got)
	}
}

func TestExecuteToolWithWorkingDirectory(t *testing.T) {
	t.Parallel()
	// Create a temporary directory that will be the working directory
	workDir := t.TempDir()

	// Create a script that outputs its current working directory
	scriptDir := t.TempDir()
	scriptPath := filepath.Join(scriptDir, "pwd.sh")
	scriptContent := "#!/bin/bash\npwd"
	if err := os.WriteFile(scriptPath, []byte(scriptContent), 0o755); err != nil {
		t.Fatalf("failed to create script: %v", err)
	}

	// Execute the script with the working directory set
	ctx := context.Background()
	result, err := executeTool(ctx, testDiscardLogger, toolCall{tool: discoveredTool{Name: "tool", Path: scriptPath}, args: map[string]any{}}, toolRunSettings{dirAbs: workDir, globalTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("executeTool failed: %v", err)
	}

	if result.IsError {
		t.Fatalf("executeTool returned an error: %s", result.Content[0])
	}

	// Extract the working directory from the script's output
	// The output is now wrapped in <stdout>...</stdout> tags
	output := strings.TrimSpace(result.Content[0].(*mcp.TextContent).Text)

	// Remove the tags and extract the actual output
	if strings.HasPrefix(output, "<stdout>") && strings.HasSuffix(output, "</stdout>") {
		output = output[len("<stdout>") : len(output)-len("</stdout>")]
	}
	outputPath := strings.TrimSpace(output)

	// Verify that the output matches the workDir we supplied
	if outputPath != workDir {
		t.Errorf("expected working directory %q, got %q", workDir, outputPath)
	}
}

func TestCombineToolOutput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		stdout         []byte
		stderr         []byte
		expectedOutput string
	}{
		{
			name:           "only_stdout",
			stdout:         []byte("hello world"),
			stderr:         nil,
			expectedOutput: "<stdout>\nhello world\n</stdout>",
		},
		{
			name:           "only_stderr",
			stdout:         nil,
			stderr:         []byte("error message"),
			expectedOutput: "<stderr>\nerror message\n</stderr>",
		},
		{
			name:           "both_stdout_and_stderr",
			stdout:         []byte("output"),
			stderr:         []byte("error"),
			expectedOutput: "<stdout>\noutput\n</stdout>\n<stderr>\nerror\n</stderr>",
		},
		{
			name:           "empty_both",
			stdout:         nil,
			stderr:         nil,
			expectedOutput: "",
		},
		{
			name:           "empty_stdout_with_stderr",
			stdout:         []byte(""),
			stderr:         []byte("error"),
			expectedOutput: "<stderr>\nerror\n</stderr>",
		},
		{
			name:           "stdout_with_trailing_newline",
			stdout:         []byte("hello\n"),
			stderr:         nil,
			expectedOutput: "<stdout>\nhello\n</stdout>",
		},
		{
			name:           "stdout_and_stderr_with_trailing_newlines",
			stdout:         []byte("output\n"),
			stderr:         []byte("error\n"),
			expectedOutput: "<stdout>\noutput\n</stdout>\n<stderr>\nerror\n</stderr>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := combineToolOutput(tt.stdout, tt.stderr)
			if got != tt.expectedOutput {
				t.Errorf("expected %q, got %q", tt.expectedOutput, got)
			}
		})
	}
}

func TestValidateRequiredParams(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		args      map[string]any
		params    []paramSpec
		wantErr   bool
		errSubstr string
	}{
		{
			name: "all_required_present",
			args: map[string]any{"path": "/tmp/file", "dpi": 150.0},
			params: []paramSpec{
				{Name: "path", Type: "string", Required: true},
				{Name: "dpi", Type: "number", Required: true},
			},
			wantErr: false,
		},
		{
			name: "one_missing_required",
			args: map[string]any{},
			params: []paramSpec{
				{Name: "path", Type: "string", Required: true},
			},
			wantErr:   true,
			errSubstr: "path",
		},
		{
			name: "no_required_params",
			args: map[string]any{},
			params: []paramSpec{
				{Name: "verbose", Type: "boolean", Required: false},
			},
			wantErr: false,
		},
		{
			name:    "empty_params",
			args:    map[string]any{},
			params:  []paramSpec{},
			wantErr: false,
		},
		{
			name: "optional_absent_no_error",
			args: map[string]any{"path": "x"},
			params: []paramSpec{
				{Name: "path", Type: "string", Required: true},
				{Name: "format", Type: "string", Required: false},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator, err := resolveInputSchema(buildInputSchema(tt.params))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(tt.args)
			if err != nil {
				t.Fatal(err)
			}
			_, err = decodeToolArguments(raw, validator)
			if tt.wantErr {
				var invalid *invalidArgumentsError
				if !errors.As(err, &invalid) {
					t.Fatalf("expected *invalidArgumentsError, got %v", err)
				}
				if tt.errSubstr != "" && !strings.Contains(err.Error(), tt.errSubstr) {
					t.Fatalf("expected error containing %q, got %q", tt.errSubstr, err.Error())
				}
			} else {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
			}
		})
	}
}

// TestBoundLogValue pins the general client-value bound (the identity fields
// use it with maxIdentityFieldBytes): short values pass through, over-long
// ones are cut at a rune boundary with the truncation marker.
func TestBoundLogValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   string
		max  int
		want string
	}{
		{name: "short", in: "hello", max: 16, want: "hello"},
		{name: "exact cap", in: strings.Repeat("x", 8), max: 8, want: strings.Repeat("x", 8)},
		{name: "over by one", in: strings.Repeat("x", 9), max: 8, want: strings.Repeat("x", 8) + "\u2026"},
		// max=0 is a full truncation: marker only, no panic.
		{name: "max zero", in: "abc", max: 0, want: "\u2026"},
		// A multi-byte rune straddling the cut must not be split: 3 × "€"
		// (9 bytes) with max 8 puts a continuation byte at index 8, so the
		// cut backs off to 6 (the start of the last rune).
		{name: "rune boundary", in: strings.Repeat("€", 3), max: 8, want: "€€" + "\u2026"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := boundLogValue(tc.in, tc.max); got != tc.want {
				t.Errorf("boundLogValue = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestExecuteToolOutcomeParamsCaps pins the per-level caps on the client's
// raw params: bounded to maxWarnParamsBytes on the WARN record,
// maxDebugParamsBytes on the DEBUG success record, and raw (uncapped) on the
// paired TRACE record. The run-length assertions are line-verified — a
// whole-log check would pass even if the cap landed on the wrong record.
func TestExecuteToolOutcomeParamsCaps(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	writeScript(t, filepath.Join(tmpDir, "ok.sh"), "#!/bin/bash\necho hello\n")
	writeScript(t, filepath.Join(tmpDir, "fail.sh"), "#!/bin/bash\necho oops >&2\nexit 3\n")

	// ~100 KiB of 'a' inside the client's params JSON. Only params carries
	// the run, so per-line run-length checks isolate each record's cap.
	rawArgs := `{"p":"` + strings.Repeat("a", 100*1024) + `"}`

	run := func(t *testing.T, script string) []string {
		t.Helper()
		var logBuf bytes.Buffer
		log := slog.New(newLogHandler(&logBuf, levelTrace))
		path := filepath.Join(tmpDir, script)
		_, _ = executeTool(context.Background(), log, toolCall{tool: discoveredTool{Name: script, Path: path}, args: map[string]any{}, rawArgs: rawArgs}, toolRunSettings{dirAbs: tmpDir, globalTimeout: 5 * time.Second})
		return strings.Split(logBuf.String(), "\n")
	}

	find := func(lines []string, prefix, msg string) string {
		for _, line := range lines {
			if strings.HasPrefix(line, prefix) && strings.Contains(line, msg) {
				return line
			}
		}
		return ""
	}

	t.Run("success-debug-capped-trace-raw", func(t *testing.T) {
		lines := run(t, "ok.sh")
		debugLine := find(lines, "DEBUG@", "tool call completed")
		traceLine := find(lines, "TRACE@", "tool call completed")
		if debugLine == "" || traceLine == "" {
			t.Fatalf("missing DEBUG/TRACE records:\n%s", strings.Join(lines, "\n"))
		}
		// The 6-byte JSON prefix leaves a ~64 KiB run inside the cap.
		if !strings.Contains(debugLine, strings.Repeat("a", 60*1024)) {
			t.Error("DEBUG record: params run shorter than expected — cap too small?")
		}
		if strings.Contains(debugLine, strings.Repeat("a", 70*1024)) {
			t.Error("DEBUG record: params exceed maxDebugParamsBytes")
		}
		if !strings.Contains(traceLine, strings.Repeat("a", 100*1024)) {
			t.Error("TRACE record: params must be raw (uncapped)")
		}
	})

	t.Run("failure-warn-capped-trace-raw", func(t *testing.T) {
		lines := run(t, "fail.sh")
		warnLine := find(lines, "WARN@", "tool call failed")
		traceLine := find(lines, "TRACE@", "tool call failed")
		if warnLine == "" || traceLine == "" {
			t.Fatalf("missing WARN/TRACE records:\n%s", strings.Join(lines, "\n"))
		}
		if !strings.Contains(warnLine, strings.Repeat("a", 900)) {
			t.Error("WARN record: params run shorter than expected — cap too small?")
		}
		if strings.Contains(warnLine, strings.Repeat("a", 2000)) {
			t.Error("WARN record: params exceed maxWarnParamsBytes")
		}
		if !strings.Contains(traceLine, strings.Repeat("a", 100*1024)) {
			t.Error("TRACE record: params must be raw (uncapped)")
		}
	})
}

// TestExecuteToolOutcomeCommandCaps pins the command-field bound: the
// command line embeds every argument value verbatim, so it gets the same
// per-level caps as params (WARN ≤ maxWarnParamsBytes, DEBUG ≤
// maxDebugParamsBytes, TRACE raw) — including the start-failed path, which
// an oversized argument reaches via E2BIG.
func TestExecuteToolOutcomeCommandCaps(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	writeScript(t, filepath.Join(tmpDir, "ok.sh"), "#!/bin/bash\necho hello\n")
	writeScript(t, filepath.Join(tmpDir, "fail.sh"), "#!/bin/bash\nexit 3\n")

	// Only the argument value carries the run; params stays tiny.
	args := map[string]any{"p": strings.Repeat("b", 100*1024)}

	run := func(t *testing.T, path string) string {
		t.Helper()
		var logBuf bytes.Buffer
		log := slog.New(newLogHandler(&logBuf, levelTrace))
		_, _ = executeTool(context.Background(), log, toolCall{tool: discoveredTool{Name: "t", Path: path}, args: args, rawArgs: `{}`}, toolRunSettings{dirAbs: tmpDir, globalTimeout: 5 * time.Second})
		return logBuf.String()
	}
	line := func(t *testing.T, logs, prefix string) string {
		t.Helper()
		for _, l := range strings.Split(logs, "\n") {
			if strings.HasPrefix(l, prefix) {
				return l
			}
		}
		t.Fatalf("no %s record in:\n%s", prefix, logs)
		return ""
	}

	for _, tc := range []struct {
		name, path, level string
		max               int
	}{
		{name: "nonzero-exit", path: filepath.Join(tmpDir, "fail.sh"), level: "WARN@", max: maxWarnParamsBytes},
		{name: "start-failed", path: filepath.Join(tmpDir, "missing.sh"), level: "WARN@", max: maxWarnParamsBytes},
		{name: "success", path: filepath.Join(tmpDir, "ok.sh"), level: "DEBUG@", max: maxDebugParamsBytes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := run(t, tc.path)
			bounded := line(t, logs, tc.level)
			if strings.Contains(bounded, strings.Repeat("b", tc.max+1)) {
				t.Errorf("%s record: command exceeds %d bytes", tc.level, tc.max)
			}
			if !strings.Contains(bounded, "command=") || !strings.Contains(bounded, "\u2026") {
				t.Errorf("%s record: command not truncated with a marker: %.200s", tc.level, bounded)
			}
			if !strings.Contains(line(t, logs, "TRACE@"), strings.Repeat("b", 100*1024)) {
				t.Error("TRACE record: command must be raw (uncapped)")
			}
		})
	}
}

// TestToolEnvDropsAPIKey: the bearer token never reaches a tool's
// environment (any case spelling); everything else passes through in order.
func TestToolEnvDropsAPIKey(t *testing.T) {
	t.Parallel()
	in := []string{"PATH=/bin", apiKeyEnvVar + "=s3cret", "HOME=/h", strings.ToLower(apiKeyEnvVar) + "=x", apiKeyEnvVar + "X=keep"}
	got := toolEnv(in)
	want := []string{"PATH=/bin", "HOME=/h", apiKeyEnvVar + "X=keep"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("toolEnv = %q, want %q", got, want)
	}
}

// TestExecuteToolHidesAPIKey runs a real script: the server's API key env var
// is invisible to it, while other variables still pass through.
func TestExecuteToolHidesAPIKey(t *testing.T) {
	// t.Setenv: not parallel.
	t.Setenv(apiKeyEnvVar, "s3cret")
	t.Setenv("MCP_COMMANDS_TEST_PASSTHROUGH", "visible")
	tmpDir := t.TempDir()
	script := filepath.Join(tmpDir, "env.sh")
	writeScript(t, script, "#!/bin/sh\nenv\n")

	result, err := executeTool(context.Background(), testDiscardLogger, toolCall{tool: discoveredTool{Name: "env", Path: script}, rawArgs: "{}"}, toolRunSettings{dirAbs: tmpDir, globalTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("executeTool: %v", err)
	}
	out := result.Content[0].(*mcp.TextContent).Text
	if strings.Contains(out, "s3cret") || strings.Contains(out, apiKeyEnvVar+"=") {
		t.Errorf("tool saw the API key:\n%s", out)
	}
	if !strings.Contains(out, "MCP_COMMANDS_TEST_PASSTHROUGH=visible") {
		t.Errorf("other environment variables must pass through:\n%s", out)
	}
}

// TestExecuteToolSetsPWD pins that hiding the API key keeps exec's PWD
// update: a tool run in dir sees PWD=dir, not the server's startup
// directory (a non-nil cmd.Env disables exec's implicit PWD handling).
// The tool is Python, not sh: a POSIX shell repairs a stale PWD itself and
// would hide the bug.
func TestExecuteToolSetsPWD(t *testing.T) {
	t.Parallel()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	workDir := t.TempDir()
	script := filepath.Join(t.TempDir(), "pwd.py")
	writeScript(t, script, "#!"+python+"\nimport os\nprint('PWD=' + os.environ.get('PWD', ''))\n")

	result, err := executeTool(context.Background(), testDiscardLogger, toolCall{tool: discoveredTool{Name: "pwd", Path: script}, rawArgs: "{}"}, toolRunSettings{dirAbs: workDir, globalTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("executeTool: %v", err)
	}
	out := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(out, "PWD="+workDir+"\n") {
		t.Errorf("tool output = %q, want PWD=%s", out, workDir)
	}
}

func TestBoundedWriter(t *testing.T) {
	t.Parallel()
	w := newBoundedWriter(10)
	// 7 bytes fit, the next 8-byte write overflows the limit.
	n1, err := w.Write([]byte("0123456"))
	if n1 != 7 || err != nil {
		t.Fatalf("Write(7 bytes) = (%d, %v), want (7, nil)", n1, err)
	}
	n2, err := w.Write([]byte("89012345"))
	if n2 != 8 || err != nil {
		t.Fatalf("Write past limit = (%d, %v), want (8, nil): the subprocess must see a healthy pipe", n2, err)
	}
	if got := w.Bytes(); string(got) != "0123456890" {
		t.Fatalf("captured = %q, want exactly the first 10 bytes", got)
	}
	if !w.Truncated() {
		t.Fatal("Truncated() = false, want true after overflow")
	}
	// A write landing exactly on the limit drops nothing.
	w2 := newBoundedWriter(10)
	if n, err := w2.Write([]byte("0123456789")); n != 10 || err != nil || w2.Truncated() {
		t.Fatalf("exact-limit Write = (%d, %v), Truncated = %v, want (10, nil), false", n, err, w2.Truncated())
	}
	// Writes after the limit are consumed, not stored.
	if n, err := w.Write([]byte("garbage")); n != 7 || err != nil || len(w.Bytes()) != 10 {
		t.Fatalf("post-overflow Write = (%d, %v), len = %d, want (7, nil), 10", n, err, len(w.Bytes()))
	}
}

func TestCombineToolOutputTruncation(t *testing.T) {
	t.Parallel()
	// The 1 MiB branch of combineToolOutput was previously untested.
	suffixLen := len(fmt.Sprintf("\n[output truncated after %d bytes]", maxToolOutputBytes))

	t.Run("2MiB_stdout_is_capped_and_tagged", func(t *testing.T) {
		got := combineToolOutput(bytes.Repeat([]byte("a"), 2<<20), nil)
		if !strings.HasPrefix(got, "<stdout>\n") {
			t.Fatalf("lost the stdout tag: %q…", got[:20])
		}
		if !strings.HasSuffix(got, fmt.Sprintf("[output truncated after %d bytes]", maxToolOutputBytes)) {
			t.Fatalf("missing truncation suffix: …%q", got[len(got)-40:])
		}
		// The cut plus suffix stays at or just under the cap + suffix.
		if len(got) > maxToolOutputBytes+suffixLen {
			t.Fatalf("len = %d, want <= %d", len(got), maxToolOutputBytes+suffixLen)
		}
		if !utf8.ValidString(got) {
			t.Fatal("result is not valid UTF-8")
		}
	})

	t.Run("below_limit_is_untouched", func(t *testing.T) {
		got := combineToolOutput(bytes.Repeat([]byte("b"), 512), nil)
		if strings.Contains(got, "truncated") {
			t.Fatalf("no truncation expected under the limit: %q…", got[:40])
		}
		if len(got) != len("<stdout>\n")+512+1+len("</stdout>") {
			t.Fatalf("len = %d, want %d (512 payload + tags/newline)", len(got), len("<stdout>\n")+512+1+len("</stdout>"))
		}
	})

	t.Run("rune_splitting_cut_backs_off", func(t *testing.T) {
		// Combined = "<stdout>\n" + payload [+ "\n" if no trailing newline] +
		// "</stdout>". Craft the payload so the 1 MiB cut lands inside the first 3-byte rune (tag + pad ends 2 bytes before the cap)
		// then verify the back-off yields valid UTF-8.
		payload := make([]byte, 0, maxToolOutputBytes)
		payload = append(payload, bytes.Repeat([]byte("a"), maxToolOutputBytes-10)...)
		payload = append(payload, bytes.Repeat([]byte("€"), 8)...) // 24 bytes
		got := combineToolOutput(payload, nil)
		if !utf8.ValidString(got) {
			t.Fatalf("truncation split a rune; got invalid UTF-8 (len %d)", len(got))
		}
		if !strings.HasSuffix(got, "bytes]") {
			t.Fatalf("missing truncation suffix: …%q", got[len(got)-40:])
		}
	})
}

func TestExecuteToolHugeStdout(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	scriptPath := filepath.Join(tmpDir, "spew.sh")
	// 5 MiB of 'a' — well past the 1 MiB cap, cheap to generate.
	body := "#!/bin/sh\nhead -c 5242880 /dev/zero | tr '\\0' a\n"
	if err := os.WriteFile(scriptPath, []byte(body), 0o755); err != nil {
		t.Fatalf("failed to create script: %v", err)
	}

	result, err := executeTool(context.Background(), testDiscardLogger, toolCall{tool: discoveredTool{Name: "tool", Path: scriptPath}, args: map[string]any{}}, toolRunSettings{dirAbs: tmpDir, globalTimeout: 30 * time.Second})
	if err != nil {
		t.Fatalf("executeTool returned unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("expected success, got IsError result")
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("unexpected content type %T", result.Content[0])
	}
	if len(text.Text) > maxToolOutputBytes+64 {
		t.Fatalf("result text is %d bytes, want <= ~%d", len(text.Text), maxToolOutputBytes)
	}
	if !strings.Contains(text.Text, "truncated after") {
		t.Fatalf("expected a truncation notice, got tail: …%q", text.Text[len(text.Text)-60:])
	}
	if !utf8.ValidString(text.Text) {
		t.Fatal("result text is not valid UTF-8")
	}
}

// TestExecuteToolOutcomeLogging pins the N2–N4 record contract: one record
// per outcome class at the correct level (success → DEBUG; timeout,
// nonzero-exit, canceled, start-failed → WARN, each with its reason), the
// raw request params rendered verbatim, the raw output present at TRACE, and
// no TRACE record at the debug minimum level.
func TestExecuteToolOutcomeLogging(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	writeScript(t, filepath.Join(tmpDir, "ok.sh"), "#!/bin/bash\necho hello\n")
	writeScript(t, filepath.Join(tmpDir, "slow.sh"), "#!/bin/bash\nsleep 5\n")
	writeScript(t, filepath.Join(tmpDir, "fail.sh"), "#!/bin/bash\necho oops >&2\nexit 3\n")
	writeScript(t, filepath.Join(tmpDir, "loud.sh"), "#!/bin/bash\nhead -c 2000000 /dev/zero | tr '\\0' 'a'\n")

	rawArgs := `{"a":1,"b":["x y","z\"q"]}`

	for _, tc := range []struct {
		name           string
		script         string
		timeout        time.Duration
		cancelCtx      bool
		clientInfo     *mcp.Implementation // the SDK's req.ClientInfo() equivalent; nil = unavailable
		wantLevel      string              // the outcome record's level prefix
		wantMsg        string
		wantLevelField []string // fields the level record itself must carry (line-verified)
		wantTrace      bool     // a TRACE record is emitted for every outcome that ran
		wantTraceField []string // fields the TRACE record must carry (WARN's full set)
		want           []string
		unwant         []string
	}{
		{
			name:      "success",
			script:    "ok.sh",
			timeout:   5 * time.Second,
			wantLevel: "DEBUG",
			wantMsg:   "tool call completed",
			wantTrace: true,
			want: []string{
				"tool=ok.sh", "path=", `command=`, "params=",
				"exitCode=0", "stdoutBytes=6", "stderrBytes=0",
				"duration=", "truncated=false",
			},
			// No client identity (nil): the fields are omitted entirely,
			// never rendered as "unknown".
			unwant: []string{"clientName", "clientVersion"},
		},
		{
			name:      "timeout",
			script:    "slow.sh",
			timeout:   200 * time.Millisecond,
			wantLevel: "WARN",
			wantMsg:   "tool call failed",
			wantTrace: true,
			// The paired TRACE record is the WARN record's complete set —
			// including the effective timeout.
			wantTraceField: []string{`reason=timeout`, "timeout="},
			want:           []string{`reason=timeout`, "timeout="},
			unwant:         []string{"tool call completed"},
		},
		{
			name:      "nonzero-exit",
			script:    "fail.sh",
			timeout:   5 * time.Second,
			wantLevel: "WARN",
			wantMsg:   "tool call failed",
			wantTrace: true,
			want:      []string{`reason=nonzero-exit`, "exitCode=3"},
			unwant:    []string{"tool call completed"},
		},
		{
			name:      "canceled",
			script:    "slow.sh",
			timeout:   0, // no deadline: only a client abort can end it
			cancelCtx: true,
			wantLevel: "WARN",
			wantMsg:   "tool call failed",
			wantTrace: true,
			want:      []string{`reason=canceled`, "exitCode=-1"},
			unwant:    []string{"tool call completed"},
		},
		{
			name:      "start-failed",
			script:    "missing.sh", // never written: the script does not exist
			timeout:   5 * time.Second,
			wantLevel: "WARN",
			wantMsg:   "tool call failed",
			wantTrace: true, // every failed outcome emits the paired TRACE record
			// The start-failed record carries the full N2 field set with empty
			// output and zero byte counts (nothing ran).
			wantTraceField: []string{"exitCode=-1", "stdoutBytes=0", "stderrBytes=0", "truncated=false"},
			want:           []string{`reason=start-failed`, "exitCode=-1", "stdoutBytes=0", "stderrBytes=0", "truncated=false"},
			unwant:         []string{"tool call completed"},
		},
		{
			name:       "success-with-client-identity",
			script:     "ok.sh",
			timeout:    5 * time.Second,
			clientInfo: &mcp.Implementation{Name: "cursor", Version: "1.2.3"},
			wantLevel:  "DEBUG",
			wantMsg:    "tool call completed",
			wantTrace:  true,
			// The identity rides on the shared attribute slice: both the
			// DEBUG and its TRACE pair carry it (each line-verified).
			wantLevelField: []string{"clientName=cursor", "clientVersion=1.2.3"},
			wantTraceField: []string{"clientName=cursor", "clientVersion=1.2.3"},
			want:           []string{"clientName=cursor", "clientVersion=1.2.3"},
		},
		{
			name:       "failed-with-oversized-client-identity",
			script:     "fail.sh",
			timeout:    5 * time.Second,
			clientInfo: &mcp.Implementation{Name: strings.Repeat("c", maxIdentityFieldBytes+10), Version: "9"},
			wantLevel:  "WARN",
			wantMsg:    "tool call failed",
			wantTrace:  true,
			// A hostile client can carry megabytes in its identity; the
			// record stays bounded with an explicit truncation indicator.
			want:           []string{"clientName=" + strings.Repeat("c", maxIdentityFieldBytes) + "\u2026", "clientVersion=9"},
			unwant:         []string{strings.Repeat("c", maxIdentityFieldBytes+1)},
			wantLevelField: []string{"clientName=" + strings.Repeat("c", maxIdentityFieldBytes) + "\u2026"},
			wantTraceField: []string{"clientName=" + strings.Repeat("c", maxIdentityFieldBytes) + "\u2026"},
		},
		{
			name:      "truncated-output",
			script:    "loud.sh",
			timeout:   10 * time.Second,
			wantLevel: "DEBUG",
			wantMsg:   "tool call completed",
			wantTrace: true,
			want:      []string{"truncated=true"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logBuf bytes.Buffer
			log := slog.New(newLogHandler(&logBuf, levelTrace))

			ctx := context.Background()
			var cancel context.CancelFunc
			if tc.cancelCtx {
				ctx, cancel = context.WithCancel(ctx)
				go func() {
					time.Sleep(100 * time.Millisecond)
					cancel()
				}()
			}

			path := filepath.Join(tmpDir, tc.script)
			_, _ = executeTool(ctx, log, toolCall{tool: discoveredTool{Name: tc.script, Path: path}, args: map[string]any{}, rawArgs: rawArgs, clientInfo: tc.clientInfo}, toolRunSettings{dirAbs: tmpDir, globalTimeout: tc.timeout})
			out := logBuf.String()

			// One record per outcome class at the correct level; its own
			// line must carry wantLevelField (a whole-log check would pass
			// even if the field landed only on the paired TRACE record).
			found := false
			for _, line := range strings.Split(out, "\n") {
				if !strings.HasPrefix(line, tc.wantLevel+"@") || !strings.Contains(line, tc.wantMsg) {
					continue
				}
				found = true
				for _, f := range tc.wantLevelField {
					if !strings.Contains(line, f) {
						t.Errorf("%s %q record lacks %s:\n%s", tc.wantLevel, tc.wantMsg, f, out)
					}
				}
				break
			}
			if !found {
				t.Errorf("log lacks a %s %q record:\n%s", tc.wantLevel, tc.wantMsg, out)
			}
			for _, s := range tc.want {
				if !strings.Contains(out, s) {
					t.Errorf("log = %q, want it to contain %s", out, s)
				}
			}
			for _, s := range tc.unwant {
				if strings.Contains(out, s) {
					t.Errorf("log = %q, want it to NOT contain %s", out, s)
				}
			}
			// The raw request params render verbatim (whitespace-quoted, no
			// re-marshaling of the client's JSON).
			if !strings.Contains(out, `params=`+strconv.Quote(rawArgs)) {
				t.Errorf("log = %q, want the raw params verbatim: %s", out, strconv.Quote(rawArgs))
			}
			// TRACE carries the raw output on every outcome that ran, with the
			// WARN record's complete attribute set (the two must not diverge).
			if tc.wantTrace {
				found := false
				for _, line := range strings.Split(out, "\n") {
					if !strings.HasPrefix(line, "TRACE@") || !strings.Contains(line, tc.wantMsg) {
						continue
					}
					found = true
					for _, f := range tc.wantTraceField {
						if !strings.Contains(line, f) {
							t.Errorf("TRACE %q record lacks %s:\n%s", tc.wantMsg, f, out)
						}
					}
					break
				}
				if !found {
					t.Errorf("log lacks a TRACE %q record:\n%s", tc.wantMsg, out)
				}
			}
		})
	}
}

// TestExecuteToolNoTraceAtDebugLevel pins the level gating: at the debug
// minimum the TRACE record is dropped while the DEBUG/WARN records remain.
func TestExecuteToolNoTraceAtDebugLevel(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	writeScript(t, filepath.Join(tmpDir, "ok.sh"), "#!/bin/bash\necho hello\n")

	var logBuf bytes.Buffer
	log := slog.New(newLogHandler(&logBuf, slog.LevelDebug))
	_, _ = executeTool(context.Background(), log, toolCall{tool: discoveredTool{Name: "ok.sh", Path: filepath.Join(tmpDir, "ok.sh")}, args: map[string]any{}}, toolRunSettings{dirAbs: tmpDir, globalTimeout: 5 * time.Second})
	out := logBuf.String()

	if !strings.Contains(out, "DEBUG@") || !strings.Contains(out, "tool call completed") {
		t.Errorf("log = %q, want the DEBUG record at the debug minimum", out)
	}
	if strings.Contains(out, "TRACE@") {
		t.Errorf("log = %q, want no TRACE record at the debug minimum", out)
	}
}

// TestExecuteToolWarnAtWarnLevel pins the upper half of the N3/N4 contract:
// at the warn minimum, a failed call produces exactly one record — the WARN
// — with no DEBUG or TRACE companion.
func TestExecuteToolWarnAtWarnLevel(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	writeScript(t, filepath.Join(tmpDir, "fail.sh"), "#!/bin/bash\necho oops >&2\nexit 3\n")

	var logBuf bytes.Buffer
	log := slog.New(newLogHandler(&logBuf, slog.LevelWarn))
	_, _ = executeTool(context.Background(), log, toolCall{tool: discoveredTool{Name: "fail.sh", Path: filepath.Join(tmpDir, "fail.sh")}, args: map[string]any{}, rawArgs: `{"a":1}`}, toolRunSettings{dirAbs: tmpDir, globalTimeout: 5 * time.Second})
	out := logBuf.String()

	if !strings.Contains(out, "WARN@") || !strings.Contains(out, "tool call failed") || !strings.Contains(out, `reason=nonzero-exit`) {
		t.Errorf("log = %q, want the WARN record at the warn minimum", out)
	}
	if strings.Contains(out, "DEBUG@") || strings.Contains(out, "TRACE@") {
		t.Errorf("log = %q, want no DEBUG/TRACE record at the warn minimum", out)
	}
}

// TestExecuteToolOutputStaysOneLine pins the single-physical-line contract
// for tool output: a multi-line script's stdout renders as one record line
// with \n-escaped newlines, never as a record that splits across lines.
func TestExecuteToolOutputStaysOneLine(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	writeScript(t, filepath.Join(tmpDir, "multi.sh"), "#!/bin/bash\necho line1\necho line2\n")

	var logBuf bytes.Buffer
	log := slog.New(newLogHandler(&logBuf, levelTrace))
	_, _ = executeTool(context.Background(), log, toolCall{tool: discoveredTool{Name: "multi.sh", Path: filepath.Join(tmpDir, "multi.sh")}, args: map[string]any{}}, toolRunSettings{dirAbs: tmpDir, globalTimeout: 5 * time.Second})

	lines := strings.Split(logBuf.String(), "\n")
	carriers := 0
	for _, line := range lines {
		if strings.Contains(line, "line1") && strings.Contains(line, "line2") {
			carriers++
		}
	}
	if carriers != 1 {
		t.Errorf("want exactly one record line carrying both output lines, got %d:\n%s", carriers, logBuf.String())
	}
	if !strings.Contains(logBuf.String(), `line1\nline2`) {
		t.Errorf("log = %q, want the newlines \n-escaped inside the value", logBuf.String())
	}
}

// TestDecodeToolArgumentsMalformed: a payload that is not a single JSON
// object is a plain (malformed) error, never an *invalidArgumentsError — the
// MCP handler maps the two to a protocol error vs. a tool result.
func TestDecodeToolArgumentsMalformed(t *testing.T) {
	t.Parallel()
	validator, err := resolveInputSchema(buildInputSchema(nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`[1]`, `{"a":1} {}`, `"x"`} {
		_, err := decodeToolArguments(json.RawMessage(raw), validator)
		var invalid *invalidArgumentsError
		if err == nil || errors.As(err, &invalid) {
			t.Errorf("decodeToolArguments(%s) = %v, want a malformed-payload error", raw, err)
		}
	}
}
