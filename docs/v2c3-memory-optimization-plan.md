# sadno/v2c3 Memory Optimization Plan

Date: 2026-06-28
Current line: `sadno/v2c3:latest`
Status: analysis only, no code changes in this document

## Current Problem

Observed production behavior:

- Startup / early runtime memory: about 80 MB
- Less than 24 hours later: about 600 MB
- Other backend on the same machine: about 150 MB

This gap is too large. We should treat it as a real production problem, but we should not assume the cause before measuring. In Go services, `docker stats` can show:

- live Go heap
- idle Go heap not returned to OS
- V2Ray connection buffers
- long-lived goroutines / old connections
- runtime pools
- leaked maps or counters
- cgroup accounting including file/cache in some cases

The first task is to distinguish which one is growing.

## Most Likely Sources

### 1. V2Ray Per-Connection Buffer Policy

Current V2Ray 4.32.1 policy defaults to a large per-connection buffer on amd64.

Relevant code:

- `features/policy/policy.go`
- `transport/pipe/pipe.go`
- `transport/pipe/impl.go`

Important details:

- `SessionDefault()` uses `ConnectionIdle = 300s`.
- Default buffer on amd64 is `512 * 1024`.
- Each proxied connection creates pipe objects.
- A single user may have multiple TCP connections.
- 100 online users does not mean only 100 TCP connections.

Risk:

If many clients keep many idle or slow connections open, memory can climb without being a classic leak.

Optimization options:

1. Set `policy.levels.0.bufferSize` lower in generated config.
2. Test values:
   - `64` means 64 KB per connection
   - `128` means 128 KB per connection
   - `256` means 256 KB per connection
3. Reduce `connIdle` from 300 seconds to 120 or 180 seconds.

Expected impact:

High. This is one of the most direct ways to reduce memory under many concurrent connections.

Risk:

Medium. If buffer is too small, very slow clients or high-latency paths may see reduced throughput. It should be tested gradually.

Recommended first test:

- `bufferSize = 128`
- `connIdle = 180`

### 2. Go 1.15 RSS Not Returning Memory Quickly

Current project uses:

```text
go 1.15
```

New Go / V2Ray v5 experiments are currently paused. For `v2c3`, we are staying on this line.

In Go 1.15, freed heap can remain visible in RSS for a long time depending on the kernel and runtime behavior. That means:

- Go heap may already be free internally
- `docker stats` can still show high memory
- the number may look like a leak even when reusable heap is stable

Optimization options:

1. Add runtime env:

```text
GODEBUG=madvdontneed=1
```

This encourages Go to return freed memory to the OS in a way Docker/RSS reflects more clearly.

2. Add runtime env:

```text
GOGC=50
```

This makes GC more aggressive than the default 100.

Expected impact:

Medium to high if the problem is RSS retention rather than live heap growth.

Risk:

- `GODEBUG=madvdontneed=1`: usually safe, may slightly increase CPU.
- `GOGC=50`: lower memory, higher CPU.

Important:

`GOMEMLIMIT` is not useful for the current Go 1.15 build. It is a newer Go feature and should not be counted on for `v2c3`.

### 3. V2Ray User Traffic Counters Are Never Unregistered

Current traffic reporting uses V2Ray stats counters:

- `app/dispatcher/default.go`
- `app/stats/stats.go`
- `app/sspanel/app.go`

The dispatcher creates counters when a user has traffic:

```text
user>>>sspanel-user-ID>>>traffic>>>uplink
user>>>sspanel-user-ID>>>traffic>>>downlink
```

The stats manager supports `UnregisterCounter`, but the SSPanel backend currently reads counters with `GetCounter()` and does not unregister them.

Why this matters:

- Every user who ever has traffic can leave two counters behind.
- Removed users are pruned from `lastTraffic`, but the V2Ray stats manager can still keep old counter names.
- Multi-node mode doubles the namespace by node id.

Expected impact:

Medium. A counter is small, but string keys and map overhead can accumulate over long runtime and many historical users.

Risk:

High if implemented incorrectly.

Important danger:

Do not unregister a counter while an active connection still holds the counter pointer. If that happens, the connection can keep adding traffic into an unregistered counter, and later traffic report may miss traffic.

Safe design:

1. Keep counters for current allowed users.
2. Keep counters for `retiringUsers`.
3. After retiring grace expires and no traffic appears, read final value.
4. Then unregister both uplink and downlink counter names.
5. Log how many counters were unregistered.

Better diagnostic before changing:

Add internal log:

```text
stats_counters_total=N
stats_user_counters=N
```

If counter count keeps rising while online users stay stable, this is confirmed.

### 4. Old Inbound Handlers And Existing Connections

Relevant code:

