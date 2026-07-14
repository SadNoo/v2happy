# v2lite 8.1 change notes

Date: 2026-07-14

Base: v2lite 8.0 (`8004c8280a898f8e6b9f38d602615de2864d8db7`)

## Scope

- Enforce SSPanel destination policy for each VMess Mux logical session.
- Count each accepted Mux logical session against the existing per-user connection limit.
- Release the Mux connection slot on every session exit path.
- Reject duplicate active Mux session IDs instead of replacing map entries.
- Merge block and unblock events by newest timestamp; equal timestamps fail closed.
- Generate Docker JSON with a small Go helper instead of shell interpolation.
- Write configuration atomically with mode `0600`.
- Print a structurally redacted configuration when `PRINT_CONFIG=1`.

## Verification

- Go 1.15.15 targeted unit tests passed.
- V2Ray configuration test returned `Configuration OK`.
- Generated configuration mode verified as `0600`.
- Synthetic secret redaction verified.
- Built image size on the Debian builder: 35,811,809 bytes.

## Image

`sadno/v2lite:8.1`

This version is kept separate from 8.2 so policy and connection-accounting changes can be tested independently from database and memory optimizations.
