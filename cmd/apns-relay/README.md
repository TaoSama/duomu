# Duomu APNs Relay (`cmd/apns-relay`)

Standalone, stateless Apple Push Notification service (APNs) forwarding relay for self-hosted Duomu Hubs.

## Why a Stateless Relay?

Apple APNs requires an ES256 JWT signed by the `.p8` key belonging to the Apple Developer Team that signed the iOS app bundle (App Store / TestFlight). Self-hosted Hub operators do not possess that `.p8` key, so their Hubs forward small, redacted push envelopes to a stateless relay, which signs the APNs JWT and delivers directly to Apple's HTTP/2 gateways (`api.push.apple.com` / `api.sandbox.push.apple.com`).

- **Zero persistence**: no database, no disk writes, no message or device-token storage.
- **Zero content logging**: notification payloads and device tokens are never written to logs.
- **No Hub dependency**: builds as an independent binary (`go build ./cmd/apns-relay`) using only the Go standard library + `internal/apns`.
- **Supports**: standard alert notifications (`apns-push-type: alert`) and iOS 17+ ActivityKit Live Activities (`apns-push-type: liveactivity` with `start`, `update`, and `end`).

## Environment Variables

| Variable | Required | Default | Description |
| --- | --- | --- | --- |
| `APNS_KEY_PATH` | One of `KEY_PATH` / `KEY_PEM` | — | Path to Apple APNs `.p8` private key file |
| `APNS_KEY_PEM` | One of `KEY_PATH` / `KEY_PEM` | — | Inline `.p8` PEM contents (supports literal `\n` escapes) |
| `APNS_KEY_ID` | Yes | — | 10-character Apple Key ID |
| `APNS_TEAM_ID` | Yes | — | 10-character Apple Developer Team ID |
| `APNS_BUNDLE_ID` | Yes | — | Primary iOS Bundle ID (e.g. `site.taoai.duomu`) |
| `APNS_ALLOWED_BUNDLE_IDS` | No | — | Optional comma-separated extra allowed Bundle IDs (e.g. `site.taoai.duomu.dev`) |
| `APNS_RELAY_ADDR` | No | `:8787` | HTTP listen address |
| `APNS_RELAY_AUTH_TOKEN` | No | — | Optional Bearer token (leave unset for public stateless relay mode) |
| `APNS_RELAY_HMAC_SECRET` | No | — | Optional HMAC-SHA256 secret verifying `X-Duomu-Timestamp` + `X-Duomu-Signature` |
| `APNS_RELAY_RATE_PER_MIN` | No | `60` | Per-IP and per-Hub sustained request rate per minute |
| `APNS_RELAY_BURST` | No | `15` | Token-bucket burst allowance |
| `APNS_RELAY_TRUST_PROXY` | No | `false` | Trust `CF-Connecting-IP` / `X-Forwarded-For` when running behind a reverse proxy |

## Build & Run

```sh
go build -o bin/duomu-apns-relay ./cmd/apns-relay

APNS_KEY_PATH=/etc/duomu-apns/AuthKey.p8 \
APNS_KEY_ID=YOURKEYID1 \
APNS_TEAM_ID=YOURTEAMID \
APNS_BUNDLE_ID=site.taoai.duomu \
APNS_ALLOWED_BUNDLE_IDS=site.taoai.duomu.dev \
APNS_RELAY_TRUST_PROXY=true \
./bin/duomu-apns-relay
```

Put it behind TLS (Caddy, Nginx, or Cloudflare Tunnel) and verify:

```sh
curl -fsS https://your-relay.example/healthz
```

## Endpoints

- `GET /healthz`: returns `{"ok": true, "service": "duomu-apns-relay", "bundle_ids": [...]}`.
- `POST /v1/apns`: accepts a JSON `apns.RelayRequest` (max 8 KiB) and returns `apns.RelayResponse` with Apple's HTTP status code (`200`, `400`, `410`, `429`, etc.) and `unregister: true` when Apple reports `410 Unregistered`, `BadDeviceToken`, or `DeviceTokenNotForTopic`.

## Hub Configuration

Self-hosted Duomu Hubs work out of the box with the default public relay (`https://push.taoai.site/v1/apns`) whenever an iOS client registers a token, and make zero relay requests otherwise.

Hub operators can override or disable relay delivery at any time:

- **Use a self-hosted relay**: `DUOMU_APNS_RELAY=https://your-relay.example/v1/apns` (optionally with `DUOMU_APNS_RELAY_TOKEN` and/or `DUOMU_APNS_RELAY_SECRET`).
- **Disable APNs completely**: `DUOMU_APNS_RELAY=off`.
- **Direct APNs mode (self-built iOS app with your own `.p8` key)**: set `DUOMU_APNS_KEY_PATH` (or `DUOMU_APNS_KEY_PEM`), `DUOMU_APNS_KEY_ID`, `DUOMU_APNS_TEAM_ID`, and optionally `DUOMU_APNS_BUNDLE_ID`.
