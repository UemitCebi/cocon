# syntax=docker/dockerfile:1
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
ARG COMMIT=none
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/UemitCebi/cocon/internal/version.Version=${VERSION} -X github.com/UemitCebi/cocon/internal/version.Commit=${COMMIT}" \
    -o /out/cocon ./cmd/cocon

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/cocon /usr/local/bin/cocon
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/cocon"]
CMD ["serve", "--role=all"]
