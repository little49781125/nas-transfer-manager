# Internal multi-LAN transfer

NAS Transfer Manager can use an additional **private IP** HTTPS origin for the
second LAN on the current remu/ramu hardware. The implementation also accepts
more alternate origins for future hardware, but this project does not require
or claim a test of three or more physical LANs. It is application-level striping. It is
not SMB Multichannel, link aggregation, policy-routing setup, or a promise of
2 Gbps.

## Addresses for the current pair

Use these values only after checking that the addresses are assigned to the
same NAS and that TCP port `18543` is reachable on both paths:

```env
# remu
NTM_ORIGIN=https://192.168.0.153:18543
NTM_ORIGIN_ALTERNATES=https://192.168.0.152:18543

# ramu
NTM_ORIGIN=https://192.168.0.237:18543
NTM_ORIGIN_ALTERNATES=https://192.168.0.238:18543
```

The values belong in a new-node setup file. Do not put passwords or private
keys in that file.

The Docker port must also be published on both host addresses. Use the
repository's optional override (in addition to `compose.yaml`):

```sh
docker compose --env-file examples/node.env \
  -f examples/compose.yaml -f examples/compose.multilan.yaml up -d --no-build app
```

Set `NTM_PRIMARY_BIND_ADDRESS` and `NTM_SECONDARY_BIND_ADDRESS` to the two
addresses of the same NAS. The guided installer selects this override
automatically when `NTM_ORIGIN_ALTERNATES` is nonempty. If the second address
is not listening, the app cannot use it even when it appears in the
certificate.

## RAM buffer setting

The transfer buffer is RAM, not disk space. New nodes use a 1 GiB safety
budget by default and accept `-transfer-buffer-mib 16..4096` during
initialization. This is an upper bound, not a reservation: the app does not
fill the whole value, and its eight-request safety ceiling normally uses much
less. The preview Compose template now defaults to a 1 GiB container limit
with a 768MiB Go heap limit, while an existing 256MiB container remains a
256MiB container until it is deliberately changed. Raise an existing
container limit only after checking free NAS memory and other services, and
never treat the configured budget as proof that the NAS has that much free
RAM.

## Important certificate rule

Every alternate address must be present in that node's HTTPS certificate SAN.
The application rejects an address that is missing from the certificate or
that is not a private/local IP. An existing installation cannot safely gain a
new address by editing only the JSON: changing the certificate changes the
node identity and can invalidate registered peers. Back up and re-pair as a
separate maintenance task if a certificate rotation is required.

## What is measured

The sender opens a bounded number of independent requests and selects
registered origins round-robin. Durable resume checkpoints remain 1 MiB. The
wire range size grows with the remaining file size and configured RAM budget:
small files keep a roughly 4 MiB boundary, while very large files can use
ranges up to 1 GiB. With two or more registered origins it keeps up to four
range requests in flight per origin (up to eight total); an older peer can fall
back to individual chunk requests. This is request pipelining, not SMB
Multichannel.
Measure
the real result with synthetic files and record switch counters, both NAS NIC
counters, CPU, disk throughput and the aggregate transfer rate. Do not change
DSM routing, bonding or firewall defaults as part of this feature. The first
two-path synthetic read measurement is recorded in
`docs/evidence/MULTI_LAN_SPEED_20270101.md`; the earlier two-path measurement
verified SHA-256 but did not reach the 1.5x target. The range-batching and
higher fan-out changes still need a fresh same-file benchmark before any
performance claim is made. A whole-file single-stream copy is a useful
benchmark baseline, but it cannot replace checkpoints for an interrupted
transfer unless a resumable HTTP range protocol is separately verified.

The local comparison harness is `go test -buildvcs=false ./cmd/ntm -run
TestTransferMethodComparison -count=1 -v`. On the development PC it measured
one cached loopback sample at 264.10 MiB/s for individual 1 MiB requests,
307.94 MiB/s for 4 MiB range batches, and 402.79 MiB/s for a single stream.
These numbers are not NAS measurements and are not a throughput guarantee;
they show why the single stream is a useful baseline while range batching is
the safer resumable optimization.

The receiver does not choose a second interface after a request arrives. Each
request is sent to the destination address selected by the sender, and the
receiver's HTTPS listener accepts both bound addresses. Therefore the expected
pattern is two destination addresses on the receiver, not a separate
"receive worker". If DSM shows traffic on only one receiver NIC, first compare
the actual destination IP and switch/NAS counters; a route, Docker port bind,
switch hash, or stale peer registration may be selecting one path. The app must
not claim two-path use from sender counters alone. A path is considered active
only when its destination-origin request succeeds and the receiver observes
that interface; otherwise it is treated as unavailable and the transfer keeps
the integrity checks on the remaining path.

## Speed target

For a large synthetic file on the two-LAN target, the engineering target is **at least 1.5x the
single-path throughput**, with **2x as the upper goal** when both links, the
switch and the disks have spare capacity. This is a target, not a guarantee.
Report the median of three single-path and three two-path runs with the same
file, destination and rate limit. A result below the target is a performance
finding, not permission to weaken integrity checks or change DSM networking.

If one advertised path cannot connect during a read-only chunk request, that
path is put on a short cooldown and the next internal path is tried. The
transfer continues with the remaining path instead of repeatedly waiting on a
dead LAN. This fallback is limited to idempotent chunk reads; file mutations
are never automatically retried.

## Acceptance limits

- One internal path must work before enabling the second.
- A failed alternate path must stop or resume safely; it must never publish a
  partial file as complete.
- The full receiver SHA-256 and existing-target protection remain mandatory.
- No user share, ACL, DSM setting or existing container is changed by the
  application-level setting.
