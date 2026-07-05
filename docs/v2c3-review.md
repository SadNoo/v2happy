# v2c3 Code Review And Memory Optimization Notes

Date: 2026-06-27
Target image: `sadno/v2c3:latest`

## Scope

This review focuses on the SSPanel VMess backend paths that affect authentication, memory usage, online reporting, and traffic reporting:

- inbound user list
- cached user list
- traffic cursor
- alive_ip map
- disconnect_ip map
- multi-node routing
- report timers

## Pass 1: Authentication And User Cache

Result: no authentication bypass found.

The backend computes `VmessUUID` before clearing `Passwd`:

1. load user `id`, `passwd`, and `disconnect_ip` from MySQL
2. compute `VmessEmail`, `VmessUUID`, and traffic counter names
3. clear `Passwd` from the cached runtime struct

Clearing `Passwd` does not remove or change the UUID. The inbound builder and inbound fingerprint read `VmessUUID`, not `Passwd`.

The user list signature still includes `passwd` from MySQL, so a password change on the panel still triggers user reload and inbound rebuild.

## Pass 2: Traffic Cursor And Retiring Users

Finding: fixed in v2c3.

When a user leaves the allowed user list, an existing VMess connection may still be alive for a short time. The backend keeps that user in `retiringUsers` so tail traffic can still be collected.

Before v2c3, one idle report cycle could remove the user from `retiringUsers` and delete `lastTraffic`. If the old connection produced traffic again after that, the tail traffic could be missed.

v2c3 adds `retiringTrafficGraceReports = 5` and a per-user idle counter:

- if tail traffic appears, the idle counter resets to 0
- if no tail traffic appears for 5 consecutive traffic report cycles, the cursor is released

With the default 60 second traffic report interval, this keeps removed-user cursors for about 5 minutes.

Risk: very low memory increase. Only recently removed users with an existing traffic cursor are retained.

## Pass 3: Memory And Runtime Stability

Implemented memory optimizations:

- avoid storing DB email; VMess email is generated from node/user id
- clear cached `Passwd` after UUID generation
- clear cached raw `DisconnectIP` after parsing it into the reject map
- keep compact traffic-only user structs in `users` and `retiringUsers`
- avoid copying a second full inbound user slice
- prune traffic cursors for users that are neither active nor retiring
- keep empty disconnect maps as nil
- allocate alive_ip maps only when needed

No new high-risk bug was found in the reviewed paths.

## Remaining Optional Optimizations

These are not required before v2c3, but may be useful in later performance versions:

1. Replace `trafficUsers()` temporary map with a preallocated append plus duplicate check if retiring users are usually very few.
2. Add debug-level memory stats logging behind an environment flag for production comparison.
3. Add a configurable `retiringTrafficGraceReports` value if different nodes need different tail-traffic retention windows.
4. Consider reducing user-list signature cost later if MySQL CPU becomes the next bottleneck.

## v2c3 Recommendation

Build and test `sadno/v2c3:latest`.

This version is suitable as a test image because it keeps the v2c2 behavior while adding the safer retiring-user cursor grace period and preserving the existing memory optimizations.
