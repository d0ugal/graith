# Protocol contributor instructions

These instructions apply to `internal/protocol/` in addition to the repository
root `AGENTS.md`.

## Wire model

Frames have a one-byte channel followed by a four-byte big-endian length:

- `0x00`: JSON control messages.
- `0x01`: raw PTY data.

Control messages use `{"type":"...","payload":{...}}`. Go wire structs live in
`messages.go`.

## Changing messages

For every added or changed exported wire struct:

1. Make the JSON shape and optionality explicit in `messages.go`.
2. Add new types to `registeredTypes` in `registry_test.go`. The payload fuzz
   targets are derived from it, and the completeness test fails closed on
   missing or stale entries.
3. Update the handler/client call sites. A new daemon handler case also requires
   a `remoteMessagePolicy` row; see `../daemon/AGENTS.md`.
4. Run:

   ```bash
   go test ./internal/protocol
   go test -race ./internal/protocol
   ```

   Run relevant integration tests for routing or lifecycle changes.
