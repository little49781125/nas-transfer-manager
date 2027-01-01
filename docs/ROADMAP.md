# Roadmap

GitHub Issues and pull requests are the work tracker. This page records priorities, not dates or guarantees. Reproducible synthetic tests and clear limits take precedence over feature counts.

## First usable preview

- [x] Administrator login, HTTPS and symmetric peers.
- [x] Local/remote browsing and user-driven file/folder copying.
- [x] Chunk resume, persistent jobs, SHA-256, timestamps and existing-target protection.
- [x] Progress/rate controls, PC uploads/downloads and basic Korean two-pane GUI.
- [x] Independent receiver checksum history without rewriting legacy records.
- [ ] Public clean-install rehearsal from repository instructions.
- [ ] Green public CI and reviewed distribution notices.
- [ ] Complete the [release checklist](RELEASE_POLICY.md) before publishing an installable release.
- [x] Conditional rename, private trash move and no-overwrite restore for writable folders.

## Next: make actual NAS folders practical

- ACL-preserving read/write eligibility and isolated file I/O with directory/mount identity protections.
- Clear GUI distinctions between disconnected, read-only and writable folders.
- Easier installation and pairing, English UI/i18n, keyboard and screen-reader access.
- Stronger large-file, disconnect, cancellation and restart recovery exercises.
- Document administrator password changes across independent nodes; safe synchronization remains a design task.

## Later

Automatic 30-day trash cleanup, metadata mapping, bounded concurrent transfers, large-directory indexing and measured multi-NIC optimization. Safe moves must preserve originals when deletion safety cannot be proven.

No automatic source deletion, ACL conversion, privileged-container fallback or whole-volume RW exposure is a roadmap shortcut.
