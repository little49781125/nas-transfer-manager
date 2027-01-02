# Clean checkout pair rehearsal — 2027-01-01

The Docker image built from the fresh public checkout was used for two
disposable Linux nodes.

- run: `f8ee6944a75b`;
- image ID: `sha256:a2a0532ea700738a3c977c28655d392994817fd25219e1a3ceb334c761e98762`;
- `NAS_connections=0`.

Both directions passed with 4,194,321-byte synthetic files, pause/resume at
1,048,576 bytes, independent SHA-256 equality, mtime preservation, existing
target `409`, mTLS pairing, restart persistence, destination readiness, network
detach recovery, and folder rename/trash/restore. Owned test resources were
cleaned up.

This is a local Docker pair rehearsal. Browser verification and real Synology
ACL/NIC measurements remain separate release gates.
