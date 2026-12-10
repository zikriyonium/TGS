# Admin and sign-up endpoints (not part of the public contract)

These endpoints are deliberately **not** in `api/openapi/v1.json`: they are for
platform admins and for invited station admins, not for the mobile app's normal
screens. They exist only when `TGS_KEYCLOAK_CLIENT_SECRET` is set. Errors use
the usual body `{"error":{"code":"...","message":"..."}}`.

A signed-in caller without the needed permission gets `404 route_not_found`
(not 403) on `/v1/admin/...`, so the endpoints are not revealed.

## Create an invite (platform admin)

`POST /v1/admin/invites`

```json
{ "station_id": "018f...", "expires_in_hours": 168 }
```

`expires_in_hours` is optional (1 to 336, default 168). Response `201`:

```json
{ "id": "...", "code": "tgsi_...", "station_id": "018f...", "expires_at": "2026-12-13T10:00:00Z" }
```

The code is shown **only here**. Only its SHA-256 is stored.

## Redeem an invite (public, no token)

`POST /v1/signup/station-admin`, limited to 5 requests per minute per address.

```json
{ "code": "tgsi_...", "email": "name@example.org", "password": "at least 12 characters" }
```

Response `202`: `{ "request_id": "...", "status": "pending" }`. The account exists but
cannot sign in until a platform admin approves it. An unknown, expired or used
code always gives `400 invite_invalid`. A taken e-mail address gives
`409 email_unavailable` and the invite stays usable.

## Review requests (platform admin)

- `GET /v1/admin/signup-requests` lists pending requests (oldest first, at most 50) with the applicant's e-mail address, read from Keycloak.
- `POST /v1/admin/signup-requests/{requestId}/approve` enables the account and grants `station_admin` for the invite's station. Safe to repeat.
- `POST /v1/admin/signup-requests/{requestId}/reject` deletes the account.

## What is stored where

| Data | Where |
|---|---|
| E-mail address, name, password | Keycloak only |
| Invite code | nowhere (only its SHA-256, in `signup_invites`) |
| Request, decision, who decided | `signup_requests` |
| Station role | `role_assignments` |


## Fleet administration (platform admin only)

These need the `station:manage` or `device:manage` permission, which only platform admins hold. Everybody else gets `404 route_not_found`. A device must be registered, and not revoked, before it can be bound.

### Devices

- `POST /v1/admin/devices` registers a device. Body: `{ "device_id": "ESP32-S3-...", "simulated": true }`. **`simulated` is required and cannot be changed later**; it must match what the device sends. Response `201`: `{ "device_id", "simulated", "created_at", "revoked_at": null }`. A device registered twice gives `409 device_exists`.
- `GET /v1/admin/devices?limit=&cursor=` lists devices by ID (revoked ones included).
- `GET /v1/admin/devices/{deviceId}` shows one device.
- `POST /v1/admin/devices/{deviceId}/revoke` revokes it. Safe to repeat. Ingestion stops accepting the device once the workers' cache has expired (about a minute). Its station bindings stay as history; replace the device to give the station a new one.

### Stations

- `POST /v1/admin/stations` creates a station. Body: `{ "name", "village", "district", "state", "code"? }`. Without `code` it is derived from the name (`Reoti` becomes `TANZILREOTI`), which needs an ASCII name. For a name in another script give a `code` that starts with `TANZIL` (4 to 32 capital letters or digits). Response `201` is the station. `409 station_code_taken` or `station_name_taken` on duplicates.
- `POST /v1/admin/stations/{stationId}/close` closes a station and ends its open device binding. Closed stations cannot get devices.

### Devices of a station

- `GET /v1/admin/stations/{stationId}/devices` is the device history, oldest first: `{ "items": [{ "station_id", "device_id", "from", "to" }] }`; `to` is `null` while the binding is open.
- `POST /v1/admin/stations/{stationId}/devices` binds a device. Body: `{ "device_id", "from"? }` (`from` defaults to now and may be at most 5 minutes in the future). Response `201`.
- `POST /v1/admin/stations/{stationId}/devices/replace` swaps the device. Body: `{ "device_id", "at"? }`. The current binding ends at `at` and the new one starts at the same instant. Response `200` with the new binding.
