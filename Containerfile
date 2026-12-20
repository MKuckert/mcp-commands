# mcp-commands container image
#
# The image downloads a prebuilt release binary (static Go build) — no Go
# toolchain needed. It is intended for *self-contained* script sets: mount
# your scripts at /scripts. For bridging the host toolchain into a sandbox,
# run the bare binary on the host instead (see the README).
#
# Build args:
#   MCP_COMMANDS_VERSION   release version to install, e.g. 0.13.0
#   TARGETARCH             amd64 | arm64 (set automatically by BuildKit;
#                          pass --platform to build for a specific one)
#
# Runtime env vars (all optional):
# With --config among the container args, HOST/PORT/DIR/SCRIPTS have no
# defaults: only the ones you set become flags, the rest come from the file.
#
#   MCP_COMMANDS_HOST               bind address            (default: 0.0.0.0)
#   MCP_COMMANDS_PORT               HTTP port               (default: 8080)
#   MCP_COMMANDS_DIR                tool working directory  (default: /work)
#   MCP_COMMANDS_SCRIPTS            scripts directory       (default: /scripts)
#   MCP_COMMANDS_API_KEY            bearer token            (native binary env var)
#   MCP_COMMANDS_ALLOWED_ORIGINS    comma-separated CORS allowlist (native)
#   MCP_COMMANDS_ALLOW_ALL_ORIGINS  true = echo any Origin  (native)
#   MCP_COMMANDS_TIMEOUT            per-tool timeout, e.g. 5m (default: binary's 5m)
#   MCP_COMMANDS_WATCH              1|true|yes (case-insensitive) = hot-reload
#                                   scripts (default: off; other values fail)
#   LOG_LEVEL                       trace|debug|info|warn|error (native)
#
# Build:
#   docker build -t mcp-commands --platform linux/amd64 .
#   docker build --build-arg MCP_COMMANDS_VERSION=0.13.0 -t mcp-commands:0.13.0 .
#
# Run:
#   docker run -p 8080:8080 -v ./my-scripts:/scripts \
#     -e MCP_COMMANDS_API_KEY=... mcp-commands

ARG MCP_COMMANDS_VERSION=0.13.0
ARG TARGETARCH

# Pinned by digest (multi-arch index): a re-pushed tag cannot change the
# base image silently. Bump tag and digest together.
FROM alpine:3.21@sha256:bc21487101ae47172509130ee1092cc273a831968d64b617776d1f69c81e42ab

# Build args are stage-scoped: re-declare after FROM so they expand in RUN.
ARG MCP_COMMANDS_VERSION
ARG TARGETARCH

# The archive is verified against the release's goreleaser checksums.txt
# before unpacking; grep fails the build when the archive is not listed.
RUN set -eux; \
	[ -n "$TARGETARCH" ] || { echo "TARGETARCH is empty (pass --platform linux/<arch>)" >&2; exit 1; }; \
	case "$TARGETARCH" in \
		amd64 | arm64) ;; \
		*) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
	esac; \
	base="https://github.com/MKuckert/mcp-commands/releases/download/v${MCP_COMMANDS_VERSION}"; \
	archive="mcp-commands_${MCP_COMMANDS_VERSION}_linux_${TARGETARCH}.tar.gz"; \
	wget -q -O "$archive" "$base/$archive"; \
	wget -q -O checksums.txt "$base/checksums.txt"; \
	grep " ${archive}\$" checksums.txt > archive.sha256; \
	sha256sum -c archive.sha256; \
	tar -xzf "$archive"; \
	install -m 0755 mcp-commands /usr/local/bin/mcp-commands; \
	rm -f mcp-commands LICENSE README.md "$archive" checksums.txt archive.sha256

COPY container/entrypoint.sh /usr/local/bin/entrypoint.sh
COPY container/healthcheck.sh /usr/local/bin/healthcheck.sh
COPY container/mcp-commands-defaults.sh /usr/local/bin/mcp-commands-defaults.sh
RUN chmod 0755 /usr/local/bin/entrypoint.sh /usr/local/bin/healthcheck.sh

# Create the working dirs as root, hand them to the service user, then drop
# privileges: a non-root user cannot mkdir under / (root-owned).
RUN mkdir -p /work /scripts && chown 10001:10001 /work /scripts
RUN adduser -D -u 10001 mcpuser
USER 10001

WORKDIR /work
VOLUME ["/work", "/scripts"]

EXPOSE 8080

# Liveness probe: the HTTP listener must answer (see healthcheck.sh).
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s \
	CMD ["/usr/local/bin/healthcheck.sh"]

ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
