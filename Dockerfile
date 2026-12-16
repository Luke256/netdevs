# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG TARGETOS
ARG TARGETARCH
RUN echo "Building netdevs for ${TARGETOS:-linux}/${TARGETARCH:-amd64}" \
    && CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
       go build -trimpath -ldflags="-s -w" -o /out/netdevs .

FROM alpine:3
RUN apk add --no-cache ca-certificates tzdata \
    && mkdir -p /data

WORKDIR /app
COPY --from=builder /out/netdevs /app/netdevs

ENV NETDEVS_ADDR=":8080" \
    NETDEVS_DB="/data/data.db" \
    NETDEVS_SUBNET="192.168.10.0/24" \
    NETDEVS_CACHE_TTL="30s"

VOLUME ["/data"]
EXPOSE 8080

ENTRYPOINT ["/app/netdevs"]
