# Security Policy

## Supported Versions

| Version | Supported          |
| ------- | ------------------ |
| 0.x.x  | :white_check_mark: |

## Reporting a Vulnerability

Report a vulnerability using the GitHub private vulnerability reporting

## Deployment Hardening

The HTTP transport authenticates with a static bearer token (at least 16
bytes on a non-loopback host) but has **no built-in rate limiting**: a wrong
token gets `401` without delay or lockout. Failed attempts are logged at
`WARN` (capped at one record per second). When the server is reachable over
the network, run it behind a TLS-terminating reverse proxy that also
rate-limits requests. See the README's Authentication and TLS sections.
