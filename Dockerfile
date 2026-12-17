# ── Stage 1: Build ────────────────────────────────────────────────────────────
FROM golang:1.23-alpine AS builder

# No CGO needed — modernc.org/sqlite is pure Go
ENV CGO_ENABLED=0 GOOS=linux GOARCH=amd64

WORKDIR /build

# Cache dependencies first
COPY go.mod go.sum ./
RUN go mod download

# Copy source
COPY . .

# Build a statically-linked binary with embedded templates and static assets
RUN go build -trimpath -ldflags="-s -w" -o /build/inventory ./cmd/server

# ── Stage 2: Runtime ──────────────────────────────────────────────────────────
FROM alpine:3.21.0

LABEL org.opencontainers.image.title="AssetFlow" \
      org.opencontainers.image.description="Self-hosted white-label IT asset and accessory lifecycle tracker"

# ca-certificates for outbound TLS; tzdata for local timezone timestamps
RUN apk --no-cache add ca-certificates tzdata

# Non-root user with UID/GID 1000 for mounted volume ownership
RUN addgroup -S -g 1000 inventory && adduser -S -u 1000 -G inventory inventory

WORKDIR /app

# Copy binary from builder (templates & static assets are embedded)
COPY --from=builder /build/inventory .

# Directories for mounted volumes (owned by UID/GID 1000)
RUN mkdir -p /data /photos && \
    chown -R inventory:inventory /data /photos /app

USER inventory

EXPOSE 8080

HEALTHCHECK --interval=15s --timeout=3s --start-period=10s --retries=3 \
  CMD wget -qO- http://127.0.0.1:8080/healthz >/dev/null || exit 1

ENTRYPOINT ["/app/inventory"]
