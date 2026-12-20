# syntax=docker/dockerfile:1
# Multi-arch image (ADR 0046): the Go build runs on the build machine's
# platform and cross-compiles for TARGETOS/TARGETARCH, so arm64 images build
# without emulation. The runtime image is distroless static, non-root.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY pkg/sdk/go.mod pkg/sdk/
RUN go mod download
COPY . .
ARG VERSION=dev
ARG COMMIT=none
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X cocon.xebi.io/internal/version.Version=${VERSION} -X cocon.xebi.io/internal/version.Commit=${COMMIT}" \
    -o /out/cocon ./cmd/cocon
# The blob directory must exist in the image so that a new volume mounted
# there is owned by the nonroot user (uid 65532).
RUN mkdir -p /out/data/blobs

FROM gcr.io/distroless/static-debian12:nonroot
ARG VERSION=dev
ARG COMMIT=none
LABEL org.opencontainers.image.title="cocon" \
      org.opencontainers.image.description="Self-hosted workflow automation server for engineers and their AI agents" \
      org.opencontainers.image.source="https://github.com/UemitCebi/cocon" \
      org.opencontainers.image.licenses="AGPL-3.0" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}"
COPY --from=build /out/cocon /usr/local/bin/cocon
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/cocon"]
CMD ["serve", "--role=all"]
