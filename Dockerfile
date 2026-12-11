# syntax=docker/dockerfile:1.7

FROM alpine:3.22 AS otelcol
RUN apk add --no-cache ca-certificates wget \
    && wget -O /tmp/collector.tar.gz https://github.com/AR-IMMS/telemetry-agent/releases/download/collector-v0.2.0/ar-imms-otelcol_0.2.0_linux_amd64.tar.gz \
    && echo "5600caa81c3a2192c1946a2eae5180769499b1bc790750ec59e3beee31dc2395  /tmp/collector.tar.gz" | sha256sum -c - \
    && tar -xzf /tmp/collector.tar.gz -C /tmp ar-imms-otelcol

FROM golang:1.26.12-alpine3.24 AS build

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
