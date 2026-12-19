# Syntax: docker/dockerfile:1
FROM golang:1.27-alpine3.23 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG VERSION=dev
ARG COMMIT=none
ARG DATE=unknown
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags \
    "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${DATE}" \
    -o /out/neroka ./cmd/neroka

# The runtime image keeps a shell and a package manager: she gets full access
# to her container in a later stage.
FROM alpine:3.23
RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -u 10001 -h /data neroka \
    && mkdir -p /data && chown neroka:neroka /data
COPY --from=build /out/neroka /neroka
USER neroka
WORKDIR /data
ENV NEROKA_DATA_DIR=/data \
    NEROKA_LISTEN_ADDR=0.0.0.0:8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1
EXPOSE 8080
ENTRYPOINT ["/neroka"]
