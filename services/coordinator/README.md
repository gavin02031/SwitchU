# SwitchU Multiplayer Coordinator

This is the first backend component for SwitchU's native multiplayer feature.

## Current scope

The service provides a small HTTPS-friendly REST coordinator for:
- Creating public or private Switch sessions.
- Generating short invite codes and separate high-entropy host/member tokens.
- Listing public sessions and looking up a session by invite code.
- Joining, leaving, heartbeating and host-closing a session.
- Expiring inactive members and rooms.

It does **not** relay game packets, perform NAT traversal, or make a Switch game online by itself. The Switch gameplay transport is a separate milestone.

## Run locally

Requires Go 1.22 or newer.

```sh
cd services/coordinator
go test ./...
go run .
```

The server listens on `:8080` by default. Set `ADDR` to change the bind address.

## API

All routes are versioned under `/v1`.

| Method | Route | Purpose |
|---|---|---|
| GET | `/health` | Health and API version |
| GET | `/sessions` | Public session discovery |
| POST | `/sessions` | Create a session |
| GET | `/sessions/{code}` | Get session details using its invite code |
| POST | `/sessions/{code}/members` | Join a session |
| POST | `/sessions/{code}/heartbeat` | Refresh member presence |
| DELETE | `/sessions/{code}/members/me` | Leave using a member token |
| DELETE | `/sessions/{code}` | Close using the host token |

Create request example:

```json
{
  "game_id": "0100000000010000",
  "game_title": "Example Game",
  "platform": "switch",
  "host_name": "Player",
  "visibility": "private",
  "max_players": 8
}
```

New rooms default to private. A public room appears in discovery only when its visibility is explicitly set to `public`.

State-changing requests use `Authorization: Bearer <token>`. The host token can close a room; member tokens can heartbeat and leave. The short invite code is never treated as authorization.

## Important limitations before public deployment

- Storage is in-memory. Restarting the process clears rooms. Run one instance only until shared storage is added.
- Put the service behind a TLS-terminating reverse proxy with request rate limits and abuse protection before exposing it to the internet.
- Add persistent storage, operational metrics, abuse reporting and a privacy policy before a public launch.
- This coordinator only manages room metadata. A separate, audited data-plane service or supported Switch local-wireless transport is required for gameplay.
- Do not put private relay credentials or signing secrets in the Switch client.
