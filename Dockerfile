# syntax=docker/dockerfile:1

FROM golang:1.24-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=2.0.0-stage0
ARG COMMIT=local
ARG BUILD_TIME=unknown
ARG TARGETOS=linux
ARG TARGETARCH=amd64

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildTime=${BUILD_TIME}" \
    -o /out/mediahub ./cmd/mediahub

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -g 1000 mediahub \
    && adduser -D -u 1000 -G mediahub -h /app mediahub \
    && mkdir -p /app/config /app/data \
    && chown -R mediahub:mediahub /app

WORKDIR /app
COPY --from=builder /out/mediahub /usr/local/bin/mediahub

ENV TZ=Asia/Shanghai \
    MH_HOST=0.0.0.0 \
    MH_PORT=10317 \
    MH_CONFIG_DIR=/app/config \
    MH_DATA_DIR=/app/data \
    MH_LEGACY_UPSTREAM=http://127.0.0.1:10307

EXPOSE 10317

USER 1000:1000

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:${MH_PORT:-10317}/healthz >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/mediahub"]
