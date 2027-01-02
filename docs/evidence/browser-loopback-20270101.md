# Chrome loopback integration — 2027-01-01

The native app and demo were built from the current source and exercised with
headless Chrome against two disposable loopback HTTPS nodes. No NAS was used.

The run passed with `receiptProofs=true` and `folderReadinessProofs=true`:

- file selection, two-pane copy, pause at 1,048,576 bytes, and resume;
- sender/receiver independent SHA-256 equality;
- progress rate and 390px layout checks;
- folder copy in the reverse direction with per-file hashes;
- ready-folder gating, legacy listing read-only behavior, and unready action disabling;
- SQLite integrity, restart persistence, existing-target protection, and cleanup.

The synthetic main file was 4,194,321 bytes. This is browser and loopback
evidence only; it does not validate DSM ACLs or physical NAS networking.
