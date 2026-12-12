FROM golang:1.19.13-bookworm AS builder
WORKDIR /src
COPY . .
RUN bash scripts/build-release.sh && tar -xzf dist/x-ui-linux-$(go env GOARCH).tar.gz -C /tmp

FROM debian:12-slim
RUN apt-get update -q && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=builder /tmp/x-ui/ .
VOLUME ["/etc/x-ui"]
CMD ["./x-ui"]
