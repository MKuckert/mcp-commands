package main

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxHTTPBodyBytes      = 10 << 20 // 10 MiB request-body cap
	httpReadHeaderTimeout = 5 * time.Second
	httpIdleTimeout       = 2 * time.Minute
)

// httpBodyReadTimeout bounds the total time a request body may take to
// arrive. It is a var (not const) so tests can shorten it. A *total*
// deadline is the right bound: a per-read deadline would not stop a client
// that dribbles a few bytes per read.
var httpBodyReadTimeout = 30 * time.Second

var errBodyReadTimeout = errors.New("request body read timed out")

const apiKeyEnvVar = "MCP_COMMANDS_API_KEY"

// maxAPIKeyFileBytes bounds --api-key-file reads: a token is a short
// secret, so anything larger is a misconfiguration (wrong file) and must
// fail loudly instead of being slurped into memory.
const maxAPIKeyFileBytes = 8 << 10 // 8 KiB

const (
	allowedOriginsEnvVar  = "MCP_COMMANDS_ALLOWED_ORIGINS"
	allowAllOriginsEnvVar = "MCP_COMMANDS_ALLOW_ALL_ORIGINS"
)

// apiKeySource identifies where the configured token came from.
type apiKeySource int

const (
	apiKeySourceNone apiKeySource = iota
	apiKeySourceFlag
	apiKeySourceFile
	apiKeySourceEnv
	apiKeySourceConfig
)

func (s apiKeySource) String() string {
	switch s {
	case apiKeySourceFlag:
		return "flag"
	case apiKeySourceFile:
		return "file"
	case apiKeySourceEnv:
		return "env"
	case apiKeySourceConfig:
		return "config file"
	default:
		return "none"
	}
}

// resolvedAPIKey is the HTTP auth token together with its source
// (--api-key > --api-key-file > MCP_COMMANDS_API_KEY > config file). The
// zero value is "no token configured" (unauthenticated).
type resolvedAPIKey struct {
	Token  string
	Source apiKeySource
}

// resolveAPIKey resolves the HTTP auth token across all sources, returning
// an error when an explicitly-named key file (flag or config) is unreadable.
// File content is TrimSpace'd so hand-written files with a trailing newline
// work. config is the file's server section (nil = no --config / no server
// object); its api-key and api-key-file keys are the lowest-precedence tier.
func resolveAPIKey(flagValue, fileValue string, config *fileServerConfig) (resolvedAPIKey, error) {
	if flagValue != "" {
		return resolvedAPIKey{Token: flagValue, Source: apiKeySourceFlag}, nil
	}
	if fileValue != "" {
		return readAPIKeyFile(fileValue, "--api-key-file", "remove the flag to fall back to "+apiKeyEnvVar)
	}
	if envToken := os.Getenv(apiKeyEnvVar); envToken != "" {
		return resolvedAPIKey{Token: envToken, Source: apiKeySourceEnv}, nil
	}
	if config != nil {
		if config.APIKey != nil {
			return resolvedAPIKey{Token: *config.APIKey, Source: apiKeySourceConfig}, nil
		}
		if config.APIKeyFile != nil {
			// The token file itself is the source of the value, but the
			// *setting* (which file to read) came from the config file.
			// The env var was already checked above, so removing the key
			// yields an unauthenticated server, not an env fallback.
			rk, err := readAPIKeyFile(*config.APIKeyFile, "config file server.api-key-file", "remove the key from the config file to run unauthenticated, or set "+apiKeyEnvVar)
			if err == nil {
				rk.Source = apiKeySourceConfig
			}
			return rk, err
		}
	}
	return resolvedAPIKey{}, nil
}

