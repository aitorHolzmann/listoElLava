# syntax=docker/dockerfile:1

FROM golang:1.26-bookworm AS dev

ARG TARGETARCH=amd64
ARG GOLANGCI_LINT_VERSION=2.16.0

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    curl \
    git \
    tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && curl -fsSL "https://github.com/golangci/golangci-lint/releases/download/v${GOLANGCI_LINT_VERSION}/golangci-lint-${GOLANGCI_LINT_VERSION}-linux-${TARGETARCH}.tar.gz" \
    | tar -xz -C /usr/local/bin --strip-components=1 "golangci-lint-${GOLANGCI_LINT_VERSION}-linux-${TARGETARCH}/golangci-lint"

ENV GOPATH=/go \
    GOMODCACHE=/go/pkg/mod \
    GOCACHE=/go/cache \
    HOME=/tmp

RUN mkdir -p /go/pkg/mod /go/cache /go/bin \
    && chmod -R 0777 /go

WORKDIR /workspace

FROM dev AS builder

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/listoellava

FROM gcr.io/distroless/static-debian12:nonroot AS prod

COPY --from=builder /out/server /server

EXPOSE 8080
ENTRYPOINT ["/server"]
