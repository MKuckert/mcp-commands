package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestResolveAPIKey(t *testing.T) {
	// Isolate from the caller's environment: an inherited token would
	// override the config-file api-key expectations in the subtests below.
	t.Setenv(apiKeyEnvVar, "")

	tests := []struct {
		name       string
		flag       string
		file       string // content written to a temp file when fileSet
		fileSet    bool
		fileMiss   bool // path set but file missing → error
		wantErr    bool // any explicit-file error (missing, empty, oversized)
		env        string
		config     *fileServerConfig // config file server section (nil = no --config)
		want       string
		wantSource apiKeySource
	}{
		{name: "flag_only", flag: "from-flag", want: "from-flag", wantSource: apiKeySourceFlag},
		{name: "env_only", env: "from-env", want: "from-env", wantSource: apiKeySourceEnv},
		{name: "file_only", file: "from-file\n", fileSet: true, want: "from-file", wantSource: apiKeySourceFile},
		{name: "flag_beats_file_and_env", flag: "from-flag", file: "from-file", fileSet: true, env: "from-env", want: "from-flag", wantSource: apiKeySourceFlag},
		{name: "file_beats_env", file: "from-file", fileSet: true, env: "from-env", want: "from-file", wantSource: apiKeySourceFile},
		{name: "empty_file_errors", file: "\n  \n", fileSet: true, env: "from-env", wantErr: true},
		{name: "oversized_file_errors", file: strings.Repeat("a", maxAPIKeyFileBytes+1), fileSet: true, wantErr: true},
		{name: "missing_file_errors", fileMiss: true, wantErr: true},
		{name: "neither_set", want: "", wantSource: apiKeySourceNone},
		{name: "config_api_key_only", config: &fileServerConfig{APIKey: strPtr("from-config")},
			want: "from-config", wantSource: apiKeySourceConfig},
		{name: "env_beats_config_api_key", env: "from-env", config: &fileServerConfig{APIKey: strPtr("from-config")},
			want: "from-env", wantSource: apiKeySourceEnv},
		{name: "flag_beats_config_api_key", flag: "from-flag", config: &fileServerConfig{APIKey: strPtr("from-config")},
			want: "from-flag", wantSource: apiKeySourceFlag},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// t.Setenv to "" counts as empty for resolveAPIKey.
			t.Setenv(apiKeyEnvVar, tt.env)

			var filePath string
			if tt.fileSet || tt.fileMiss {
				if tt.fileMiss {
					filePath = filepath.Join(t.TempDir(), "missing.txt")
				} else {
					filePath = filepath.Join(t.TempDir(), "key.txt")
					if err := os.WriteFile(filePath, []byte(tt.file), 0o600); err != nil {
						t.Fatalf("failed to write key file: %v", err)
					}
				}
			}

			got, err := resolveAPIKey(tt.flag, filePath, tt.config)
			if tt.fileMiss || tt.wantErr {
				if err == nil {
					t.Fatalf("expected an error for %s, got %v", tt.name, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveAPIKey returned unexpected error: %v", err)
			}
			if got.Token != tt.want {
				t.Errorf("resolveAPIKey token = %q, want %q", got.Token, tt.want)
			}
			if got.Source != tt.wantSource {
				t.Errorf("resolveAPIKey source = %v, want %v", got.Source, tt.wantSource)
			}
		})
	}

	// Config-file api-key-file: the shared read path (cap, empty check)
	// with config-file source labels.
	t.Run("config_api_key_file", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "key.txt")
		if err := os.WriteFile(p, []byte("from-config-file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := resolveAPIKey("", "", &fileServerConfig{APIKeyFile: strPtr(p)})
		if err != nil || got.Token != "from-config-file" || got.Source != apiKeySourceConfig {
			t.Fatalf("got %v err %v, want from-config-file/config file", got, err)
		}
	})
	t.Run("config_api_key_beats_config_api_key_file", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "key.txt")
		if err := os.WriteFile(p, []byte("from-config-file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := resolveAPIKey("", "", &fileServerConfig{APIKey: strPtr("inline"), APIKeyFile: strPtr(p)})
		if err != nil || got.Token != "inline" {
			t.Fatalf("got %v err %v, want inline", got, err)
		}
	})
	t.Run("config_api_key_file_missing_errors", func(t *testing.T) {
		_, err := resolveAPIKey("", "", &fileServerConfig{APIKeyFile: strPtr(filepath.Join(t.TempDir(), "nope"))})
		if err == nil || !strings.Contains(err.Error(), "config file server.api-key-file") {
			t.Fatalf("want config-file label in error, got %v", err)
		}
	})
	t.Run("env_beats_config_api_key_file", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "key.txt")
		if err := os.WriteFile(p, []byte("from-config-file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(apiKeyEnvVar, "from-env")
		got, err := resolveAPIKey("", "", &fileServerConfig{APIKeyFile: strPtr(p)})
		if err != nil || got.Token != "from-env" || got.Source != apiKeySourceEnv {
			t.Fatalf("got %v err %v, want from-env/env", got, err)
		}
	})
	t.Run("flag_api_key_file_beats_config_api_key", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "key.txt")
		if err := os.WriteFile(p, []byte("from-flag-file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := resolveAPIKey("", p, &fileServerConfig{APIKey: strPtr("inline")})
		if err != nil || got.Token != "from-flag-file" || got.Source != apiKeySourceFile {
			t.Fatalf("got %v err %v, want from-flag-file/file", got, err)
		}
	})
}

func (b *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// captureWriter is a goroutine-safe strings.Builder for log output capture.
type captureWriter struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (c *captureWriter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *captureWriter) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func TestBearerAuthMiddleware(t *testing.T) {
	t.Parallel()
	const token = "tok"

	tests := []struct {
		name        string
		header      string
		wantStatus  int
		wantReached bool
		wantReason  string // failed-auth log reason; "" = no record
	}{
		{name: "no_header", header: "", wantStatus: http.StatusUnauthorized, wantReached: false, wantReason: "missing"},
		{name: "scheme_only", header: "Bearer", wantStatus: http.StatusUnauthorized, wantReached: false, wantReason: "malformed"},
		{name: "empty_token", header: "Bearer ", wantStatus: http.StatusUnauthorized, wantReached: false, wantReason: "malformed"},
		{name: "wrong_scheme", header: "Basic abc", wantStatus: http.StatusUnauthorized, wantReached: false, wantReason: "malformed"},
		{name: "lowercase_scheme_accepted", header: "bearer " + token, wantStatus: http.StatusOK, wantReached: true},
		{name: "wrong_token", header: "Bearer wrong", wantStatus: http.StatusUnauthorized, wantReached: false, wantReason: "mismatch"},
		{name: "correct_token", header: "Bearer " + token, wantStatus: http.StatusOK, wantReached: true},
		{name: "double_space_token", header: "Bearer  " + token, wantStatus: http.StatusUnauthorized, wantReached: false, wantReason: "mismatch"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reached := false
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached = true
				w.WriteHeader(http.StatusOK)
			})

			req := httptest.NewRequest(http.MethodPost, "/", nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			var logBuf bytes.Buffer
			failures := newAuthFailureLogger(slog.New(newLogHandler(&logBuf, slog.LevelInfo)))

			newBearerAuthHandler(next, token, failures).ServeHTTP(rec, req)

			logged := logBuf.String()
			if tt.wantReason == "" {
				if logged != "" {
					t.Errorf("unexpected log for accepted request: %q", logged)
				}
			} else {
				if !strings.Contains(logged, "WARN@") || !strings.Contains(logged, "HTTP auth failed") || !strings.Contains(logged, "reason="+tt.wantReason) {
					t.Errorf("log = %q, want WARN HTTP auth failed with reason=%s", logged, tt.wantReason)
				}
				if got := strings.TrimPrefix(tt.header, "Bearer "); got != "" && got != tt.header && strings.Contains(logged, got) {
					t.Errorf("log leaks the presented token: %q", logged)
				}
			}

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if reached != tt.wantReached {
				t.Errorf("downstream reached = %v, want %v", reached, tt.wantReached)
			}
			if rec.Code == http.StatusUnauthorized && rec.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Errorf("401 without WWW-Authenticate: Bearer, got %q", rec.Header().Get("WWW-Authenticate"))
			}
		})
	}
}

