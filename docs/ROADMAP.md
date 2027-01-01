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

## Next: make actual NAS folders practical

- ACL-preserving read/write eligibility and isolated file I/O with directory/mount identity protections.
- Clear GUI distinctions between disconnected, read-only and writable folders.
- Easier installation and pairing, English UI/i18n, keyboard and screen-reader access.
- Safe 30-day trash cleanup runs when the trash is opened; only records with matching metadata and object identity are removed, while malformed or changed records remain preserved. Recoverable trash and restore are available on explicitly configured writable shares.
- Stronger large-file, disconnect, cancellation and restart recovery exercises.
- Document administrator password changes across independent nodes; safe synchronization remains a design task.

## Later

Metadata mapping, bounded concurrent transfers, large-directory indexing and measured multi-NIC optimization. File previews and archive creation or extraction are outside the current project scope. Safe moves must preserve originals when deletion safety cannot be proven.

No automatic source deletion, ACL conversion, privileged-container fallback or whole-volume RW exposure is a roadmap shortcut.

