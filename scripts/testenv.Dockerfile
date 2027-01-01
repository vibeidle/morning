FROM golang:1.27.5 AS go
FROM postgres:18.7

# Test subprocesses need Go and git; backup/restore uses matching pg_dump/pg_restore, upgrades need curl, and race needs a C compiler.
COPY --from=go /usr/local/go /usr/local/go
ENV PATH="/usr/local/go/bin:${PATH}"
RUN apt-get update && apt-get install -y --no-install-recommends curl gcc git libc6-dev \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /gocache && chmod 0777 /gocache