// newTestMCPServer builds an mcp.Server with one trivial tool.
func newTestMCPServer(t *testing.T) *mcp.Server {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0.0.1"}, nil)
	server.AddTool(&mcp.Tool{Name: "noop", Description: "no-op", InputSchema: buildInputSchema([]paramSpec{})}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	return server
}

// postInitializeStatus POSTs a JSON-RPC initialize request to url and returns
// the response status code. An empty auth value omits the Authorization header.
func postInitializeStatus(t *testing.T, url, auth string) int {
	t.Helper()
	resp := doInitialize(t, url, auth, "")
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// doInitialize POSTs a JSON-RPC initialize request and returns the response.
// Empty auth/origin values omit the corresponding headers.
func doInitialize(t *testing.T, url, auth, origin string) *http.Response {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0.0.1"}}}`
	req, err := http.NewRequest(http.MethodPost, url+"/", strings.NewReader(body))
	if err != nil {
		t.Fatalf("failed to build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST failed: %v", err)
	}
	return resp
}

func TestBuildHTTPHandlerAuthDisabled(t *testing.T) {
	t.Parallel()
	server := newTestMCPServer(t)
	httpServer := httptest.NewServer(buildHTTPHandler(server, testDiscardLogger, "", corsConfig{}))
	defer httpServer.Close()

	if status := postInitializeStatus(t, httpServer.URL, ""); status != http.StatusOK {
		t.Fatalf("unauthenticated request: status = %d, want 200 (only 401s were being checked before; 400/404/500 used to pass silently)", status)
	}
}

// TestBuildHTTPHandlerToolCallClientIdentity covers the client identity on
// tool-call records (option B): the identity comes from the SDK's per-request
// ClientInfo(), not from a transport-boundary peek. A 2026-07-28 tools/call
// whose _meta carries clientInfo lands bounded clientName/clientVersion on
// the tool-call record; a call without identity (stateless legacy-protocol
// synthesis) omits the fields entirely. No "client connected" record exists.
func TestBuildHTTPHandlerToolCallClientIdentity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		body   string
		header string // Mcp-Protocol-Version; empty omits it
		want   []string
		unwant []string
	}{
		{
			name:   "with clientInfo (2026-07-28 protocol)",
			body:   `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"noop","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"claude-code","version":"1.0.6"}}}}`,
			header: "2026-07-28",
			want:   []string{"tool call completed", "clientName=claude-code", "clientVersion=1.0.6"},
			unwant: []string{"client connected", "unknown"},
		},
		{
			// No _meta: the stateless SDK synthesizes empty InitializeParams
			// per request, so ClientInfo() is nil — the fields are omitted.
			name:   "without clientInfo",
			body:   `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"noop","arguments":{}}}`,
			want:   []string{"tool call completed"},
			unwant: []string{"clientName", "clientVersion"},
		},
		{
			// A hostile client can carry megabytes in its identity (the body
			// cap is 10 MiB); the record must stay bounded with an explicit
			// truncation indicator.
			name:   "oversized clientInfo is bounded",
			body:   `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"noop","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"` + strings.Repeat("a", maxIdentityFieldBytes+10) + `","version":"1.0"}}}}`,
			header: "2026-07-28",
			want:   []string{"clientName=" + strings.Repeat("a", maxIdentityFieldBytes) + "\u2026"},
			unwant: []string{strings.Repeat("a", maxIdentityFieldBytes+1)},
		},
		{
			// A terminal escape sequence smuggled into clientInfo (\u001b is
			// valid JSON; the decoded value carries a raw ESC byte) must not
			// reach the log verbatim — the renderer quotes and escapes control
			// characters, so no raw control byte appears in the record.
			name:   "escape sequence in clientInfo is inert",
			body:   `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"noop","arguments":{},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"\u001b[2Jcursor","version":"1.0"}}}}`,
			header: "2026-07-28",
			want:   []string{`clientName="\x1b[2Jcursor"`},
			unwant: []string{"\x1b"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			scriptPath := filepath.Join(tmpDir, "noop.sh")
			writeScript(t, scriptPath, "#!/bin/bash\necho ok\n")

			var logBuf bytes.Buffer
			log := slog.New(newLogHandler(&logBuf, levelTrace))
			server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0.0.1"}, nil)
			registry := newToolRegistry(server, tmpDir, 30*time.Second, 16, log)
			registry.replace([]discoveredTool{{Name: "noop", Path: scriptPath, Description: "no-op"}})

			httpServer := httptest.NewServer(buildHTTPHandler(server, log, "", corsConfig{}))
			defer httpServer.Close()

			req, err := http.NewRequest(http.MethodPost, httpServer.URL+"/", strings.NewReader(tc.body))
			if err != nil {
				t.Fatalf("failed to build request: %v", err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if tc.header != "" {
				req.Header.Set("Mcp-Protocol-Version", tc.header)
				// The 2026-07-28 protocol requires the method and, for
				// tools/call, the tool name in headers (validated against
				// the body).
				req.Header.Set("Mcp-Method", "tools/call")
				req.Header.Set("Mcp-Name", "noop")
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("POST failed: %v", err)
			}
			defer resp.Body.Close()
			_, _ = io.Copy(io.Discard, resp.Body)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}

			out := logBuf.String()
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
		})
	}
}

// TestIdentityAttrsBound pins the client-identity field bound: short values (incl. one
// exactly at the cap) pass through; over-long values are cut to
// maxIdentityFieldBytes at a rune boundary and marked with the truncation
// indicator, so no client can grow a log record past cap + marker.
func TestIdentityAttrsBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{name: "short", in: "cursor", want: "cursor"},
		{name: "exact cap", in: strings.Repeat("a", maxIdentityFieldBytes), want: strings.Repeat("a", maxIdentityFieldBytes)},
		{name: "over by one", in: strings.Repeat("a", maxIdentityFieldBytes+1), want: strings.Repeat("a", maxIdentityFieldBytes) + "\u2026"},
		// A multi-byte rune straddling the cut must not be split: 86 × "€"
		// (3 bytes) + "a" puts a continuation byte at index 256, so the cut
		// backs off to the start of the last rune (255).
		{name: "rune boundary", in: strings.Repeat("€", 86) + "a", want: strings.Repeat("€", 85) + "\u2026"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := identityAttrs(&mcp.Implementation{Name: tc.in, Version: tc.in})
			want := []any{"clientName", tc.want, "clientVersion", tc.want}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("identityAttrs = %q, want %q", got, want)
			}
		})
	}
}

