# Two-LAN activation evidence

Date: 2027-01-01 (local test record)

## Scope

Only the two physical LAN addresses on each NAS were activated. No three-LAN
or larger physical test was performed.

| NAS | primary | alternate |
| --- | --- | --- |
| remu | `192.168.0.153` | `192.168.0.152` |
| ramu | `192.168.0.237` | `192.168.0.238` |

## Local image and source verification

- Docker image: `ntm:multilan-2lan`
- Image ID: `sha256:55afef7e8f3ce89db1ab0c108d5ea9f8898c47fa4bcb45a55b9ab8eeb966f9a2`
- Two-node synthetic Docker smoke: PASS (bidirectional copy, 1 MiB interruption/resume, independent SHA-256, mtime, existing-target 409, restart/reconnect, cleanup).
- Go tests and vet: PASS.
- The current physical target has two paths; the generic implementation's future-origin capacity is not a claim about this hardware.

## Read-only findings before activation

- Both NAS hosts had both LAN addresses assigned.
- Before activation, TCP 18543 was open only on `.153` and `.237`.
- Existing certificates contained only `.153` (remu) and `.237` (ramu).
- Existing app images did not contain the new two-origin configuration.
- ramu MD arrays and the existing app data SQLite database were readable; no RAID or storage repair action was performed.

## Applied changes

For each NAS, the existing node configuration, certificate and key were copied
to a unique `m2lan-20270101.bak` file in the private app data volume before
replacement. The new certificate contains both IP addresses and server/client
extended usages. The peer registration records were updated to the new public
identity packets (new fingerprints) while the app was stopped, then the new
container was started.

New running containers:

- remu: `ntm-app-remu-multilan-m2lan-20270101`
- ramu: `ntm-app-ramu-multilan-m2lan-20270101`

Both use the existing app data volume, existing network, UID/GID `61042:61042`,
read-only root, `cap_drop=ALL`, `no-new-privileges`, 256 MiB memory, existing
tmpfs and ulimits. Only the app's port bindings were expanded to the two LAN
addresses. Existing old app containers were stopped and retained as rollback
containers; they were not deleted.

## Observed result

- TCP 18543: remu `.153` PASS, `.152` PASS; ramu `.237` PASS, `.238` PASS.
- From remu to ramu, mutual client-certificate authentication to
  `/peer/identity` succeeded on both `.237` and `.238`.
- From ramu to remu, mutual client-certificate authentication to
  `/peer/identity` succeeded on both `.153` and `.152`.
- Returned identity packets contained the expected alternate origin and new
  fingerprint on both directions.
- No user-share ACL, DSM firewall, RAID, or network routing setting was changed.

The diagnostic curl used `-k` only for the host-side check because the new
self-signed certificate was not in the PC trust store. The application itself
continues to use its pinned mutual-TLS identity and certificate SAN checks.

## Not yet measured

Aggregate large-file throughput, NIC counter distribution and the 1.5–2x speed
target still need a dedicated synthetic transfer measurement. No user file was
used for that measurement.
