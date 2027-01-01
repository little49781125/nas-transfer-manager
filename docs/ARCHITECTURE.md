# Architecture

Both NAS devices run the same application and image. There is no permanent primary node. The node holding a copy's destination owns its receive job and private staging; the originating browser can control that job through either application's authenticated interface.

```mermaid
flowchart LR
    Browser[Web browser] -->|HTTPS control| A[NAS A: web + files + jobs]
    Browser -->|HTTPS control| B[NAS B: web + files + jobs]
    A <-->|Pinned mTLS: metadata and chunks| B
    A --> AD[(Local SQLite + private state)]
    B --> BD[(Local SQLite + private state)]
    A --> AF[Explicitly connected folders]
    B --> BF[Explicitly connected folders]
```

The browser is not a NAS-to-NAS payload relay. PC uploads/downloads are separate workflows. Each node owns its local SQLite file; a database file is never mounted/shared between nodes.

## Multiple LAN paths

An installation may advertise an additional HTTPS origin for the second NIC (the current remu/ramu target). The node certificate includes every advertised address, and requests continue to use the same pinned mutual-TLS identity. Peer requests select the registered origins round-robin, and a remote file is fetched in a bounded batch of independent chunks, so large-file transfers can use two TCP connections when routing and the switch permit it. This is application-level striping similar in purpose to SMB Multichannel; it does not bond interfaces, change DSM routing, or guarantee doubled throughput. Support for more origins is reserved for future hardware and is not part of the current physical test claim. A single origin remains the default.

## Storage and integrity

Copy jobs capture source metadata and a source SHA-256, request bounded chunks, verify each chunk and durably record checkpoints. Resume revalidates committed data. The receiver hashes the complete stage independently, rechecks source metadata and publishes without replacing an existing destination. File and directory synchronization precede durable completion. New file jobs retain both checksums in their existing JSON record format; older records without a receiver digest remain readable and are not filled in by assumption.

Writable exports require private stage/file ownership and permissions. Linux traversal uses held directory FDs, no-follow opens, mount identity and single-link checks. These protections complement authentication; path string validation alone is insufficient. Source deletion is not part of copying.

Paged listings can opt into `readiness=1`, returning a read-only destination snapshot bound to the listed directory. The snapshot checks the existing ancestry/private-stage policy and current OS directory access without creating a probe file. Linux uses a held directory FD, filesystem read-only flags and raw `faccessat` with matching real/effective IDs; no old-kernel POSIX-only flag emulation is used. Windows requests creation rights on the existing directory handle and compares its identity. These checks are advisory: all actual mutations still revalidate and handle kernel failures. Kernel I/O time bounds remain cooperative.

The UI disables destination actions for read-only, unsafe, unverified or missing readiness states. Only clients requesting the field receive it, preserving older strict peer decoders. New clients can still browse older peers but cannot infer write readiness from an absent field. This does not enable the experimental Synology ACL policy or grant new export permissions.

## Trust boundaries

Administrator sessions are separate from peer mTLS. Peer origins and certificate fingerprints are pinned. CSRF/Origin checks apply to administrative mutations. The single administrator is local to each node; automatic password/TOTP synchronization is not implemented.

Containers should have only approved folder mounts and minimum numeric UID/group access. Whole-volume RW exposure cannot provide OS-level share confinement merely because an application allowlist exists. Do not expose Docker control sockets to the service.

## Code map

- `cmd/ntm`: application, authentication, storage, jobs, SQLite and embedded web assets.
- `cmd/ntm-demo`: disposable native two-node development launcher.
- `cmd/ntm-image`: offline static-image/archive and dependency-notice packaging.
- `internal/synoacl`: experimental conservative ACL representation/policy; not a general Windows ACL evaluator or enabled general-share writer.
- `tests`: portable synthetic API/browser integration tests.

Private machine-specific deployment controllers, raw storage evidence and credentials are intentionally not in the public repository.