- `app/sspanel/app.go`
- `app/proxyman/inbound/inbound.go`
- `app/proxyman/inbound/always.go`
- `proxy/vmess/inbound/inbound.go`

The current backend removes and closes the old inbound handler when users change.

Good:

- `RemoveHandler()` calls `handler.Close()`.
- The listening socket and mux server are closed.

Remaining issue:

Existing accepted connections can still hold references to old VMess handler data until those connections exit. If user list changes frequently, multiple old handler generations may coexist temporarily.

Why this matters:

- A handler contains VMess validator state.
- It contains user email maps.
- It contains session history.
- Each old connection can keep goroutines and buffers alive.

Optimization options:

1. Avoid full inbound rebuild if only `disconnect_ip` changed.
2. Update disconnect map separately from VMess auth user list.
3. Rebuild inbound only when UUID, port, alterID, or transport settings changed.
4. Add generation metrics:
   - inbound rebuild count
   - currently active connections
   - old generation close count

Expected impact:

Medium to high if the panel user list changes often.

Risk:

Low to medium. This must preserve strict auth behavior: user enable, class, group, expiry, and transfer limit still need to remove auth access.

### 5. `aliveIPs` Map Can Grow Between Reports Or During DB Failure

Relevant code:

- `RecordAliveIP()`
- `drainAliveIP()`
- `restoreAliveIP()`
- `uploadAliveIP()`

Current behavior:

- Every accepted connection records `userID -> IP`.
- Successful alive_ip report drains the map.
- Failed upload restores the old map.

Why this matters:

- If MySQL alive_ip insert fails repeatedly, the map can keep old entries and new entries.
- If many users rotate IPs quickly, the map grows until report succeeds.

Expected impact:

Usually low to medium. With normal 60-second alive_ip upload, this should not explain 600 MB by itself.

Optimization options:

1. Add global cap for alive IP records per node per interval.
2. Add per-user cap, for example 8 or 16 IPs.
3. If upload fails repeatedly, keep only the latest bounded set.
4. Add metric:

```text
alive_ip_pending_users=N
alive_ip_pending_records=N
```

Risk:

Low. Device limit uses `disconnect_ip` from panel, not `aliveIPs` directly. Capping alive_ip records may reduce panel-side diagnostic detail but should not bypass auth.

### 6. `retiringUsers` Grace Window

v2c3 added:

```text
retiringTrafficGraceReports = 5
```

With a 60-second traffic interval, removed users remain in retiring state for about 5 minutes after their last observed traffic.

Why it exists:

It prevents losing tail traffic from old connections after a user is removed from the allowed list.

Memory impact:

Normally low. It stores compact traffic counter names, not passwords.

Possible issue:

If many users are removed frequently and continue sending traffic, retiring users can stay longer.

Optimization options:

1. Keep the grace behavior.
2. Add an absolute max age, for example 30 minutes.
3. Log:

```text
retiring_users=N
retiring_last_traffic_cursors=N
```

Risk:

Low if max age is long enough. Too short can miss tail traffic.

### 7. User Cache And Inbound User Copies

Current memory-saving behavior already exists:

- `passwd` is cleared after UUID calculation.
- `disconnect_ip` raw string is cleared after parsing.
- `users` map keeps compact traffic-only structs.

Remaining possible improvement:

The code still keeps these user representations:

- `cachedUsers`
- `users`
- `inboundUsers`
- VMess handler internal user validator
- VMess `usersByEmail`
- V2Ray stats counter names

Expected impact:

Medium for thousands of users, especially with multi-node.

Optimization options:

1. Remove or reduce `inboundUsers` storage if restore path can be redesigned.
2. Store only fingerprint/compact auth data where possible.
3. Avoid rebuilding full `protocol.User` slices except when auth list changes.
4. Avoid storing raw `RawOptions` if not needed after parse.

Risk:

Medium. Must not break restore-on-failure behavior.

### 8. Logging Volume And Docker Log Buffer

The current backend logs every sync summary. Docker logs are configured with max-size/max-file in deployment commands, which is good.

Memory risk:

Low in app memory, but high log volume can affect disk and Docker daemon behavior.

Optimization options:

1. Keep sync summary at INFO.
2. Add memory metrics only every N syncs, not every sync, unless debug is enabled.
3. Avoid logging huge error strings or SQL payloads.

### 9. Database Behavior

DB writes do not directly explain Go memory jumping from 80 MB to 600 MB, but DB stalls can indirectly increase memory:

- traffic upload blocked
- alive_ip upload blocked
- more connections remain open while sync is delayed
- maps restored after upload failure

Current pool:

- max open conns: 4
- max idle conns: 2
- conn max lifetime: 5 minutes

Optimization options:

1. Keep small pool for memory.
2. Add metrics for DB operation duration.
3. Add consecutive failure counters.
4. If alive_ip insert fails, do bounded restore.

