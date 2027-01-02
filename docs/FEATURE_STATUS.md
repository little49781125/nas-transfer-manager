# Feature status

This page separates implemented behavior from evidence that is still local-only. `Locally verified` means synthetic Docker nodes and automated tests; it does not certify every DSM share or ACL.

## Usable preview behavior

| Feature | Status | Evidence / limit |
| --- | --- | --- |
| Administrator login and HTTPS | Implemented, locally verified | Two local nodes and Go tests |
| Multiple server registration | Implemented, locally verified | Three local HTTPS nodes with mTLS |
| Two-pane file browser | Implemented, locally verified | Chrome and local-node tests |
| Explicit share selection | Implemented, conditional | Only explicitly mapped shares; no automatic all-share exposure |
| Listing, back/up navigation and keyboard movement | Implemented, locally verified | Long lists and mobile widths |
| Name, size, modified time, sorting, search and multi-select | Implemented, locally verified | Synthetic fixtures |
| PC upload/download | Implemented, locally verified | Independent SHA-256 checks |
| Direct NAS-to-NAS copy engine | Implemented, locally verified | Bidirectional local Docker nodes |
| Transfer rate and ETA | Implemented, locally verified | Based on committed chunk progress |
| Pause/reconnect/resume | Implemented, locally verified | Network loss and node restart |
| Independent SHA-256 and mtime verification | Implemented, locally verified | Sender and receiver calculate independently |
| Existing-target protection | Implemented, locally verified | Conflict returns 409; no implicit overwrite |
| Create folder | Implemented, conditional | Only on an approved writable folder |
| Rename | Implemented, conditional | No-replace rename on an approved writable folder |
| Delete, trash, restore and confirmed permanent deletion | Implemented, conditional | `.ntm-trash`, writable approval required; automatic cleanup is still disabled |
| Mobile layout | Implemented, locally verified | 320/390px layouts |
| Simple Korean UI | Implemented, locally verified | Uses NAS/share-folder wording and minimal controls |
| Multiple LAN paths | Conditional, locally verified | The current remu/ramu target uses two paths (one alternate); failed read paths cool down and chunks continue on the remaining path. Target is 1.5–2x on large files, but physical throughput is unmeasured |

## Not yet proven as an operational feature

- Automatic discovery and mounting of every DSM shared folder
- General DSM-ACL-preserving writes on arbitrary shares
- Rename/delete on live remu or ramu user data
- Whole-volume, `homes`, or Docker-socket access
- Physical NIC aggregation or a guaranteed 2 Gbps result
- Automatic restart/deployment of the current ramu app container

Only explicitly approved test shares should be used on a real NAS. Read-only and writable mappings must remain visibly distinct; ambiguous permissions must fail closed.

## Verification commands

```text
go test ./...
go vet ./...
node --check cmd/ntm/web/app.js
```

The two-node Docker test covers bidirectional copy, interruption at 1 MiB, resume, independent SHA-256, timestamps, existing-target protection, node restart, reconnect and cleanup. It is not a real-NAS acceptance test.

