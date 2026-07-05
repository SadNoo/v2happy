# Docker Images Status

Date: 2026-06-28

This document tracks the VMess single-port backend Docker images created during development.

Time source: `docker image inspect .Created` on the test build server. The Docker raw time is `EDT -0400`; Shanghai time is Docker time plus 12 hours.

## Current Direction

Stable rollback image:

`sadno/v2c3:latest`

Current memory test image:

`sadno/v2m1:latest`

Reason:

- Go 1.15.15 / V2Ray 4.32.1 line is still the stable baseline.
- `v2c3` includes the v2c2 fixes plus retiring-user traffic cursor grace cleanup.
- `v2m1` is based on `v2c3`, adds memory diagnostics, and uses conservative memory policy values.
- New-Go and V2Ray v5 experiments are paused because the feedback showed runtime failures.

## Image Table

| Image | Docker Created Time | Shanghai Time | Size | Status | Feedback |
| --- | --- | --- | --- | --- | --- |
| `sadno/v2codex:latest` | 2026-06-26 11:35:21 -0400 | 2026-06-26 23:35:21 | 44,120,320 bytes | Deprecated | Feedback received: early image had DB scan issue such as `node_speedlimit` decimal scan. Do not use. |
| `sadno/v2codextest:latest` | 2026-06-26 12:12:00 -0400 | 2026-06-27 00:12:00 | 44,120,320 bytes | Historical test | Feedback received indirectly through later test versions. Superseded. |
| `sadno/v2codextest1.0:latest` | 2026-06-27 03:11:42 -0400 | 2026-06-27 15:11:42 | 44,139,606 bytes | Historical good baseline | Feedback received: used as the better base after later tests; became the basis for `sadno/v2c`. |
| `sadno/v2codextest2.0:latest` | 2026-06-27 03:24:29 -0400 | 2026-06-27 15:24:29 | 44,147,665 bytes | Historical test, not main | Feedback received: later decision was to return to the 1.0 base instead of making this official. |
| `sadno/v2codextest3.0:latest` | 2026-06-27 03:43:15 -0400 | 2026-06-27 15:43:15 | 44,151,861 bytes | Historical performance test | Feedback not needed now. Superseded by later discussion and not current main line. |
| `sadno/v2codextest4.0:latest` | 2026-06-27 04:10:36 -0400 | 2026-06-27 16:10:36 | 44,164,122 bytes | Historical multi-node test | Feedback partially received through review/testing. Multi-node work was absorbed into later images. |
| `sadno/v2c:latest` | 2026-06-26 13:56:56 -0400 | 2026-06-27 01:56:56 | 44,135,829 bytes | Old formal image | Feedback received: made official from the 1.0 base. Kept as rollback reference. |
| `sadno/v2c2:latest` | 2026-06-27 08:34:36 -0400 | 2026-06-27 20:34:36 | 44,163,939 bytes | Superseded by v2c3 | Feedback not required now. It contains the first batch fixes and online report default 60 seconds. |
| `sadno/v2c3:latest` | 2026-06-27 09:12:43 -0400 | 2026-06-27 21:12:43 | 44,165,256 bytes | Current main line | Feedback needed: continue 24-hour and 1-month test. This is the image we return to now. |
| `sadno/v2m1:latest` | 2026-06-27 15:27:32 -0400 | 2026-06-28 03:27:32 | 38,229,187 bytes / Docker list 154MB | Current memory test | Feedback needed: 24-hour memory curve and speed comparison. Based on v2c3, with `connIdle=240`, `bufferSize=256`, memory diagnostics, Go 1.15.15, V2Ray 4.32.1. |
| `sadno/v2c4:latest` | 2026-06-27 09:59:36 -0400 | 2026-06-27 21:59:36 | 43,282,543 bytes | Paused / abandoned for now | Feedback received: new Go line is not accepted for now. Go 1.16.15 can start, but we are returning to v2c3. |
| `sadno/v2sad:latest` | 2026-06-27 10:22:11 -0400 | 2026-06-27 22:22:11 | 59,267,381 bytes | Paused / broken test | Feedback received: V2Ray 5.49.0 + Go 1.26.4 panics at inbound startup: `environment.ProxyEnvironment: missing method NarrowScope`. Do not use now. |
| `sad/v2sad:latest` | 2026-06-27 10:22:11 -0400 | 2026-06-27 22:22:11 | 59,267,381 bytes | Wrong local tag | Typo image name. Not the intended Docker Hub namespace. Ignore. |

## Current Test Target

Use this image for the current test:

```bash
sadno/v2m1:latest
```

Suggested single-node command:

```bash
docker run -d --name=v2 \
  -e speedtest=0 \
  -e api_port=2333 \
  -e PANELTYPE=0 \
  -e usemysql=1 \
  -e downWithPanel=0 \
  -e MYSQLHOST="database_ip" \
  -e MYSQLDBNAME="sspanel" \
  -e MYSQLUSR="database_user" \
  -e MYSQLPASSWD="database_password" \
  -e MYSQLPORT=3306 \
  --network=host \
  --restart=always \
  --memory="1000m" \
  --memory-swap="2g" \
  --log-opt max-size=10m \
  --log-opt max-file=3 \
  -e node_id=37 \
  sadno/v2m1:latest
```

Suggested multi-node command:

```bash
docker run -d --name=v2 \
  -e speedtest=0 \
  -e api_port=2333 \
  -e PANELTYPE=0 \
  -e usemysql=1 \
  -e downWithPanel=0 \
  -e MYSQLHOST="database_ip" \
  -e MYSQLDBNAME="sspanel" \
  -e MYSQLUSR="database_user" \
  -e MYSQLPASSWD="database_password" \
  -e MYSQLPORT=3306 \
  --network=host \
  --restart=always \
  --memory="1000m" \
  --memory-swap="2g" \
  --log-opt max-size=10m \
  --log-opt max-file=3 \
  -e node_id=37,38 \
  sadno/v2m1:latest
```

## Feedback Needed For v2m1

- 24-hour memory stability.
- Speed comparison versus `sadno/v2c3`.
- 1-month long run stability.
- Online user report accuracy.
- User traffic report.
- Node traffic report.
- Device limit / `disconnect_ip` behavior.
- Multi-node behavior when using `node_id=37,38`.

## Stable Rollback

Use `sadno/v2c3:latest` if the memory test image causes any speed, connection, or reporting regression.

## Paused Lines

Do not continue these unless explicitly restarted:

- New Go test line: `sadno/v2c4`.
- V2Ray v5 migration line: `sadno/v2sad`.
