FROM golang:1.15.15-buster AS builder

ARG V2HAPPY_VERSION=8.5
ARG V2HAPPY_COMMIT=unknown

WORKDIR /src
COPY . .

RUN find . -name '._*' -delete
RUN go test -count=1 ./app/sspanel ./common/sspanelruntime ./common/mux ./proxy/vmess ./proxy/vmess/aead ./proxy/vmess/inbound \
        ./main/jsonlite ./main/configgen ./main/distro/all ./main ./app/stats \
    && if go list -deps ./main | grep -Eq 'infra/conf|proxy/(http|socks|trojan|vless|shadowsocks)|transport/internet/(http|kcp|quic|websocket)'; then exit 1; fi \
    && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/v2happy-config ./main/configgen \
    && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
        -ldflags="-s -w -X v2ray.com/core/app/sspanel.backendVersion=${V2HAPPY_VERSION} -X v2ray.com/core/app/sspanel.backendCommit=${V2HAPPY_COMMIT}" \
        -o /out/v2happy ./main

FROM debian:11-slim

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/*

COPY --from=builder /out/v2happy /usr/local/bin/v2happy
COPY --from=builder /out/v2happy-config /usr/local/bin/v2happy-config
COPY docker/v2lite/entrypoint.sh /entrypoint.sh

RUN /bin/sh -n /entrypoint.sh \
    && chmod +x /entrypoint.sh \
    && mkdir -p /etc/v2happy

ENV GOGC=20
ENV GODEBUG=madvdontneed=1,scavengepercent=10
ENV NOFILE_MIN=65535
ENV MAX_CONNECTIONS_TOTAL=3000
ENV MYSQLDBNAME=sspanel
ENV MYSQLUSR=root

ENTRYPOINT ["/entrypoint.sh"]
