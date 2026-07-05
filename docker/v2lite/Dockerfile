FROM golang:1.15.15-buster AS builder

WORKDIR /src
COPY . .

RUN find . -name '._*' -delete
RUN go test ./main/jsonlite ./main/distro/all ./app/sspanel ./common/sspanelruntime ./proxy/vmess/inbound ./app/stats
RUN go list -deps ./main | grep -E 'infra/conf|proxy/(http|socks|trojan|vless|shadowsocks)|transport/internet/(kcp|quic|websocket)' && exit 1 || true
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o /out/v2happy ./main

FROM debian:11-slim

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/*

COPY --from=builder /out/v2happy /usr/local/bin/v2happy
COPY docker/v2lite/entrypoint.sh /entrypoint.sh

RUN chmod +x /entrypoint.sh \
    && mkdir -p /etc/v2happy

ENV GOGC=20
ENV GODEBUG=madvdontneed=1,scavengepercent=10

ENTRYPOINT ["/entrypoint.sh"]
