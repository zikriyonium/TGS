# Device security (certificates)

Decision D-007: every device signs in to the broker with its own X.509
certificate (mutual TLS), issued by a private CA of ours; the broker lets each
device use only its own topics; simulated devices have a separate CA. This
page describes the first part: the certificates and the broker configuration.
A security review is required before production.

## Model

- **Two CAs**, one per domain: `production` (real devices) and `simulator`. The domain is written into the CA certificate. A certificate of the simulator CA names a *simulated* device (`urn:tgs:simulated-device:{id}`) and cannot pass as a real one, whatever a broker trusts. The simulator broker trusts only the simulator CA; the production broker only the production CA.
- **Device certificate**: ECDSA P-256, common name = device ID, URI `urn:tgs:device:{id}`, only usable to sign in as a client, not a CA. Valid 2 years by default (at most 5) (PROPOSED).
- **Service certificate** (for example `tgs-worker`): same profile with URI `urn:tgs:service:{name}`; the name always starts with `tgs-`, which no device ID can, so a device can never take the place of the worker on the broker. Valid 1 year (PROPOSED).
- **Broker certificate**: server authentication only (host names), valid 1 year (PROPOSED). Devices must be given `ca.crt` to check the broker.
- **CRL**: a signed list of revoked certificates, valid 7 days by default (1 hour to 30 days). The broker reads it from `crlfile`. `VerifyClient` refuses everything when the CRL is stale, so renew it well before it expires.
- **The CA key never leaves the CA.** It is a file here; for production keep it offline or in an HSM, and issue from a protected machine. The backend does not hold it (yet).

## Tools

`cmd/pki` works on a CA directory (`ca.crt`, `ca.key` with permission 0600, `ledger.jsonl`, `crl.number`):

    pki ca init   -dir ca-prod -domain production -name "TANZIL Device CA" -days 3650
    pki server issue  -dir ca-prod -host broker.example.org -out broker/
    pki service issue -dir ca-prod -name tgs-worker -out worker/
    pki device issue  -dir ca-prod -device ESP32-S3-ABC123 -out devices/     # the CA makes the key
    pki device sign   -dir ca-prod -device ESP32-S3-ABC123 -csr req.pem -out ESP32-S3-ABC123.crt   # the device made the key
    pki revoke -dir ca-prod -device ESP32-S3-ABC123 -reason 1
    pki crl    -dir ca-prod -days 7 -out crl.pem
    pki verify -ca ca-prod/ca.crt -cert ESP32-S3-ABC123.crt -domain production -crl crl.pem

Reasons: 0 unspecified, 1 key compromise, 3 affiliation changed, 4 superseded, 5 cessation of operation.

## Provisioning a device

Preferred: the device makes its own key pair (it never leaves the device), sends a certificate signing request with common name = its device ID, and the CA signs it (`pki device sign`). Whatever else the request asks for (names, extensions) is ignored: the identity of the certificate comes from the device ID, not from the request. Making the key in the CA (`pki device issue`) is for the simulator and for factory provisioning where the key goes straight into the device.

Before a certificate is issued the device must be registered (`POST /v1/admin/devices`) with the right `simulated` value.

## Revoking and renewing

1. `pki revoke ...` (a lost or stolen device, a leaked key).
2. `pki crl ...` and copy `crl.pem` to the broker.
3. Reload the broker (`SIGHUP`, or restart). The broker refuses the certificate from then on. Also revoke the device in the registry (`POST /v1/admin/devices/{id}/revoke`), which makes the worker reject its data.

Renew a certificate 30 days before it expires: issue a new one for the same device ID, install it, then revoke the old one with reason 4.

## The broker

`deploy/broker/mosquitto-mtls.conf` requires a client certificate, uses its common name as the user name and applies `deploy/broker/acl.conf`: every client may write `tgs/v1/devices/{its own ID}/telemetry` and `.../command-acks` and read `.../commands`; only `tgs-worker` may read all telemetry and acknowledgements and write all commands. Gateways are not covered yet.

## Open items

- Does Arc OS on the ESP32-S3 do mutual TLS with an ECDSA P-256 client certificate, and where does it keep the private key (flash encryption, secure boot)? To confirm with the firmware.
- Signing service: a way for the backend to request certificates without holding the CA key (offline CA with a queue, or an HSM).
- A certificate profile for gateways.
- Commands are not signed yet; for now the broker's ACL is the protection.
- A security review of this package and of the broker configuration.
