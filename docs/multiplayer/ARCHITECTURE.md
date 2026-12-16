# SwitchU Multiplayer — Architecture & Implementation Plan

Status: design baseline for `feature/emufii-multiplayer-foundation`

## Goal

Add an Emufii-inspired multiplayer hub to SwitchU while keeping SwitchU's existing HOME replacement, launcher, themes, settings, music player, and update path intact.

The first deliverable is session discovery and joining. Actual gameplay networking is a separate adapter and must not be represented as working until it has passed two-console testing.

## Repository findings

- SwitchU is a native C++20 Nintendo Switch HOME replacement built with devkitPro, libnx, Xmake, SDL2 and nxui.
- `projects/menu/src/**.cpp` is already included by the `SwitchU` target in `xmake.lua`; new menu implementation files under this tree are picked up by the existing source glob.
- SwitchU already has a native HTTPS layer in `projects/menu/src/themeshop/ThemeHttp.{hpp,cpp}`. It initializes NIFM, the libnx socket service and libcurl, checks internet readiness, serializes requests, applies timeouts and supports cancellation.
- The existing HTTP helper is in the Theme Shop namespace. Multiplayer should depend on a small generic transport interface or a carefully extracted shared transport, not take a dependency on Theme Shop UI code.
- The upstream Emufii app is Android/Kotlin. Its published app client describes session creation, session listing, six-character invite codes, presence and relay-region discovery. Its coordinator and relay services are private; the public source does not provide a deployable server implementation or a public compatibility guarantee.
- Emufii's Android VPN tunnel cannot be copied to Switch. The Switch game process must receive the correct local-wireless networking behavior independently of the HOME menu.

## Non-goals for the first milestone

- Do not claim that arbitrary Switch games can play online.
- Do not inject code into commercial games or bundle game ROMs, keys, BIOS files or copyrighted assets.
- Do not embed Emufii's private client secret, signing key, coordinator URL assumptions or undocumented server credentials.
- Do not tunnel all console traffic. Only explicitly supported multiplayer traffic should be routed.
- Do not add friend presence until device identity, privacy controls and server-side abuse limits are in place.

## Proposed architecture

### SwitchU client

Add a self-contained `projects/menu/src/multiplayer/` module:

- `MultiplayerModels.hpp`: session, player, region, status and error value types.
- `MultiplayerTransport.hpp`: small asynchronous/request boundary around HTTPS; UI must never block on network I/O.
- `MultiplayerClient.hpp/.cpp`: typed API client, request validation, response parsing and cancellation.
- `MultiplayerStore.hpp/.cpp`: cached public sessions and current session state.
- `MultiplayerScreen.hpp/.cpp`: browse, host, join-by-code, session details and connection status.
- `NetplayAdapter.hpp`: capability boundary for the actual game-traffic transport. It reports unsupported until a real adapter is installed and verified.

Keep the multiplayer module isolated from the existing HOME launch path. Launching a game must continue to work if the multiplayer service is offline or disabled.

### Coordinator service

Use a separately deployable HTTPS service with a documented, versioned API. Initial API contract:

- `GET /v1/health` — service health/version.
- `GET /v1/sessions?visibility=public` — public, joinable sessions only.
- `POST /v1/sessions` — create a session; server generates the invite code and host token.
- `GET /v1/sessions/{code}` — session details safe for guests.
- `POST /v1/sessions/{code}/members` — join and receive a member token.
- `DELETE /v1/sessions/{code}/members/me` — leave.
- `DELETE /v1/sessions/{code}` — host closes the session.
- `POST /v1/sessions/{code}/heartbeat` — refresh presence/TTL.

Session fields: code, game/title ID, game label, platform, host display name, current/max players, visibility, compatibility profile, relay region, creation time and readiness. Never return private host tokens in public listings.

### Security and reliability requirements

- Generate invite codes using the server's cryptographically secure random source. A short code is a locator, not an authentication credential.
- Issue separate, high-entropy host/member tokens; store only token hashes server-side and compare in constant time.
- Validate every state-changing request against its role token. Guests cannot change host settings or close a room.
- Enforce request size limits, per-IP/device rate limits, session capacity, TTL expiry and heartbeat expiry.
- Private sessions must never appear in public discovery.
- Do not publish players' public IP addresses in session listings.
- Use HTTPS with normal certificate validation. Never disable TLS verification to make multiplayer connect.
- Keep user-visible errors actionable and avoid logging tokens, friend codes, raw IP addresses or game traffic.
- Add explicit consent before joining public rooms; default new rooms to private.

## Gameplay transport research gate

Session discovery alone does not make a Switch game online. The HOME replacement exits/suspends when a game launches, so the data plane must be handled outside the HOME UI.

Before implementing a tunnel, evaluate the established Switch local-wireless interception path (including ldn_mitm / Switch-Lan-Play compatibility) and document:

1. Which Atmosphère and firmware versions are supported.
2. Whether the solution runs as a sysmodule while the game is active.
3. How host discovery, peer discovery, UDP forwarding, NAT traversal and relay fallback work.
4. Which game traffic is forwarded and how the service prevents arbitrary LAN access.
5. How the feature is disabled and how the console returns to normal local wireless.
6. Whether the chosen implementation is compatible with the GPL-3.0 project and its dependencies.

The first supported game list must be evidence-based and title-specific. Do not label a title compatible solely because it has local wireless.

## Milestones

### M0 — Architecture baseline
- Record platform constraints and define the coordinator contract.
- Keep this work on a feature branch; do not alter `master`.

### M1 — Session browser
- Add typed models and a non-blocking HTTPS client.
- Add browse, refresh, host and join-by-code UI.
- Show loading, offline, empty, full, expired and incompatible states.
- Use a mock coordinator in tests; no fake live sessions in release builds.

### M2 — Identity and presence
- Add local device identity and display name.
- Add friend codes and presence only after privacy and abuse controls are implemented.

### M3 — Gameplay adapter
- Implement the selected Switch local-wireless transport integration.
- Add connection health, reconnect, leave/cleanup and safe fallback.
- Keep unsupported titles clearly marked.

### M4 — Hardware validation
- Test with two real Switch consoles on separate networks.
- Verify host/join, latency, packet loss, room expiry, disconnect cleanup and ordinary local wireless fallback.
- Publish the tested firmware, Atmosphère, sysmodule and title compatibility matrix.

## Acceptance criteria for M1

- Existing SwitchU HOME behavior and normal game launching are unchanged.
- Multiplayer can be opened without blocking frame rendering.
- Public sessions are fetched from a real coordinator; no fabricated sample rooms appear in production.
- Host/join/leave state transitions are validated and errors are recoverable.
- No secrets or private server credentials are embedded in the client.
- Network-offline mode leaves the rest of SwitchU fully usable.

## Reference material

- SwitchU: https://github.com/PoloNX/SwitchU
- Emufii client source: https://github.com/jojodogm-ctrl/emufii
- Emufii documents that the Android app uses a VPN-based private network and that its coordinator/relay are private. The SwitchU port therefore needs its own documented backend and native Switch gameplay adapter.
