# Synology and ACL boundaries

The limited trial workflow has been exercised on DSM7.4.1/Linux4.4.302+/Docker24.0.2, including a DS220+ and a separate nonstandard DSM host. This is not certification of every model, official support for a third-party loader or proof of storage health.

## Reading shares

Bind only explicitly approved share paths. Start read-only with a non-administrator numeric UID/GID and only the necessary supplementary group. The application can discover configured mounted paths; it cannot see unmounted shares. DSM File Station API discovery is separate and also needs network, TLS and account permissions.

New volumes or unmounted shares require deployment configuration. The app must not mount them by accessing the Docker socket. Names beginning with `@` are not a reliable authorization or share-registration mechanism.

## Writing without weakening checks

Synology's ACL-enabled filesystem can show a directory as mode0000 to host root and mode0777 to a service UID. Neither view alone proves whether private staging is safe. Numeric UID tests also do not prove every DSM user or group mapping.

The current stable storage path requires service-owned, restrictive POSIX staging. An explicitly approved synthetic trial succeeded using private0700 child directories. **Do not apply that ACL conversion to an arbitrary existing share.** General ACL-preserving writes remain incomplete.

The experimental `internal/synoacl` parser reads the version1 inherited xattr representation and conservatively rejects unknown fields, untrusted grants and applicable denials. A group is not trusted merely because the service belongs to it: it must also be explicitly trusted, with membership verified and monitored outside this parser. The parser cannot prevent membership changes. It is not enabled by config/HTTP and has not established safety for arbitrary Synology shared-folder writes. Kernel access checks, complete effective ACLs, actual service groups, root/file identity, mount and hardlink protections, and concurrent ACL changes all need to be considered together.

Destination-readiness snapshots report whether the selected folder currently passes the existing storage policy and OS access checks. They never create a test file or change an ACL. A read-only or unverified result disables destination actions in the new UI; a ready result does not enable general ACL writes or replace the checks performed during the real copy.

ABI reference: [public Linux4.4 header mirror](https://github.com/wellfrogliu/Synology-MT7601u/blob/90ee0df49755fac621e2dc967adcf9fea189bfe2/kernel/linux-4.4.x/include/uapi/linux/syno_acl_xattr_ds.h). This mirror is not the exact target DSM kernel or the entire proprietary enforcement module. The parser is independently implemented; ABI constants are not a claim to reproduce all ACL evaluation behavior.

DSM File Station APIs are another possible approach to preserving DSM account permissions, but are not a drop-in replacement for the transfer engine. The [File Station API guide](https://global.download.synology.com/download/Document/Software/DeveloperGuide/Package/FileStation/All/enu/Synology_File_Station_API_Guide.pdf), checked 2026-12-23 UTC, documents list, permission check, upload, download and file operations. Its upload v2/v3 parameter table describes a multipart file, modification time and conflict handling, but does not specify a byte-offset resume protocol; its listed server-side checksum API is MD5. This guide alone therefore does not establish resumable uploads or independent SHA-256 on the destination. Other DSM versions or APIs may behave differently and require discovery and testing. A permission check is a point-in-time observation, not a guarantee against concurrent changes. No File Station writer is enabled by this project.

## Deployment constraints

- No root/privileged container, host agent, whole-volume RW default, host network or Docker socket workaround.
- No parent-share ACL/account/group/firewall changes as an installation shortcut.
- Keep app state, credentials and backups separate from exported user files.
- CPU shares are relative weights, not a strict CPU-percentage limit. Hardware and Docker resource support vary.
- Two NICs do not guarantee2Gbps, and no transcoding/hardware-acceleration performance is promised.

Use synthetic files and documented ownership first. Stop writes on ambiguous permissions, identity, storage warnings or cleanup. Preserve original files and partial data while investigating.
