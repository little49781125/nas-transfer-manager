# Try and install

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

The image is built from source; there is no supported registry image yet:

```sh
docker build -t ntm:local .
```

The runtime uses UID/GID61042, a read-only root filesystem, no added capabilities, no Docker socket and a private data volume. Confirm that this numeric identity does not collide with a real account or another service on your host. Container setup and app must run one at a time against the data volume.

Copy `examples/node.env.example` to `examples/node.env` and replace the volume name with a unique **new** name. No password belongs in this file. Verify that the name is unused: an inspect permission/connection error is not proof of absence. Create only that new named volume:

```sh
docker volume create --label org.ntm.purpose=developer-preview YOUR_NEW_VOLUME_NAME
```

Set `NTM_DATA_VOLUME` to the same name in `examples/node.env`. For a local preview keep the loopback bind/origin. The following Bash example reads the new application password without displaying or storing it in an environment file. Prepare Docker permissions separately; do not mix a sudo-password reader into this pipe.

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

Open the origin configured in `node.env`, verify the certificate and log in. The managed preview contains synthetic read-only examples and a writable received-files folder. Stop the app with `docker compose ... stop app`; preserve its volume. `down --volumes`, data restoration, schema repair and volume deletion are not update instructions.

## Two actual hosts

Each node needs its own ID, private data volume, HTTPS identity and reachable LAN origin. A peer's `127.0.0.1` is not the other NAS. Keep the service bound to the intended LAN IP and restricted to a trusted network. Verify routing/firewall reachability without disabling the firewall.

The Compose file now declares the application bridge explicitly. Before starting on a NAS, set `NTM_NETWORK_NAME` and `NTM_NETWORK_SUBNET` in `node.env` to the dedicated network and narrow subnet already allowed by that NAS's firewall. Do not accept a random Compose subnet: inspect the network and confirm that only the intended app containers are attached, then start the app.

In the web interface, exchange the public registration information and confirm the complete certificate fingerprints. Register each direction, then verify remote folder listing. Never exchange TLS private keys or database backups as pairing data.

Connecting a real share is an explicit deployment decision. Begin with a dedicated read-only test share and minimum UID/group access; follow [Synology notes](SYNOLOGY.md). This example intentionally mounts no host share, homes, whole volume or Docker socket.

## Updating

Pause jobs, verify that no transfer is active, stop the app normally and make a consistent private backup. The product's `-backup-managed`/`-verify-backup` commands are offline tools: the original data must be stopped and the backup kept private. Preserve administrator credentials, certificates, identities, peers and job records. Initial setup is never an upgrade command. Automatic upgrade/migration/restore tooling is not part of this public preview.
