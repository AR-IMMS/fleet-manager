# syntax=docker/dockerfile:1.7

FROM alpine:3.22 AS otelcol
ARG OTELCOL_VERSION=0.2.2
ARG OTELCOL_SHA256=6225d559c09b04176f2cb69805e4d43a2b6369602a51ebc0f34660843a69eeee
RUN apk add --no-cache ca-certificates wget \
    && wget -O /tmp/collector.tar.gz "https://github.com/AR-IMMS/telemetry-agent/releases/download/collector-v${OTELCOL_VERSION}/ar-imms-otelcol_${OTELCOL_VERSION}_linux_amd64.tar.gz" \
    && echo "${OTELCOL_SHA256}  /tmp/collector.tar.gz" | sha256sum -c - \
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
