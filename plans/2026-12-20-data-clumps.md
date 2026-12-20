# PLAN — Resolve Data Clumps (#45)

**Branch:** `claude/admiring-bell-pw1iip` (from `main` @ `59e98e8`)
Status: ready for review

Source: issue #45 (follow-up to the full-repository review). This is a pure
refactoring: no behaviour changes, and the existing tests must pass with
only their call sites adapted. The signatures were agreed with the user
before any code changed.

## Scope

- [ ] D1: `executeTool(ctx, log, call toolCall, run toolRunSettings)`.
      `toolCall{tool, args, rawArgs, clientInfo}` is one invocation and
      `toolRunSettings{dirAbs, globalTimeout}` holds the per-server settings.
      The effective timeout comes from `resolveToolTimeout` inside
      `executeTool`. `toolRegistry` holds a `toolRunSettings`, and
      `runCallTool` takes one. `newToolRegistry` keeps its signature.
- [ ] D2: `toolSetConfig{dir, scriptsDir, watch, timeout}` is embedded in
      `serverConfig` and `diagnosticConfig`. `parseCLI` resolves it once and
      assigns it to both. `runListTools(env, tools toolSetConfig)`.
- [ ] D3: `resolveCORS(src corsSources)` with a generic
      `setting[F, C]{flag F; set bool; file *C}` (flag and file types differ
      for allowed-origins: CSV string vs JSON array) for the allowed-origins and
      allow-all keys. `flagOrFile` callers are not migrated (out of scope).
- [ ] D4: `extractFrontmatter(path, log) (toolDescriptor, error)`, where
      `toolDescriptor{Description, Params, Timeout}`. It is not embedded in
      `discoveredTool`, because that would break every composite literal of
      `discoveredTool`.

## Verification

- `go vet ./...` and `go test ./...` pass after each unit.

## Progress log
- D1 done: executeTool takes toolCall + toolRunSettings.
- D2 done: toolSetConfig embedded in serverConfig/diagnosticConfig; runListTools takes it.
- D3 done: setting needs two type parameters (CSV flag vs array file for allowed-origins).
- D4 done: extractFrontmatter returns toolDescriptor (helper mustExtractFrontmatter too).
- Note: watch tests (TestWatchToolsSkipsIdenticalRescan, TestRunWatchSetupFailure) are intermittently flaky on main as well; unrelated to this refactor.
