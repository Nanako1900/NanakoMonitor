# Stage 1: Build frontend assets
FROM node:22-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

# Stage 2: Build Go panel server binary (CGO_ENABLED=0, pure Go SQLite, without testoauth tag)
FROM golang:1.26-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY web/embed.go ./web/embed.go
COPY --from=web-builder /src/web/dist ./web/dist
# Optional build-arg override; when omitted (e.g. Coolify default builds), Go uses
# the single source of truth defined in internal/version/version.go.
ARG VERSION=""
RUN if [ -n "${VERSION}" ]; then \
        CGO_ENABLED=0 go build -trimpath \
            -ldflags="-s -w -X github.com/Nanako1900/NanakoMonitor/internal/version.Version=${VERSION}" \
            -o /out/nanako-server ./cmd/nanako-server; \
    else \
        CGO_ENABLED=0 go build -trimpath \
            -ldflags="-s -w" \
            -o /out/nanako-server ./cmd/nanako-server; \
    fi

# Stage 3: Minimal runtime image
FROM alpine:3.23
RUN apk add --no-cache ca-certificates tzdata && mkdir -p /data/backups
COPY --from=go-builder /out/nanako-server /usr/local/bin/nanako-server

ENV DATA_DIR=/data \
    PORT=8080

VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- "http://127.0.0.1:${PORT:-8080}/healthz" >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/nanako-server"]
