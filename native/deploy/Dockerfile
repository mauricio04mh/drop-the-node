# One node. Built from native/: deploy/cluster.sh build
FROM golang:1.26.8-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /out/ ./cmd/...

FROM alpine:3.22
RUN adduser -D -u 10001 dtn && install -d -o dtn /data
COPY --from=build /out/ /usr/local/bin/
USER dtn
VOLUME /data
ENTRYPOINT ["dtn-store"]