// readAPIKeyFile reads a token file with the shared size cap and empty-file
// check. label names the source in error text (--api-key-file or config file
// server.api-key-file); emptyHint is the parenthetical in the empty-file
// error, which differs per tier because the fallback after removal differs.
func readAPIKeyFile(path, label, emptyHint string) (resolvedAPIKey, error) {
	f, err := os.Open(path)
	if err != nil {
		return resolvedAPIKey{}, fmt.Errorf("cannot read %s: %w", label, err)
	}
	defer f.Close()
	// Bound the *read* itself (cap + 1 so an over-size file is detectable)
	// so a misconfigured path — a multi-GB file, a symlink to /dev/zero —
	// cannot be slurped into memory and OOM the process at startup.
	data, err := io.ReadAll(io.LimitReader(f, maxAPIKeyFileBytes+1))
	if err != nil {
		return resolvedAPIKey{}, fmt.Errorf("cannot read %s: %w", label, err)
	}
	if len(data) > maxAPIKeyFileBytes {
		return resolvedAPIKey{}, fmt.Errorf("%s %s exceeds the %d-byte maximum (wrong file?)", label, path, maxAPIKeyFileBytes)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return resolvedAPIKey{}, fmt.Errorf("%s %s is empty; a token file must contain a non-empty token (%s)", label, path, emptyHint)
	}
	return resolvedAPIKey{Token: token, Source: apiKeySourceFile}, nil
}

// minAPIKeyBytes is the shortest accepted bearer token: 16 bytes, i.e. 128
// bits for a random token. The server does not rate-limit guesses (that is
// the reverse proxy's job), so the token's own entropy is the defence.
const minAPIKeyBytes = 16

// isLoopbackHost reports whether host binds only to the local machine: the
// 127.0.0.0/8 range, ::1, and the name "localhost". Anything else —
// including unparseable values and non-IP hostnames — is treated as
// non-loopback, the conservative choice: a hostname that resolves outside
// loopback binds externally.
func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		return v4[0] == 127
	}
	return ip.Equal(net.ParseIP("::1"))
}

// checkHTTPSecurityPolicy validates the startup posture of an HTTP bind:
// the bind host, the auth token, the CORS mode, and TLS. It returns an
// error when the server would start unauthenticated on a non-loopback host
// without the explicit --insecure-no-auth escape hatch (an unguarded remote
// command-execution endpoint), plus a list of warnings for postures that
// start but are dangerous:
//
//   - unauthenticated non-loopback bind (authorized via --insecure-no-auth)
//   - --allow-all-origins with no bearer token: the preflight bypass plus
//     the echoed origin let any web page invoke tools and read their output
//   - authenticated non-loopback bind without TLS: a reusable bearer
//     credential and every body transit in cleartext
//   - a token shorter than minAPIKeyBytes on a loopback bind (on a
//     non-loopback bind it is an error: the token is guessable online)
//
// Warnings are advisory only by design: every posture it names is an
// explicit operator choice, so the server starts and tells the operator
// loudly what they chose. There is deliberately no additional flag.
func checkHTTPSecurityPolicy(host, apiKey string, cors corsConfig, tlsEnabled, acceptsRisk bool) (warnings []string, err error) {
	if apiKey == "" && !isLoopbackHost(host) {
		if !acceptsRisk {
			return nil, fmt.Errorf("refusing to start unauthenticated HTTP server on non-loopback host %q: set --api-key, %s, or server.api-key in the config file, or pass --insecure-no-auth explicitly to accept the risk", host, apiKeyEnvVar)
		}
		warnings = append(warnings, fmt.Sprintf("UNAUTHENTICATED HTTP server bound to %q — anyone who can reach it can execute scripts as the server user (authorized via --insecure-no-auth)", host))
	}
	if apiKey != "" && len(apiKey) < minAPIKeyBytes {
		if !isLoopbackHost(host) {
			return nil, fmt.Errorf("refusing to start HTTP server on non-loopback host %q with a %d-byte API token: use at least %d bytes (e.g. the output of `openssl rand -hex 32`)", host, len(apiKey), minAPIKeyBytes)
		}
		warnings = append(warnings, fmt.Sprintf("API token is only %d bytes — use at least %d (e.g. the output of `openssl rand -hex 32`); a short token is refused on a non-loopback host", len(apiKey), minAPIKeyBytes))
	}
	if cors.allowAll && apiKey == "" {
		warnings = append(warnings, "--allow-all-origins with no bearer token (set --api-key, "+apiKeyEnvVar+", or server.api-key in the config file) — any web page opened in a browser can invoke tools against this server and read their output")
	}
	if apiKey != "" && !isLoopbackHost(host) && !tlsEnabled {
		warnings = append(warnings, fmt.Sprintf("authenticated HTTP server on non-loopback host %q without TLS — the bearer token and every request/response body transit in cleartext; put a TLS-terminating proxy in front or pass --tls-cert/--tls-key", host))
	}
	return warnings, nil
}

