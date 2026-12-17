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

## Farmer access (station admin)

A farmer registers once with the identity provider (e-mail and password, or Google). A station admin then gives the farmer access to the station by e-mail address. These endpoints need the station admin role for that station (`farmer:grant`; a platform admin can use them for any station) and exist only when `TGS_KEYCLOAK_CLIENT_SECRET` is set. A farmer calling them gets `403`; someone who cannot see the station gets `404`.

- `POST /v1/stations/{stationId}/farmers` gives access. Body: `{ "email": "farmer@example.org" }`. Response `201` for a new access, `200` if the farmer already had it: `{ "id", "email", "granted_at", "created" }`. `404 farmer_not_found` if no enabled account has that address (ask the farmer to register first). `409 farmer_email_not_verified` if the farmer has not verified the address; set `TGS_ALLOW_UNVERIFIED_FARMER_EMAIL=true` only in development.
- `GET /v1/stations/{stationId}/farmers?limit=&cursor=` lists the farmers of the station, oldest first (at most 100 a page): `{ "items": [{ "id", "email", "granted_at" }], "next_cursor" }`. The e-mail address is read from the identity provider and is `null` if that fails.
- `DELETE /v1/stations/{stationId}/farmers/{accessId}` takes the access away (`204`, safe to repeat). The farmer no longer sees the station and gets no more of its notifications.

The e-mail address is never stored by the backend, only the farmer's account ID.


## Commands (station admin)

A station admin can send a command to the device a station has now. The command is sent by the worker, which repeats it every 30 seconds (up to 5 times) until the device answers; see `api/mqtt/commands-v1.md` for what the device does. These endpoints need the station admin role for that station (`command:issue`; a platform admin can use them for any station). A farmer gets `403`, someone who cannot see the station `404`.

- `POST /v1/stations/{stationId}/commands` creates a command. Body: `{ "type", "params"?, "ttl_seconds"? }`. Types and parameters: `set_sampling_interval` with `{ "interval_s": 5 to 3600 }`, `reboot`, `sync_clock`, and `set_maintenance` with `{ "enabled": true or false }`. `ttl_seconds` (30 to 86400, default 3600) is how long the command may wait for an answer. Response `201`: `{ "id", "device_id", "seq", "type", "params", "status", "attempts", "created_at", "expires_at", "sent_at", "answered_at", "detail" }`. `409 station_has_no_device` if the station has no device, `409 command_queue_full` if the device already has 20 open commands.
- `GET /v1/stations/{stationId}/commands?limit=&cursor=` lists the commands of the station, newest first.
- `GET /v1/stations/{stationId}/commands/{commandId}` shows one.
- `POST /v1/stations/{stationId}/commands/{commandId}/cancel` stops further attempts (`409 command_not_cancellable` once the device has answered, it has expired or failed). The device may already have received the command.

`status` is `pending` (waiting to be sent), `sent` (waiting for the answer), `acked` (the device did it), `rejected` (the device refused it), `failed` (the device could not do it, or never answered), `expired` or `cancelled`.

## Audit log (platform admin)

`GET /v1/admin/audit` lists the audit events, newest first. See `docs/audit.md` for the fields and filters.
