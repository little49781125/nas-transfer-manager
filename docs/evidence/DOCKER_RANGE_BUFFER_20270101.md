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

## LAN path failover revision

The range reader now retries one failed idempotent range request on the next
advertised private origin and places the failed origin on a short cooldown.
Mutations are not retried. The fallback unit test passed, and the latest
two-node Compose run `458e6b70ac6d` passed the bidirectional,
pause/resume, network-detach recovery and SHA-256 checks above.

- Latest image ID: `sha256:1bb4d169d143ae4291c383814ab31b1801a301729bc1a30da0335ba7bb52eea0`
- Latest image tar SHA-256: `1531F54224D399E1DA39935A1A908BFBFE3D5E9667423B9C5D76F50982E291A2`

These results validate the local Docker implementation only. They do not prove
arbitrary DSM ACL behavior, all-share discovery, or NAS HDD/multi-NIC speed.
