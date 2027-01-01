# Explicit read-only shares in a new preview

[한국어](READ_ONLY_SHARES.ko.md) · [Installation](INSTALLATION.md)

This is a fresh **test installation**, not an upgrade or migration. Do not initialize an existing app volume or change a production share's ACL. The current preview does not automatically connect all DSM shares or support general ACL-preserving writes. File/folder rename and recoverable trash/restore are available only on explicitly configured writable shares. A PC Docker test has verified listing two synthetic bind-mounted folders and rejecting writes; this is not validation of arbitrary DSM permissions.

Build `ntm:local` as described in [installation](INSTALLATION.md). Choose two separate test-share paths, a new unique Docker volume and a new container name; confirm `docker info`, `docker volume ls` and `docker ps -a` work and that the names are unused. Do not use an entire volume, `homes`, a system folder or an existing app volume. `--mount` must point to existing directories, and the service UID/GID 61042 must have read permission without modifying existing ACLs.

The Bash example below uses `bind-recursive=disabled`, which was tested on PC Docker 29; Docker 24 and other versions may use different options. If the installed Docker rejects the nonrecursive option, stop instead of removing it. Docker warns that on older kernels a read-only bind does not necessarily make submounts read-only. [Docker bind-mount documentation](https://docs.docker.com/engine/storage/bind-mounts/)

## Initialize a new test instance

Replace `/volume1/SHARE_A` and `/volume1/SHARE_B` with the exact existing **test** paths. Choose a new volume name instead of `ntm-example-data` if needed. This example is not suitable for source paths containing commas. Enter a new application password when prompted; do not use the DSM password. The password is read without terminal echo and is not put in the environment file.

```bash
docker volume create --label org.ntm.purpose=readonly-preview ntm-example-data

read -r -s -p 'New application password (12 or more characters): ' ntm_password
printf '\n'
printf '%s\n' "$ntm_password" | docker run --rm -i --network none \
  --read-only --user 61042:61042 --cap-drop ALL \
  --security-opt no-new-privileges:true --memory 128m --cpu-shares 128 \
  --tmpfs /tmp:rw,noexec,nosuid,nodev,size=16m,uid=61042,gid=61042,mode=0700 \
  --mount type=volume,src=ntm-example-data,dst=/data \
  --mount type=bind,src=/volume1/SHARE_A,dst=/shares/alpha,readonly,bind-recursive=disabled \
  --mount type=bind,src=/volume1/SHARE_B,dst=/shares/beta,readonly,bind-recursive=disabled \
  ntm:local -init /data/node -node-id preview-a -listen 0.0.0.0:8443 \
  -origin https://127.0.0.1:18543 \
  -share-readonly alpha=/shares/alpha -share-readonly beta=/shares/beta
unset ntm_password
```

Proceed only if initialization succeeds. If it fails, preserve and inspect the new data rather than deleting files or retrying with an existing volume. Each additional share needs its own explicit read-only mount and `-share-readonly` argument.

## Start and check

Use the same new volume and the same two read-only mounts. This publishes HTTPS only on the machine's loopback address. For access from another device, first choose a free port and trusted LAN binding and set that address consistently in the initialization origin and the published port.

```bash
docker run -d --name ntm-example --read-only --user 61042:61042 --cap-drop ALL \
  --security-opt no-new-privileges:true --memory 128m --cpu-shares 128 \
  --tmpfs /tmp:rw,noexec,nosuid,nodev,size=16m,uid=61042,gid=61042,mode=0700 \
  -p 127.0.0.1:18543:8443 \
  --mount type=volume,src=ntm-example-data,dst=/data \
  --mount type=bind,src=/volume1/SHARE_A,dst=/shares/alpha,readonly,bind-recursive=disabled \
  --mount type=bind,src=/volume1/SHARE_B,dst=/shares/beta,readonly,bind-recursive=disabled \
  ntm:local -config /data/node/config/node.json
```

Check `docker inspect ntm-example` for the intended source paths and `RW: false`, confirm the server certificate independently, then verify both lists and disabled write actions. Inspect alone does not establish every DSM ACL or submount property. If access is denied, stop rather than modifying production ACLs or switching to a privileged/root container. Check the full scope of any supplementary group before adding it.

For two hosts, use separate new volumes and different node IDs and configure each reachable HTTPS origin and LAN binding consistently before setup. The example creates no automatic mounts and requires one explicit mount and `-share-readonly` argument per folder. Stop the app with `docker stop ntm-example`; retain its volume. Never remove the volume or reinitialize it as an update shortcut.

## Additional explicitly mounted shares

The development source includes an opt-in startup option for separately mounted shares, including installations without DSM discovery configured. It accepts `-extra-readonly-share 'photos|/mnt/ntm/shares/photos|/volume1/photos'`, with a unique ID, the container path and the matching DSM share path. Repeat the option for each share; the combined existing and added scoped mappings are limited to 64. The `|` characters are literal separators and must be quoted in a shell; paths containing `|` are not supported. Older preview images may not include this option. Without DSM discovery configured, the app offers only the explicitly mounted shares and makes no DSM network request.

This option does not create mounts, change DSM ACLs, edit the saved app configuration or automatically publish a share. The operator must mount exactly the intended share read-only at that path; the app verifies a distinct read-only private mount with no nested mounts, a non-root process without capabilities and `no-new-privileges`. It refuses startup when it cannot verify these conditions. The normal share approval remains necessary. Keep the same mapping on every restart; if a mapping is omitted, its saved approval is retained but unavailable rather than rebound to a different path.

This is not an automatic all-share solution. The additional mapping has been tested on local Linux containers, not on the target DSM Linux 4.4 kernel. Back up and verify the stopped app before changing deployment settings. Do not use this as an excuse to mount a whole volume, `homes`, the Docker socket, or a production share read-write. General DSM ACL-preserving writes remain unsupported.
