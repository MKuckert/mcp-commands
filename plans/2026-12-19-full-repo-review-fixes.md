# PLAN — Fixes from the full-repository review (Standards / Spec / Security)

**Branch:** `fix/full-repo-review` (from `main` @ `2f2e179`)
Status: in progress

Source: three-axis review of the whole repository (empty tree → `2f2e179`).
Scope decisions were made by the user per finding; deferred items become
GitHub issues instead of code.

## Scope

### Standards — hard violations
- [ ] S1: `discover.go` — a broken symlink / unstat-able entry logs a WARN naming
      the file and the now-missing tool (was a bare `continue`)
- [ ] S2: `discover.go` — an unreadable script logs a WARN and is **not** registered
      (was registered with an empty description and no params)
- [ ] S3: `ci.yml` — keep `|| true` on the comment lookup (duplicate comments are
      preferred over a failing CI); document the choice in place
- [ ] S4: `container/entrypoint.sh` — `MCP_COMMANDS_WATCH` parsed exactly like the
      binary's `parseBoolEnv` (`""` → off; `1|true|yes` case-insensitive → on;
      anything else → error)
- [ ] S5: `Containerfile` — default version 0.13.0, `LOG_LEVEL` comment lists `trace`

### Standards — smells (all except Data Clumps → GitHub issue)
- [ ] M1: Duplicated Code — `parseCLI` flag > file precedence via one generic helper
- [ ] M2: Duplicated Code — `Access-Control-Request-Headers` read once
- [ ] M3: Duplicated Code — WARN/TRACE "tool call failed" records built by one helper
- [ ] M4: Duplicated Code / Middle Man — argument parse + schema validation shared by
      the MCP handler and `--call-tool` (`decodeToolArguments`), one "tool call
      rejected" log site; `validateToolArguments` folded in
- [ ] M5: Duplicated Code — `canonicalOrigin` and origin validation share `parseOrigin`
- [ ] M6: Duplicated Code — CI coverage awk computed once per job
- [ ] M7: Duplicated Code — `Makefile buildall` loops over one platform list
- [ ] M8: Primitive Obsession / Repeated Switches — `paramType` type with one shared
      table (accepted set + `--list-tools` short form); timeout units in one ordered table
- [ ] M9: Mysterious Name — drop `valid := relevant` alias; `diagnostic` → `diagnosticConfig`
- [ ] M10: Speculative Generality — drop the no-op `replaceIfChanged(initialTools)` in
      `watchTools`; `originSet` fails loudly on an unvalidated origin instead of dropping it
- [ ] M11: Middle Man — inline `boundIdentityField`
- [ ] M12: Swallowed error — `http.Server.Shutdown` failure logged at WARN
- [ ] M13: Mislabel — CORS mutual-exclusion error names `MCP_COMMANDS_ALLOWED_ORIGINS`
      when the env var is the source

### Spec
- [ ] P1: JSONC `//` comments end at CR as well as LF (CR-only files)
- [ ] P2: `2026-11-06-config-file.md` and `2026-10-02-tier2-hardening.md` status → complete
- [ ] P3: `docs/index.html` sample version → 0.13.0
- [ ] P4: README refusal message quoted verbatim from `checkHTTPSecurityPolicy`
- [ ] P5: README "non-IP hostname" wording — `localhost` counts as loopback
- [ ] P6: container + `--config`: the entrypoint passes its default
      host/port/dir/scripts only when no `--config` is given; env vars still win
- [ ] P7: `HEALTHCHECK` probes the HTTP listener (any HTTP response = alive)
- [ ] P8: README documents that an empty `--dir=`/`--scripts=` falls back to the file

### Security
- [ ] X1: `command` log field bounded per level like `params` (WARN 1 KiB, DEBUG 64 KiB,
      TRACE raw)
- [ ] X3: tool subprocesses do not inherit `MCP_COMMANDS_API_KEY`
- [ ] X4: `Containerfile` verifies the release tarball against `checksums.txt`;
      base image pinned by digest
- [ ] X5: every GitHub Action pinned to a full commit SHA (tag in a comment)
- [ ] X2 → GitHub issue (breaking change: values starting with `-`)
- [ ] X6 → GitHub issue (token strength / auth-failure rate limiting and logging)

## Verification

`go vet ./...`, `gofmt -l .`, `go test ./...`; container and workflow changes
are reviewed statically (no container runtime in the sandbox).

## Progress log

- 2026-12-19: plan created.
- 2026-12-19: all code/doc units landed on the branch (S1–S5, M1–M13, P1–P8,
  X1, X3–X5). Notes:
  - S4 tightens the container's `MCP_COMMANDS_WATCH`: `0`/`false`/`no` were
    accepted as "off" and are now startup errors, matching the binary.
  - M12 (shutdown WARN) has no automated test: the 5 s grace period is a
    constant, and forcing an incomplete shutdown would need a hanging request.
  - X4/P6/P7 (Containerfile, entrypoint, healthcheck) were verified
    statically, plus an entrypoint run against a stubbed binary; no container
    runtime in the sandbox. CI now shellchecks `container/*.sh`.
  - Full suite green except `TestWatchToolsSymlinkTargetEditNotWatched`,
    which also fails on unmodified `main` under macOS (kqueue), so it is not
    caused by this branch.
  - The GitHub issues for Data Clumps, X2 and X6 are drafted but could not be
    filed from the sandbox (no `gh` config access); the user files them.
- 2026-12-20: branch review (Standards / Spec / Security) follow-ups landed:
  - `docs/reference/logging.md` names `command` as bounded on WARN too.
  - M12 now tested: shutdown extracted into `shutdownHTTP` with a
    grace-period test (WARN on expiry, silent when clean).
  - S4/P6/P7 now tested: `container_test.go` runs `entrypoint.sh` and
    `healthcheck.sh` against a stub binary (`MCP_COMMANDS_BIN`) and a stub
    `wget`; the image defaults live once in
    `container/mcp-commands-defaults.sh`.
  - Smells: typed `toolCallRecord` outcome fields built once; one discovery
    skip-warning helper; `flagOrFileWithSource` replaces `sourceLabel`;
    `unboundedLogValue` → `noLogBound`; CI coverage gate defined once
    (`COVERAGE_GATE`).
  - X3 limit documented: stripping `MCP_COMMANDS_API_KEY` is defence in depth;
    same-UID tools can still read `/proc/<pid>/environ`, the command line and
    the key file. Isolation needs a separate UID or container.
  - Not changed: commit `5745ab6` bundles four units; splitting it would
    rewrite the already-pushed branch.
- 2026-12-20: PR #44 review (Copilot) addressed:
  - Tools got a stale `PWD` once `cmd.Env` was set (exec only updates PWD
    when Env is nil): `toolEnv` now filters `cmd.Environ()`; tested with a
    Python tool (a POSIX shell repairs PWD itself and hid the bug).
  - The healthcheck ignored explicit container args (`--port 9090`): it now
    reads the server's argv from `/proc/1/cmdline` (last flag wins), falling
    back to the env vars and image defaults; the stdio fallback passes the
    server's `--config`/`--dir`/`--scripts`.