// corsConfig holds the resolved CORS and streamable-HTTP mode options for the
// HTTP transport.
type corsConfig struct {
	origins                    []string // exact origin allowlist
	allowAll                   bool     // echo any Origin (dev)
	disableLocalhostProtection bool     // StreamableHTTPOptions.DisableLocalhostProtection
}

// enabled reports whether any CORS behavior is requested.
func (c corsConfig) enabled() bool { return len(c.origins) > 0 || c.allowAll }

// canonicalOrigin returns the origin in the exact form a browser sends in
// the Origin header — the HTML spec's serialized origin: scheme://host[:port]
// with a lowercased host and the port omitted when it is the scheme's
// default (80 for http, 443 for https). Both the configured allowlist and
// the per-request Origin header are compared in this form, so an operator
// who lists "http://host:80" matches the "http://host" the page actually
// sends, and vice versa. It returns "" for unparseable, non-http(s), hostless,
// or non-origin-shaped origins (anything with userinfo, path, query, or fragment
// — a serialized origin can carry none of those), which callers treat as a
// non-match. Such values are protocol violations (a browser only sends a
// serialized origin or "null"); rejecting them fails closed.
func canonicalOrigin(origin string) string {
	u, err := parseOrigin(origin)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname()) // browsers lowercase the host; Go does not
	if strings.Contains(host, ":") {
		// IPv6 literals keep their brackets: the bracketed form is part of the
		// serialized origin, and dropping them makes distinct hosts collide
		// (http://[2001:db8::1]:8080 vs http://[2001:db8::1:8080]).
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		if (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
			return u.Scheme + "://" + host
		}
		return u.Scheme + "://" + host + ":" + port
	}
	return u.Scheme + "://" + host
}

// originSet returns the allowlist as a canonicalized map for membership
// checks (see canonicalOrigin). Every entry was validated by resolveCORS, so
// one that does not canonicalize is a programming error: panic rather than
// silently serve a narrower allowlist than configured.
func (c corsConfig) originSet() map[string]bool {
	set := make(map[string]bool, len(c.origins))
	for _, origin := range c.origins {
		canon := canonicalOrigin(origin)
		if canon == "" {
			panic(fmt.Sprintf("unvalidated CORS origin %q reached the handler", origin))
		}
		set[canon] = true
	}
	return set
}

// summary is the startup-log fragment for enabled CORS.
func (c corsConfig) summary() string {
	if c.allowAll {
		return "CORS: any origin — dev mode"
	}
	return fmt.Sprintf("CORS: %d origin(s)", len(c.origins))
}

// parseBoolEnv parses a boolean environment variable value: "" → false;
// "1"/"true"/"yes" (case-insensitive) → true; anything else → error (fail
// loud, no silent misparse).
func parseBoolEnv(name, value string) (bool, error) {
	switch strings.ToLower(value) {
	case "":
		return false, nil
	case "1", "true", "yes":
		return true, nil
	default:
		return false, fmt.Errorf("%s must be 1, true, or yes (case-insensitive), got %q", name, value)
	}
}

// parseOrigin parses an exact http/https origin: a parsable URL with an
// http or https scheme, a non-empty host, and no path, userinfo, query, or
// fragment (https://host[:port] only). It is the single shape check behind
// both configuration validation and request matching (canonicalOrigin).
func parseOrigin(origin string) (*url.URL, error) {
	u, err := url.Parse(origin)
	if err != nil {
		return nil, fmt.Errorf("invalid origin %q: %v", origin, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("invalid origin %q: scheme must be http or https", origin)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("invalid origin %q: missing host", origin)
	}
	if u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid origin %q: must be exactly scheme://host[:port]", origin)
	}
	return u, nil
}

// parseCSVOrigins splits flag/env origin input on commas, trims entries,
// skips empty ones, and validates each as an exact http/https origin.
func parseCSVOrigins(raw string) ([]string, error) {
	var origins []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if _, err := parseOrigin(part); err != nil {
			return nil, err
		}
		origins = append(origins, part)
	}
	return origins, nil
}

