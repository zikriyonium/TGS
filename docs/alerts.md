# Alerts

The worker's alert engine looks at the newest reading of every device every 30
seconds and compares it with the rules below. It raises, escalates,
de-escalates and clears alerts. Farmers and station admins read them with
`GET /v1/stations/{stationId}/alerts`; station admins acknowledge them with
`POST /v1/stations/{stationId}/alerts/{alertId}/ack`.

## Default rules [PROPOSED, waiting for the owner's approval]

| Metric | Direction | Warning | Critical | Hysteresis |
|---|---|---|---|---|
| temperature_c | below (frost) | < 4 | < 0 | 1 |
| temperature_c | above (heat) | > 40 | > 45 | 1 |
| battery_v | below | < 3.6 | < 3.4 | 0.05 |
| soil_moisture_pct | below (dry) | < 15 | none | 2 |

The rules are in `DefaultRules()` in `internal/alerts/rules.go`. Per-station
rules are planned.

## How an alert behaves

- One open alert per station, metric and direction. It can become more or less serious while it is open.
- Hysteresis: an open alert only gives up a level when the value is that much beyond the limit on the safe side. A battery at 3.62 V keeps its warning (limit 3.6 V, hysteresis 0.05 V); at 3.7 V it clears.
- After it clears, a new violation creates a new alert; the old one stays as history.
- Ignored readings: older than 5 minutes, from a device that is not bound to a station, from a sensor marked faulted, or without that metric.
- `raised_at` of the alerts of one station is strictly increasing (steps of a microsecond), so it is a safe pagination cursor.
- Alerts of simulated devices carry `simulated = true`, and so do their events. No notification is ever sent for them.

## Events

`alert_events` records `raised`, `escalated`, `deescalated`, `cleared` and `acknowledged`, in order. A change of the value alone records nothing. The notification sender (see `docs/notifications.md`) processes each event of a real device once and marks it with `fanned_out_at`.
