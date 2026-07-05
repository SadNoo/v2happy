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

## sadno/v2lite:4.0 inbound incremental user update

Reason:

- `sadno/v2lite:3.0` still showed real heap growth during production testing.
- The 4-hour sample had `heap_alloc` around 294 MB to 296 MB with only about
  329 to 354 active connections.
- The same sample showed `inbound_rebuilds=6`, so a likely pressure point was
  repeated full inbound rebuilds when the user list changed.

Goal:

- Keep the same protocol, SSPanel SQL API, Docker interface, and runtime policy
  as `sadno/v2lite:3.0`.
- Avoid full inbound replacement when only the VMess user list changes.
- Preserve full rebuild behavior for initial start, port/listen/security setting
  changes, or incremental update failure.

Changed inbound behavior:

- `nodeRuntime` now keeps the active inbound handler reference.
- When node settings are unchanged and only users changed, the backend tries to
  update the live VMess inbound through V2Ray's `proxy.UserManager`.
- Added users are applied with `AddUser`.
- Removed users are applied with `RemoveUser`.
- Changed UUIDs are handled as remove old user, then add new user.
- Full inbound rebuild remains the fallback if the live handler does not expose
  the expected VMess user manager.
- Full rebuilds call `debug.FreeOSMemory()` after replacement to encourage old
  inbound memory to return to the OS sooner.

Changed VMess validator behavior:

- `TimedUserValidator.Remove` now also clears legacy `userHash` entries that
  point to the removed user.
- This avoids a short stale-auth window after incremental user removal and keeps
  removed user hashes from lingering until the normal validator expiry window.

Changed diagnostics:

- `SSPanel INFO: memory diagnostics` now includes:
  - `inbound_user_updates`
  - `inbound_users_added`
  - `inbound_users_removed`
  - `inbound_users_changed`

Expected production signal:

- `inbound_rebuilds` should stay low after initial startup.
- `inbound_user_updates` should increase when the SSPanel user list changes.
- If heap growth was mainly caused by repeated full inbound rebuilds, `heap_alloc`
  and `vm_rss_kb` should be less likely to jump after normal user-list changes.

Build verification:

- Docker build passed `go test ./main/jsonlite ./main/distro/all ./app/sspanel ./common/sspanelruntime ./proxy/vmess/inbound ./app/stats`.
- Docker build passed the dependency-trim check for full JSON, HTTP, SOCKS,
  Trojan, VLESS, Shadowsocks, KCP, QUIC, and WebSocket dependencies.
- Final Docker `go build` passed with V2Ray 4.32.1 and Go 1.15.15.
- Smoke test used `node_id=37,38`, `PRINT_CONFIG=1`, and fake MySQL.

Smoke test result:

- Config generated `nodeid=37`, `nodeids=[37,38]`, and `memoryReportSec=60`.
- V2Ray started as `V2Ray 4.32.1 ... Custom (go1.15.15 linux/amd64)`.
- Fake MySQL failed with expected `dial tcp 127.0.0.1:3306: connect: connection refused`.

Pushed image:

- Image: `sadno/v2lite:4.0`
- Digest: `sha256:ac209f82aa216e061241ee97462e0ac1fabf41a590a802626e6cd9347d137393`
- Local image ID before push: `sha256:ac209f82aa216e061241ee97462e0ac1fabf41a590a802626e6cd9347d137393`
- Created: `2026-06-30T00:21:08.53119404+08:00`
- Size: `35,993,537 bytes`

## sadno/v2lite:5.0 stats counter cleanup test

Reason:

- `sadno/v2lite:4.0` remained stable through multi-day observation, but
  `stats_user_counters` continued to rise.
- The counter rise did not yet cause heap/RSS growth, but it became the clearest
  next optimization target.

Goal:

- Keep `sadno/v2lite:4.0` behavior as the rollback baseline.
- Only adjust the user traffic stats counter lifecycle.
- Avoid touching VMess protocol behavior, inbound incremental user updates,
  online reporting, alive IP reporting, or SQL API shape.

