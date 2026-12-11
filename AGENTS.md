# AGENTS.md

Guidance for coding agents working in this repository.

## What this repo is

Go SDK for WebSocket-based avatar sessions, published as `github.com/spatius-ai/spatius-sdk-go`. Both models send audio over WebSocket. Spectrum V3 requires LiveKit, Agora, or TRTC for motion output. Prism V2 still returns animation frames over WebSocket when no egress is configured; v2.0.0 will remove that fallback. The two protobuf descriptors live in `proto/message.proto` and `proto/spectrum/spectrum.proto`.

## Layout

- `model_sessions.go` — `NewPrismSession` (V2) and `NewSpectrumSession` (V3). `AvatarSession` is the v1.1.0 compatibility alias for `PrismSession`.
- `avatar_session.go` — shared session-token exchange, WebSocket handshake, audio send and frame receive loop. Session flow: `Init(ctx)` → `Start(ctx)` → `SendAudio(...)` → `Close()`.
- `session_config.go` — `SessionConfig`, functional options (`WithAPIKey`, `WithAvatarID`, etc.).
- `transport.go`, `expression.go`, `avatar_detail.go` — motion destinations, per-reply expressions, and cached avatar metadata.
- `bootstrap.go` — resolves `region="auto"` via the global bootstrap API; process-wide 5-minute cache, never fails.
- `net.go` — process-wide TLS config and HTTP transport shared by HTTP and WebSocket connections.
- `prewarm.go`, `token_cache.go` — optional warm-up (region resolution, TLS, session token) ahead of session dispatch.
- `telemetry.go` — process-wide OpenTelemetry metrics/traces, on by default; `ConfigureTelemetry("")` disables.
- `errors.go` — `AvatarSDKError` with stable error codes.
- `proto/message.proto`, `proto/generated/` — protocol definition and generated code (regenerate with `cd proto && buf generate`).

Behavioral facts that are easy to get wrong:

- Auth is header-based by default; `WithUseQueryAuth(true)` switches to query-param auth.
- Egress modes (LiveKit/Agora/TRTC) stream output to a room/channel instead of the WebSocket; the `TransportFrames` callback is not invoked in egress mode, and `Interrupt` targets the latest reply on every transport.
- In Spectrum, W3C trace context travels in the session handshake. `BeginReply("happy")` opens a reply with explicit emotion labels. Each reply begins with a set-expression event carrying strength 1.0 for every label and sharing its request ID with the audio. `SendAudio` uses the avatar's cached default emotion at strength 1 when no expression is supplied.

## Build and development commands

```bash
go test ./...                                                # run tests
go test ./... -covermode=atomic -coverprofile=coverage.out   # run tests with coverage (used in CI)
cd proto && buf generate                                     # regenerate protobuf code after editing message.proto
```

## Rules for agents

- Never add or change content in `README.md` unless explicitly told to.
- After editing `proto/message.proto`, always regenerate the code under `proto/generated/` with `buf generate`.
