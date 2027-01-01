# Try and install

[한국어 설치 안내](INSTALLATION.ko.md)

Start with synthetic files on your PC. The code is a developer preview; existing NAS installations must not be pointed at a new initializer.

## Two-node PC demo

Go1.26+ and a modern browser are required. Windows and Linux are the native development targets. Native macOS is not implemented/verified.

```sh
go build -o ntm ./cmd/ntm
go build -o ntm-demo ./cmd/ntm-demo
./ntm-demo -binary ./ntm
```

On Windows use `scripts/run-local.ps1`; on Linux use `sh scripts/run-local.sh`. The demo prepares its own data, two identities, certificates and a temporary administrator password. Follow the printed loopback URLs. Nothing is mounted from a NAS.

## Docker developer installation

For a Synology NAS, first check that your model supports DSM's Container Manager package and install it through Package Center. The following steps require a terminal with permission to use Docker. Run `docker info` and `docker compose version` first; if either fails, resolve access before continuing. These commands describe a **new disposable installation**, not an update to an existing app. Synology also documents its [Container Manager project screen](https://kb.synology.com/en-global/DSM/help/ContainerManager/docker_project), but the initialization command below must complete successfully before starting the app.

The [v0.1.0-alpha release](https://github.com/little49781125/nas-transfer-manager/releases/tag/v0.1.0-alpha) includes a prebuilt Linux amd64 Docker image and a checksum. The current development preview excludes photo, video, PDF and text previews and archive tools. If you download it, verify the ZIP and follow its `START-HERE.md` or `START-HERE.ko.md`. Use the commands below when building from source. There is no supported registry image yet:

```sh
docker build -t ntm:local .
```

To create a self-contained Linux/amd64 package from a clean Windows checkout,
run `scripts/build-package.ps1`. It writes a new directory containing the
image archive, `compose.yaml`, instructions and `SHA256SUMS`; it never replaces
an existing output directory. After `docker load`, use the generated image tag
in `node.env.example`. Docker may normalize an image ID while loading an
archive, so do not replace that tag with the receipt's raw config digest.

The runtime uses UID/GID61042, a read-only root filesystem, no added capabilities, no Docker socket and a private data volume. Confirm that this numeric identity does not collide with a real account or another service on your host. Container setup and app must run one at a time against the data volume.

If you want a guided fresh preview install, copy `examples/node.env.example` to `examples/node.env`, fill in the values, and run `scripts/install-preview.ps1` on Windows or `sh scripts/install-preview.sh` on Linux. The helper creates only a new named volume, refuses an existing volume, never pulls an image, and asks for the application password without writing it to the env file.

Copy `examples/node.env.example` to `examples/node.env` and replace the volume name with a unique **new** name, such as `ntm-preview-a`. Choose a node ID such as `preview-a`; keep the example loopback address and port when testing on the same PC. No password belongs in this file. Run `docker volume ls` and verify that the name is unused: an inspect permission/connection error is not proof of absence. Create only that new named volume:

```sh
docker volume create --label org.ntm.purpose=developer-preview YOUR_NEW_VOLUME_NAME
```

Set `NTM_DATA_VOLUME` to the same name in `examples/node.env`. For a local preview keep the loopback bind/origin. The following Bash example reads the new application password without displaying or storing it in an environment file. Prepare Docker permissions separately; do not mix a sudo-password reader into this pipe.

Set `NTM_NETWORK_NAME` to a unique Docker network name when multiple previews share one host. Set `NTM_NETWORK_SUBNET` to a free private subnet that does not overlap the LAN or another Docker network. The default is `172.30.0.0/28`. On a NAS, allow only this app subnet to reach the peer HTTPS port in the firewall; verify the actual assigned subnet before registering a peer.

```bash
read -r -s -p 'New application password (12+ characters): ' ntm_demo_password
printf '\n'
printf '%s\n' "$ntm_demo_password" | docker compose --env-file examples/node.env -f examples/compose.yaml --profile setup run --rm -T setup
unset ntm_demo_password
```

Proceed only if setup exits successfully. It refuses an already initialized/nonempty managed directory. Do not delete a marker, config or database to force another setup.

```sh
docker compose --env-file examples/node.env -f examples/compose.yaml up -d app
```

If setup reports `provide the administrator password through redirected stdin`, the password was not attached to the container. Do not run setup with a bare `docker run`; use the exact `printf ... | docker compose ... run --rm -T setup` form from step 5. `-T` disables only the display TTY, while the pipe still supplies standard input. Never put the password in a command argument or file.

Open the origin configured in `node.env`, verify the certificate and log in. The managed preview contains synthetic read-only examples and a writable received-files folder. Stop the app with `docker compose ... stop app`; preserve its volume. `down --volumes`, data restoration, schema repair and volume deletion are not update instructions.

## Two actual hosts

Each node needs its own ID, private data volume, HTTPS identity and reachable LAN origin. A peer's `127.0.0.1` is not the other NAS. Keep the service bound to the intended LAN IP and restricted to a trusted network. Verify routing/firewall reachability without disabling the firewall.

For a **new, disposable preview** on each host, follow the Docker developer installation above independently. Use a different node ID and a new private data volume on each host. Set `NTM_ORIGIN` to that host's reachable HTTPS address and port, and `NTM_BIND_ADDRESS` to its LAN address. Do not use these initialization steps for an existing installation. Confirm the port is free and that the application is limited to a trusted network. The first browser connection uses a self-signed certificate: independently confirm its fingerprint before accepting it.

In the web interface, exchange the public registration information and confirm the complete certificate fingerprints. Register each direction, then verify remote folder listing. Never exchange TLS private keys or database backups as pairing data.

In the first server, open **서버 연결**, choose **연결 정보 복사**, and transfer the copied public information to a trusted device. On the second server open the same screen, choose **연결 정보 붙여넣기**, compare the full fingerprint with the first server, confirm it and choose **서버 등록**. Repeat in the other direction. The current interface is Korean. If a server shows that it cannot connect, check the correct address, certificate and network path; do not disable the firewall to make it work.

When creating a dedicated Docker network, explicitly specify the subnet permitted by your existing firewall policy and verify the assigned subnet. Host connectivity alone does not establish container connectivity. Check the authenticated server connection in both directions. Begin with a dedicated read-only test share and minimum UID/group access; follow [Synology notes](SYNOLOGY.md). This example intentionally mounts no host share, homes, whole volume or Docker socket.

For the second internal LAN path on remu/ramu, set `NTM_ORIGIN_ALTERNATES` to one **private IP** HTTPS address before the first setup (remu: `https://192.168.0.152:18543`; ramu: `https://192.168.0.238:18543`). The setup creates a certificate containing both addresses. Peer requests distribute round-robin and large-file chunks may run in parallel. Public IPs and DNS names are rejected for this feature. This is not link aggregation and does not guarantee doubled throughput. Measure the actual switch, routes, NICs, CPU and disks without changing DSM routing during installation. Three-or-more physical LANs are outside this project's hardware test scope.

The example does **not** automatically expose all DSM shares, and ordinary DSM ACL-preserving writes are not yet supported. Do not change a production share's ACL or grant a whole volume write access as a shortcut. File/folder rename and recoverable trash/restore are available only on explicitly configured writable shares. Opening the trash safely removes only records older than 30 days whose metadata and object identity still match; malformed or changed records are preserved. Use this preview only where these limitations are acceptable.

For a separate new preview with explicitly mounted read-only folders, see the [read-only share walkthrough](READ_ONLY_SHARES.md). It is not an update path for an existing NAS installation.

## Updating

Pause jobs, verify that no transfer is active, stop the app normally and make a consistent private backup. The product's `-backup-managed`/`-verify-backup` commands are offline tools: the original data must be stopped and the backup kept private. Preserve administrator credentials, certificates, identities, peers and job records. Initial setup is never an upgrade command. Automatic upgrade/migration/restore tooling is not part of this public preview.

