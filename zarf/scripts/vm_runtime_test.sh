#!/bin/sh
# Check VM report ownership in an isolated tmpfs, including a retained root-owned ledger.
set -eu
lab_dir=/work
mkdir -m 700 reports
touch settings.env reports/alpha-sender.ndjson
chmod 600 settings.env reports/alpha-sender.ndjson
ln -s ../settings.env reports/link
. /runtime.sh
[ "$LAB_UID:$LAB_GID" = "65532:65532" ]
[ "$(stat -c '%u:%g:%a' reports)" = "65532:65532:700" ]
[ "$(stat -c '%u:%g:%a' reports/alpha-sender.ndjson)" = "65532:65532:600" ]
[ "$(stat -c '%u:%g:%a' settings.env)" = "0:0:600" ]
