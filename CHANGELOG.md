# Changelog

## Unreleased

- Added safe rename, private trash move and no-overwrite restore actions for writable shares.
- Added an explicit configurable Docker bridge subnet so deployment does not silently pick a firewall-incompatible network.
- Removed the text-preview UI; the copy-confirmation list remains.

## Unreleased developer preview

- Symmetric two-node browser UI, explicit shared-folder browsing and direct mTLS copies.
- File/folder copying, chunk checkpoints, pause/resume, persistent jobs and restart recovery.
- Active copies save recent progress so an unexpected receiver restart can display it while the job waits for the user to resume. The resumed copy verifies its stored chunks before continuing.
- SHA-256 verification, modification times, no-overwrite publication, upload/download and copy rate limits.
- Independent receiver SHA-256 receipts for new file copies; preserve old completion records without inventing a missing receiver hash.
- Read-only destination-folder readiness checks and clearer disabled copy/upload/folder actions when safety or permissions cannot be confirmed.
- Korean UI with source/destination panes, folder shortcuts, multi-selection and verification details.
- Initial public contributor, security, installation and release documentation.

No stable release has been published. General Synology ACL-preserving writes, native macOS support and media/trash/archive features are not completed.
