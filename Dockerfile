# syntax=docker/dockerfile:1
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY pkg/sdk/go.mod pkg/sdk/
RUN go mod download
COPY . .
ARG VERSION=dev
ARG COMMIT=none
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X cocon.xebi.io/internal/version.Version=${VERSION} -X cocon.xebi.io/internal/version.Commit=${COMMIT}" \
    -o /out/cocon ./cmd/cocon
# The blob directory must exist in the image so that a new volume mounted
# there is owned by the nonroot user (uid 65532).
RUN mkdir -p /out/data/blobs

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/cocon /usr/local/bin/cocon
COPY --from=build --chown=65532:65532 /out/data /data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/cocon"]
CMD ["serve", "--role=all"]
