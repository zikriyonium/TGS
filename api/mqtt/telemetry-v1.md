# MQTT telemetry contract, version 1

Status: PROPOSED (owner approval pending). Broker: Mosquitto (D-005). Device authentication: mTLS (D-007).

## Topics

| Sender | Topic | QoS |
|---|---|---|
| Device (direct) | `tgs/v1/devices/{device_id}/telemetry` | 1 |
| Gateway on behalf of a device | `tgs/v1/gateways/{gateway_id}/devices/{device_id}/telemetry` | 1 |

The backend subscribes to `tgs/v1/devices/+/telemetry` and `tgs/v1/gateways/+/devices/+/telemetry`.

- `device_id`: 8 to 64 characters of `A-Z`, `0-9`, `-`.
- `gateway_id`: 3 to 64 characters of `A-Z`, `0-9`, `-`.
- Messages are not retained.
- **The identity of the sender is the topic, never a field in the payload.** The broker ACL lets a device publish only to its own topic.

## Payload (UTF-8 JSON, at most 4096 bytes)

| Field | Type | Meaning |
|---|---|---|
| `v` | integer | Contract version. Must be 1. |
| `boot` | unsigned 32-bit | Boot counter. |
| `seq` | unsigned 64-bit | Sequence number within a boot. Together with `boot` it is strictly increasing. |
| `ts` | integer | Device clock, Unix time in milliseconds. |
| `synced` | boolean | `false` while the device clock is not synchronised; `ts` is then not a real time. |
| `cal` | unsigned 32-bit | Calibration version applied to the values. |
| `sim` | boolean | `true` only for simulated data. Optional, default `false`. |
| `values` | object | Metric name to number. A metric without a value is absent. `null` is not allowed. |
| `faulted` | array of strings | Metrics whose sensor reported a fault. A metric is never in both `values` and `faulted`. |

Metrics: `temperature_c`, `humidity_pct`, `pressure_hpa`, `dew_point_c`, `soil_moisture_pct`, `rain_mm`, `battery_v`.

Example:

    {"v":1,"boot":1,"seq":10,"ts":1764756000000,"synced":true,"cal":2,"sim":false,
     "values":{"temperature_c":27.5,"humidity_pct":68},"faulted":["soil_moisture_pct"]}

## Rules

- Delivery is at least once. Duplicates (same device, `boot`, `seq`) are expected and ignored.
- Order is not guaranteed. The backend orders by (`boot`, `seq`), never by clock.
- A message the backend cannot accept (unknown device, revoked device, `sim` flag that does not match the device registration, unknown metric, value out of range, malformed JSON, unsupported version) is moved to the dead-letter store with its payload, not dropped, and is acknowledged.
- When the backend cannot store a message because a dependency is down, it does not acknowledge and retries until it can.
