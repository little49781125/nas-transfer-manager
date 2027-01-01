# NAS Transfer Manager

**Browse two NAS devices side by side. Copy directly. Resume safely. Verify every file.**

[한국어](README.ko.md) · [Feature status](docs/FEATURE_STATUS.md) · [Try the demo](#try-it-locally) · [Installation](docs/INSTALLATION.md) · [Internal multi-LAN](docs/MULTI_LAN.md) · [Contribute](CONTRIBUTING.md) · [Roadmap](docs/ROADMAP.md)

NAS Transfer Manager is an independent, Docker-oriented web file manager for direct NAS-to-NAS copying. The same application runs on both devices: either web interface can browse the connected folders and control transfers.

**Status: developer preview.** Core copy workflows work and a guided fresh Docker-volume installer is included. General Synology ACL-preserving writes, upgrades of existing installations and production hardening are still being developed. The interface is currently Korean-first. English documentation and translation contributions are welcome. No stable release or prebuilt production image is promised yet.

## What works

- Two-pane local/remote browsing, folder navigation, file details, sorting, bounded search and multiple selection.
- Direct HTTPS/mTLS file and folder copying. Your browser controls the job; the NAS devices exchange the payload.
- Chunk checkpoints, pause/resume, persisted jobs and restart recovery.
- Per-chunk checksums and independent full-file SHA-256 verification before publication.
- Receiver checksum receipts, modification-time preservation and protection against existing-file replacement.
- Progress, speed limits, recent job history, clear failure states and explicit resume controls.
- The live transfer speed is shown in `MB/s`; the range-read RAM budget defaults to 1 GiB and can be set from 16 MiB to 4 GiB.
- Per-folder destination checks with clear read-only/unavailable states before copying, uploading or creating a folder.
- Administrator login with Argon2id, secure sessions, CSRF checks and pinned peer identities.
- Browser upload with incremental hashing and resumable chunks; local/remote downloads with HTTP Range support.
- Optional alternate HTTPS origins can split large-file chunk requests across several paths; a failed read path is temporarily skipped and the transfer continues on the remaining path. The target is 1.5–2x on large files when hardware allows it, but this is application-level striping, not SMB bonding or a 2 Gbps guarantee.

The core uses Go, SQLite and browser JavaScript. It does not require a DSM host agent or a Docker socket inside the application.

## Download the developer preview

The [v0.1.0-alpha release](https://github.com/little49781125/nas-transfer-manager/releases/tag/v0.1.0-alpha) includes a Linux amd64 Docker image, a checksum, and English and Korean quick-start guides. To try it without a Go toolchain, verify the ZIP, extract it, and open `START-HERE.md`.

This preview intentionally excludes photo, video, PDF and text previews and archive tools. It focuses on the file-management UI and transfer safety.

## Try it locally

Use synthetic data first. Go **1.26 or newer** is required.

```sh
git clone https://github.com/little49781125/nas-transfer-manager.git
cd nas-transfer-manager
```

**Windows PowerShell:**

```powershell
.\scripts\run-local.ps1
```

**Linux:**

```sh
sh scripts/run-local.sh
```

If you only have Docker Desktop and do not want to install Go, build the image and run the PowerShell launcher:

```powershell
docker build -t ntm:local-ui-trash .
.\scripts\run-local-docker.ps1
```

It creates two fresh synthetic volumes and serves the nodes on ports `18543` and `18544`. No NAS folder is mounted.

The launcher prepares two disposable nodes, certificates and example files. Open the HTTPS address printed in the terminal and use the generated **demo** password. The local demo uses a self-signed certificate; verify that you are opening the printed loopback address. Never reuse your DSM password for the demo.

1. Log in and choose a server and folder in each pane.
2. Click a folder to open it. Select files or folders in either pane.
3. Click **여기에 복사** (“Copy here”) in the other pane or drag the selection there. Watch progress below the browser panes.
4. Pause, resume and open the completed job's verification details to inspect both checksums.

Stop the launcher with Ctrl+C. [Installation](docs/INSTALLATION.md) covers Docker and the extra considerations for actual NAS folders.

## Safety and current limits

- The app sees only explicitly connected and approved folders. It cannot automatically access an unmounted host share.
- Writable folders and private staging must pass ownership, permissions, directory identity, mount-boundary and link checks. Read-only access does not imply safe write access.
- Synology ACLs can produce different POSIX mode views. **Do not disable the checks, remove existing ACLs, run as root or mount the whole NAS to make an error disappear.** General ACL-preserving writes remain a development task.
- Existing destinations are refused. File and folder rename, recoverable trash/restore, and explicit permanent deletion from the trash are available only on explicitly configured writable shares. Permanent deletion requires a confirmation and is never automatic. Automatic 30-day cleanup awaits a safe deletion procedure; ambiguous records are preserved. Automatic source deletion or rollback are not available. File previews and archive creation or extraction are outside the current scope.
- A checksum confirms the copied contents. It does not prove the health of a storage pool or make concurrently edited source files a consistent snapshot.
- Keep the service on a trusted network. It is an early developer preview, not an audited internet-facing file service.

See [Synology notes](docs/SYNOLOGY.md), [architecture](docs/ARCHITECTURE.md) and [testing](docs/TESTING.md). A [local verification screenshot](docs/assets/verification.png) shows the actual checksum details.

## Help build it

Useful contributions include English UI/i18n, accessible file navigation, container installation, ACL-preserving storage design and reproducible failure cases. Hardware reports are welcome without private filenames, addresses, logs containing secrets or access to your NAS.

- [Report a bug](https://github.com/little49781125/nas-transfer-manager/issues/new/choose)
- [Discuss an improvement](https://github.com/little49781125/nas-transfer-manager/issues/new/choose)
- Read [CONTRIBUTING](CONTRIBUTING.md), [CODE_OF_CONDUCT](CODE_OF_CONDUCT.md) and [SECURITY](SECURITY.md).
- Track work in GitHub Issues and pull requests. Small, reviewable changes with synthetic-data tests are easiest to merge.

## License

Apache-2.0 for project code. Bundled and linked dependencies retain their own licenses; see [NOTICE](NOTICE) and [third-party notices](THIRD_PARTY_NOTICES.md). This project is not affiliated with Synology.

