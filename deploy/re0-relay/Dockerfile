# syntax=docker/dockerfile:1

FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/re0-relay ./cmd/re0-relay
COPY internal/re0relay ./internal/re0relay
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/re0-relay ./cmd/re0-relay

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -u 10001 relay
USER relay
COPY --from=builder /out/re0-relay /usr/local/bin/re0-relay
EXPOSE 8787
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8787/health >/dev/null 2>&1 || exit 1
ENTRYPOINT ["/usr/local/bin/re0-relay"]