Changed behavior:

- Added `idleTrafficCounterGraceReports=10`.
- Active users with no open connection and no traffic delta for 10 traffic
  report cycles can have their uplink/downlink stats counters unregistered.
- Users with active connections are never cleaned by this idle-counter path.
- Users with any new traffic reset the idle-counter grace.
- Removed users still use the existing retiring-user traffic cursor grace.
- If an idle counter is unregistered, that user's traffic cursor is reset to
  zero so the next connection starts from a clean counter baseline.

Changed diagnostics:

- `SSPanel INFO: memory diagnostics` now includes:
  - `idle_traffic_counter_users`
- `stats_counters_unregistered` in the sync-completed log now includes both:
  - retiring removed-user counter cleanup
  - idle allowed-user counter cleanup

Expected production signal:

- `stats_user_counters` should grow more slowly, flatten, or decrease when many
  previously active users go idle.
- `idle_traffic_counter_users` may rise while users are waiting for the 10-cycle
  grace window, then fall as counters are unregistered.
- `heap_alloc`, `vm_rss_kb`, and traffic reporting should remain comparable to
  `sadno/v2lite:4.0`.

Build verification:

- Remote source was formatted with Go 1.15.15 `gofmt`.
- Docker build passed `go test ./main/jsonlite ./main/distro/all ./app/sspanel ./common/sspanelruntime ./proxy/vmess/inbound ./app/stats`.
- Docker build passed the dependency-trim check for full JSON, HTTP, SOCKS,
  Trojan, VLESS, Shadowsocks, KCP, QUIC, and WebSocket dependencies.
- Final Docker `go build` passed with V2Ray 4.32.1 and Go 1.15.15.
- Smoke test used `node_id=37,38`, `PRINT_CONFIG=1`, and fake MySQL.

Smoke test result:

- Config generated `nodeid=37`, `nodeids=[37,38]`, and `memoryReportSec=60`.
- V2Ray started as `V2Ray 4.32.1 ... Custom (go1.15.15 linux/amd64)`.
- Fake MySQL failed with expected `dial tcp 127.0.0.1:3306: connect: connection refused`.

Pushed image:

- Image: `sadno/v2lite:5.0`
- Digest: `sha256:3600e39ce4ece5b7bea6cbd00ad023d7eaadc030a77e5a4e8237ff7c3ffd1c0d`
- Local image ID before push: `sha256:3600e39ce4ece5b7bea6cbd00ad023d7eaadc030a77e5a4e8237ff7c3ffd1c0d`
- Created: `2026-07-03T21:39:46.667357181+08:00`
- Size: `35,995,406 bytes`

## sadno/v2lite:5.1 idle counter observe-only test

Reason:

- `sadno/v2lite:5.0` showed excellent memory behavior, but a断流 report
  appeared during testing.
- The source of the disconnects is not yet confirmed.
- 5.1 is designed to separate the idle-counter detection logic from the actual
  `UnregisterCounter` action.

Goal:

- Keep 4.0 and 5.0 under long-term observation.
- Create a diagnostic image that keeps 5.0's idle detection but does not delete
  idle allowed-user traffic counters.
- Determine whether 5.0's disconnects correlate with actual counter unregister.

Changed behavior compared with 5.0:

- Idle allowed-user counters are observed but not unregistered.
- Idle allowed-user traffic cursors are not reset.
- Removed users still use the retiring-user grace cleanup path.
- `stats_counters_unregistered` now only counts actual cleanup, such as
  retiring removed-user counter cleanup.
- New sync-completed log field:
  - `idle_counter_unregister_candidates`

Expected production signal:

- If 5.1 is stable while 5.0 disconnects, the actual idle counter unregister
  action or timing becomes the leading suspect.
- If 5.1 also disconnects, the disconnects are less likely to be caused by
  `UnregisterCounter`.
- `stats_user_counters` may grow more like 4.0 because 5.1 intentionally does not
  delete idle allowed-user counters.
