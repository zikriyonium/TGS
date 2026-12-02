# Copilot Instructions: TANZIL GEO SENTINEL (CR9)

## Project
TANZIL GEO SENTINEL is a backend-only, national-scale distributed weather, agriculture and environmental intelligence platform for India. Language: Go. Stations are ESP32-S3 devices (and optional gateways) talking MQTT. Real towers do not exist yet; all validation uses a simulator.

Do NOT build: Android app, mobile UI, web dashboard, React/Vite frontend, or any user-facing UI.

## Current phase: Phase 0 (architecture and specification)
- Do NOT write Go code, SQL migrations, Dockerfiles, docker-compose, Kubernetes manifests or GitHub Actions workflow files.
- Do NOT create go.mod, Makefile, main.go or any source file.
- Only documentation under docs/ and empty folders (.gitkeep) are allowed until the owner explicitly says Phase 0 is signed off.

## Owner and decisions
- The repository owner is the final decision-maker.
- Never make a material architecture, security, cost or scope decision silently. If a task needs one, stop and write it as OPEN / OWNER APPROVAL REQUIRED in the pull request description.
- Never rename, move, delete or overwrite existing files or folders. Existing docs folders (docs/architecture, docs/adr, docs/api-contracts, docs/database, docs/security, docs/deployment, docs/simulation) must be kept as they are.

## Locked decisions
- Go backend; modular monolith for core domains; separately deployable processes only for api, worker and simulator.
- Station is locally authoritative (sampling, calibration, Magnus dew point, thresholds, hysteresis, cooldown, offline operation, local buffering). Backend must never become a dependency for station safety.
- Default cloud telemetry: hourly and daily aggregates (with sample count, completeness ratio, partial indicator). Raw 15 s samples stay on the station, plus a small configurable rolling raw window in the cloud. Longer raw retention requires an ADR.
- Every record carries device timestamp, monotonic sequence number and calibration version. Detect gaps, duplicates, late data, out-of-order data and clock loss. Older samples never overwrite newer live state.
- Gateways (authenticated bridges with durable store-and-forward) are designed from day one. LoRa hardware is deployment-configurable.
- No farmer or household PII by default. Operator identity data is separated from environmental telemetry.
- Firebase is optional and disabled by default. It must never be a core dependency.
- Simulated data must always be explicitly flagged.

## Open decisions (do NOT decide these)
Device authentication (mTLS/X.509 or other), MQTT broker (EMQX or Mosquitto), TimescaleDB vs native PostgreSQL partitioning, Kafka/Redpanda now vs later, Firebase adapter scope, optional long raw archival, station ID format, rolling raw window default (7 or 14 days).

## Honesty rules
- Never claim a test, build, benchmark, scan or deployment succeeded unless it was actually executed and the result is visible. Otherwise write NOT EXECUTED.
- Do not invent requirements. Separate: PDF-derived requirements, owner-approved decisions, proposals, assumptions, open questions.
- Design targets are not measured results.

## Source of truth order
1. Original architecture PDF (TANZIL-ADD-01 v1.0)
2. CR9 decisions
3. Approved ADRs
4. Existing repository files
5. Unresolved items stay OPEN

## Working style
- Keep pull requests small and single-purpose.
- Mention every file added, changed or deleted in the pull request description.
- Do not merge pull requests; the owner reviews and merges.
- No pseudo-code or unexplained placeholders in files.
- Write in clear technical English inside files.
