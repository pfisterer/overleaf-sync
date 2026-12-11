## Stage 1: build
# The build stage runs on the machine that builds (BUILDPLATFORM) and cross-compiles for the target; no cgo, so the binary is static.
# Base images are pinned by tag and digest (the same as the other services of the platform); bump both on purpose.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.24@sha256:b06f2e2c1335c73a9a528db388690cf5190e2d93d1352bfe962ddd2cfc21b968 AS builder
ARG TARGETOS TARGETARCH

RUN apk add --no-cache make

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY Makefile VERSION ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/

RUN CGO_ENABLED=0 BUILD_GOOS=$TARGETOS BUILD_GOARCH=$TARGETARCH make build

## Stage 2: runtime
FROM alpine:3.24.1@sha256:28bd5fe8b56d1bd048e5babf5b10710ebe0bae67db86916198a6eec434943f8b AS final

# Links the package on ghcr.io to this repository, so that the repository's Actions may push to it.
LABEL org.opencontainers.image.source="https://github.com/pfisterer/overleaf-sync"
LABEL org.opencontainers.image.licenses="Apache-2.0"

WORKDIR /app

COPY --from=builder /app/tmp/build/overleaf-sync /app/

# Non-root, numeric so a runtime can enforce it without resolving names. Nothing is written at runtime.
USER 65532:65532
EXPOSE 8080

CMD ["./overleaf-sync"]
