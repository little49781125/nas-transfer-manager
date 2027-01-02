# Changelog

## Unreleased

- Scaled resumable range reads with file size and the configured 16 MiB–4 GiB
  RAM budget, while keeping durable checkpoints at 1 MiB. Failed idempotent
  range reads now move to the next advertised private LAN path once.
- Displayed live transfer speed in `MB/s`, including a clear `<0.01 MB/s` value
  for very slow transfers, and published the reproducible Docker package
  builder and tag-based archive loading instructions.
- Preserved expired trash entries until an explicit, verified cleanup procedure exists. Trash records now bind to the moved object's device and inode identity, validate the recovery item before restore, and refuse service staging/trash paths as mutation targets.
- Documented the Docker subnet and firewall mismatch that can make one peer direction fail while the host remains reachable. Installation guidance now requires checking the application network in both directions.
- Added a fixed, configurable Docker bridge subnet to the Compose example and a two-node regression for remote folder rename, trash movement and restore.

## Unreleased developer preview

- Add confirmed file/folder rename and delete actions for explicitly configured writable shares, with path containment, symlink rejection and destination collision protection.

- Simplify the file browser, allow swapping the two panes, and add independent back/forward navigation across folders, shares, servers and search results. Remove the text-preview UI; file previews and archives are outside the current scope.
- Show recent copy speed and the estimated remaining transfer time.
- Simplify copying and pasting server connection information while requiring fingerprint confirmation.
- Expand the folder-selection touch target and keep large shared-folder lists compact.
- On narrow screens, switch between file and destination panes while keeping the selected files.
- Show file sizes and modification dates in sortable browser columns.
- Select and copy files or folders in either direction, including dragging to a destination folder, using the existing copy protections.
- Choose either open pane as the destination for a PC upload.
- Save a selected file from either pane to the PC.
- Create folders in either writable pane without switching their locations.
- Allow explicitly mounted, isolated read-only shares to be added at startup to an existing discovery configuration without rewriting it; DSM hardware validation is pending.
- Load the next page when scrolling through a large folder, preserving selection and position.
- Keep the server list compact while retaining per-server connection details and removal confirmation.
- Symmetric two-node browser UI, explicit shared-folder browsing and direct mTLS copies.
- File/folder copying, chunk checkpoints, pause/resume, persistent jobs and restart recovery.
- Active copies save recent progress so an unexpected receiver restart can display it while the job waits for the user to resume. The resumed copy verifies its stored chunks before continuing.
- SHA-256 verification, modification times, no-overwrite publication, upload/download and copy rate limits.
- Independent receiver SHA-256 receipts for new file copies; preserve old completion records without inventing a missing receiver hash.
- Read-only destination-folder readiness checks and clearer disabled copy/upload/folder actions when safety or permissions cannot be confirmed.
- Korean UI with source/destination panes, folder shortcuts, multi-selection and verification details.
- Initial public contributor, security, installation and release documentation.

No stable release has been published. General Synology ACL-preserving writes and native macOS support are not completed. Media previews and archive tools remain outside the current scope; recoverable trash and restore are available on explicitly configured writable shares.

- Added user-confirmed permanent deletion for an individual, verified trash item. It rejects tampered identities, links and special files, bounds recursive removal, and never runs automatically.
