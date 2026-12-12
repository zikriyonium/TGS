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

## Per-station rules

A station admin can change the rules for their station. These endpoints are not part of the public OpenAPI contract.

- `GET /v1/stations/{stationId}/alert-rules` lists the rules that apply to the station: `{ "items": [{ "metric", "direction", "levels": [{ "severity", "limit" }], "hysteresis", "disabled", "custom" }] }`. `custom` is true for a rule the station changed. A rule the station switched off is listed with `disabled: true`. Anyone who can read the station's alerts may call it.
- `PUT /v1/stations/{stationId}/alert-rules/{metric}/{direction}` changes one rule. Body: `{ "critical_limit"?, "warning_limit"?, "hysteresis"?, "disabled"? }`. A limit that is left out keeps the default, so `{"warning_limit": 35}` moves only the warning limit. A new PUT replaces the station's earlier change of that rule. `{"disabled": true}` switches the rule off for the station. For a metric and direction that have no default rule (for example humidity), give at least one limit. Needs the station-admin role (`config:write`); a farmer gets 403. Limits must keep their order (for above: critical higher than warning) and be at most 1e9 in size; otherwise 400 `alert_rule_invalid`.
- `DELETE /v1/stations/{stationId}/alert-rules/{metric}/{direction}` removes the station's change; the default applies again. Safe to repeat.

The worker reads a station's rules at most once a minute, so a change takes up to a minute to take effect. When a rule is switched off, the station's open alerts of that rule are cleared at that moment.
