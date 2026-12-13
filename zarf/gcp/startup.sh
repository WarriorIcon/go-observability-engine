#!/usr/bin/env bash
# Verify and mount the existing data disk before starting Docker Compose on each VM boot.
# Never format or repair a disk during automatic startup.
set -euo pipefail
device=/dev/disk/by-id/google-goobs-data
root=/srv/goobs
for _ in {1..30}; do
  [[ -b "$device" ]] && break
  sleep 1
done
if [[ ! -b "$device" || $(blkid -s TYPE -o value "$device") != ext4 ||
      $(blkid -s LABEL -o value "$device") != goobs-data ]]; then
  echo "Expected initialized goobs-data disk missing. Leaving the stack stopped." >&2
  exit 1
fi
mkdir -p "$root"
mountpoint -q "$root" || mount -t ext4 -o nodev,nosuid "$device" "$root"
[[ "$(findmnt -nr -o MAJ:MIN -M "$root")" == "$(lsblk -dnro MAJ:MIN "$device")" ]]
[[ $(blkid -s UUID -o value "$device") == "$(< "$root/volume-id")" ]]
[[ -s "$root/lab/.lab/demo/settings.env" ]]

if ! docker compose version >/dev/null 2>&1; then
  export DEBIAN_FRONTEND=noninteractive
  apt-get -o Acquire::Retries=3 update
  apt-get -o DPkg::Lock::Timeout=180 install -y docker.io docker-buildx docker-compose-v2 curl
fi
systemctl start docker
bash "$root/lab/zarf/gcp/host.sh" up
