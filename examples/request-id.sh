#!/usr/bin/env bash
# Add 10 gold exactly once, also when a reply is lost: bash examples/request-id.sh
# It reads CHUNKDB_URI and CHUNKDB_PASSWORD and needs a server that reports the
# request_ids feature. The wallet_cli table is created when it is missing.
set -euo pipefail

cli=${CHUNKCLI_BIN:-chunk-cli}
command=("$cli" --uri "${CHUNKDB_URI:-chunk://admin@127.0.0.1:4242/}")
statement='SET BLOCK 0 0 IN wallet_cli gold = gold + 10'

"${command[@]}" "CREATE TABLE IF NOT EXISTS wallet_cli (gold u32 DEFAULT 0) CHUNK 2 x 2"
"${command[@]}" "SET BLOCK 0 0 IN wallet_cli gold = 100"

# One new random ID for this request. Keep it with the request until the
# outcome is known.
id=$(uuidgen)

# The CLI repeats the same request for up to 30 seconds after a lost reply or
# OUTCOME_UNKNOWN. The server applies it once and answers with the first result.
status=0
"${command[@]}" --id "$id" --retry-id 30s "$statement" || status=$?
if [[ "$status" == 5 ]]; then
  # Still unknown. NULL means that the server has no commit with this ID.
  echo "request-id example: unknown outcome of $id; look it up when the server is back:" >&2
  echo "  chunk-cli --id $id 'SHOW COMMIT'" >&2
fi
if [[ "$status" != 0 ]]; then
  exit "$status"
fi

"${command[@]}" --id "$id" "SHOW COMMIT"
# Sending the same request again changes nothing.
"${command[@]}" --id "$id" "$statement"
"${command[@]}" "GET BLOCK 0 0 FROM wallet_cli"
