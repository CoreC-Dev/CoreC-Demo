# syntax=docker/dockerfile:1
FROM golang:1.27.5-bookworm AS build
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
WORKDIR /src/corec
# Both binaries come from the same source revision, including the simulator's own go.mod.
ARG COREC_REV=bef0b6c3f943335883dcedcf9bc109f3d8431f3f
ARG COREC_SHA256=b682bec8367e86f46e4dc26f58415e957771150aebe575f94512bb4ca71f1a6b
RUN curl -fsSL --retry 3 "https://codeload.github.com/CoreC-Dev/CoreC/tar.gz/${COREC_REV}" -o /tmp/corec.tar.gz \
    && echo "${COREC_SHA256}  /tmp/corec.tar.gz" | sha256sum -c - \
    && tar xzf /tmp/corec.tar.gz --strip-components=1 \
    && version="demo-$(printf '%.7s' "$COREC_REV")" \
    && go build -mod=readonly -trimpath -ldflags="-s -w -X main.version=$version -X github.com/CoreC-Dev/CoreC/hub/route.Version=$version" -o /out/corec ./cmd/corec \
    && go -C demo/chained/mock-plc build -mod=readonly -trimpath -ldflags='-s -w' -o /out/mock-plc .

WORKDIR /src/demo
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN go test -mod=readonly ./... && go build -mod=readonly -trimpath -ldflags='-s -w' -o /out/corec-demo .

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends mosquitto \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=build /out/ /usr/local/bin/
COPY --from=build /src/corec/LICENSE /app/LICENSE.CoreC
COPY configs/ ./configs/
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/corec-demo"]
