# Product development instructions

Read README, CONTRIBUTING, SECURITY and docs/ARCHITECTURE.md before changing
the product. Use GitHub Issues and PRs for user-facing work and acceptance
criteria. Keep reports factual about what was run.

## Invariants

- Same application on each node; no fixed primary server or DSM host agent.
- Administrator sessions and pinned peer mTLS are different trust boundaries.
- Containers remain non-root; no Docker socket, privileged or host-network fix.
- Exports require held directory identity, no-follow traversal, mount-boundary
  and link checks. Never substitute a string-prefix path check.
- Preserve existing target files. Full receiver SHA-256 and durable checkpoint
  validation precede no-replace publication. Do not auto-delete sources.
- Keep private state/staging checks. General Synology ACL-preserving writes are
  experimental; never silently select that policy or convert a user's ACL.
- Trash deletion is recoverable by default. Permanent deletion is an explicit,
  authenticated, identity-checked action for one trash item at a time; it must
  reject links/special files, bound recursive work, and never run automatically.
- Existing config, credentials, certificates, peers and job JSON must survive.
  Preserve legacy completion rows without inventing a missing receiver digest.
- A database/checkpoint/cleanup uncertainty stops writes; do not initialize an
  empty replacement or call a later successful write proof of recovery.

## Structure and validation

`ntm` contains the backend and embedded browser UI. `ntm-demo` creates disposable
local nodes. `ntm-image` packages static images and license notices offline.

Use `go test ./...`, `go vet ./...` and the synthetic API/Chrome/Compose tests
in docs/TESTING.md as appropriate. Distinguish Windows, Linux Docker, mocks and
physical NAS observations. Never run a public test against real user data or
add automatic NAS deployment to CI. Scope cleanup to test-owned resources.

Local deployment evidence, private backups, credentials and personal NAS
details are excluded from the public Git tree. Do not force-add them.
