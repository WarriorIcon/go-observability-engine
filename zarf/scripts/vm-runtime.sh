#!/bin/sh
# Run the VM's Go containers as the image user and migrate only retained report files.
export LAB_UID=65532 LAB_GID=65532
reports="$lab_dir/reports"
[ -d "$reports" ] && [ ! -L "$reports" ] || { echo "Invalid reports directory." >&2; exit 1; }
# Keep the parent directory, settings and database ownership private to their owners.
find "$reports" -maxdepth 1 -type f -links 1 -user 0 -exec chown -h "$LAB_UID:$LAB_GID" {} +
chown -h "$LAB_UID:$LAB_GID" "$reports"