func TestBuildHTTPHandlerEndToEnd(t *testing.T) {
	t.Parallel()
	server := newTestMCPServer(t)
	httpServer := httptest.NewServer(buildHTTPHandler(server, testDiscardLogger, "s3cret", corsConfig{}))
	defer httpServer.Close()

	if status := postInitializeStatus(t, httpServer.URL, ""); status != http.StatusUnauthorized {
		t.Errorf("unauthenticated request: status = %d, want 401", status)
	}

	status := postInitializeStatus(t, httpServer.URL, "Bearer s3cret")
	if status == http.StatusUnauthorized {
		t.Errorf("authenticated request: status = %d, want non-401", status)
	}
}

// TestBuildHTTPHandlerRejectsOversizedBody covers the maxHTTPBodyBytes cap
// end-to-end: a chunked request whose body exceeds the 10 MiB limit must be
// rejected (413) without being read into memory. Chunked (ContentLength -1)
// so the SDK's io.ReadAll hits the MaxBytesReader limit mid-stream, exactly
// the multi-GB-chunked-body exhaustion vector from the review.
//
// The Accept header must be valid: the SDK validates it *before* reading the
// body, so without it the 400 from Accept validation would mask the size cap.
func TestBuildHTTPHandlerRejectsOversizedBody(t *testing.T) {
	t.Parallel()
	server := newTestMCPServer(t)
	httpServer := httptest.NewServer(buildHTTPHandler(server, testDiscardLogger, "", corsConfig{}))
	defer httpServer.Close()

	// Valid JSON-RPC initialize prefix, then enough padding to cross the cap.
	prefix := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
	body := io.NopCloser(io.MultiReader(
		strings.NewReader(prefix),
		strings.NewReader(strings.Repeat("a", maxHTTPBodyBytes+1<<10)),
	))

	req, err := http.NewRequest(http.MethodPost, httpServer.URL, body)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.ContentLength = -1 // chunked transfer encoding
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer res.Body.Close()

	// The SDK's MaxBytesReader path answers 413 (go-sdk >= 1.8.0).
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: status = %d, want 413", res.StatusCode)
	}
	if res.ContentLength >= maxHTTPBodyBytes {
		t.Fatalf("handler appeared to buffer the whole body (resp Content-Length = %d)", res.ContentLength)
	}
}

