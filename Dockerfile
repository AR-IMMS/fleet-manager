# syntax=docker/dockerfile:1.7

FROM otel/opentelemetry-collector-contrib:0.160.0 AS otelcol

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
COPY --from=otelcol --chown=65532:65532 /otelcol-contrib /usr/local/bin/otelcol-contrib
ENV FLEET_OTELCOL_VALIDATOR_BIN=/usr/local/bin/otelcol-contrib

USER 65532:65532
EXPOSE 8081
ENTRYPOINT ["/usr/local/bin/fleet-manager"]