Risk:

Low.

## Diagnostics Needed Before Changing Behavior

To avoid guessing, the next test image should add lightweight memory diagnostics.

Recommended log every 5 minutes:

```text
mem_alloc
mem_heap_alloc
mem_heap_inuse
mem_heap_idle
mem_heap_released
mem_sys
num_gc
goroutines
stats_counters_total
stats_user_counters
alive_ip_pending_users
alive_ip_pending_records
retiring_users
last_traffic_cursors
cached_users
inbound_users
inbound_rebuilds
```

How to interpret:

- If `heap_alloc` grows with RSS: real live memory growth.
- If `heap_alloc` is stable but RSS grows: Go/runtime RSS retention or buffer pool behavior.
- If `stats_user_counters` grows forever: counter lifecycle issue.
- If `goroutines` grows forever: connection/goroutine leak or long-lived connections.
- If `alive_ip_pending_records` grows: alive_ip upload failure or too many IP rotations.
- If `inbound_rebuilds` grows often: old handler generations may be contributing.

Host commands useful during testing:

```bash
docker stats v2 --no-stream
docker exec v2 sh -c 'cat /proc/1/status | egrep "VmRSS|VmHWM|VmSize|Threads"'
docker exec v2 sh -c 'cat /proc/1/statm'
docker exec v2 sh -c 'cat /proc/1/smaps_rollup 2>/dev/null | egrep "Rss|Pss|Private|Swap" || true'
```

## Optimization Priority

### Batch 1: Lowest Risk / Highest Signal

1. Add periodic memory and internal map/counter diagnostics.
2. Add Docker/runtime env support:
   - `GODEBUG=madvdontneed=1`
   - optional `GOGC=50`
3. Lower V2Ray policy buffer:
   - start with `bufferSize=128`
4. Lower idle timeout:
   - start with `connIdle=180`

Why first:

These changes are easy to test, easy to roll back, and directly target the biggest likely sources.

### Batch 2: Counter Lifecycle

1. Add stats counter count metrics.
2. Unregister counters only after retiring grace is complete.
3. Never unregister counters for current allowed users.
4. Never unregister counters for users still in retiring grace.

Why second:

This may fix long-run growth, but traffic accounting must be protected.

### Batch 3: Inbound Rebuild Reduction

1. Separate auth-list changes from `disconnect_ip` changes.
2. Rebuild inbound only when VMess auth material changes.
3. Keep device-limit changes in the runtime reject map.

Why third:

It reduces old handler generations and VMess user map churn.

### Batch 4: Alive IP Bounds

1. Per-user alive IP cap.
2. Per-node alive IP cap per reporting interval.
3. Bounded restore after upload failure.

Why fourth:

It protects against unusual IP churn and DB failure without changing auth.

### Batch 5: Larger Architecture Change

Replace V2Ray stats-manager-based per-user accounting with a custom SSPanel runtime traffic collector.

Possible design:

- when VMess request is accepted, parse generated email into node/user id
- attach lightweight atomic per-user counters directly in SSPanel runtime
- report and reset those counters from SSPanel app
- disable V2Ray user stats counters

Expected impact:

Potentially high. It removes string-based global V2Ray stats counters from the hot path.

Risk:

High. This touches traffic accounting deeply and needs careful validation against user traffic and node traffic reports.

This should not be the first fix unless diagnostics prove stats manager is the main problem.

## Recommended Next Test Image Direction

For the next memory-focused test image based on `sadno/v2c3`, I recommend:

1. Keep V2Ray 4.32.1 and Go 1.15 line.
2. Add memory diagnostics.
3. Add `GODEBUG=madvdontneed=1`.
4. Add optional `GOGC=50`.
5. Set policy:

```json
"policy": {
  "levels": {
    "0": {
      "connIdle": 180,
      "uplinkOnly": 1,
      "downlinkOnly": 1,
      "statsUserUplink": true,
      "statsUserDownlink": true,
      "bufferSize": 128
    }
  },
  "system": {
    "statsInboundUplink": false,
    "statsInboundDownlink": false,
    "statsOutboundUplink": false,
    "statsOutboundDownlink": false
  }
}
```

6. Do not change traffic accounting logic yet.
7. Run 24-hour comparison against current `sadno/v2c3`.

Success target:

- Memory should stabilize near 150 MB to 250 MB under the same traffic.
- If RSS remains high but heap is low, tune runtime env.
- If heap keeps growing, use the added metrics to identify the owning structure.

## Current Best Guess

The most likely explanation is a combination of:

1. large V2Ray per-connection buffers,
2. Go 1.15 RSS retention,
3. long-lived old connections after inbound rebuilds,
4. stats counters not being unregistered over long runtime.

The first next move should be a diagnostic + buffer/GC test image, not a large rewrite.

