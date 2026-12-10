FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine AS build
ARG TARGETOS
ARG TARGETARCH

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-$(go env GOHOSTARCH)} \
  go build -trimpath -ldflags="-s -w" -o /out/solax ./cmd/solax

FROM --platform=$BUILDPLATFORM alpine:3.22.0 AS runtime-layout
RUN adduser -D -u 1000 solax \
  && mkdir -p /data \
  && chown solax:solax /data

FROM alpine:3.22.0
COPY --from=runtime-layout /etc/passwd /etc/group /etc/
COPY --from=runtime-layout --chown=1000:1000 /data /data
COPY --from=runtime-layout --chown=1000:1000 /home/solax /home/solax
COPY --from=build --chmod=0755 /out/solax /usr/local/bin/solax
COPY --chmod=0755 docker-entrypoint.sh /usr/local/bin/docker-entrypoint.sh

USER solax
WORKDIR /data
EXPOSE 8740
ENTRYPOINT ["/usr/local/bin/docker-entrypoint.sh"]
