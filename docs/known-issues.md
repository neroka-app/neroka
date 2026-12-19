# Known issues

## disgo v0.20.0: data races in the gateway and the REST rate limiter

Found by `go test -race` in `TestGatewayReconnectKeepsRoutingRules`
(`internal/discord/gateway_test.go`), which closes the gateway while its
heartbeat goroutine runs.

- v0.20.0 (2026-11-06, the latest release): `(*gatewayImpl).CloseWithCode`
  reads `heartbeatCancel` while `(*gatewayImpl).heartbeat` writes it, and
  `lastHeartbeatReceived` / `lastHeartbeatSent` are unguarded. Upstream
  issue [disgoorg/disgo#494](https://github.com/disgoorg/disgo/issues/494)
  (closed by the maintainers), fixed on `main` by
  [#559](https://github.com/disgoorg/disgo/pull/559), "guard gateway &
  voice shared state against data races" (2026-11-08), followed by
  [#676](https://github.com/disgoorg/disgo/pull/676) and
  [#680](https://github.com/disgoorg/disgo/pull/680) for reconnects.
- Our shutdown order cannot avoid it: the race is between two library
  goroutines and every close reaches `CloseWithCode`.
- Resolution: the module pins disgo to upstream `main` at commit
  `c6fce6d99037` (2026-12-08) as a pseudo-version. That commit removes
  the `WithAutoReconnect` option (reconnecting is always on), which the
  service no longer sets. Move to the next tagged release when it exists.

At that commit the REST rate limiter still races when two requests run
at once (`(*rateLimiterImpl).Wait` reads a bucket while `Unlock` writes
it, `rest/rest_rate_limiter.go`). The service sends typing indicators
and messages from different goroutines, so `RESTSender` serialises every
REST call behind one mutex; a few requests per turn do not need
concurrency. The startup notice shares the same sender.
