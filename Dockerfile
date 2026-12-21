# syntax=docker/dockerfile:1.7

# Stage 1: Build static gov binary with zero CGO and reproducible paths.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=none
ARG BUILD_DATE=unknown

WORKDIR /src

# Cache module downloads separately from source changes.
COPY go.mod go.sum ./
RUN go mod download && go mod verify

COPY cmd/ ./cmd/
COPY internal/ ./internal/

RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE}" \
    -o /out/gov ./cmd/gov

# Stage 2: Minimal distroless runtime (non-root uid 65532, no shell, no pkg manager).
FROM gcr.io/distroless/static-debian12:nonroot

LABEL org.opencontainers.image.title="t3-gov" \
      org.opencontainers.image.description="Local resource governor (govd) for coding harnesses" \
      org.opencontainers.image.source="https://github.com/vivekkhimani/t3-gov" \
      org.opencontainers.image.licenses="MIT"

COPY --from=builder --chown=65532:65532 /out/gov /usr/local/bin/gov

USER 65532:65532
ENTRYPOINT ["/usr/local/bin/gov"]
CMD ["version"]
