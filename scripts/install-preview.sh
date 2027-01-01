#!/bin/sh
# Create one new, disposable preview installation. Never updates an existing volume.
set -eu

env_file=${1:-examples/node.env}
[ -f "$env_file" ] || { echo "Environment file not found: $env_file" >&2; exit 1; }
command -v docker >/dev/null 2>&1 || { echo 'Docker is required.' >&2; exit 1; }
docker info >/dev/null 2>&1 || { echo 'Docker is not available to this user.' >&2; exit 1; }

value() {
    sed -n "s/^$1=//p" "$env_file" | head -n 1
}

image=$(value NTM_IMAGE)
volume=$(value NTM_DATA_VOLUME)
node_id=$(value NTM_NODE_ID)
origin=$(value NTM_ORIGIN)
alternates=$(value NTM_ORIGIN_ALTERNATES)
[ -n "$image" ] && [ -n "$volume" ] && [ -n "$node_id" ] && [ -n "$origin" ] || {
    echo 'Set NTM_IMAGE, NTM_DATA_VOLUME, NTM_NODE_ID and NTM_ORIGIN first.' >&2
    exit 1
}
case "$volume" in *REPLACE*|'') echo 'Choose a new data volume name first.' >&2; exit 1;; esac

compose_files='-f examples/compose.yaml'
if [ -n "$alternates" ]; then
    primary=$(value NTM_PRIMARY_BIND_ADDRESS)
    secondary=$(value NTM_SECONDARY_BIND_ADDRESS)
    [ -n "$primary" ] && [ -n "$secondary" ] || {
        echo 'Set NTM_PRIMARY_BIND_ADDRESS and NTM_SECONDARY_BIND_ADDRESS when using alternate origins.' >&2
        exit 1
    }
    compose_files="$compose_files -f examples/compose.multilan.yaml"
fi

if docker image inspect "$image" >/dev/null 2>&1; then :; else
    echo "Image not found locally: $image. Build or load it first; this script will not download it." >&2
    exit 1
fi
if docker volume inspect "$volume" >/dev/null 2>&1; then
    echo "Refusing to use an existing volume: $volume" >&2
    exit 1
fi

docker volume create --label org.ntm.purpose=developer-preview "$volume" >/dev/null
printf '새 프로그램 비밀번호 (12자 이상): ' >&2
stty -echo
IFS= read -r password
stty echo
printf '\n' >&2
trap 'unset password' EXIT HUP INT TERM
printf '%s\n' "$password" | docker compose --env-file "$env_file" $compose_files --profile setup run --rm -T setup
unset password
trap - EXIT HUP INT TERM
docker compose --env-file "$env_file" $compose_files up -d --no-build app
echo "설치가 끝났습니다. $origin 을 브라우저에서 여세요."
