# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=2.1.52
ARG CHANGELOG_B64=""
ARG COMMIT=local
ARG BUILD_TIME=unknown
ARG TARGETOS
ARG TARGETARCH

RUN set -eu; \
    TARGET_OS="${TARGETOS:-linux}"; \
    TARGET_ARCH="${TARGETARCH:-$(go env GOARCH)}"; \
    CGO_ENABLED=0 GOOS="${TARGET_OS}" GOARCH="${TARGET_ARCH}" \
    go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildTime=${BUILD_TIME}" \
    -o /out/mediahub ./cmd/mediahub; \
    ELF_MACH="$(dd if=/out/mediahub bs=1 skip=18 count=2 2>/dev/null | od -An -tx1 | tr -d ' \n')"; \
    case "${TARGET_ARCH}" in \
      amd64) [ "${ELF_MACH}" = "3e00" ] || { echo "FATAL: expected amd64 ELF (3e00), got ${ELF_MACH}" >&2; exit 1; } ;; \
      arm64) [ "${ELF_MACH}" = "b700" ] || { echo "FATAL: expected arm64 ELF (b700), got ${ELF_MACH}" >&2; exit 1; } ;; \
    esac

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata font-wqy-zenhei font-dejavu \
    && addgroup -g 1000 mediahub \
    && adduser -D -u 1000 -G mediahub -h /app mediahub \
    && mkdir -p /app/config /app/data /app/templates /app/static \
    && chown -R mediahub:mediahub /app

WORKDIR /app
COPY --from=builder /out/mediahub /usr/local/bin/mediahub
COPY frontend/templates/ /app/templates/
COPY frontend/static/ /app/static/
COPY frontend/CHANGELOG.md /app/CHANGELOG.md

ARG VERSION=2.1.52
ARG CHANGELOG_B64=""

LABEL io.mediahub.version="${VERSION}" \
      io.mediahub.changelog_b64="${CHANGELOG_B64}"

ENV TZ=Asia/Shanghai \
    MH_HOST=0.0.0.0 \
    MH_PORT=10307 \
    MH_PORTAL_LISTEN=127.0.0.1:10308 \
    MH_EDGE_LISTEN=127.0.0.2:19298 \
    MH_EDGE_UPSTREAM=127.0.0.1:10308 \
    MH_EDGE_TRUSTED=127.0.0.1/32,::1/128 \
    MH_WEBHOOK_BRIDGE_LISTEN=127.0.0.1:10309 \
    MH_WEBHOOK_BRIDGE_UPSTREAM=http://127.0.0.1:10307 \
    MH_LEGACY_UPSTREAM=none \
    MH_CONFIG_DIR=/app/config \
    MH_DATA_DIR=/app/data \
    MH_TEMPLATES_DIR=/app/templates \
    MH_STATIC_DIRS=/app/static \
    MH_CHANGELOG_PATH=/app/CHANGELOG.md

EXPOSE 10307 10308 19298 10309
VOLUME ["/app/config", "/app/data"]

USER 1000:1000

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- http://127.0.0.1:10307/healthz >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/mediahub"]
