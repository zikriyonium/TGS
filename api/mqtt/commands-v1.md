# MQTT contract: commands (version 1) [PROPOSED]

Commands go from the backend to one device; the device answers with an
acknowledgement. Nothing here is implemented in firmware yet.

## Topics

| Direction | Topic | QoS |
|---|---|---|
| backend to device | `tgs/v1/devices/{device_id}/commands` | 1, not retained |
| device to backend | `tgs/v1/devices/{device_id}/command-acks` | 1 |

The device a message belongs to is the one in the topic, never one named inside
the payload. The broker must let a device subscribe only to its own `commands`
topic and publish only to its own `command-acks` topic.

## Command (backend to device)

```json
{
  "v": 1,
  "id": "0b6f1c2e-9d3a-4f5b-8a7c-1d2e3f4a5b6c",
  "seq": 7,
  "type": "set_sampling_interval",
  "params": { "interval_s": 30 },
  "issued_at": 1796554800000,
  "expires_at": 1796558400000
}
```

| Field | Meaning |
|---|---|
| `v` | contract version, always 1 |
| `id` | unique ID of the command (lower-case UUID); repeated in the acknowledgement |
| `seq` | per device, counts up by 1 for every new command and never repeats |
| `type` | one of the types below |
| `params` | the parameters of the type, an object (empty when there are none) |
| `issued_at`, `expires_at` | milliseconds since 1970-01-01 UTC |

The backend sends the same command (same `id` and `seq`) again every 30 seconds
until it is acknowledged, expires or has been sent 5 times. So the device must
treat a command it has already done as done and acknowledge it again.

### What the device must check

1. The command is not expired (`expires_at` is later than its clock, if its clock is synchronised).
2. `seq` is greater than the highest `seq` it has accepted, or the `id` is one it has already acknowledged. Anything else is a replay and is ignored.
3. `type` and `params` are valid for the type. Otherwise answer `rejected`.

### Types

| Type | `params` | Effect |
|---|---|---|
| `set_sampling_interval` | `{ "interval_s": 5 to 3600 }` | time between samples |
| `reboot` | `{}` | restart (acknowledge first, then restart) |
| `sync_clock` | `{}` | synchronise the clock now |
| `set_maintenance` | `{ "enabled": true or false }` | maintenance mode on or off |

## Acknowledgement (device to backend)

```json
{ "v": 1, "id": "0b6f1c2e-9d3a-4f5b-8a7c-1d2e3f4a5b6c", "status": "ok", "detail": "interval is now 30 s" }
```

| `status` | Meaning |
|---|---|
| `ok` | done |
| `rejected` | refused: unknown type, invalid parameters, not allowed now |
| `failed` | accepted but could not be done |

`detail` is optional, at most 200 characters. An acknowledgement for an unknown
command, for a command of another device, or for one that is already finished
is ignored. A message that is not valid JSON of this shape is ignored.