// corsSources carries every source of the two CORS keys (see resolveCORS)
// plus the already-resolved localhost-protection switch.
type corsSources struct {
	allowedOrigins             setting[string, []string] // flag is CSV; file is the JSON array
	allowAll                   setting[bool, bool]
	disableLocalhostProtection bool
}

// resolveCORS resolves flags over config file and env and validates origins.
// Returns an error for malformed origins or a contradictory
// --allowed-origins + --allow-all-origins combination, across any source
// combination. src.allowedOrigins.set distinguishes an explicit
// --allowed-origins[=...] from an unset flag: a non-empty flag value always
// wins, and an explicitly *empty* value is a deliberate "no origins" choice
// that does not consult the file or env var (mirrors the allowAll.set rule
// for the bool flag). The settings' file fields are the config file's server
// keys (nil = key absent); a present-but-empty/zero value is explicit and
// suppresses the env-var fallback, exactly like an explicitly-set flag.
func resolveCORS(src corsSources) (corsConfig, error) {
	// Precedence per key: flag (visit-tracked) > config file (key present,
	// even with a zero value — presence is an explicit choice that
	// suppresses the env var, mirroring an explicitly-set flag) > env var.
	allowAll := src.allowAll.flag
	allowAllLabel := "--allow-all-origins"
	if !src.allowAll.set {
		if src.allowAll.file != nil {
			allowAll = *src.allowAll.file
			allowAllLabel = "config file server.allow-all-origins"
		} else {
			parsed, err := parseBoolEnv(allowAllOriginsEnvVar, os.Getenv(allowAllOriginsEnvVar))
			if err != nil {
				return corsConfig{}, err
			}
			allowAll = parsed
			allowAllLabel = allowAllOriginsEnvVar
		}
	}

	// The per-source contradiction checks below run before origin
	// validation, so a bad origin string doesn't mask the more actionable
	// error. The labels name the effective sources, so a file-vs-file
	// conflict doesn't blame flags.
	var origins []string
	switch {
	case src.allowedOrigins.set || src.allowedOrigins.flag != "":
		// Flag input is CSV. An explicitly-set-but-empty value is a
		// deliberate "no origins" choice that does not consult the file or
		// env var (mirrors the allowAll.set rule for the bool flag).
		if len(strings.TrimSpace(src.allowedOrigins.flag)) > 0 && allowAll {
			return corsConfig{}, fmt.Errorf("--allowed-origins and %s are mutually exclusive", allowAllLabel)
		}
		var err error
		origins, err = parseCSVOrigins(src.allowedOrigins.flag)
		if err != nil {
			return corsConfig{}, err
		}
	case src.allowedOrigins.file != nil:
		// File input is a JSON array of exact origins: validate each element
		// as-is, without comma splitting or empty-entry filtering — that
		// would change element boundaries ("a,b" in one element is an
		// invalid origin, not two) and let "" pass instead of failing fast.
		// An explicit empty array is a deliberate "no origins" choice that
		// suppresses the env var.
		if len(*src.allowedOrigins.file) > 0 && allowAll {
			return corsConfig{}, fmt.Errorf("config file server.allowed-origins and %s are mutually exclusive", allowAllLabel)
		}
		for _, o := range *src.allowedOrigins.file {
			if _, err := parseOrigin(o); err != nil {
				return corsConfig{}, err
			}
			origins = append(origins, o)
		}
	default:
		// Env input is CSV, same as the flag.
		envRaw := os.Getenv(allowedOriginsEnvVar)
		if len(strings.TrimSpace(envRaw)) > 0 && allowAll {
			return corsConfig{}, fmt.Errorf("%s and %s are mutually exclusive", allowedOriginsEnvVar, allowAllLabel)
		}
		var err error
		origins, err = parseCSVOrigins(envRaw)
		if err != nil {
			return corsConfig{}, err
		}
	}

	return corsConfig{
		origins:                    origins,
		allowAll:                   allowAll,
		disableLocalhostProtection: src.disableLocalhostProtection,
	}, nil
}

