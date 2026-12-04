# goobs v1.9.0, patched for WolfTV

Copy of [github.com/andreykaipov/goobs](https://github.com/andreykaipov/goobs)
v1.9.0 (MIT, see LICENSE; tests, examples and docs left out), used through a
`replace` in the agent's go.mod. Changed: `client.go`, `api/client.go`.

**The bug:** `Disconnect` closed the `Opcodes` channel while goobs' own reader
goroutine (`handleRawServerMessages`) could still be about to send a message
that OBS had just sent: `panic: send on closed channel` in a library
goroutine, which no caller can recover -- the agent ended after hours of
short-lived OBS connections (Windows, crash-fatal.log 2026-12-04). Still
present in v1.11.1. `obs_race_test.go` in the agent reproduces it.

**The patch:**

- `Opcodes` is never closed; `Close` closes only `Disconnected`. Every sender
  (`sendOpcode` for the reader and the Identify goroutine, `SendRequest`) and
  the receiver (`handleOpcodes`) select on `Disconnected`.
- `SendRequest` cannot wait forever handing the request over (it holds the
  mutex `Close` needs) and returns an error instead of a nil response.
- A response for a request nobody waits for any more no longer blocks
  `handleOpcodes` after `Disconnect`.
- The auth result is buffered and sent without blocking, so a result after
  the connect timeout leaves no goroutine stuck.
