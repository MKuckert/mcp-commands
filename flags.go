package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"
)

// cliMode selects the operating mode resolved from the flags.
type cliMode int

const (
	modeServer cliMode = iota
	modeListTools
	modeCallTool
)

// toolSetConfig carries the tool-set options shared by the server and the
// diagnostic modes: where the tools run, where they are discovered, whether
// the scripts directory is watched, and the global timeout. parseCLI
// resolves it once; serverConfig and diagnosticConfig embed it.
type toolSetConfig struct {
	dir        string
	scriptsDir string
	watch      bool
	timeout    time.Duration // 0 = no global timeout (--no-timeout)
}

// serverConfig carries every server-mode option: the fully resolved (fail-
// fast, in parseCLI) result of the server flags. run consumes it as a whole.
type serverConfig struct {
	toolSetConfig
	host           string
	port           int
	apiKey         resolvedAPIKey // HTTP mode only; zero value = unauthenticated
	tlsCert        string         // HTTP mode only; non-empty switches to ListenAndServeTLS
	tlsKey         string
	cors           corsConfig
	insecureNoAuth bool
	maxConcurrent  int // 0 = default
}

// diagnosticConfig carries every diagnostic-mode option (--list-tools / --call-
// tool). runDiagnostic consumes it as a whole.
type diagnosticConfig struct {
	toolSetConfig
	listTools    bool
	callTool     string
	callToolSet  bool // --call-tool present (active even when its value is "")
	params       string
	ignoredFlags []string
}

// cliConfig is the fully resolved and validated result of parseCLI. main
// dispatches on mode: the server mode consumes cfg.server, the diagnostic
// modes cfg.diagnostic.
type cliConfig struct {
	version    bool
	mode       cliMode
	logLevel   slog.Level // resolved --log-level (all modes)
	server     serverConfig
	diagnostic diagnosticConfig
}

// errMissingRequiredFlags is the sentinel parseCLI returns when --dir/
// --scripts are absent; main prints the usage line for it specifically.
var errMissingRequiredFlags = errors.New("--dir and --scripts are required")

// flagParseError wraps a raw flag-package parse error (undefined flag,
// invalid value, -h) together with the rendered full flag help, so main
// can restore the flag package's user-visible conventions: -h → help on
// stdout, exit 0; other parse errors → error + help on stderr, exit 2 —
// matching the pre-extraction flag.ExitOnError behavior.
type flagParseError struct {
	err   error
	usage string
}

func (e *flagParseError) Error() string { return e.err.Error() }
func (e *flagParseError) Unwrap() error { return e.err }

