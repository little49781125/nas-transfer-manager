# Local Docker pair verification — 84da7f9

Run: `17c100980c68`  
Image: `sha256:7064b0c1409e4cb9a5e53c2cebf243aee136dbb38191ec490345be96371e1f4a`  
Environment: two disposable Linux Docker containers on the development PC. `NAS_connections=0`.

The run passed with:

- bidirectional 4,194,321-byte copies;
- pause and resume at 1,048,576 bytes in both directions;
- independent sender/receiver SHA-256 equality;
- preserved modification times and existing-target `409` protection;
- mTLS pairing, destination readiness, and both-node restart recovery;
- automatic recovery after a Docker network detach;
- folder rename, trash, and restore checks;
- completed receipts and identities preserved;
- all resources owned by the test cleaned up.

This is a synthetic local Docker result. It does not prove DSM ACL behavior, physical NAS disk performance, or two-NIC throughput.
