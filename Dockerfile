# syntax=docker/dockerfile:1

FROM golang:1.26-bookworm AS dev

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    curl \
    git \
    tzdata \
    && rm -rf /var/lib/apt/lists/*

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
