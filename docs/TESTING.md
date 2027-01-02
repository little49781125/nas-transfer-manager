# Tests and evidence

## Core

```sh
go test ./...
go vet ./...
```

CI is configured for Linux and Windows native tests plus a Linux image build/Compose rehearsal. Remote CI success must be observed on the actual commit; the presence of this workflow is not a passing result. CI does not connect to a NAS or validate a particular DSM ACL configuration. Linux service-UID-specific tests may skip when run under another UID; a green general test job must not be reported as that hardware test.

Windows CI resolves its fixture temporary root before running tests. Windows short-name or junction aliases are not valid exported-directory paths; this setup gives synthetic fixtures the real path rather than weakening the application's canonical-directory checks. The workflow prints the original and resolved runner paths for diagnosis.

After a local image build, the portable public-install test uses only fresh labelled resources and loopback ports:

```sh
docker build -t ntm:local .
python tests/compose_smoke.py --image ntm:local
python tests/mounted_only_smoke.py --image ntm:local
python tests/compose_pair_smoke.py --image ntm:local
```

It checks the actual public Compose setup, non-root isolation, synthetic upload/copy, pause/restart/resume, the persisted receiver checksum, modification times and409 destination protection. The fixture is a self-copy within one Linux container; the separate two-node browser tests cover the peer workflow. These scopes must not be conflated. Cleanup checks exact project/image/volume ownership and never performs a system prune.

The mounted-only test starts a separate disposable app and an explicit synthetic read-only bind mount. It checks approval without DSM discovery, write rejection, absence of access after the mount is omitted, restoration after reattaching the same mount, and fixture preservation. It requires Docker's `bind-recursive=disabled` option. It does not test a real DSM ACL or NAS.

The second script prepares two independent Compose nodes on a dedicated Docker bridge. It pairs the nodes, copies in both directions, and restarts both nodes during each paused transfer. It checks independent downloads, timestamps, destination conflicts and persisted receiver receipts. In a separate copy, it stops the source after a committed chunk and checks automatic recovery at the recorded offset once the source starts again. The receiver stays running throughout that copy.

The test publishes only loopback ports. Its HTTP adapter routes the test DNS names to those ports and retains TLS hostname and certificate checks. The apps use ordinary Docker DNS and mTLS. The bridge has the same outbound capability as the public Compose example. The test uses synthetic data and connects to no NAS.

Run `python tests/compose_pair_smoke.py --image ntm:local --disconnect-network` to interrupt only the source's connection to the disposable bridge. Both app processes stay running during that copy. The test waits for the receiver to report reconnection, confirms the destination is still hidden, restores the source's Docker DNS name and checks the resumed offset and independent SHA-256. This exercises Docker network loss and recovery on the test PC.

## Real browser integration

Build a native app and demo launcher. The scripts use disposable loopback processes and synthetic files, never a NAS.

```sh
go build -o ntm ./cmd/ntm
go build -o ntm-demo ./cmd/ntm-demo
python tests/copy_rate_smoke.py --ntm ./ntm --demo ./ntm-demo \
  --browser-node /path/to/node --chrome /path/to/chrome --receipt-proofs \
  --folder-readiness-proofs
```

Python3.10+, Node.js24+ and Chrome are needed. Use absolute browser paths. On Windows use the `.exe` output names. The test selects a file through Chrome, pauses, restarts both nodes, resumes the same job, checks source/receiver/independent destination hashes, modification time, collision protection and persisted checksum receipts after another restart. It also renders old/mismatched checksum records as **DOM-only fixtures**, leaving the real saved job untouched.

Other portable scripts cover uploads, folder trees and downloads. Read their CLI usage before running. Do not run scripts from an issue against your real NAS.

For a three-node loopback browser test, run `python tests/three_node_smoke.py --ntm ./ntm --demo ./ntm-demo --browser-node /path/to/node --chrome /path/to/chrome`. With Python 3.11 or later, it starts three disposable processes, registers all six peer directions and copies both ways between nodes B and C from node A's UI at a 320px viewport. It checks the resulting files with independent SHA-256 calculations and cleans up the fixtures. It does not validate three physical NAS devices.

The folder-readiness option checks an actual writable target, requests a legacy-format listing with the readiness field omitted, and confirms browsing still works while destination actions remain disabled. Other denial states use DOM-only fixtures. Separate Linux tests exercise actual permission failures and a read-only container filesystem; neither is a test of the Synology ACL enforcement module.

## Observed scope

- Native Windows and actual PC Linux containers have exercised the core copy engine, persistent jobs, resume and no-overwrite behavior.
- A limited physical DSM trial copied16MiB+17 bytes in each direction, paused/resumed at2MiB, checked independent full SHA-256 and modification times and preserved existing targets. Only two explicitly prepared private trial children were writable.
- New receiver-checksum receipt/UI changes are verified locally; the existing DSM apps continue to use their earlier fixed binary until a separately verified update.
- These results do not validate every share ACL, simultaneous external source edits, multi-NIC speed, power-loss durability or long-term unattended operation.

Private execution logs, actual addresses, certificates, databases and backups are not published. Public tests must stand on their own and use synthetic fixtures. Report unrun tests as unverified and retain failures honestly.

## Large file recovery

Use the freshly built `ntm` and `ntm-demo` binaries to run the optional native loopback test. It requires at least 16 GiB free in the local temporary storage and creates a synthetic 4.25 GiB file plus its copy. The timeout is in seconds.

```sh
python tests/large_transfer_smoke.py --ntm ./ntm --demo ./ntm-demo --timeout 300 --crash-receiver
```

The test kills the receiver after the committed progress crosses 4 GiB, restarts it with the same state, and resumes the original job. It checks the recent progress stored in SQLite, the durable chunk log, independent SHA-256 hashes, modification time and destination protection. This exercises abrupt process termination on the test PC. It does not simulate power loss or connect to a NAS.

For the folder limit, run `python tests/tree_smoke.py --ntm ./ntm --demo ./ntm-demo --full-tree` with Python 3.11 or later. The synthetic folder contains 507 files and five directories including its root. The test first checks that one additional entry is rejected without creating a destination. It then copies the 512 entries with a pause and restart, and checks file hashes, modification times, empty directories and existing-target protection.

## Large-file transfer checks

Run `go test ./cmd/ntm -run 'TestVerifiedWaveNegotiation|TestStreamingCopyPendingManifestAndResume|TestBatchedCheckpointDurability'` to cover a bad or missing checksum trailer, a legacy response, interrupted manifest calculation, changed sources and corrupted staged data.

For a disposable 256 MiB + 17 byte loopback copy, set `NTM_MEASURE_COPY=1` and run `go test -count=3 -v ./cmd/ntm -run '^TestLargeCopyThroughput$'`. Also set `NTM_MEASURE_DUAL=1` to exercise two local TLS listeners and repeated buffer swaps with a 32 MiB budget. The host and RAM budget affect results. The printed allocation figure is cumulative across the test process. It does not measure peak RAM or physical NIC throughput.

Report rates in decimal MB/s (1,000,000 bytes per second). For physical hosts, measure from job submission through verified completion. Record payload transfer time separately and compare interface byte counters on both nodes. Keep simultaneous unrelated traffic and disk maintenance in the run notes.
