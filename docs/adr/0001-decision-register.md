# ADR-0001: Decision register (2026-12-03)

Status values: **Owner** = approved by the project owner. **Delegated** = decided by the engineering assistant under the owner's written delegation of 2026-12-03, limited to the open questions raised in that conversation. Delegated decisions can be reopened by the owner at any time.

| ID | Decision | Status |
|---|---|---|
| D-001 | Time-series storage uses native PostgreSQL range partitioning (daily, by `received_at`). TimescaleDB is not adopted. Code sits behind the `timeseries.Store` interface so it can be added later. | Owner |
| D-002 | Cloud raw telemetry window is 14 days (configurable). More than 14 days, up to 90, needs a new ADR. Full raw cloud archival is not approved. Hourly and daily aggregates are kept. | Owner |
| D-003 | Three identifiers: `device_id` (hardware, public, not a credential), `station_code` (human, immutable), `station_uuid` (internal, UUIDv7). Devices are linked to stations by a binding history. | Owner |
| D-004 | Identity provider is Keycloak (OIDC). Roles: platform_admin, station_admin (invite-only sign-up with approval), farmer, developer. Farmer sign-in by email and password and by Google. Phone OTP waits for an SMS vendor. | Owner |
| D-005 | MQTT broker is Mosquitto for P6 to P12 (development, CI, 1,000-station validation). Revisit EMQX or VerneMQ before stage S4, when high availability is needed. | Delegated |
| D-006 | In-process EventBus plus MQTT, worker and PostgreSQL. Kafka or Redpanda is deferred. | Delegated |
| D-007 | Device authentication is mTLS with a per-device X.509 certificate from a private CA. The broker maps the certificate identity to `device_id` and limits topics to the device's own. The simulator uses a separate CA and credentials. The Arc Ed25519 identity is used for firmware signing and enrolment proof. Needs a security review before production. Reopen if the firmware cannot use client certificates. | Delegated |
| D-008 | Firebase: only an FCM push adapter, disabled by default. No data migration or mirroring. | Delegated |
| D-009 | Optional farmer field data (crop, area) is allowed as a minimal, farmer-owned, deletable domain, implemented in P8. | Delegated |
| D-010 | Forecast sources sit behind a provider interface. The provider (licence and cost check) is chosen in P8. | Delegated |
| D-011 | "Station Trust" is a derived indicator (completeness, sensor faults, calibration age, battery). The formula is defined in P8. | Delegated |
| D-012 | Hourly and daily windows are aligned to IST (UTC+05:30, no daylight saving). Hours start at minute 30 of the UTC hour. | Delegated |
| D-013 | Migrations are plain SQL files named `NNNN_name.up.sql` and `.down.sql`, compatible with golang-migrate. | Delegated |
| D-014 | Product spelling is TANZIL, as in TANZIL-ADD-01. | Delegated |
| D-015 | Wind and PM2.5 are expansion metrics, added by migration when the hardware exists. | Delegated |