// TestBuildHTTPHandlerAcceptsBodyBelowCap is the regression guard for
// go-sdk v1.8.0's MaxRequestBodyBytes option, whose zero value defaults to a
// 4 MiB internal cap: a 5 MiB body (above that default, below the app's
// 10 MiB limit) must be served, not rejected.
func TestBuildHTTPHandlerAcceptsBodyBelowCap(t *testing.T) {
	t.Parallel()
	server := newTestMCPServer(t)
	httpServer := httptest.NewServer(buildHTTPHandler(server, testDiscardLogger, "", corsConfig{}))
	defer httpServer.Close()

	// Valid JSON whose clientInfo name carries ~5 MiB of padding.
	payload := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"` + strings.Repeat("a", 5<<20) + `","version":"1"}}}`
	body := io.NopCloser(strings.NewReader(payload))

	req, err := http.NewRequest(http.MethodPost, httpServer.URL, body)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.ContentLength = -1 // chunked transfer encoding
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Fatalf("5 MiB body: status = %d, want 200 (SDK internal cap must be the app's 10 MiB)", res.StatusCode)
	}
}

func TestResolveCORS(t *testing.T) {
	tests := []struct {
		name           string
		flag           string
		originsSet     bool
		originsEnv     string
		allowAllEnv    string
		allowAllFlag   bool
		allowAllSet    bool
		fileOrigins    *[]string // config file server.allowed-origins (nil = key absent)
		fileAllowAll   *bool     // config file server.allow-all-origins (nil = key absent)
		disableLocalhp bool
		wantOrigins    []string
		wantAllowAll   bool
		wantDisableLHP bool
		wantErr        bool
		errSubstr      string
	}{
		{name: "flag_only", flag: "https://a.example", wantOrigins: []string{"https://a.example"}},
		{name: "env_only", originsEnv: "https://a.example, https://b.example",
			wantOrigins: []string{"https://a.example", "https://b.example"}},
		// An explicitly empty --allowed-origins= is a deliberate "no origins"
		// choice: it must not fall back to the env var (flag always wins).
		{name: "explicit_empty_flag_ignores_env", flag: "", originsSet: true, originsEnv: "https://env.example",
			wantOrigins: []string{}},
		{name: "explicit_empty_flag_ignores_file", flag: "", originsSet: true,
			fileOrigins: &[]string{"https://f.example"},
			wantOrigins: []string{}},
		{name: "both_set_flag_wins", flag: "https://flag.example", originsEnv: "https://env.example",
			wantOrigins: []string{"https://flag.example"}},
		{name: "neither_set", wantOrigins: []string{}},
		{name: "comma_space_parsing", flag: "https://a.example, https://b.example",
			wantOrigins: []string{"https://a.example", "https://b.example"}},
		{name: "port_accepted", flag: "https://x.example:8443", wantOrigins: []string{"https://x.example:8443"}},
		// Default ports are valid origins and stored verbatim; canonicalization
		// happens at match time (see canonicalOrigin) so both spellings match.
		{name: "default_port_accepted", flag: "http://x.example:80,https://y.example:443",
			wantOrigins: []string{"http://x.example:80", "https://y.example:443"}},
		{name: "port_only_authority_rejected", flag: "https://:8443", wantErr: true},
		{name: "allow_all_flag", allowAllFlag: true, allowAllSet: true, wantOrigins: []string{}, wantAllowAll: true},
		{name: "allow_all_env_true", allowAllEnv: "TRUE", wantOrigins: []string{}, wantAllowAll: true},
		{name: "allow_all_env_yes", allowAllEnv: "yes", wantOrigins: []string{}, wantAllowAll: true},
		// "0" is not in the recognized set (1/true/yes) → fail loud, per spec.
		{name: "allow_all_env_zero_rejected", allowAllEnv: "0", wantErr: true},
		// An explicit --allow-all-origins[=false] suppresses the env var, so
		// only an unset flag consults it.
		{name: "explicit_false_suppresses_env", allowAllFlag: false, allowAllSet: true, allowAllEnv: "1",
			wantOrigins: []string{}, wantAllowAll: false},
		{name: "unset_flag_reads_env", allowAllFlag: false, allowAllSet: false, allowAllEnv: "1",
			wantOrigins: []string{}, wantAllowAll: true},
		{name: "disable_localhost_protection", flag: "https://a.example", disableLocalhp: true,
			wantOrigins: []string{"https://a.example"}, wantDisableLHP: true},
		{name: "contradictory_origins_and_allow_all", flag: "https://a.example", allowAllFlag: true, allowAllSet: true,
			wantErr: true, errSubstr: "mutually exclusive"},
		{name: "contradiction_reported_before_bad_origin", flag: "notaurl", allowAllFlag: true, allowAllSet: true,
			wantErr: true, errSubstr: "mutually exclusive"},
		{name: "env_origins_and_env_allow_all", originsEnv: "https://a.example", allowAllEnv: "1", wantErr: true,
			errSubstr: "MCP_COMMANDS_ALLOWED_ORIGINS and MCP_COMMANDS_ALLOW_ALL_ORIGINS are mutually exclusive"},
		{name: "env_origins_and_flag_allow_all_names_sources", originsEnv: "https://a.example", allowAllFlag: true, allowAllSet: true,
			wantErr: true, errSubstr: "MCP_COMMANDS_ALLOWED_ORIGINS and --allow-all-origins are mutually exclusive"},
		{name: "malformed_not_a_url", flag: "notaurl", wantErr: true},
		{name: "malformed_missing_host", flag: "https://", wantErr: true},
		{name: "malformed_scheme", flag: "ftp://x.example", wantErr: true},
		{name: "malformed_userinfo", flag: "https://user@x.example", wantErr: true},
		{name: "malformed_path", flag: "https://x.example/path", wantErr: true},
		{name: "malformed_env_origin", originsEnv: "https://a.example, not-a-url", wantErr: true},
		{name: "allow_all_env_banana", allowAllEnv: "banana", wantErr: true},
		// Config-file tier: flag > env > file.
		{name: "file_only", fileOrigins: &[]string{"https://f.example"},
			wantOrigins: []string{"https://f.example"}},
		// File key presence is an explicit choice: it suppresses the env
		// var (mirrors an explicitly-set flag).
		{name: "file_present_suppresses_env", originsEnv: "https://env.example",
			fileOrigins: &[]string{"https://f.example"},
			wantOrigins: []string{"https://f.example"}},
		{name: "flag_beats_file", flag: "https://flag.example",
			fileOrigins: &[]string{"https://f.example"},
			wantOrigins: []string{"https://flag.example"}},
		// An explicit empty allowed-origins array is a deliberate "no
		// origins" choice: it suppresses the env var (like an explicit
		// --allowed-origins=).
		{name: "explicit_empty_file_suppresses_env", fileOrigins: &[]string{},
			originsEnv: "https://env.example", wantOrigins: []string{}},
		{name: "file_allow_all", fileAllowAll: boolPtr(true), wantAllowAll: true},
		// An explicit false suppresses the env var (like an explicit
		// --allow-all-origins=false).
		{name: "explicit_false_file_suppresses_env", fileAllowAll: boolPtr(false),
			allowAllEnv: "1", wantAllowAll: false},
		// Cross-source mutual exclusion.
		{name: "file_origins_and_flag_allow_all", fileOrigins: &[]string{"https://f.example"},
			allowAllFlag: true, allowAllSet: true, wantErr: true, errSubstr: "mutually exclusive"},
		{name: "flag_origins_and_file_allow_all", flag: "https://f.example",
			fileAllowAll: boolPtr(true), wantErr: true, errSubstr: "mutually exclusive"},
		{name: "file_origins_and_env_allow_all", fileOrigins: &[]string{"https://f.example"},
			allowAllEnv: "1", wantErr: true, errSubstr: "config file server.allowed-origins and MCP_COMMANDS_ALLOW_ALL_ORIGINS are mutually exclusive"},
		{name: "file_origins_and_file_allow_all_names_config", fileOrigins: &[]string{"https://f.example"},
			fileAllowAll: boolPtr(true), wantErr: true,
			errSubstr: "config file server.allowed-origins and config file server.allow-all-origins are mutually exclusive"},
		{name: "malformed_file_origin", fileOrigins: &[]string{"not-a-url"}, wantErr: true},
		// File array elements are exact origins: no CSV splitting or
		// empty-entry filtering (that would change element boundaries and
		// let "" pass instead of failing fast).
		{name: "file_element_with_comma_rejected", fileOrigins: &[]string{"https://a.example,https://b.example"},
			wantErr: true},
		{name: "file_empty_element_rejected", fileOrigins: &[]string{""}, wantErr: true},
		{name: "file_multi_element", fileOrigins: &[]string{"https://a.example", "https://b.example"},
			wantOrigins: []string{"https://a.example", "https://b.example"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(allowedOriginsEnvVar, tt.originsEnv)
			t.Setenv(allowAllOriginsEnvVar, tt.allowAllEnv)

			got, err := resolveCORS(corsSources{
				allowedOrigins:             setting[string, []string]{flag: tt.flag, set: tt.originsSet, file: tt.fileOrigins},
				allowAll:                   setting[bool, bool]{flag: tt.allowAllFlag, set: tt.allowAllSet, file: tt.fileAllowAll},
				disableLocalhostProtection: tt.disableLocalhp,
			})
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (%+v)", got)
				}
				if tt.errSubstr != "" && !strings.Contains(err.Error(), tt.errSubstr) {
					t.Fatalf("error %q does not contain %q", err.Error(), tt.errSubstr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got.origins) != len(tt.wantOrigins) {
				t.Fatalf("origins = %v, want %v", got.origins, tt.wantOrigins)
			}
			for i, want := range tt.wantOrigins {
				if got.origins[i] != want {
					t.Errorf("origin[%d] = %q, want %q", i, got.origins[i], want)
				}
			}
			if got.allowAll != tt.wantAllowAll {
				t.Errorf("allowAll = %v, want %v", got.allowAll, tt.wantAllowAll)
			}
			if got.disableLocalhostProtection != tt.wantDisableLHP {
				t.Errorf("disableLocalhostProtection = %v, want %v", got.disableLocalhostProtection, tt.wantDisableLHP)
			}
			if !tt.wantAllowAll && len(tt.wantOrigins) == 0 && got.enabled() {
				t.Errorf("enabled() = true, want false for empty config")
			}
		})
	}
}

func TestCORSHandlerPreflight(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		requestHdr string // Access-Control-Request-Headers; "-" means omit
		wantACRHdr string
	}{
		{name: "echoes_requested_headers", requestHdr: "content-type, authorization", wantACRHdr: "content-type, authorization"},
		{name: "omits_when_not_requested", requestHdr: "-", wantACRHdr: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := corsConfig{origins: []string{"https://app.example.com"}}
			reached := false
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached = true
				w.WriteHeader(http.StatusTeapot)
			})

			req := httptest.NewRequest(http.MethodOptions, "/", nil)
			req.Header.Set("Origin", "https://app.example.com")
			if tt.requestHdr != "-" {
				req.Header.Set("Access-Control-Request-Headers", tt.requestHdr)
			}
			rec := httptest.NewRecorder()

			newCORSHandler(next, testDiscardLogger, cfg).ServeHTTP(rec, req)

			if rec.Code != http.StatusNoContent {
				t.Errorf("status = %d, want 204", rec.Code)
			}
			if reached {
				t.Error("preflight was forwarded to next")
			}
			if rec.Body.Len() != 0 {
				t.Errorf("body = %q, want empty", rec.Body.String())
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
				t.Errorf("Access-Control-Allow-Origin = %q, want echoed origin", got)
			}
			if got := rec.Header().Get("Access-Control-Allow-Methods"); got != http.MethodPost+", "+http.MethodOptions {
				t.Errorf("Access-Control-Allow-Methods = %q, want %q", got, http.MethodPost+", "+http.MethodOptions)
			}
			if got := rec.Header().Get("Access-Control-Max-Age"); got != "900" {
				t.Errorf("Access-Control-Max-Age = %q, want 900", got)
			}
			if !strings.Contains(rec.Header().Get("Vary"), "Origin") {
				t.Errorf("Vary = %q, want to include Origin", rec.Header().Get("Vary"))
			}
			if got := rec.Header().Get("Access-Control-Allow-Headers"); got != tt.wantACRHdr {
				t.Errorf("Access-Control-Allow-Headers = %q, want %q", got, tt.wantACRHdr)
			}
		})
	}
}

func TestCanonicalOrigin(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want string
	}{
		{in: "http://blackberry", want: "http://blackberry"},
		{in: "http://blackberry:80", want: "http://blackberry"},
		{in: "http://blackberry:8080", want: "http://blackberry:8080"},
		{in: "https://blackberry", want: "https://blackberry"},
		{in: "https://blackberry:443", want: "https://blackberry"},
		{in: "https://blackberry:8443", want: "https://blackberry:8443"},
		// Host case is normalized; browsers lowercase the host in Origin.
		{in: "https://BlackBerry.Example:443", want: "https://blackberry.example"},
		{in: "https://BlackBerry.Example:8443", want: "https://blackberry.example:8443"},
		{in: "http://BlackBerry:80", want: "http://blackberry"},
		// A leading-zero port is not the default: it is kept verbatim and
		// matches nothing a browser can send (fails closed; documented).
		{in: "http://x.example:080", want: "http://x.example:080"},
		// IPv6 literals keep their brackets; dropping them would make distinct
		// hosts collide (both canonicalizations would read as one).
		{in: "http://[2001:db8::1]", want: "http://[2001:db8::1]"},
		{in: "http://[2001:db8::1]:80", want: "http://[2001:db8::1]"},
		{in: "http://[2001:db8::1]:8080", want: "http://[2001:db8::1]:8080"},
		{in: "http://[2001:db8::1:8080]", want: "http://[2001:db8::1:8080]"},
		{in: "http://[2001:DB8::1]:8080", want: "http://[2001:db8::1]:8080"},
		// Non-http(s) and unparseable origins canonicalize to "" (never match).
		{in: "ftp://x.example", want: ""},
		{in: "notaurl", want: ""},
		{in: "https://", want: ""},
		// Non-origin-shaped URLs are protocol violations (a browser only sends a
		// serialized origin or "null"): fail closed, never drop the components.
		{in: "https://allowed.example/path", want: ""},
		{in: "https://allowed.example/", want: ""},
		{in: "https://allowed.example?x=1", want: ""},
		{in: "https://allowed.example#frag", want: ""},
		{in: "https://user@allowed.example", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			if got := canonicalOrigin(tt.in); got != tt.want {
				t.Errorf("canonicalOrigin(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestCORSHandlerNonPreflight(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		cfg         corsConfig
		origin      string // "-" means omit the header
		wantAllowed bool   // CORS headers present?
		wantReached bool
	}{
		{name: "no_origin_passthrough", cfg: corsConfig{origins: []string{"https://app.example.com"}}, origin: "-",
			wantAllowed: false, wantReached: true},
		{name: "disallowed_origin_passthrough", cfg: corsConfig{origins: []string{"https://app.example.com"}}, origin: "https://evil.example",
			wantAllowed: false, wantReached: true},
		{name: "allowed_origin", cfg: corsConfig{origins: []string{"https://app.example.com"}}, origin: "https://app.example.com",
			wantAllowed: true, wantReached: true},
		{name: "allow_all", cfg: corsConfig{allowAll: true}, origin: "https://any.example",
			wantAllowed: true, wantReached: true},
		// Default-port normalization: the browser omits the default port in the
		// Origin header, so a :80 entry must match a bare http origin — and
		// vice versa. The echoed header is always the request's raw value.
		{name: "config_80_matches_bare_http", cfg: corsConfig{origins: []string{"http://blackberry:80"}}, origin: "http://blackberry",
			wantAllowed: true, wantReached: true},
		{name: "config_bare_matches_80", cfg: corsConfig{origins: []string{"http://blackberry"}}, origin: "http://blackberry:80",
			wantAllowed: true, wantReached: true},
		{name: "config_443_matches_bare_https", cfg: corsConfig{origins: []string{"https://blackberry:443"}}, origin: "https://blackberry",
			wantAllowed: true, wantReached: true},
		// A non-default port in the config must not match a bare origin.
		{name: "config_8080_no_match_bare", cfg: corsConfig{origins: []string{"http://blackberry:8080"}}, origin: "http://blackberry",
			wantAllowed: false, wantReached: true},
		// Real-world non-match inputs: sandboxed/null origins and garbage
		// headers canonicalize to "" and never match.
		{name: "null_origin_no_match", cfg: corsConfig{origins: []string{"https://blackberry"}}, origin: "null",
			wantAllowed: false, wantReached: true},
		{name: "garbage_origin_no_match", cfg: corsConfig{origins: []string{"https://blackberry"}}, origin: "notaurl",
			wantAllowed: false, wantReached: true},
		// Protocol-violating Origin (carries a path): must fail closed, not
		// collapse into the allowlisted host.
		{name: "origin_with_path_no_match", cfg: corsConfig{origins: []string{"https://allowed.example"}}, origin: "https://allowed.example/path",
			wantAllowed: false, wantReached: true},
		// Host case is normalized on both sides.
		{name: "uppercase_request_host_matches", cfg: corsConfig{origins: []string{"https://blackberry"}}, origin: "https://BLACKBERRY",
			wantAllowed: true, wantReached: true},
		// IPv6 regression: distinct hosts must not collide via bracket loss.
		{name: "ipv6_distinct_host_no_match", cfg: corsConfig{origins: []string{"http://[2001:db8::1]:8080"}}, origin: "http://[2001:db8::1:8080]",
			wantAllowed: false, wantReached: true},
		{name: "ipv6_same_host_80_matches_bare", cfg: corsConfig{origins: []string{"http://[2001:db8::1]:80"}}, origin: "http://[2001:db8::1]",
			wantAllowed: true, wantReached: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reached := false
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached = true
				w.WriteHeader(http.StatusOK)
			})

			req := httptest.NewRequest(http.MethodPost, "/", nil)
			if tt.origin != "-" {
				req.Header.Set("Origin", tt.origin)
			}
			rec := httptest.NewRecorder()

			newCORSHandler(next, testDiscardLogger, tt.cfg).ServeHTTP(rec, req)

			if reached != tt.wantReached {
				t.Fatalf("downstream reached = %v, want %v", reached, tt.wantReached)
			}
			if rec.Code != http.StatusOK {
				t.Errorf("status = %d, want 200 (unchanged)", rec.Code)
			}
			acAO := rec.Header().Get("Access-Control-Allow-Origin")
			if tt.wantAllowed {
				if acAO != tt.origin {
					t.Errorf("Access-Control-Allow-Origin = %q, want %q", acAO, tt.origin)
				}
				if !strings.Contains(rec.Header().Get("Vary"), "Origin") {
					t.Errorf("Vary = %q, want to include Origin", rec.Header().Get("Vary"))
				}
				if got := rec.Header().Get("Access-Control-Expose-Headers"); got != "Mcp-Session-Id, Last-Event-ID" {
					t.Errorf("Access-Control-Expose-Headers = %q, want %q", got, "Mcp-Session-Id, Last-Event-ID")
				}
			} else if acAO != "" {
				t.Errorf("Access-Control-Allow-Origin = %q, want absent", acAO)
			}
		})
	}
}

func TestBuildHTTPHandlerPreflightUnauthenticated(t *testing.T) {
	t.Parallel()
	server := newTestMCPServer(t)
	cors := corsConfig{origins: []string{"https://app.example.com"}}
	httpServer := httptest.NewServer(buildHTTPHandler(server, testDiscardLogger, "s3cret", cors))
	defer httpServer.Close()

	req, err := http.NewRequest(http.MethodOptions, httpServer.URL+"/", nil)
	if err != nil {
		t.Fatalf("failed to build request: %v", err)
	}
	req.Header.Set("Origin", "https://app.example.com")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204 (not 401)", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Errorf("Access-Control-Allow-Origin = %q, want echoed origin", got)
	}
}

func TestBuildHTTPHandler401CarriesCORS(t *testing.T) {
	t.Parallel()
	server := newTestMCPServer(t)
	cors := corsConfig{origins: []string{"https://app.example.com"}}
	httpServer := httptest.NewServer(buildHTTPHandler(server, testDiscardLogger, "s3cret", cors))
	defer httpServer.Close()

	req, err := http.NewRequest(http.MethodPost, httpServer.URL+"/", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("failed to build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer wrong")
	req.Header.Set("Origin", "https://app.example.com")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST failed: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Errorf("401 Access-Control-Allow-Origin = %q, want echoed origin", got)
	}
	if got := resp.Header.Get("Access-Control-Expose-Headers"); got != "Mcp-Session-Id, Last-Event-ID" {
		t.Errorf("401 Access-Control-Expose-Headers = %q, want %q", got, "Mcp-Session-Id, Last-Event-ID")
	}
}

// TestCORSHandlerPreflightDisallowedOrigin: a preflight OPTIONS from an
// origin NOT on the allowlist must be forwarded to the next handler (no 204
// short-circuit, no echoed CORS headers) — the browser then blocks the read.
func TestCORSHandlerPreflightDisallowedOrigin(t *testing.T) {
	t.Parallel()
	cfg := corsConfig{origins: []string{"https://app.example.com"}}
	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusTeapot)
	})

	req := httptest.NewRequest(http.MethodOptions, "/", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()

	newCORSHandler(next, testDiscardLogger, cfg).ServeHTTP(rec, req)

	if !reached {
		t.Error("preflight from a disallowed origin must be forwarded to next, not answered by the CORS layer")
	}
	if acAO := rec.Header().Get("Access-Control-Allow-Origin"); acAO != "" {
		t.Errorf("Access-Control-Allow-Origin = %q, want absent for a disallowed origin", acAO)
	}
	if rec.Code != http.StatusTeapot {
		t.Errorf("status = %d, want 418 (unchanged by the CORS layer)", rec.Code)
	}
}

// TestBuildHTTPHandlerMethodAllowlist: the streamable HTTP transport answers
// GET (SSE) and all other non-POST methods (including DELETE) with 405 (the
// README's documented behavior). The SDK validates the Accept header before
// the method, so a stream Accept header is set.
func TestBuildHTTPHandlerMethodAllowlist(t *testing.T) {
	t.Parallel()
	server := newTestMCPServer(t)
	httpServer := httptest.NewServer(buildHTTPHandler(server, testDiscardLogger, "", corsConfig{}))
	defer httpServer.Close()

	do := func(method string) (int, string) {
		req, err := http.NewRequest(method, httpServer.URL+"/", nil)
		if err != nil {
			t.Fatalf("failed to build %s request: %v", method, err)
		}
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s request failed: %v", method, err)
		}
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Allow")
	}

	// go-sdk v1.8.0 checks the method allowlist before the session
	// precondition, so a DELETE without a session ID gets the 405 like the
	// other non-POST methods (v1.6.1 answered it with 400).
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		status, allow := do(method)
		if status != http.StatusMethodNotAllowed {
			t.Errorf("%s: status = %d, want 405", method, status)
		}
		if allow != "POST" {
			t.Errorf("%s: Allow = %q, want POST", method, allow)
		}
	}
}

func TestBuildHTTPHandlerInitializeCORS(t *testing.T) {
	t.Parallel()
	server := newTestMCPServer(t)
	cors := corsConfig{origins: []string{"https://app.example.com"}}
	httpServer := httptest.NewServer(buildHTTPHandler(server, testDiscardLogger, "s3cret", cors))
	defer httpServer.Close()

	resp := doInitialize(t, httpServer.URL, "Bearer s3cret", "https://app.example.com")
	if resp.StatusCode == http.StatusUnauthorized {
		t.Fatalf("authenticated request: status = %d, want non-401", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Errorf("Access-Control-Allow-Origin = %q, want echoed origin", got)
	}
	sessionID := resp.Header.Get("Mcp-Session-Id")
	resp.Body.Close()

	// Always stateless: a stored/re-sent session ID must keep working
	// (the SDK ignores it) — even if it is a made-up value.
	req, err := http.NewRequest(http.MethodPost, httpServer.URL+"/", strings.NewReader(
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
	if err != nil {
		t.Fatalf("failed to build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer s3cret")
	req.Header.Set("Origin", "https://app.example.com")
	if sessionID == "" {
		sessionID = "some-stale-id"
	}
	req.Header.Set("Mcp-Session-Id", sessionID)

	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("tools/list failed: %v", err)
	}
	defer resp2.Body.Close()
	_, _ = io.Copy(io.Discard, resp2.Body)
	if resp2.StatusCode == http.StatusUnauthorized || resp2.StatusCode == http.StatusNotFound {
		t.Errorf("request with session ID %q: status = %d, want served (stateless ignores session IDs)", sessionID, resp2.StatusCode)
	}
	if got := resp2.Header.Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Errorf("Access-Control-Allow-Origin = %q, want echoed origin", got)
	}
}

func TestBuildHTTPHandlerCORSDisabled(t *testing.T) {
	t.Parallel()
	server := newTestMCPServer(t)
	httpServer := httptest.NewServer(buildHTTPHandler(server, testDiscardLogger, "", corsConfig{}))
	defer httpServer.Close()

	resp := doInitialize(t, httpServer.URL, "", "")
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode == http.StatusUnauthorized {
		t.Fatalf("unauthenticated server: status = %d, want non-401", resp.StatusCode)
	}
	headers := resp.Header
	if got := headers.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("Access-Control-Allow-Origin = %q, want absent (CORS disabled)", got)
	}
	if got := headers.Get("Access-Control-Expose-Headers"); got != "" {
		t.Errorf("Access-Control-Expose-Headers = %q, want absent (CORS disabled)", got)
	}
	if got := headers.Get("Vary"); got != "" {
		t.Errorf("Vary = %q, want absent (CORS disabled)", got)
	}
}

// stallingBody serves one byte, then blocks until Close. It simulates a
// client that starts a POST and then dribbles nothing.
type stallingBody struct {
	once     sync.Once
	released chan struct{}
	done     bool
}

func (s *stallingBody) Read(p []byte) (int, error) {
	if !s.done {
		s.done = true
		if len(p) == 0 {
			return 0, nil
		}
		p[0] = '{' // partial JSON; the rest never arrives
		return 1, nil
	}
	<-s.released // the deadline must fire before the test releases
	return 0, io.EOF
}

func (s *stallingBody) Close() error {
	s.once.Do(func() { close(s.released) })
	return nil
}

// TestHTTPBodyReadDeadline: a stalled partial POST must be cut off by the
// total body-read deadline, not pin the handler. Deliberately not
// t.Parallel: it mutates the httpBodyReadTimeout package var.
func TestHTTPBodyReadDeadline(t *testing.T) {
	old := httpBodyReadTimeout
	httpBodyReadTimeout = 300 * time.Millisecond
	t.Cleanup(func() { httpBodyReadTimeout = old })

	server := newTestMCPServer(t)
	httpServer := httptest.NewServer(buildHTTPHandler(server, testDiscardLogger, "", corsConfig{}))
	defer httpServer.Close()

	body := &stallingBody{released: make(chan struct{})}
	req, err := http.NewRequest(http.MethodPost, httpServer.URL+"/mcp", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)

	if elapsed > 10*time.Second {
		t.Errorf("stalled body took %v, want bounded by ~%v (the deadline must release the handler)", elapsed, old)
	}
	if resp.StatusCode == http.StatusOK {
		t.Errorf("status = %d, want an error for the timed-out body", resp.StatusCode)
	}
}

func TestHTTPSecurityPolicy(t *testing.T) {
	t.Parallel()
	const strongKey = "0123456789abcdef" // exactly minAPIKeyBytes
	tests := []struct {
		name         string
		host         string
		apiKey       string
		acceptsRisk  bool
		allowAll     bool
		tls          bool
		wantErr      bool
		wantErrHas   []string // substrings expected in the error (default: escape hatch + host)
		wantWarnings []string // substrings each expected in the joined warnings
	}{
		{name: "loopback no auth", host: "127.0.0.1"},
		{name: "loopback 127 range", host: "127.0.0.2"},
		{name: "loopback v6", host: "::1"},
		{name: "loopback localhost", host: "localhost"},
		{name: "remote with key cleartext", host: "0.0.0.0", apiKey: strongKey, wantWarnings: []string{"cleartext"}},
		// The remote-bind case: no key, no escape hatch → refuse.
		{name: "remote no auth refuses", host: "0.0.0.0", wantErr: true},
		{name: "lan ip no auth refuses", host: "192.168.1.10", wantErr: true},
		{name: "private ip no auth refuses", host: "10.0.0.5", wantErr: true},
		// Unparseable host → treated as non-loopback (conservative).
		{name: "unparseable host refuses", host: "not-an-ip", wantErr: true},
		// Escape hatch: starts, but loudly.
		{name: "remote no auth escape hatch", host: "0.0.0.0", acceptsRisk: true, wantWarnings: []string{"UNAUTHENTICATED"}},
		// M6: --allow-all-origins with no token — any web page can invoke
		// tools and read their output.
		{name: "loopback allow-all no auth", host: "127.0.0.1", allowAll: true, wantWarnings: []string{"--allow-all-origins"}},
		{name: "remote allow-all escape no tls", host: "0.0.0.0", acceptsRisk: true, allowAll: true, wantWarnings: []string{"UNAUTHENTICATED", "--allow-all-origins"}},
		// Allow-all WITH a token is defensible: the preflight bypass does not
		// bypass the auth on the real call.
		{name: "loopback allow-all with key", host: "127.0.0.1", apiKey: strongKey, allowAll: true},
		// M6: authenticated remote bind without TLS — cleartext credential.
		{name: "remote key with tls", host: "0.0.0.0", apiKey: strongKey, tls: true},
		// #47: a short token is guessable online. Refused on a remote bind
		// (even with TLS or --insecure-no-auth), only warned on loopback.
		{name: "remote short key refuses", host: "0.0.0.0", apiKey: "s3cret", tls: true, wantErr: true, wantErrHas: []string{"6-byte", "16 bytes", "0.0.0.0"}},
		{name: "remote short key escape hatch still refuses", host: "0.0.0.0", apiKey: "s3cret", tls: true, acceptsRisk: true, wantErr: true, wantErrHas: []string{"6-byte"}},
		{name: "remote one byte short refuses", host: "0.0.0.0", apiKey: strongKey[1:], tls: true, wantErr: true, wantErrHas: []string{"15-byte"}},
		{name: "loopback short key warns", host: "127.0.0.1", apiKey: "s3cret", wantWarnings: []string{"only 6 bytes"}},
		{name: "localhost short key warns", host: "localhost", apiKey: "k", wantWarnings: []string{"only 1 bytes"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			warnings, err := checkHTTPSecurityPolicy(tt.host, tt.apiKey, corsConfig{allowAll: tt.allowAll}, tt.tls, tt.acceptsRisk)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tt.wantErr)
			}
			if tt.wantErr {
				wantErrHas := tt.wantErrHas
				if wantErrHas == nil {
					wantErrHas = []string{"--insecure-no-auth", tt.host}
				}
				for _, want := range wantErrHas {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q should contain %q", err, want)
					}
				}
				return
			}
			joined := strings.Join(warnings, "\n")
			for _, want := range tt.wantWarnings {
				if !strings.Contains(joined, want) {
					t.Fatalf("warnings = %q, want them to contain %q", joined, want)
				}
			}
			if len(tt.wantWarnings) == 0 && len(warnings) != 0 {
				t.Fatalf("warnings = %q, want none", joined)
			}
		})
	}
}

func TestAPIKeySourceString(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		src  apiKeySource
		want string
	}{
		{name: "none", src: apiKeySourceNone, want: "none"},
		{name: "flag", src: apiKeySourceFlag, want: "flag"},
		{name: "file", src: apiKeySourceFile, want: "file"},
		{name: "env", src: apiKeySourceEnv, want: "env"},
		{name: "config", src: apiKeySourceConfig, want: "config file"},
		// Unknown values fail closed to "none", never to a source name.
		{name: "unknown", src: apiKeySource(99), want: "none"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.src.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCORSConfigSummary(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  corsConfig
		want string
	}{
		{name: "allow_all", cfg: corsConfig{allowAll: true}, want: "CORS: any origin — dev mode"},
		{name: "single_origin", cfg: corsConfig{origins: []string{"https://a.example"}}, want: "CORS: 1 origin(s)"},
		{name: "multiple_origins", cfg: corsConfig{origins: []string{"https://a.example", "https://b.example"}}, want: "CORS: 2 origin(s)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.summary(); got != tt.want {
				t.Errorf("summary() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestCORSHandlerPreflightLogging pins N7 (allowed preflight → DEBUG with
// origin, requestHeaders, maxAge) and N8 (rejected preflight origin → WARN
// with the reason; no record for origin-less requests).
func TestCORSHandlerPreflightLogging(t *testing.T) {
	t.Parallel()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("next"))
	})
	var logBuf bytes.Buffer
	log := slog.New(newLogHandler(&logBuf, levelTrace))
	h := newCORSHandler(next, log, corsConfig{origins: []string{"https://app.example"}})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	do := func(t *testing.T, headers map[string]string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodOptions, srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp
	}

	t.Run("allowed", func(t *testing.T) {
		resp := do(t, map[string]string{
			"Origin":                         "https://app.example",
			"Access-Control-Request-Method":  http.MethodPost,
			"Access-Control-Request-Headers": "x-api-key",
		})
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", resp.StatusCode)
		}
		out := logBuf.String()
		for _, want := range []string{"CORS preflight allowed", "origin=https://app.example", `requestHeaders=x-api-key`, "maxAge=900"} {
			if !strings.Contains(out, want) {
				t.Errorf("log = %q, want it to contain %s", out, want)
			}
		}
	})

	logBuf.Reset()
	t.Run("rejected-not-in-allowlist", func(t *testing.T) {
		resp := do(t, map[string]string{
			"Origin":                        "https://evil.example",
			"Access-Control-Request-Method": http.MethodPost,
		})
		// Rejected preflight falls through to next: no CORS headers.
		if resp.StatusCode != 200 {
			t.Fatalf("status = %d, want 200 (fell through to next)", resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("Allow-Origin = %q, want empty", got)
		}
		out := logBuf.String()
		if !strings.Contains(out, "CORS preflight rejected") || !strings.Contains(out, `origin=https://evil.example`) || !strings.Contains(out, "reason=not-in-allowlist") {
			t.Errorf("log = %q, want a rejection WARN with origin and reason", out)
		}
	})

	logBuf.Reset()
	t.Run("rejected-non-canonical", func(t *testing.T) {
		do(t, map[string]string{
			"Origin":                        "null",
			"Access-Control-Request-Method": http.MethodPost,
		})
		out := logBuf.String()
		if !strings.Contains(out, "CORS preflight rejected") || !strings.Contains(out, `origin=null`) || !strings.Contains(out, "reason=non-canonical") {
			t.Errorf("log = %q, want a non-canonical rejection WARN", out)
		}
	})

	logBuf.Reset()
	t.Run("no-origin-no-record", func(t *testing.T) {
		do(t, map[string]string{"Access-Control-Request-Method": http.MethodPost})
		if got := logBuf.String(); got != "" {
			t.Errorf("log = %q, want nothing for an origin-less preflight", got)
		}
	})
}