// checkTLSFile validates a --tls-cert/--tls-key path fail-fast: it must be
// openable for reading and be a regular file. A bare os.Stat would also
// accept a directory, or a file lacking read permission, and the failure
// would surface only inside ListenAndServeTLS, after the listener opens.
func checkTLSFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("cannot stat %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

// logLevelEnvVar is the environment-variable fallback for --log-level;
// it is consulted only when the flag is not set (empty value = unset).
const logLevelEnvVar = "LOG_LEVEL"

// logLevels is the accepted --log-level value set, mapped to slog levels.
var logLevels = map[string]slog.Level{
	"trace": levelTrace,
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

// resolveLogLevel validates a log-level value and resolves it to the slog
// level that gates the logger (records below it are dropped). source names
// where the value came from (--log-level or LOG_LEVEL) for the error text.
func resolveLogLevel(value, source string) (slog.Level, error) {
	level, ok := logLevels[value]
	if !ok {
		return 0, fmt.Errorf("%s must be one of trace, debug, info, warn, or error (got %q)", source, value)
	}
	return level, nil
}

// usageLine is the one-line usage synopsis printed with errMissingRequiredFlags.
const usageLine = "Usage: mcp-commands --dir <directory> --scripts <directory> [--config <path>] [--list-tools [--watch]] | [--call-tool <name> --params <json>] | [--watch] [--host <host>] [--port <port>] [--api-key <token>|--api-key-file <path>] [--tls-cert <path> --tls-key <path>] [--allowed-origins <origin[,origin...]>]|[--allow-all-origins] [--disable-localhost-protection] [--insecure-no-auth] [--max-concurrent <n>] [--timeout <duration>] | [--no-timeout] [--log-level <level>]"

func parseCLI(args []string) (cliConfig, error) {
	fs := flag.NewFlagSet("mcp-commands", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors are formatted by the caller

	dirFlag := fs.String("dir", "", "Working directory for tool execution (required)")
	scriptsFlag := fs.String("scripts", "", "Directory containing executable scripts (required)")
	configFlag := fs.String("config", "", "Path to a .json/.jsonc configuration file (CLI flags take precedence over file values; a present server.allowed-origins or allow-all-origins key also takes precedence over its env var)")
	watchFlag := fs.Bool("watch", false, "Watch for tool changes: hot-reload in server mode, live re-print in --list-tools mode (ignored with --call-tool)")
	hostFlag := fs.String("host", "127.0.0.1", "IP address for HTTP server")
	portFlag := fs.Int("port", 0, "Port for HTTP server (0 for stdio mode; must be 1..65535)")
	apiKeyFlag := fs.String("api-key", "", "API token for HTTP mode (alternatives: --api-key-file, MCP_COMMANDS_API_KEY)")
	apiKeyFileFlag := fs.String("api-key-file", "", "Read the API token from a file (content is trimmed; trailing newline ok)")
	tlsCertFlag := fs.String("tls-cert", "", "TLS certificate file for HTTP mode (PEM); requires --tls-key")
	tlsKeyFlag := fs.String("tls-key", "", "TLS key file for HTTP mode (PEM); requires --tls-cert")
	insecureNoAuthFlag := fs.Bool("insecure-no-auth", false, "Allow an unauthenticated HTTP server on a non-loopback host (loudly warned; never use in production)")
	maxConcurrentFlag := fs.Int("max-concurrent", defaultMaxConcurrentTools, fmt.Sprintf("Maximum concurrent tool executions (0 for default; 1..%d; calls beyond the cap get a clean at-capacity error)", maxConcurrentCap))
	allowedOriginsFlag := fs.String("allowed-origins", "", "Comma-separated exact origin allowlist for CORS (or set MCP_COMMANDS_ALLOWED_ORIGINS)")
	allowAllOriginsFlag := fs.Bool("allow-all-origins", false, "Echo any Origin header for CORS, dev convenience (or set MCP_COMMANDS_ALLOW_ALL_ORIGINS)")
	disableLocalhostProtectionFlag := fs.Bool("disable-localhost-protection", false, "Disable the SDK's DNS-rebinding protection for loopback servers")
	versionFlag := fs.Bool("version", false, "Print version and exit")
	timeoutFlag := fs.String("timeout", "", "Global per-tool timeout as a formatted duration (e.g. 5m, 1h 30m 5s, NONE); default 5m")
	noTimeoutFlag := fs.Bool("no-timeout", false, "Disable the global tool timeout (mutually exclusive with --timeout)")
	listToolsFlag := fs.Bool("list-tools", false, "List the discovered tools (name, signature, description) and exit; no server is started. With --watch: re-print the list live on script changes")
	callToolFlag := fs.String("call-tool", "", "Run one discovered tool by name and exit (debug mode; no server is started)")
	paramsFlag := fs.String("params", "{}", "JSON object of named arguments for --call-tool (default: empty object; required-param validation applies)")
	logLevelFlag := fs.String("log-level", "info", "Minimum log level: trace, debug, info, warn, or error (or LOG_LEVEL when the flag is absent; logs always go to stderr)")

	if err := fs.Parse(args); err != nil {
		// Wrapped so main can restore the flag package's parse-error
		// convention (help to stderr, exit 2) and -h (help to stdout,
		// exit 0); validation errors keep the regular Error:/exit 1 path.
		var usage strings.Builder
		fs.SetOutput(&usage)
		fs.Usage() // "Usage of mcp-commands:" + every flag and description
		fs.SetOutput(io.Discard)
		return cliConfig{}, &flagParseError{err: err, usage: usage.String()}
	}

	cfg := cliConfig{
		server: serverConfig{
			host:           *hostFlag,
			port:           *portFlag,
			insecureNoAuth: *insecureNoAuthFlag,
			maxConcurrent:  *maxConcurrentFlag,
		},
		diagnostic: diagnosticConfig{
			listTools: *listToolsFlag,
			callTool:  *callToolFlag,
			params:    *paramsFlag,
		},
	}

	// --version works without the required flags and skips all validation,
	// including any --config file.
	if *versionFlag {
		cfg.version = true
		return cfg, nil
	}

	// Without --config every file key is absent (nil), so the flag > file
	// precedence below needs no separate no-file branch.
	file := &fileConfig{}
	if *configFlag != "" {
		var loadErr error
		file, loadErr = loadConfigFile(*configFlag)
		if loadErr != nil {
			return cliConfig{}, loadErr
		}
	}

	// dir/scripts precedence: flag > config file; an explicitly empty flag
	// value is not a usable directory, so it falls through to the file.
	// The tool-set options are resolved once into tools and assigned to
	// both the server and the diagnostic config at the end of this block.
	var tools toolSetConfig
	tools.dir = flagOrFile(*dirFlag, *dirFlag != "", file.Dir)
	tools.scriptsDir = flagOrFile(*scriptsFlag, *scriptsFlag != "", file.Scripts)
	if tools.dir == "" || tools.scriptsDir == "" {
		return cliConfig{}, errMissingRequiredFlags
	}

	// Resolved and validated here (all modes, fail-fast); run only consumes it.
	allowAllSet := false
	allowedOriginsSet := false
	timeoutSet := false
	callToolSet := false
	logLevelSet := false
	visited := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
		switch f.Name {
		case "allow-all-origins":
			allowAllSet = true
		case "allowed-origins":
			allowedOriginsSet = true
		case "timeout":
			timeoutSet = true
		case "call-tool":
			callToolSet = true
		case "log-level":
			logLevelSet = true
		}
	})

	// watch precedence: flag (visit-tracked, so --watch=false counts as
	// explicitly set) > config file > default false.
	tools.watch = flagOrFile(*watchFlag, visited["watch"], file.Watch)

	// The mode is resolved first: server-only validation (CORS, max
	// concurrent) must not block a diagnostic invocation whose server
	// flags are documented and reported as ignored.
	callToolActive := *callToolFlag != "" || callToolSet
	cfg.diagnostic.callToolSet = callToolSet
	cfg.mode = modeServer
	if callToolActive {
		cfg.mode = modeCallTool
	} else if *listToolsFlag {
		cfg.mode = modeListTools
	}
	if cfg.diagnostic.listTools && callToolActive {
		return cliConfig{}, errors.New("--list-tools and --call-tool are mutually exclusive")
	}

	// Shared by every mode (fail-fast); run only consumes the resolved
	// value. Precedence: --log-level > LOG_LEVEL > config file > info; an
	// empty env value counts as unset.
	logLevelValue, logLevelSource := *logLevelFlag, "--log-level"
	if !logLevelSet {
		if envValue := os.Getenv(logLevelEnvVar); envValue != "" {
			logLevelValue, logLevelSource = envValue, logLevelEnvVar
		} else if file.LogLevel != nil {
			logLevelValue, logLevelSource = *file.LogLevel, "config file log-level"
		}
	}
	logLevel, err := resolveLogLevel(logLevelValue, logLevelSource)
	if err != nil {
		return cliConfig{}, err
	}
	cfg.logLevel = logLevel
	tools.timeout, err = resolveTimeout(*timeoutFlag, timeoutSet, *noTimeoutFlag, file.Timeout)
	if err != nil {
		return cliConfig{}, err
	}
	cfg.server.toolSetConfig, cfg.diagnostic.toolSetConfig = tools, tools

	if cfg.mode != modeServer {
		// The server-mode flags are always ignored in diagnostic modes
		// (presence is visit-tracked, so default-valued forms like
		// --port=0, --host=127.0.0.1, --watch=false are noticed too).
		for _, name := range serverModeFlagNames {
			if visited[name] {
				cfg.diagnostic.ignoredFlags = append(cfg.diagnostic.ignoredFlags, "--"+name)
			}
		}
		// --watch is honored with --list-tools and ignored with --call-tool;
		// appended last to preserve the pre-refactor notice ordering.
		if cfg.mode == modeCallTool && visited["watch"] {
			cfg.diagnostic.ignoredFlags = append(cfg.diagnostic.ignoredFlags, "--watch")
		}
		return cfg, nil
	}

	// HTTP mode only. The config file's server section (nil = no --config or
	// no "server" key) merges in with flag > env > file precedence — except
	// the two CORS keys, where a present file key also beats the env var;
	// reaching this point means server mode, so in diagnostic modes the
	// section is silently ignored (no report — unlike server flags).
	fileServer := file.Server
	if fileServer == nil {
		fileServer = &fileServerConfig{} // every key absent
	}

	// host: flag > file (no env var). The flag default 127.0.0.1 is not an
	// "unset" marker, so visit-tracking decides (like --watch).
	cfg.server.host = flagOrFile(*hostFlag, visited["host"], fileServer.Host)

	// port: flag > file; the range check applies to file values too, with
	// the source named in the error.
	portValue, portSource := flagOrFileWithSource(*portFlag, visited["port"], fileServer.Port, "--port", "config file server.port")
	cfg.server.port = portValue
	if portValue < 0 || portValue > 65535 {
		return cliConfig{}, fmt.Errorf("%s must be 0 (stdio) or 1..65535 (got %d)", portSource, portValue)
	}

	// max-concurrent: flag > file; the range check applies to file values too.
	maxConcValue, maxConcSource := flagOrFileWithSource(*maxConcurrentFlag, visited["max-concurrent"], fileServer.MaxConcurrent, "--max-concurrent", "config file server.max-concurrent")
	cfg.server.maxConcurrent = maxConcValue
	if maxConcValue < 0 || maxConcValue > maxConcurrentCap {
		return cliConfig{}, fmt.Errorf("%s must be 0 (default) or 1..%d (got %d)", maxConcSource, maxConcurrentCap, maxConcValue)
	}

	// insecure-no-auth: flag > file (visit-tracked, so an explicit
	// --insecure-no-auth=false counts as set).
	cfg.server.insecureNoAuth = flagOrFile(*insecureNoAuthFlag, visited["insecure-no-auth"], fileServer.InsecureNoAuth)
	disableLHP := flagOrFile(*disableLocalhostProtectionFlag, visited["disable-localhost-protection"], fileServer.DisableLocalhostProtection)

	var corsErr error
	cfg.server.cors, corsErr = resolveCORS(corsSources{
		allowedOrigins:             setting[string, []string]{flag: *allowedOriginsFlag, set: allowedOriginsSet, file: fileServer.AllowedOrigins},
		allowAll:                   setting[bool, bool]{flag: *allowAllOriginsFlag, set: allowAllSet, file: fileServer.AllowAllOrigins},
		disableLocalhostProtection: disableLHP,
	})
	if corsErr != nil {
		return cliConfig{}, corsErr
	}
	// In stdio mode the auth and TLS options are documented as ignored, so
	// an unreadable --api-key-file or --tls-cert/--tls-key must not block a
	// stdio server from starting.
	if cfg.server.port > 0 {
		cfg.server.apiKey, err = resolveAPIKey(*apiKeyFlag, *apiKeyFileFlag, fileServer)
		// TLS paths merge across sources: a flag value wins when non-empty,
		// otherwise the file's. The pairing check and fail-fast file check
		// apply to the merged pair.
		tlsCert := flagOrFile(*tlsCertFlag, *tlsCertFlag != "", fileServer.TLSCert)
		tlsKey := flagOrFile(*tlsKeyFlag, *tlsKeyFlag != "", fileServer.TLSKey)
		if err == nil && (tlsCert != "") != (tlsKey != "") {
			if *tlsCertFlag == "" && *tlsKeyFlag == "" {
				// Both effective values came from the config file.
				err = errors.New("config file server.tls-cert and server.tls-key must be given together")
			} else {
				err = errors.New("--tls-cert and --tls-key must be given together")
			}
		}
		for _, tlsFile := range []string{tlsCert, tlsKey} {
			if err == nil && tlsFile != "" {
				if err = checkTLSFile(tlsFile); err != nil {
					err = fmt.Errorf("invalid TLS configuration: %w", err)
				}
			}
		}
		if err == nil {
			cfg.server.tlsCert, cfg.server.tlsKey = tlsCert, tlsKey
		}
	}
	return cfg, err
}

// setting carries one config key from its command-line and config-file
// sources: the flag value, whether the flag counts as given, and the config
// file value (nil = key absent). The two types differ where the forms do
// (e.g. a CSV flag vs a JSON array in the file). The precedence between the
// sources, and any env-var tier, stays with the key's resolver.
type setting[F, C any] struct {
	flag F
	set  bool
	file *C
}

// flagOrFile applies the flag > config file precedence for one setting: the
// file value wins only when flagGiven is false and the file supplies the key
// (fileValue non-nil). Callers decide what "given" means for their flag:
// visited on the command line, or — for path settings, where an empty value is
// unusable — non-empty.
func flagOrFile[T any](flagValue T, flagGiven bool, fileValue *T) T {
	value, _ := flagOrFileWithSource(flagValue, flagGiven, fileValue, "", "")
	return value
}

// flagOrFileWithSource is flagOrFile that also names the source that supplied
// the value (flagLabel or fileLabel), for error messages.
func flagOrFileWithSource[T any](flagValue T, flagGiven bool, fileValue *T, flagLabel, fileLabel string) (T, string) {
	if !flagGiven && fileValue != nil {
		return *fileValue, fileLabel
	}
	return flagValue, flagLabel
}
