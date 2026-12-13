#!/usr/bin/env bash
# Format the new data disk once, copy the project onto it and start the first VM's stack.
# Run manually on the first VM only. Never run this on a replacement host.
set -euo pipefail
[[ $EUID == 0 && -t 0 ]] || { echo "Run interactively with sudo." >&2; exit 1; }
cd "$(dirname "$0")/../.."
[[ -f zarf/compose/compose.yaml && -f zarf/gcp/host.sh && ! -e .lab && ! -e .git ]]
device=/dev/disk/by-id/google-goobs-data
root=/srv/goobs
[[ -b "$device" && $(lsblk -nr -o TYPE "$device") == disk ]]
signatures=$(wipefs --noheadings --output TYPE "$device")
if [[ -n "$signatures" ]] || findmnt -rn -S "$device" || mountpoint -q "$root"; then
  echo "Refusing a used disk or existing mount." >&2
  exit 1
fi
lsblk -o NAME,TYPE,SIZE,FSTYPE,MOUNTPOINTS "$device"
read -r -p "Confirm this is the NEW blank disk. Type FORMAT-goobs-data: " answer
[[ $answer == FORMAT-goobs-data ]]
mkfs.ext4 -L goobs-data "$device"
mkdir -p "$root"
mount -t ext4 -o nodev,nosuid "$device" "$root"
chmod 700 "$root"
blkid -s UUID -o value "$device" > "$root/volume-id"
mkdir "$root"/{pg-alpha,pg-beta,logs,metrics,lab}
cp -R . "$root/lab/"
cd "$root/lab"
source zarf/scripts/common.sh demo  # Generate the demo credentials once, on the data disk.
bash zarf/gcp/startup.sh
