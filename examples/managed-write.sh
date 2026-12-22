#!/usr/bin/env bash
# Write one block through a managed group's leader: bash examples/managed-write.sh
# CHUNKDB_URI lists seed members, such as chunks://admin@a.example,b.example/.
# CHUNKDB_PASSWORD supplies the login. The world_cli table must already exist.
set -euo pipefail

: "${CHUNKDB_URI:?set CHUNKDB_URI to the seed addresses}"
cli=${CHUNKCLI_BIN:-chunk-cli}

"$cli" --uri "$CHUNKDB_URI" group

# The CLI finds the leader and sends a statement refused for leadership once
# more. Exit 5 means the write may have applied, or may still apply.
status=0
"$cli" --uri "$CHUNKDB_URI" --managed "SET BLOCK 0 0 IN world_cli kind = 1" || status=$?
if [[ "$status" == 5 ]]; then
  echo 'managed write: the outcome is unknown; check the current block before writing again' >&2
elif [[ "$status" != 0 ]]; then
  exit "$status"
fi
"$cli" --uri "$CHUNKDB_URI" --managed "GET BLOCK 0 0 FROM world_cli" || [[ "$status" == 5 ]]
exit "$status"
