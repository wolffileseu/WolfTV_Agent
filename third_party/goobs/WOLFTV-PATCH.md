# goobs v1.9.0, patched for WolfTV

Copy of [github.com/andreykaipov/goobs](https://github.com/andreykaipov/goobs)
v1.9.0 (MIT, see LICENSE; tests, examples and docs left out), used through a
`replace` in the agent's go.mod. Only `client.go` is changed:

- `sendOpcode`: the reader goroutine (`handleRawServerMessages`) and the
  Identify goroutine no longer send on `Opcodes` after `Disconnect` closed it.
  A message that arrived just as `Disconnect` ran caused
  `panic: send on closed channel` in a library goroutine, which the agent
  cannot recover: the agent ended after hours of short-lived OBS connections
  (Windows, OBS 30, crash-fatal.log 2026-12-04). Still present in v1.11.1.
- `authComplete` is buffered, so an auth result after the connect timeout does
  not leave the reader goroutines blocked.
