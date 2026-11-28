# Select the Go toolchain version used by the builder stage.
ARG GO_VERSION=1.27.4

# Compile Leoxy in a dedicated builder stage.
FROM golang:${GO_VERSION}-bookworm AS builder

# Set the module workspace.
WORKDIR /app/app

# Copy module manifests separately to cache dependency downloads.
COPY app/go.mod app/go.sum ./
# Download Go dependencies.
RUN go mod download

# Copy repository source and documentation into the builder.
WORKDIR /app
COPY . .

# Build a static Linux executable without the Go workspace file.
WORKDIR /app/app
RUN GOWORK=off CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/leoxy ./cli

# Use a small Debian runtime image instead of the full Go toolchain image.
FROM debian:bookworm-slim

# Listen on all container interfaces and use HTTP port 80 by default.
ENV LEOXY_HOST=0.0.0.0 PORT=80

# Patch installed packages, install the certificate store and health-check client,
# create the runtime account, and prepare writable directories.
RUN apt-get update \
    && apt-get upgrade -y --no-install-recommends \
    && apt-get install -y --no-install-recommends ca-certificates wget \
    && apt-get clean \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --system --gid 10001 leoxy \
    && useradd --system --uid 10001 --gid leoxy --no-create-home leoxy \
    && mkdir -p /app/leoxy /app/log /app/docs/html \
    && chown -R leoxy:leoxy /app

# Set the runtime working directory.
WORKDIR /app

# Copy the executable and bundled HTML documentation from the builder.
COPY --from=builder /out/leoxy /usr/local/bin/leoxy
COPY --from=builder --chown=leoxy:leoxy /app/docs/html /app/docs/html

# Run the service without root privileges.
USER 10001:10001

# Document the HTTP service port.
EXPOSE 80

# Ask the process to shut down gracefully when the container stops.
STOPSIGNAL SIGTERM

# Check the service's local liveness endpoint.
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null "http://127.0.0.1:${PORT:-80}/health/live" || exit 1

# Launch Leoxy when the container starts.
ENTRYPOINT ["/usr/local/bin/leoxy"]