// TestOriginSetPanicsOnUnvalidatedOrigin: resolveCORS validates every origin,
// so an invalid one reaching the handler is a bug — it must fail loudly, not
// silently shrink the allowlist.
func TestOriginSetPanicsOnUnvalidatedOrigin(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "not-an-origin") {
			t.Errorf("originSet must panic naming the origin, got %v", r)
		}
	}()
	corsConfig{origins: []string{"https://ok.example", "not-an-origin"}}.originSet()
}

// fakeClock is a manually advanced clock for authFailureLogger tests.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func TestAuthFailureLoggerRecordShapeAndCap(t *testing.T) {
	t.Parallel()
	var logBuf bytes.Buffer
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	failures := newAuthFailureLogger(slog.New(newLogHandler(&logBuf, slog.LevelInfo)))
	failures.now = clock.now

	const secret = "the-correct-token-value"
	handler := newBearerAuthHandler(http.NotFoundHandler(), secret, failures)
	attempt := func(presented, ua string) {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		req.RemoteAddr = "203.0.113.7:51234"
		req.Header.Set("Authorization", "Bearer "+presented)
		req.Header.Set("User-Agent", ua)
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}

	longUA := strings.Repeat("A", 4096)
	attempt("guess-0001", longUA)
	for i := 0; i < 5; i++ { // inside the interval: counted, not logged
		clock.t = clock.t.Add(100 * time.Millisecond)
		attempt("guess-burst", "burst")
	}
	clock.t = clock.t.Add(authFailureLogInterval)
	attempt("guess-0002", "curl/8.0")

	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d records, want 2 (burst capped):\n%s", len(lines), logBuf.String())
	}
	first, second := lines[0], lines[1]
	for _, want := range []string{"WARN@", "HTTP auth failed", "remoteAddr=203.0.113.7:51234", "reason=mismatch"} {
		if !strings.Contains(first, want) {
			t.Errorf("first record %q missing %q", first, want)
		}
	}
	if strings.Contains(first, "suppressed=") {
		t.Errorf("first record must not carry suppressed: %q", first)
	}
	if strings.Contains(first, strings.Repeat("A", maxUserAgentLogBytes+1)) || !strings.Contains(first, "userAgent="+strings.Repeat("A", maxUserAgentLogBytes)+"\u2026") {
		t.Errorf("userAgent not bounded to %d bytes with marker: %q", maxUserAgentLogBytes, first)
	}
	if !strings.Contains(second, "suppressed=5") || !strings.Contains(second, "userAgent=curl/8.0") {
		t.Errorf("second record %q, want suppressed=5 and userAgent=curl/8.0", second)
	}
	for _, leaked := range []string{"guess-", secret} {
		if strings.Contains(logBuf.String(), leaked) {
			t.Errorf("log contains token material %q:\n%s", leaked, logBuf.String())
		}
	}
}

func TestBuildHTTPHandlerLogsFailedAuth(t *testing.T) {
	t.Parallel()
	var logBuf syncBuffer
	server := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, nil)
	httpServer := httptest.NewServer(buildHTTPHandler(server, slog.New(newLogHandler(&logBuf, slog.LevelInfo)), "0123456789abcdef", corsConfig{}))
	defer httpServer.Close()

	resp, err := http.Post(httpServer.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
	if got := logBuf.String(); !strings.Contains(got, "HTTP auth failed") || !strings.Contains(got, "reason=missing") {
		t.Errorf("log = %q, want a failed-auth record", got)
	}
}

// syncBuffer is a bytes.Buffer safe for a server goroutine writing while the
// test reads.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
