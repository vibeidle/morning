# morning runtime image: Debian runtime dependencies and one prebuilt binary, without source or Go/Node toolchains.
# `bash scripts/build.sh linux <arch>` writes dist/linux_<arch>/morning with the Web console embedded.
# TARGETARCH follows the target platform: docker buildx build --platform linux/arm64 .
# Pass `--init` to standalone `docker run` (`deploy/compose.yaml` sets `init: true`) so local Channel child processes are reaped cleanly.
FROM debian:13-slim

LABEL org.opencontainers.image.source="https://github.com/vibeidle/morning"

ARG TARGETARCH

# Install gosu from Debian packages so the build does not access GitHub or other download sites.
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates tzdata curl gosu; \
    rm -rf /var/lib/apt/lists/*; \
    groupadd -r -g 1000 morning; \
    useradd --no-log-init -r -u 1000 -g morning -m -d /home/morning morning; \
    mkdir -p /data; \
    chown morning:morning /data /home/morning

COPY deploy/docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
COPY dist/linux_${TARGETARCH}/morning /usr/local/bin/morning

RUN chmod 0755 /usr/local/bin/docker-entrypoint.sh /usr/local/bin/morning

# Use /data as the service directory and listen on all addresses; MORNING_PUBLIC_URL is optional.
# An empty MORNING_LOG_DIR sends both JSON log streams to stderr for docker logs.
ENV MORNING_HOME=/data \
    MORNING_HTTP_ADDR=0.0.0.0:5031 \
    MORNING_LOG_DIR=""

WORKDIR /data
EXPOSE 5031

# Check only HTTP process liveness on MORNING_HTTP_ADDR, not the database or message path.
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD ["sh", "-c", "curl -fsS \"http://127.0.0.1:${MORNING_HTTP_ADDR##*:}/health\" >/dev/null || exit 1"]

ENTRYPOINT ["docker-entrypoint.sh"]
CMD ["morning", "server"]
