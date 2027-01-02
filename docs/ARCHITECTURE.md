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

A node advertises one HTTPS origin by default and can add up to three more. All addresses use one pinned peer identity. Large remote files use a separate request for each path, with disjoint byte ranges. Failed paths enter a temporary cooldown. A fallback read must pass the same identity, version and checksum checks. A range has a separate 20-second idle timer while waiting for response headers or body bytes, alongside its longer overall deadline. Receiving bytes renews the idle timer. A stopped stream can therefore enter reconnect handling without waiting for the complete large-range deadline. DSM routing and firewall rules stay under the operator's control.

The optional `NTM_LAN_SOURCE_MAP` maps a peer's private IPv4 addresses to distinct private addresses present in the local network namespace. The app listens only on the corresponding advertised addresses when this option is enabled. An absent source address stops startup. An unmapped peer is rejected. Keep the default bridge deployment unless the network design has been reviewed. Host networking reduces isolation and can change firewall behavior.

Two physical NICs per node were exercised with synthetic data. Both receive counters increased in the dual-path runs. Physical cable failure and configurations with more than two physical links remain unverified. Actual throughput depends on disk, CPU, link and verification time.

## Storage and integrity

For unrestricted remote files of at least 64 MiB, the receiver can start fetching ranges while the source calculates its full SHA-256. A pending snapshot pins the original version across interruption. The receiver rejects a changed snapshot. Older peers that return a full manifest or a whole-range digest still work. Before a downgrade, finish jobs with a `pending_source` field and verify the backup. Older strict JSON readers can reject those in-progress records.

Two alternating memory buffers overlap reads and writes. Each path uses up to 64 MiB per round within the job's transfer budget. A negotiated response carries a SHA-256 digest of the ordered 1 MiB checkpoint hashes in its trailer. The receiver independently computes these hashes and checks the trailer before writing. Linux can reserve up to 128 MiB ahead on the private stage without changing its logical size. Only a synced stage followed by a synced checkpoint counts toward resume. Resume revalidates the stored bytes.

The receiver reads back every synced stage byte in order, overlapping verification with later network ranges. Resume hashes the committed prefix again. Finalization checks the exact stage size and compares the full receiver SHA-256 to the full source digest, rechecks the source version and publishes without overwriting. Completion requires file and directory synchronization. Legacy records without a receiver digest remain readable.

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