// newBearerAuthHandler wraps next, requiring an
// "Authorization: Bearer <token>" header that matches token.
// Mismatches get 401 with a WWW-Authenticate: Bearer header and are
// reported to failures.
func newBearerAuthHandler(next http.Handler, token string, failures *authFailureLogger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		scheme, got, ok := strings.Cut(header, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || got == "" {
			reason := "malformed"
			if header == "" {
				reason = "missing"
			}
			failures.record(r, reason)
			reject(w)
			return
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			failures.record(r, "mismatch")
			reject(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

const (
	// authFailureLogInterval caps failed-auth records to one per interval:
	// WARN is on at the default level, so a guessing flood must not become
	// a log flood. Failures in between are counted, not dropped silently.
	authFailureLogInterval = time.Second
	// maxUserAgentLogBytes bounds the client-controlled User-Agent field.
	maxUserAgentLogBytes = 128
)

// authFailureLogger reports rejected bearer-auth requests at WARN, at most
// once per interval. Failures inside the interval increment a counter that
// the next emitted record carries as suppressed=<n>. The presented token is
// never logged.
type authFailureLogger struct {
	log      *slog.Logger
	interval time.Duration
	now      func() time.Time

	mu         sync.Mutex
	last       time.Time
	suppressed int
}

func newAuthFailureLogger(log *slog.Logger) *authFailureLogger {
	return &authFailureLogger{log: log, interval: authFailureLogInterval, now: time.Now}
}

// record logs one failed attempt, or counts it when the previous record is
// younger than the interval. reason is missing, malformed or mismatch.
func (l *authFailureLogger) record(r *http.Request, reason string) {
	l.mu.Lock()
	now := l.now()
	if !l.last.IsZero() && now.Sub(l.last) < l.interval {
		l.suppressed++
		l.mu.Unlock()
		return
	}
	suppressed := l.suppressed
	l.last, l.suppressed = now, 0
	l.mu.Unlock()

	args := []any{"remoteAddr", r.RemoteAddr, "reason", reason, "userAgent", boundLogValue(r.UserAgent(), maxUserAgentLogBytes)}
	if suppressed > 0 {
		args = append(args, "suppressed", suppressed)
	}
	l.log.Warn("HTTP auth failed", args...)
}

// reject writes a 401 with the WWW-Authenticate header per RFC 6750.
func reject(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte("unauthorized"))
}

const (
	corsAllowMaxAge = "900" // 15 min; browsers cap at 7200s
	// The go-sdk exposes no Last-Event-ID/Mcp-Session-Id constants, so the
	// exposed header names stay local. (The method list has no CORS
	// constants in net/http, but the methods do — see corsAllowedMethods.)
	corsExposedHeaders = "Mcp-Session-Id, Last-Event-ID"
)

var corsAllowedMethods = []string{http.MethodPost, http.MethodOptions}

func newCORSHandler(next http.Handler, log *slog.Logger, cfg corsConfig) http.Handler {
	allowed := cfg.originSet()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		isPreflight := r.Method == http.MethodOptions
		if origin == "" || (!cfg.allowAll && !allowed[canonicalOrigin(origin)]) {
			// A preflight whose origin was rejected fails closed in the
			// browser (no CORS headers are echoed); the WARN shows the
			// operator which origin was blocked and why (N8).
			if isPreflight && origin != "" {
				reason := "not-in-allowlist"
				if canonicalOrigin(origin) == "" {
					reason = "non-canonical"
				}
				log.Warn("CORS preflight rejected", "origin", origin, "reason", reason)
			}
			next.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", origin) // echo, never "*"
		h.Add("Vary", "Origin")
		h.Set("Access-Control-Expose-Headers", corsExposedHeaders)
		if isPreflight { // preflight
			// An allowed preflight is a routine record at DEBUG (N7).
			args := []any{"origin", canonicalOrigin(origin), "maxAge", corsAllowMaxAge}
			achr := r.Header.Get("Access-Control-Request-Headers")
			if achr != "" {
				args = append(args, "requestHeaders", achr)
				h.Set("Access-Control-Allow-Headers", achr)
			}
			log.Debug("CORS preflight allowed", args...)
			h.Set("Access-Control-Allow-Methods", strings.Join(corsAllowedMethods, ", "))
			h.Set("Access-Control-Max-Age", corsAllowMaxAge)
			w.WriteHeader(http.StatusNoContent)
			return // never call next for preflight
		}
		next.ServeHTTP(w, r)
	})
}

// bodyReadDeadline bounds how long the total body read may take (see
// httpBodyReadTimeout). The SDK's MaxRequestBodyBytes caps size but not
// time, so this is the slow-drip defense: a client that dribbles a partial
// body must not be able to pin a connection and its handler indefinitely.
//
// The mechanism is the socket read deadline, armed once for the whole
// remaining window via ResponseController.SetReadDeadline and *not* cleared
// per read. (Clearing after each read is not safe: the runtime processes
// deadline clears asynchronously, and a stale clear can land after the next
// read re-arms the deadline, silently disarming it. The http server itself
// resets the read deadline when the connection is released for keep-alive
// or closed, so leaving it armed is harmless.) When the deadline cannot be
// set — no real connection behind the ResponseWriter, e.g. a test fake —
// the read falls back to a plain synchronous read. Racing it in a goroutine
// against a timer is unsafe: the read is uncancellable, so after the timer
// wins and Read returns it would keep writing into the caller's buffer (and
// leak). In production SetReadDeadline never fails on a live connection, so
// this path is test-only; a closed connection's read returns its error
// promptly.
type bodyReadDeadline struct {
	w        http.ResponseWriter
	in       io.ReadCloser
	deadline time.Time
}

func (b *bodyReadDeadline) Read(p []byte) (int, error) {
	if !time.Now().Before(b.deadline) {
		return 0, errBodyReadTimeout
	}
	if http.NewResponseController(b.w).SetReadDeadline(b.deadline) != nil {
		// No real connection behind this ResponseWriter (hijacked, closed, or
		// a test fake): the read cannot be bounded at the socket, so fall
		// back to a plain read. Deliberately not raced in a goroutine against
		// a timer — see the type comment: an uncancellable read must not be
		// left writing into the caller's buffer after Read returns.
		return b.in.Read(p)
	}
	// The socket enforces the deadline; the inner read returns i/o timeout
	// once it elapses. Map that to the sentinel so callers can classify it.
	n, err := b.in.Read(p)
	if err != nil && !time.Now().Before(b.deadline) {
		return 0, errBodyReadTimeout
	}
	return n, err
}

func (b *bodyReadDeadline) Close() error { return b.in.Close() }

// buildHTTPHandler returns the streamable MCP handler, always constructed
// stateless (the app keeps no per-session state, so protocol sessions are
// vestigial). The body size cap (maxHTTPBodyBytes) is enforced by the SDK
// (MaxRequestBodyBytes); the handler is wrapped (innermost) in a total
// body-read deadline (httpBodyReadTimeout); when token is non-empty it is
// wrapped in bearer-token auth middleware (failures logged to log, capped);
// when CORS is enabled it is wrapped (outermost) in the CORS middleware,
// so preflights bypass auth and 401s carry CORS headers.
func buildHTTPHandler(server *mcp.Server, log *slog.Logger, token string, cors corsConfig) http.Handler {
	var streamable http.Handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return server
	}, &mcp.StreamableHTTPOptions{
		// Always stateless: the app keeps no per-session state, so protocol
		// sessions are vestigial.
		Stateless:                  true,
		DisableLocalhostProtection: cors.disableLocalhostProtection,
		// go-sdk v1.8.0's internal body cap defaults to 4 MiB; raise it to
		// the app's documented 10 MiB so 4–10 MiB bodies keep working.
		MaxRequestBodyBytes: maxHTTPBodyBytes,
	})
	// Bound request bodies (innermost: below auth and CORS) — a multi-GB
	// chunked body must not be read into memory, and a body that dribbles
	// must not pin the handler past the total read deadline.
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, &bodyReadDeadline{w: w, in: r.Body, deadline: time.Now().Add(httpBodyReadTimeout)}, maxHTTPBodyBytes)
		}
		streamable.ServeHTTP(w, r)
	})
	if token != "" {
		h = newBearerAuthHandler(h, token, newAuthFailureLogger(log))
	}
	if cors.enabled() {
		h = newCORSHandler(h, log, cors) // outermost: preflight unauthenticated, 401s carry CORS
	}
	return h
}
