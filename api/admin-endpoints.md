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
