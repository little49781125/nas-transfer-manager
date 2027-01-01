# Docker range-buffer verification — 2027-01-01

This is a disposable PC Docker verification. It did not connect to remu, ramu,
or any user NAS data.

## Image

- Tag: `ntm:range-buffer-20270101`
- Image ID: `sha256:7541071476510e7aafc8f94404fe7db1ba776886f85d34330dbaf5f8019396e6`
- The image was built from the `codex/ui-navigation` working tree after commit
  `3f74d21`.

## Single-node Compose smoke

- Run: `c9a05ca55c1c`
- Result: PASS
- Synthetic payload: 4,194,321 bytes
- Pause/resume offset: 1,048,576 bytes
- Source and receiver SHA-256: `d9174f1d17e695b4de846b2a00b9516d032255cacff687446383bd77511d6fdc`
- Modification time preserved: yes
- Existing target protection (HTTP 409): yes
- Receipt survived restart: yes
- Owned Docker resources cleaned: yes

## Two-node Compose smoke

- Run: `23f426b26760`
- Result: PASS
- Bidirectional copy: yes
- Both nodes restarted: yes
- Network-detach recovery: yes
- Pause/resume offset in both directions: 1,048,576 bytes
- Independent sender/receiver SHA-256 values matched in both directions
- Rename, trash and restore through the opposite node: yes
- Owned Docker resources cleaned: yes

## Read-only mounted-share smoke

- Result: PASS
- Explicit synthetic bind mounts only
- Missing mount became unavailable after restart
- Reattaching the same mount restored access
- Write remained rejected and fixtures were preserved
- Owned Docker resources cleaned: yes

These results validate the local Docker implementation only. They do not prove
arbitrary DSM ACL behavior, all-share discovery, or NAS HDD/multi-NIC speed.
