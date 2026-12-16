# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM node:22-alpine AS web-build
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS go-build
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY web/embed.go ./web/embed.go
COPY --from=web-build /src/web/dist ./web/dist
RUN set -eux; \
    for arch in amd64 arm64; do \
      GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go build -trimpath \
        -ldflags="-s -w -X main.version=${VERSION}" \
        -o "internal/agentbin/dist/fluxlite-agent-linux-${arch}" ./cmd/fluxlite-agent; \
    done; \
    GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" CGO_ENABLED=0 go build -trimpath \
      -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/fluxlited ./cmd/fluxlited

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
 && mkdir -p /etc/fluxlite /var/lib/fluxlite \
 && chmod 700 /etc/fluxlite /var/lib/fluxlite
COPY --from=go-build /out/fluxlited /usr/local/bin/fluxlited
COPY docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh
RUN chmod 755 /usr/local/bin/fluxlited /usr/local/bin/docker-entrypoint.sh

EXPOSE 7800
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD sh -c 'port="${FLUXLITE_LISTEN:-0.0.0.0:7800}"; port="${port##*:}"; wget -qO /dev/null "http://127.0.0.1:${port}/api/setup/status" || exit 1'

ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
