# syntax=docker/dockerfile:1.7

FROM alpine:3.22 AS otelcol
RUN apk add --no-cache ca-certificates wget \
    && wget -O /tmp/collector.tar.gz https://github.com/AR-IMMS/telemetry-agent/releases/download/collector-v0.1.0/ar-imms-otelcol_0.1.0_linux_amd64.tar.gz \
    && echo "a45c3d9049ee1d6a922d24a0edd8f3cf58e92ccb74f52cdede3224e7ff009b3a  /tmp/collector.tar.gz" | sha256sum -c - \
    && tar -xzf /tmp/collector.tar.gz -C /tmp ar-imms-otelcol

FROM golang:1.26.11-alpine3.23 AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    mkdir -p /out \
    && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" \
    -o /out/fleet-manager ./cmd/fleet-manager

FROM alpine:3.22

RUN apk upgrade --no-cache \
    && apk add --no-cache ca-certificates \
    && addgroup -S -g 65532 app \
    && adduser -S -D -H -u 65532 -G app app

COPY --from=build --chown=65532:65532 /out/fleet-manager /usr/local/bin/fleet-manager
COPY --from=otelcol --chown=65532:65532 /tmp/ar-imms-otelcol /usr/local/bin/ar-imms-otelcol
ENV FLEET_OTELCOL_VALIDATOR_BIN=/usr/local/bin/ar-imms-otelcol

USER 65532:65532
EXPOSE 8081
ENTRYPOINT ["/usr/local/bin/fleet-manager"]
