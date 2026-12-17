# Audit log

Every change that a service reports with an `audit` log message is also stored
in the table `audit_events`, and platform admins can read it.

## What is recorded

| Field | Meaning |
|---|---|
| `occurred_at` | when it happened |
| `source` | the process: `api` or `worker` |
| `action` | what was done: `station_created`, `station_closed`, `device_registered`, `device_revoked`, `device_bound`, `device_replaced`, `invite_created`, `signup_requested`, `signup_approved`, `signup_rejected`, `farmer_granted`, `farmer_revoked`, `alert_rule_changed`, `alert_rule_reset`, `command_issued`, `command_cancelled`, `command_answered`, `audit_read` |
| `actor` | the account ID of whoever did it (empty for what the system did on its own) |
| `station_id`, `subject`, `device_id`, `target` | the station, the account affected, the device, and the object (command, access, request or invite ID) |
| `details` | a few more facts, only from the keys `type`, `metric`, `direction`, `disabled`, `simulated`, `code`, `status` |

Nothing else is stored, so an e-mail address, a name or a token that is written
to a log message by mistake never reaches the table. To record a new kind of
fact, add its key to `detailKeys` in `internal/audit/handler.go` on purpose.

## Reading it

`GET /v1/admin/audit` (platform admins only; everybody else gets `404`).
Filters: `station_id`, `actor`, `action`, `subject`, `from`, `to` (RFC 3339,
`to` excluded). `limit` (default 100, at most 500) and `cursor` page through the
events, newest first. Response: `{ "items": [{ "id", "occurred_at", "source", "action", "actor", "station_id", "subject", "device_id", "target", "details" }], "next_cursor" }`.
Reading the audit log is itself recorded (`audit_read`).

## Guarantees and their limits

- The table is **append-only**: a database trigger refuses `UPDATE`, `TRUNCATE` and `DELETE`. Only the retention job, which deletes events older than two years (PROPOSED), may delete; it says so with `SET LOCAL`-style setting `tgs.audit_purge` for its transaction. A database administrator can still remove the trigger.
- It is **best effort**. Events go through a queue of 10,000 and are written in batches every second. If the database is unreachable they wait and are tried again; if the queue is full, or the process ends before the database could be reached, events are **not** in the table. They are still in the log. Until changes and their audit record are written in one transaction, **the log is the source of truth**.
- A station admin cannot yet read the audit log of their own station.
- Acknowledging an alert is not yet in the audit log (it is in `alert_events`).
