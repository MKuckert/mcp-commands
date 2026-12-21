# PLAN — API token strength and failed-auth logging (#47)

**Branch:** `claude/zen-hopper-6anaj1` (from `main` @ `7f8ccf1`)
Status: implemented, awaiting code review

Source: issue #47 (OWASP A07, low severity). Options were decided with the
user before any code changed: adopt 1 (minimum token length), 2 (log failed
auth) and 4 (document proxy rate limiting). Option 3 (in-process rate
limiting) is not adopted.

## Decisions

- Minimum token length: **16 bytes** (`minAPIKeyBytes`). A shorter token on a
  non-loopback bind is a **startup error** (no escape hatch); on a loopback
  bind it is a **WARN**.
- Failed auth logs `WARN HTTP auth failed` with `remoteAddr`, `reason`
  (`missing` | `malformed` | `mismatch`) and `userAgent` (bounded to 128
  bytes via `boundLogValue`). Never the presented token.
- Cap: at most one record per second; failures in between are counted and
  reported as `suppressed=<n>` on the next logged record.
- Rate limiting is the reverse proxy's job (README + SECURITY.md).

## Scope

- [ ] A1: `checkHTTPSecurityPolicy` enforces `minAPIKeyBytes` (error on
      non-loopback, warning on loopback). Table tests updated.
- [ ] A2: `authFailureLogger` (mutex, injectable clock, 1 s interval) wired
      into `newBearerAuthHandler` via `buildHTTPHandler`. Tests for the record
      shape, the token never appearing, UA bounding and suppression.
- [ ] A3: Docs: README Authentication section, `docs/reference/logging.md`,
      SECURITY.md note on rate limiting behind a proxy.

## Verification

- `go vet ./...` and `go test ./...` pass after each unit.

## Progress log
- A1 done: short token refused on non-loopback, warned on loopback.
- A2 done: authFailureLogger (1 record/s, suppressed count) wired via buildHTTPHandler.
- A3 done: README auth section + flag row, logging.md "Failed authentication", SECURITY.md hardening note; example tokens lengthened to 20 bytes.
