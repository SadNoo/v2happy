# sadno/v2lite:1.0 build runbook

Date: 2026-06-28

This file records the local-only build packaging for `sadno/v2lite:1.0`.
No GitHub push is intended for this test image.

## Docker layout

- Build file: `docker/v2lite/Dockerfile`
- Entrypoint: `docker/v2lite/entrypoint.sh`
- Builder image: `golang:1.15.15-buster`
- Runtime image: `debian:11-slim`
- Runtime binary: `/usr/local/bin/v2happy`
- Runtime config: `/etc/v2happy/config.json`
- Runtime memory env:
  - `GOGC=50`
  - `GODEBUG=madvdontneed=1`

## Entrypoint behavior

The container reads the old SSPanel-style environment variables and writes a
jsonlite config before starting V2Ray:

- `node_id=37` or `node_id=37,38`
- `MYSQLHOST`
- `MYSQLPORT`
- `MYSQLUSR`
- `MYSQLPASSWD`
- `MYSQLDBNAME`
- `PANELTYPE`
- `usemysql`
- `downWithPanel`
- `speedtest`

Default report intervals are all 60 seconds:

- `checkRate`
- `trafficReportSec`
- `aliveIpReportSec`
- `nodeReportSec`
- `onlineReportSec`

## Build command

```bash
COPYFILE_DISABLE=1 tar --exclude='.git' --exclude='tmp_remote_sync' --exclude='.DS_Store' --exclude='._*' -czf /tmp/v2lite1-src.tgz v2lite1
docker build -f docker/v2lite/Dockerfile -t sadno/v2lite:1.0 .
```

The Dockerfile also runs `find . -name '._*' -delete` inside the builder. This
is a guard for Mac-created AppleDouble files if a source tarball is created
without `COPYFILE_DISABLE=1`.

## Smoke test command

```bash
docker run --name v2lite-smoke --rm \
  -e node_id=37 \
  -e MYSQLHOST=127.0.0.1 \
  -e MYSQLDBNAME=sspanel \
  -e MYSQLUSR=root \
  -e MYSQLPASSWD=bad \
  -e PRINT_CONFIG=1 \
  sadno/v2lite:1.0
```

Expected result with a fake database is that config prints successfully,
V2Ray starts, and then the SSPanel app exits with MySQL connection refused.

## 2026-06-28 build result

Build host:

- `remote Debian build host`

Build verification:

- `go test ./main/jsonlite ./main/distro/all ./app/sspanel ./common/sspanelruntime ./proxy/vmess/inbound ./app/stats`
- `go list -deps ./main` module-trim check for full JSON, HTTP, SOCKS, Trojan, VLESS, Shadowsocks, KCP, QUIC, and WebSocket dependencies.
- Smoke test with `node_id=37,38` and fake MySQL.

Smoke test result:

- Config generated `nodeid=37` and `nodeids=[37,38]`.
- V2Ray started as `V2Ray 4.32.1 ... Custom (go1.15.15 linux/amd64)`.
- Fake MySQL failed with expected `connect: connection refused`.

Pushed image:

- Image: `sadno/v2lite:1.0`
- Digest: `sha256:5c2e9dc4ed9879eff5010428f18b1a437b3f1cef7a2f851311f231980679135a`
- Local image ID before push: `sha256:5c2e9dc4ed9879eff5010428f18b1a437b3f1cef7a2f851311f231980679135a`
- Created: `2026-06-28T16:43:53.669017045+08:00`
- Size: `35,986,612 bytes`

Note:

- First full-source transfer from macOS accidentally included `._*` AppleDouble
  files. They caused Go 1.15 to print misleading `cannot find package` errors
  during `go test`.
- The pushed image was built after deleting all `._*` files and after adding the
  builder cleanup guard.

## sadno/v2lite:2.0 plan

Goal:

- Reduce Docker log pressure, CPU usage, and memory churn caused by V2Ray
  connection-level `Info` logs.
- Keep SSPanel backend `Info`, `Warning`, and `Error` logs visible.
- Do not change authentication, traffic reporting, online reporting, block IP,
  detect rules, multi-node behavior, or VMess handling.

Changed connection-level logs from default Info to Debug:

