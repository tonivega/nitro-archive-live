# syntax=docker/dockerfile:1
# Copyright (c) 2026 Antonio Vega Alvarez
# Licensed under the Apache License, Version 2.0.
# https://github.com/tonivega/nitro-archive-live - nar@nitrobutton.com

ARG GO_VERSION=1.23

FROM golang:${GO_VERSION}-alpine AS base
ENV CGO_ENABLED=0
WORKDIR /src
RUN apk add --no-cache git
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY . .

# Test stage: go vet, the full test suite, and the 100 MiB PRNG integrity
# round trip. A results banner is always printed. The compile stages copy the
# marker produced here, so nothing is compiled unless every test passed.
FROM base AS test
ARG TEST_TIMEOUT=30m
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    TEST_TIMEOUT="${TEST_TIMEOUT}" TESTS_PASSED_MARKER=/tests-passed sh ./scripts/run-tests.sh

# Distribution stage: cross-compile every supported platform.
FROM base AS dist
# Tests always run before compiling.
COPY --from=test /tests-passed /tests-passed
ARG VERSION=v1.0.0-dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    set -eu; \
    mkdir -p /out; \
    for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do \
        goos="${target%/*}"; \
        goarch="${target#*/}"; \
        name="nitro-archive-live-${goos}-${goarch}"; \
        if [ "${goos}" = "windows" ]; then name="${name}.exe"; fi; \
        echo "building ${name} (${VERSION})"; \
        if GOOS="${goos}" GOARCH="${goarch}" go build -trimpath \
                -ldflags "-s -w -X main.programVersion=${VERSION}" \
                -o "/out/${name}" ./cmd/nitro-archive-live; then \
            echo "built ${name}"; \
        else \
            echo "warning: target ${target} is not supported by this source tree and was skipped" >&2; \
            rm -f "/out/${name}"; \
        fi; \
    done; \
    hostbin="/out/nitro-archive-live-$(go env GOHOSTOS)-$(go env GOHOSTARCH)"; \
    if [ -f "${hostbin}" ]; then cp "${hostbin}" /out/nitro-archive-live; fi

# Single-platform stage for `docker build --platform ...`.
FROM base AS singleplatform
# Tests always run before compiling.
COPY --from=test /tests-passed /tests-passed
ARG VERSION=v1.0.0-dev
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    GOOS="${TARGETOS:-linux}" GOARCH="${TARGETARCH:-amd64}" \
    go build -trimpath -ldflags "-s -w -X main.programVersion=${VERSION}" \
    -o /out/nitro-archive-live ./cmd/nitro-archive-live

FROM scratch AS artifact
COPY --from=dist /out/ /

FROM scratch AS binary
COPY --from=singleplatform /out/nitro-archive-live /nitro-archive-live
