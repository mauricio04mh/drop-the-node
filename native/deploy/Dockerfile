# One node. Built from native/: deploy/cluster.sh build
FROM golang:1.26.8-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /out/ ./cmd/...

# The tools that break the network of a node. They run in a container of their
# own that enters it, so nodes need no privileges and do not carry them.
FROM alpine:3.22 AS faults
RUN apk add --no-cache nftables iproute2-tc

FROM alpine:3.22 AS node
RUN adduser -D -u 10001 dtn && install -d -o dtn /data /etc/dtn/tls
COPY --from=build /out/ /usr/local/bin/
USER dtn
VOLUME /data
ENTRYPOINT ["dtn-node"]