- `proxy/vmess/inbound`: `received request for ...`
- `proxy/vmess/inbound`: normal `connection ends`
- `app/dispatcher`: `default route for ...`
- `proxy/freedom`: `opening connection to ...`
- `proxy/freedom`: normal `connection ends`
- `transport/internet/tcp`: `dialing TCP to ...`
- `app/proxyman/inbound`: normal inbound `connection ends`

Expected effect:

- `LOGLEVEL=info` should still show SSPanel sync/memory/backend messages.
- Per-connection request/routing/dialing/context-canceled lines should no
  longer flood `docker logs`.
- To inspect connection-level details temporarily, run with `-e LOGLEVEL=debug`.

## 2026-06-28 v2lite 2.0 build result

Build host:

- `remote Debian build host`

Build verification:

- Docker build passed `go test ./main/jsonlite ./main/distro/all ./app/sspanel ./common/sspanelruntime ./proxy/vmess/inbound ./app/stats`.
- Docker build passed the dependency-trim check for full JSON, HTTP, SOCKS,
  Trojan, VLESS, Shadowsocks, KCP, QUIC, and WebSocket dependencies.
- Smoke test used `node_id=37,38`, `PRINT_CONFIG=1`, and fake MySQL.

Smoke test result:

- Config generated `nodeid=37` and `nodeids=[37,38]`.
- Default report intervals remained 60 seconds.
- V2Ray started as `V2Ray 4.32.1 ... Custom (go1.15.15 linux/amd64)`.
- Fake MySQL failed with expected `dial tcp 127.0.0.1:3306: connect: connection refused`.

Pushed image:

- Image: `sadno/v2lite:2.0`
- Digest: `sha256:0e6e1a6391a4ae4ebb73f0888f3b6323015081bc751440a859912374f0e83a2e`
- Local image ID before push: `sha256:0e6e1a6391a4ae4ebb73f0888f3b6323015081bc751440a859912374f0e83a2e`
- Created: `2026-06-28T17:46:51.484868545+08:00`
- Size: `35,986,772 bytes`

## sadno/v2lite:3.0 memory test

Goal:

- Continue the V2Ray memory optimization based on the `bufferSize` direction.
- Make memory diagnostics visible even when a MySQL sync fails.
- Add process RSS/HWM fields to the existing Go heap diagnostics.

Changed runtime policy defaults:

- `handshake=4`
- `connIdle=120`
- `uplinkOnly=2`
- `downlinkOnly=5`
- `bufferSize=16`

Changed runtime environment:

- `GOGC=20`
- `GODEBUG=madvdontneed=1,scavengepercent=10`

Changed diagnostics:

- `memoryReportSec` is supported in the generated config.
- Default memory diagnostics interval is now 60 seconds.
- `SSPanel INFO: memory diagnostics` now runs after each sync attempt, including
  failed sync attempts, subject to the interval.
- Diagnostics now include `/proc/self/status` fields:
  - `vm_rss_kb`
  - `vm_hwm_kb`
  - `vm_size_kb`
  - `vm_data_kb`
  - `vm_swap_kb`
  - `proc_threads`

MySQL behavior:

- DSN now includes `timeout=10s`, `readTimeout=15s`, and `writeTimeout=15s`.

Build verification:

- Docker build passed `go test ./main/jsonlite ./main/distro/all ./app/sspanel ./common/sspanelruntime ./proxy/vmess/inbound ./app/stats`.
- Docker build passed the dependency-trim check for full JSON, HTTP, SOCKS,
  Trojan, VLESS, Shadowsocks, KCP, QUIC, and WebSocket dependencies.
- Smoke test used `node_id=37,38`, `PRINT_CONFIG=1`, and fake MySQL.

Smoke test result:

- Config generated `nodeid=37`, `nodeids=[37,38]`, and `memoryReportSec=60`.
- V2Ray started as `V2Ray 4.32.1 ... Custom (go1.15.15 linux/amd64)`.
- Fake MySQL failed with expected `dial tcp 127.0.0.1:3306: connect: connection refused`.

Pushed image:

- Image: `sadno/v2lite:3.0`
- Digest: `sha256:0b20ef42038e9fe6e8cc6112147acc01b750d2515997f3acbb435aed83b6cfbe`
- Local image ID before push: `sha256:0b20ef42038e9fe6e8cc6112147acc01b750d2515997f3acbb435aed83b6cfbe`
- Created: `2026-06-29T00:27:55.740795541+08:00`
- Size: `35,988,417 bytes`
