# Commands

Run a CQL statement, open a shell, or use a CLI command.
Global options precede the command or quoted statement.

```text
chunk-cli [options] <CQL statement>
chunk-cli [options] shell
chunk-cli [options] transaction <file>
chunk-cli [options] watch [<table>] [--slot name] [--partition p[,p...]] [--ack-every n] [--area cx0,cy0[,cz0],cx1,cy1[,cz1]] [--after epoch:revision]
          [--area-input] [--columns a,b] [--channel name ...] [--no-before] [--chunks] [--takeover] [--ack-timeout-ms ms] [--no-reconnect] [--json]
chunk-cli [options] watch [<table>] --slot name --member name --ack-timeout-ms ms [--ack-every n] [--no-reconnect] [--json]
chunk-cli [options] watch [<table>] --replication [--after epoch:revision] [--no-reconnect] [--json]
chunk-cli [options] watch --catalog [--after epoch:revision] [--no-reconnect] [--json]
chunk-cli [options] backup --stream <file>
chunk-cli [options] migrate <file>
chunk-cli [options] migrations
chunk-cli [options] hello
chunk-cli [options] group [show]
chunk-cli [options] group add <member> [--at-configuration <index>]
chunk-cli [options] group remove <member> [--at-configuration <index>]
chunk-cli [options] group replace <member> [--with <member>] [--at-configuration <index>]
chunk-cli [options] group transfer [--to <member>]
chunk-cli version
chunk-cli help
```

`chunk-cli version` prints the installed v2 module version or `2.0.0-dev` for an untagged build.

## Options

| Option | Meaning |
| --- | --- |
| `--uri <URI>` | Connection URI; default `chunk://127.0.0.1:4242/` |
| `--endpoint <host[:port]>` | Append an address to the URI list. Repeat for more addresses. |
| `--managed` | Use the addresses as seeds and connect to the [managed replication group leader](CONNECTION.md#managed-replication-groups). |
| `--table <name>` | Select the routing table for [table primary discovery](CONNECTION.md#several-addresses-for-one-table) or the default table for `watch`. |
| `--user <name>` | Override the URI's login user |
| `--password-file <file>` | Read the login password from the first line |
| `--timeout <duration>` | Request timeout, including typed area validation; for BACKUP STREAM it bounds the start reply and each bulk frame. Default `5s`. |
| `--no-retry` | Run a transaction file once |
| `--tls-insecure` | Accept an untrusted TLS certificate |
| `--tls-server-name <name>` | Override the TLS certificate name |
| `--tls-ca <file>` | Verify the server with the PEM CA certificates in the file instead of the system roots |
| `--channel-binding <mode>` | Bind the login to the TLS connection: `auto` (default), `off` or `require` |
| `--hello-option <key=value>` | Supply a HELLO session option; repeat for multiple keys |
| `--default-tag-file <file>` | Supply a binary HELLO `default_tag`, up to 256 bytes |
| `--json` | Print JSON replies |
| `--blocks` | Include present blocks in chunk, area and scan data output |
| `--in <file>` or `--in <n>=<file>` | Supply binary parameter `$1`, or `$n`; repeat for several, numbered from `$1` without a gap, up to `$65535`; a file name that starts with digits and `=` needs `./` in front |
| `--in-null <n>` | Supply NULL as parameter `$n`; can be mixed with numbered files |
| `--id <id>` | Request ID of SET BLOCK, DELETE BLOCK, SET CHUNK, a transaction or SHOW COMMIT, 1 to 64 bytes. The CLI adds the `ID $n` clause. See [Request IDs](TRANSACTIONS.md#request-ids). |
| `--retry-id <duration>` | Repeat a request with an ID for up to this long after a lost reply or `OUTCOME_UNKNOWN`. With `--managed`, also search this long for a leader before the request is sent. For a [group command](CONNECTION.md#change-a-group) without an ID. Off by default. |
| `--after-position <position>` | Run a read or a transaction file once the server has everything up to this [position](CONNECTION.md#read-after-a-write) |
| `--after-latest` | Run it on the leader after every write acknowledged so far |
| `--within <duration>` | The longest wait for either, from `0s` to `1m`; default `1s` |
| `--position` | Print the position of the reply. With `--json` print `{position, position_index, reply}`. |
| `--read-own-writes` | Make each read of the shell see its earlier writes, also after a change of the leader |
| `--out <file>` | Write reply bytes to a file |
| `--new-password-file <file>` | Read the new password for CREATE USER PASSWORD or ALTER USER [ADD] PASSWORD |

The URI path selects the table for `watch` when it names none: `chunk://host:4242/world` makes `watch --json` watch `world`.
Statements name their tables themselves.
Without `--uri` the CLI connects to `chunk://127.0.0.1:4242/`.
`CHUNKDB_URI` in these examples is a shell variable.
See [Connection](CONNECTION.md) for password precedence.

The shell accepts one statement per line, plus `exit`, `quit`, and `help`.
Per-line options are `--json`, `--blocks`, `--in`, `--in-null`, `--id`, `--after-position`, `--after-latest`, `--within`, `--position`, `--out` and `--new-password-file`.
A line's own `--in` or `--in-null` replaces the inputs given on the command line.
Type `help` in the shell for the statement list.

## Returns

A block is one cell with named values.
A chunk groups blocks under a version, which changes when its stored data changes.
A schema version identifies the columns used to encode the chunk.
A revision orders committed changes within a table epoch. Use the reported chunk version as the token for `IF VERSION`.
On ordinary tables, `SWAP TABLES`, `ALTER TABLE ... RENAME TO` and `RESTORE TABLE` can raise the minimum version reported under a table name.
Two older chunks written at different revisions can then show the same version even within one epoch.
For WATCH, save the event's epoch and revision. For SCAN, keep the page's epoch and position and use its `after` coordinate for pagination.
`DESCRIBE` includes the epoch, completed revision frontier, dimensions, block columns and chunk columns.
A building index appears in its `indexes` list with the completed and total chunk counters. Once ready, the entry shows its definition and state.
A table with CHECK constraints adds `checks:` with one `name (condition)` line each; a fenced table ends with `fenced = <reason>`.
Its revision is `NULL` when a read-only server cannot establish the writer's frontier.

- Blocks print `column = value` lines; an absent block prints `NULL`.
- Never-written chunks print `(null)`, or JSON `null`.
- Written empty chunks retain their versioned form while their stored or cached state remains.
- Chunk replies show version, schema version, commit time, chunk columns and presence count; `--blocks` adds rows.
- Area replies group blocks by chunk.
- `GET AREA` and rectangular `GET BLOCKS` with `SCALE k USING reduction` print `scale = k USING reduction`. Reductions are MAX, MIN, MODE, FIRST and ANY. Presence counts and `--blocks` rows count samples. Each sample's coordinates give the lowest block coordinate of its group on every axis. JSON includes `scale` and `reduction`.
- `SET BLOCK` and `DELETE BLOCK` with `RETURNING` print `applied`, `version` and each returned block's coordinates and named values. JSON prints `{applied,version,rows}`. Each row contains `x`, `y`, optional `z` and a `values` object keyed by the selected column names, as in `{"x":2,"y":3,"values":{"x":9}}`.
- GET AREA and rectangular GET BLOCKS with LIMIT or AFTER print `more` and `after` with their chunk summaries. JSON preserves the `chunks`, `more`, `after` page map.
- `EXPLAIN` prints how a read finds its blocks. See [Check how a read runs](#check-how-a-read-runs).
- Writes print the affected chunk's new version.
- Area writes, `COPY`, `MOVE` and `SET CHUNKS` print `chunks`, `blocks` and `versions`, a list of `[cx, cy, version]` or `[cx, cy, cz, version]`. JSON prints `{chunks,blocks,versions}`. With `RETURNING` the rows follow in the form of SET BLOCK. Inside a transaction `versions` is null.
- `COMMIT` prints one revision, or `txn` and `versions` with a revision for each written table when it wrote several tables or had an ID. `SHOW COMMIT` adds `durability` and prints `NULL` for an unknown ID.

Values print as CQL literals: numbers, booleans, `NULL`, quoted text, `x'hex'` bytes and `b'bits'`.
Bits print lowest bit first.
JSON uses objects for GET BLOCK values, hex strings for bytes and strings for bits.
Schema defaults in JSON use the column's type, including hex for bytes and the lowest bit first for bits.

Integers print exactly.
JSON integers within inclusive ±9007199254740991 are numbers; larger magnitudes are decimal strings.
This applies to values, coordinates, versions, revisions, timestamps, transaction IDs and numeric error metadata.
Non-finite floats print as strings.
Unknown column types retain their type names and print raw bytes as hex for that column.
Unknown chunk sections are listed by section ID; `--out` preserves their complete bytes.
Chunk summaries validate the complete form without expanding block values.
Area output admits at most 64 MiB of decoded array storage across its chunks before printing anything.
Use a smaller LIMIT or fewer COLUMNS when that bound is exceeded; summaries avoid block arrays, and GET CHUNK with `--out` preserves binary data.
`--blocks` accepts at most 524288 present block-column values per chunk; select fewer columns or use `--out` for a larger chunk.
World coordinates outside signed 64-bit range print as `[chunk,offset]` pairs, including in JSON.

Tables have two or three coordinate axes; a three-axis table requires the third coordinate even when it is zero.
Chunk and area output retains that third coordinate, with x varying fastest within a chunk.
Transaction-private chunk forms print `NULL` for version and commit time and include `private = true`.
Block-column projections retain all chunk columns and include `projected = true` when the form is projected.
With WHERE or a BLOCKS selection, the count and rows show only the retained blocks in each returned form.

`SCAN CHUNKS` lists rows of chunk coordinates and retained versions as `[cx,cy,version]` or `[cx,cy,cz,version]`.
`WITH DATA` adds the decoded chunk. JSON entries contain `{cx,cy,cz?,version,deleted,chunk}`. A tombstone has `deleted: true` and `chunk: null`.
`SCAN CHUNKS FROM table AREA cx0 cy0 [cz0] TO cx1 cy1 [cz1]` or `AREA AROUND cx cy [cz] RADIUS r` lists the chunks inside the area, in coordinate order. Put the selector immediately after the table name. The CLI refuses a page with a chunk outside the area. A radius also takes [WITHIN](#divide-a-round-area).
`SCAN CHUNKS FROM table BLOCKS x0 y0 [z0] TO x1 y1 [z1]` keeps chunks with blocks inside those bounds. With `WITH DATA`, each form contains only the selected blocks.
With BLOCKS, LIMIT can count excluded candidates and `after` can lie outside the selection. Copy that chunk coordinate into the next page. BLOCKS or WHERE with SINCE requires WITH DATA, and a null form tells the consumer to remove the chunk from its filtered copy.
`SINCE` includes retained deletions and selects chunks whose stored change revision exceeds the supplied revision. The minimum reported version has no effect on this filter.
The page retains its table epoch, nullable completed frontier and retained deletion floor.
If the supplied revision precedes that floor, start a fresh snapshot before resuming changes.
`COMPACT TOMBSTONES` prints the resulting retained deletion floor.

`GET BLOCK ... WITH VERSION` adds a nullable chunk version beside the values.
If the table gains a column during an unprojected read, the CLI can reject the wider row. Repeat the read to get the updated column names and values.
The version is `NULL` for never-written chunks, collected empty chunks and transaction-private modified chunks.
An absent block can still have a retained committed chunk version.
`WITH SCHEMA` adds the schema version to a block or area read.
Both clauses together produce version, schema version and values, regardless of clause order.
JSON uses `{version,values}`, `{schema_version,values}` or `{version,schema_version,values}` for blocks and `{schema_version,entries}` for areas.
The CLI refuses to decode rows when returned schema metadata differs from its fetched schema.

`SHOW TABLES` lists visible table names, including fenced tables. `SHOW USERS` lists users with their flags, verifier count, grants and server rights. `SHOW CONNECTIONS` lists connection IDs, users, peers, states, statements and progress. User, statement and progress can be null. CHECK TABLE reports chunks through the file counters and keeps the byte counters at zero. `CANCEL` and `KILL CONNECTION` return the booleans `cancelled` and `killed`.
`SHOW METRICS` prints Prometheus text or a single JSON string. `--out` saves the metrics text to a file.
`SHOW MIGRATIONS` and `migrations` show the name, application time, applying user, full statement, outcome and ordered steps for each visible migration. The user is null for authenticated callers without `MANAGES USERS`.
One migration can contain up to 64 semicolon-separated steps. Its history entry contains the whole unit. See [Migrations](MIGRATIONS.md).
See [Apply replication and catalog pushes](FEED.md#apply-replication-and-catalog-pushes) for APPLY replies and input files.

## Errors

| Error | When | What to do |
| --- | --- | --- |
| `VERSION_MISMATCH` | A conditional write has an outdated version | Read the chunk again before retrying. SWAP TABLES, RESTORE TABLE and ALTER TABLE RENAME TO can invalidate a version even if the statement fails. |
| `SCHEMA_MISMATCH` | A reply or imported form uses a different schema version | Read the schema again before retrying a read. Export the chunk again before retrying an import. |
| NULL binary export | `--out` receives a NULL reply | Write data before exporting |
| `AUTH_REQUIRED` | No login is supplied | Follow [Connection](CONNECTION.md) |
| `DISK_FULL reason=min_free_disk` | Free bytes are below the server floor | Free space. The error reports `available` and `limit`. |
| `DISK_FULL reason=max_disk_bytes` | A table reached its disk budget | Free space in the table or raise its limit. The error reports `table`, `used` and `limit`. |
| `DISK_FULL reason=disk_full` | The filesystem ran out of space during a write | Free space before retrying. |
| `OUTCOME_UNKNOWN stage=barrier_sync` | A durability sync failed | Recover the affected table or restart the server before retrying FLUSH WAL. Check what applied. |
| `BUSY reason=input_budget` or `reason=reply_budget` | The server cannot admit the request or reply within its byte budget | Reduce load or request size. |
| `BUSY reason=large_chunk_cache_full` | A new large-chunk cache container would exceed the shared pool | Reduce concurrent cache demand or increase the pool limit. |
| `INVALID_ARGUMENT reason=id_reused` | The ID belongs to a commit with another statement, parameters or tag | Use a new ID for each request. |
| `INVALID_ARGUMENT reason=id_transcript` | A statement of a transaction with an ID was refused before it ran | Run the whole transaction again with the same ID. |
| `INTERNAL reason=transaction_recovery` | An earlier commit is unsettled, so the server takes no new ID or multi-table commit | Restart the server, then repeat the request. |
| `INVALID_ARGUMENT` with `reason=group_required`, `group_incomplete` or `group_position` | A push is one part of a transaction over several tables | Send the pushes of all its tables [together](FEED.md#apply-replication-and-catalog-pushes). |
| `TIMEOUT reason=position_timeout` | The server did not reach the position of `--after-position` in time. The read did not run. | Ask another member, or raise `--within`. |
| "needs a server with the feature ..." | The server's greeting does not list the feature. Nothing was sent. | Use a newer server. |
| `CONFLICT reason=history_limit` | Retained transaction states reached the table or server history limit | Rerun the whole transaction. |

Failed commands print `error: <CODE> <keys> <message>` to stderr.
With `--json`, stderr contains `{error:{code,class,reason,keys,message}}`. The `reason` is null when absent. Local failures without a protocol code use `CLIENT_ERROR`.
For block and chunk reads and chunk imports, the CLI reports a locally detected `SCHEMA_MISMATCH` with `reason=schema_mismatch`, the `table` name, `current` from DESCRIBE and `actual` from the reply or imported form.
Unknown error codes are fatal; unknown keys remain diagnostic strings.
`PERMISSION_DENIED` reports the required `right` and its `table` scope. An empty `table` means the check has no specific table scope.
A connection lost after a statement was sent exits 5 and reports `CLIENT_ERROR` with class `unknown_outcome`, since the statement may have applied; inside a transaction only `COMMIT` does, because the server rolls back the statements before it.
The error code determines the retry class. The code and `reason` identify [terminal replies](https://github.com/chunkdb/chunkdb/blob/main/docs/protocol/connection-closing-replies.md). The server discards any remaining pipelined requests after a terminal reply.

| Exit | Class | Codes |
| --- | --- | --- |
| 1 | `fatal` | `PROTOCOL`, `BAD_REQUEST`, `AUTH_REQUIRED`, `AUTH_FAILED`, `PERMISSION_DENIED`, `SYNTAX`, `INVALID_ARGUMENT`, `OUT_OF_RANGE`, `NO_TABLE`, `TABLE_EXISTS`, `UNKNOWN_COMMAND`, `CHECK_FAILED`, `MIGRATION_MISMATCH`, `SLOT_BUSY`, `SLOT_LOST`, `RESYNC_REQUIRED`, `CANCELLED`, `TIMEOUT`, `KILLED`, `INTERNAL` and unknown codes |
| 2 | `reread` | `VERSION_MISMATCH`, `CONDITION_FAILED`, `SCHEMA_MISMATCH` |
| 3 | `rerun` | `CONFLICT`; roll back and rerun the transaction, or run a single COPY or MOVE again |
| 4 | `backoff` | `BUSY`, `DISK_FULL`, `RATE_LIMITED` |
| 5 | `unknown_outcome` | `OUTCOME_UNKNOWN`, or a connection lost or timed out after a statement was sent; determine whether the write applied before retrying |

[Transaction files](TRANSACTIONS.md#transaction-files) retry known retryable errors; one-shot and interactive statements are not retried, except a write with an ID under [`--retry-id`](TRANSACTIONS.md#request-ids).
Watches reconnect unless `--no-reconnect` is supplied; see [Connection](CONNECTION.md#watch-reconnection).
The interactive shell prints recoverable statement errors and continues. If the connection becomes unusable, the shell prints the error once using that line's output mode and exits with its error status.
A successful `KILL CONNECTION` that targets the shell's own connection prints `killed = true` and `reason = self_kill`, then exits successfully.
A refused NULL export leaves an existing output file unchanged.

## Examples

Set the variables in [Connection](CONNECTION.md) and use an unused `world` table name.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "CREATE TABLE world (kind u8, name text(16) NULL) CHUNK 2 x 2"
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCK 1 1 IN world kind = 2, name = 'door'"
chunk-cli --uri "$CHUNKDB_URI" --json "GET BLOCK 1 1 FROM world"
chunk-cli --uri "$CHUNKDB_URI" --blocks "GET CHUNK 0 0 FROM world"
chunk-cli --uri "$CHUNKDB_URI" "GET CHUNK 8 8 FROM world"
```

```output
OK
1
{"kind":2,"name":"door"}
version = 1
schema_version = 1
commit_time_ms = <time-ms>
present = 1 of 4 blocks
block 1 1
  kind = 2
  name = 'door'
(null)
```

Read values with their version and schema metadata:

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" --json "GET BLOCK 1 1 FROM world WITH VERSION WITH SCHEMA"
chunk-cli --uri "$CHUNKDB_URI" --json "GET BLOCK 16 16 FROM world WITH VERSION WITH SCHEMA"
```

```output
{"version":1,"schema_version":1,"values":{"kind":2,"name":"door"}}
{"version":null,"schema_version":1,"values":null}
```

Use one server address and a version from a non-NULL chunk reply for a conditional write.
When copying the form to an empty destination, guard the first write with `IF ABSENT` so a concurrent writer's blocks survive.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "GET CHUNK 0 0 FROM world" > chunk.txt
read -r label separator version < chunk.txt
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCK 1 1 IN world kind = 3 IF VERSION $version"
chunk-cli --uri "$CHUNKDB_URI" --out chunk.bin "GET CHUNK 0 0 FROM world"
chunk-cli --uri "$CHUNKDB_URI" --in chunk.bin 'SET CHUNK 1 0 IN world $1 IF ABSENT'
chunk-cli --uri "$CHUNKDB_URI" "GET BLOCK 3 1 FROM world"
```

```output
2
wrote 133 bytes to chunk.bin
3
kind = 3
name = 'door'
```

Create a three-axis table with a separate chunk-column row:

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "CREATE TABLE space (kind u8) CHUNK 2 x 2 x 2 CHUNK COLUMNS (owner text(8) NULL)"
printf 'base' > owner.bin
chunk-cli --uri "$CHUNKDB_URI" --in owner.bin 'SET CHUNK 0 0 0 IN space META owner=$1'
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCK 1 0 1 IN space kind = 7"
chunk-cli --uri "$CHUNKDB_URI" "GET BLOCK 1 0 1 FROM space"
```

```output
OK
1
2
kind = 7
```

Use `--blocks "GET CHUNK 0 0 0 FROM space"` to include the present block and chunk columns, or `"SCAN CHUNKS FROM space SINCE 0 WITH DATA"` for retained versions and tombstones.

List retained chunk coordinates and versions without fetching chunk data.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "SCAN CHUNKS FROM space"
chunk-cli --uri "$CHUNKDB_URI" --json "AGGREGATE CHUNK 0 0 0 FROM space COUNT(*), MAX(kind) BY CHUNK"
```

```output
chunks:
  1) [0, 0, 0, 2]
more = false
epoch = <epoch>
position = 2
retained_deletion_floor = 0
[[0,0,0,1,7]]
```

Aggregate the present blocks of an area; BY CHUNK prints one row per chunk as `[cx, cy, results...]`:

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "AGGREGATE AREA 0 0 TO 1 0 FROM world COUNT(*), SUM(kind), MAX(kind)"
chunk-cli --uri "$CHUNKDB_URI" --json "AGGREGATE AREA 0 0 TO 1 0 FROM world COUNT(*), SUM(kind) BY CHUNK"
```

```output
count(*) = 2
sum(kind) = 6
max(kind) = 3
[[0,0,1,3],[1,0,1,3]]
```

In JSON, integers beyond 2^53 - 1, such as a large `SUM`, print as decimal strings.

GET BLOCKS with `TO` and AGGREGATE BLOCKS take inclusive block-coordinate bounds. GET AREA, rectangular GET BLOCKS, AGGREGATE and SCAN CHUNKS take `WHERE condition`, which keeps the present blocks for which the condition is true.
`GET BLOCKS (x y), (x y) FROM table` prints rows in request order, including duplicates and nulls. Present rows are arrays of typed values in `COLUMNS` order or, by default, schema order. `WITH VERSION` wraps each row as `[chunk_version, row_or_null]`. In JSON, `WITH SCHEMA` wraps the complete result as `[schema_version, entries]`. Text prints the schema version above the entries.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" --json "AGGREGATE BLOCKS 1 1 TO 1 1 FROM world COUNT(*), SUM(kind) BY CHUNK"
chunk-cli --uri "$CHUNKDB_URI" "GET BLOCKS 2 1 TO 2 1 FROM world"
chunk-cli --uri "$CHUNKDB_URI" --json "GET AREA 0 0 TO 1 0 FROM world WHERE kind > 3 WITH SCHEMA"
```

```output
[[0,0,1,3]]
(empty)
{"schema_version":1,"entries":[]}
```

SET BLOCK and DELETE BLOCK take `IF condition` and expressions such as `coins = coins + $1`. See the server's [expression syntax](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/expressions/expressions.md).
A `$n` parameter takes the type of the column it meets, so an integer goes in an 8-byte little-endian `--in` file, and each `$n` appears once.
For a nullable value, `chunk-cli --in-null 1 'SET BLOCK 1 1 IN world name = $1'` sends a NULL frame. An empty file with `--in` sends a zero-byte value.
Frames are numbered from `$1` without gaps. An expression can refer to them in any order. For a binary SET CHUNK with PUBLISH or TAG, put the form in the file numbered for the form parameter.
A false IF condition fails with `CONDITION_FAILED current=<version>` and exit code 2.
A filtered scan page can hold no chunks; continue with `AFTER` the printed `after` coordinate while `more` is true.

Connection controls report whether they accepted the request. ID 0 identifies no client connection.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "PING"
chunk-cli --uri "$CHUNKDB_URI" "SHOW TABLES"
chunk-cli --uri "$CHUNKDB_URI" "CANCEL 0"
chunk-cli --uri "$CHUNKDB_URI" --json "KILL CONNECTION 0"
```

```output
PONG
1) space
2) world
cancelled = false
{"killed":false}
```

## Notes

Ctrl-C during a one-shot statement sends `CANCEL` for it from a second connection with the same login: the server stops it with `CANCELLED applied=false`, and a statement past its decision point still completes; a second Ctrl-C quits at once.
`--out` exports the raw chunk form, including columns whose types this client does not know.
Typed output and binary imports require checked CKCF forms in both table dimensions.
Binary `SET CHUNK --in` imports require known column types and a form within the fetched schema size bound.
The size bound uses the combined hard variable-byte ceiling; the server enforces its current quota while allowing non-growing replacements of older data above a lowered quota.
Supported `text(max)` and `bytes(max)` columns are variable-length known types.
An unknown type is refused before sending the write, with its column name and type in the error.
After a schema change, old chunk files may fail with `SCHEMA_MISMATCH`.
Full chunk imports replace block data and chunk columns.
`SET CHUNK ... COLUMNS ... $1` preserves chunk columns and replaces only the selected block columns.
`SET CHUNK ... META name=$1` updates chunk columns using scalar parameters rather than a chunk-form file.
`IF ABSENT` accepts an unpopulated chunk, including a retained empty chunk. Use it separately from `IF VERSION`.
If another writer populated the destination, read it again, merge your changes and guard the replacement with the destination's current version.
For statement options, see [CQL names, values and options](https://github.com/chunkdb/chunkdb/blob/main/docs/cql/names-values-and-options.md).
For connection state, see [Transactions](TRANSACTIONS.md).

`DESCRIBE` shows a server-stamped default as `DEFAULT COMMIT_TIME` in text and `"default":"COMMIT_TIME"` in JSON. The default is available on non-null `u64` block columns. The table option `expire_column` names a `u64` block column whose expired blocks the server deletes. See [Commit time](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/tables/commit-time.md) and [expiry](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/tables/expiry.md).

`SHOW STATUS` reports the server `version`, `uptime_ms`, `read_only`, the directory's and each table's enabled features with raw unsigned `compat`, `ro_compat` and `incompat` masks, each table's `state`, `reason`, `role` and `epoch`, the `fenced` tables, and `activation_pending`.
State `frozen` identifies a fenced table whose durable slot frontier stopped. The reason says what stopped it.
It requires `MONITOR` or `ADMIN` on `*`.
When the server has WAL archiving enabled, `SHOW STATUS` includes the archive mode (`dir` or `command`), `last_seal_ms`, `last_txn`, the last pass's nullable `error`, `staged_bytes` awaiting shipment and the last seal `revision` for each listed table. See [Backups and archiving](BACKUP.md#monitor-wal-archiving).
`ENABLE FEATURE '<name>'` explicitly enables a registered feature for the directory and its affected tables; it requires `ADMIN` on `*`, and activation can change which server versions can open the data.
`SHOW TABLE STATS <table>` reports `epoch`, the nullable `revision`, `dims`, `chunks`, `present_blocks`, `tombstones`, `retained_deletion_floor`, `loaded_chunks`, `files`, `disk_bytes`, `slots` and `watches`. It requires `READ` on the table or `MONITOR` on `*`.
`present_blocks` counts occupied block positions, including those with zero or NULL values. The server publishes the chunk and present-block counts together when a transaction commits.
The memory counters are `cache_bytes` for loaded chunks, `history_bytes` for retained transaction state and `feed_bytes` for live feed memory. `open_transactions` counts registered snapshots for the table, including transactions that have yet to read it. The disk breakdown reports `image_bytes`, `wal_bytes`, `archive_bytes` for the table's local feed files and `index_bytes` for its coordinate and secondary indexes. `wal_archive_bytes` measures the continuous WAL archive separately and is null when `wal_archive_state` is `disabled` or `unavailable`. See the [table stats reference](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/chunks/table-stats.md).

## Write areas and several chunks

These statements need a server that reports `area_writes` in `hello`. Each one commits all its chunks together or changes nothing.

```sh
chunk-cli --uri "$CHUNKDB_URI" "SET AREA 0 0 TO 3 3 IN world kind = 1 WHERE kind = 0"
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCKS -1 0 TO 1 0 IN world kind = 1 WHERE NOT EXISTS"
chunk-cli --uri "$CHUNKDB_URI" --json "DELETE AREA AROUND 0 0 RADIUS 2 FROM world WHERE kind = 1 RETURNING OLD kind"
chunk-cli --uri "$CHUNKDB_URI" --in a.bin --in 2=b.bin 'SET CHUNKS IN world (0 0 $1 IF VERSION 17), (1 0 $2 IF ABSENT)'
```

AREA takes chunk coordinates and BLOCKS takes block coordinates. Without WHERE, SET changes only present blocks. With WHERE it also creates blocks where the condition is true.
SET CHUNKS takes one full chunk form for each chunk, such as the files that `--out` writes. The CLI checks every form against the current schema before it sends the batch. If a condition fails, `VERSION_MISMATCH` names the `chunk` and its `current` version, and exits 2.
These writes take a final `TAG $n` and no ID of their own. To repeat an area write safely, put it in a [transaction file with an ID](TRANSACTIONS.md#request-ids). Transaction files take no parameter files, so run SET CHUNKS in the shell after `--id <id> BEGIN`. See [area writes](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/chunks/area-writes.md) for the rules and limits.

## Copy and move areas

`COPY` places the blocks of a selection at another position, in the same table or in another one. `MOVE` does the same inside one table and removes the blocks from their old place. Both need a server that reports `area_copy` in `hello`. Each statement is one commit.

```sh
chunk-cli --uri "$CHUNKDB_URI" "COPY BLOCKS 0 0 TO 9 4 FROM plans INTO world AT -5 30"
chunk-cli --uri "$CHUNKDB_URI" --json "COPY AREA 0 0 TO 1 1 FROM plans INTO world AT 32 0 CLEAR ABSENT WHERE kind > 0 RETURNING kind"
chunk-cli --uri "$CHUNKDB_URI" "MOVE BLOCKS -5 30 TO 4 34 IN world AT -3 31"
```

AT takes the block coordinates of the lowest corner at the new position. An absent block leaves its target position alone, and `CLEAR ABSENT` deletes the block there. WHERE reads the source table, and its `$n` values have the types of the source columns.
Columns pair by name. If a column of the source is missing in the target or has another type, the server returns `INVALID_ARGUMENT reason=incompatible_columns`.
The output is the one of an area write. Counts, versions and RETURNING rows describe the target table. With several addresses and no `--managed`, name the target table in the URI.
Both statements take a final `TAG $n` and no ID. If a table is dropped or replaced meanwhile, the statement returns `CONFLICT reason=table_changed`, changes nothing and exits 3. Run it again. See [copy and move areas](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/chunks/copy-area.md) for the rules and limits.

## Find blocks by value

On a table with a fixed-width block column `kind`, enable `secondary_indexes` as an administrator, then create an index and look up values.

```sh
chunk-cli --uri "$CHUNKDB_URI" "ENABLE FEATURE 'secondary_indexes'"
chunk-cli --uri "$CHUNKDB_URI" "CREATE INDEX by_kind ON world (kind)"
chunk-cli --uri "$CHUNKDB_URI" --json "GET BLOCKS FROM world WHERE kind = 3 COLUMNS kind LIMIT 100"
```

Text prints each row as `[x, y, value, ...]` or `[x, y, z, value, ...]`. JSON returns `rows`, `more` and `after`. While `more` is true, repeat the query with `AFTER '<cursor>'` using the returned cursor, even if `rows` is empty. The limit counts rows and ranges from 1 to 1024.
Keep the table identity and projected column types stable while a standalone lookup runs. The CLI reads the schema with DESCRIBE, and the server runs the lookup as a separate statement.
If the server reports `reason=no_index` or `reason=index_unavailable`, use a qualifying index or start a new query with `ALLOW SCAN`. Include `ALLOW SCAN` on every page of a scan. For large rectangular GET BLOCKS WHERE queries, pass `--hello-option block_value_lookup=true` to require an index or explicit scan permission. Rectangular queries return chunk forms in either mode. See [block lookups by value](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/blocks/block-value-lookups.md).

`DESCRIBE world` lists each index with its column and state. A build in progress shows its chunk counts there and in SHOW CONNECTIONS under `chunks_done` and `chunks_total`. Watch the catalog for a table `alter` when the definition is published or dropped. To remove the index, use `DROP INDEX by_kind ON world`. See [secondary index statements](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/tables/secondary-indexes.md).

## Check how a read runs

Put `EXPLAIN` in front of a complete GET AREA, GET BLOCKS with TO or WHERE, SCAN CHUNKS or AGGREGATE statement, with the same options and parameters. It prints how the read finds its blocks, without reading a chunk. The server must report the `explain` feature.

```sh
chunk-cli --uri "$CHUNKDB_URI" "EXPLAIN GET BLOCKS FROM world WHERE kind = 3 AND name = 'door'"
```

With the index `by_kind` this prints:

```text
statement = GET BLOCKS
table = world
access = index
index:
  name = by_kind
  column = kind
  prefix = NULL
  ranges:
    1) low = 3, include_low = true, high = 3, include_high = true
residual = name = 'door'
reason = NULL
detail = NULL
allow_scan = not_needed
refused = false
```

- `access` is `index` or `scan`. `reason` and `detail` say why a read scans.
- `residual` is the part of the condition that the ranges do not decide.
- `refused = true` means that the read as written fails with `INVALID_ARGUMENT` and this `reason`. EXPLAIN itself succeeds.
- A `NULL` bound is open. Text bounds print quoted, and bounds that are not text print as `x'hex'`. A prefix index can cut a text bound inside a character.
- JSON prints the same fields. A bound that is not valid UTF-8 is an object such as `{"hex":"61ff"}`.

See [Explain a read](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/blocks/explain.md) for every field and reason.

## Statements

Use a quoted statement in a one-shot invocation or enter it on its own shell line. Transactions, streams and login use the forms below.

| Statements | CLI form |
| --- | --- |
| GET BLOCK, SET BLOCK, DELETE BLOCK, AGGREGATE CHUNK, AREA or BLOCKS | Statement. Use `--in` for `$n` values. |
| GET CHUNK, SET CHUNK, GET AREA, GET BLOCKS, SCAN CHUNKS, COMPACT TOMBSTONES, SHOW TABLE STATS | Statement. GET CHUNK with `--out` saves a chunk form. SET CHUNK with `--in` sends one. |
| EXPLAIN | Put it in front of GET AREA, GET BLOCKS with TO or WHERE, SCAN CHUNKS or AGGREGATE. See [Check how a read runs](#check-how-a-read-runs). |
| SET AREA, SET BLOCKS, DELETE AREA, DELETE BLOCKS, SET CHUNKS | Statement. See [Write areas and several chunks](#write-areas-and-several-chunks). |
| COPY AREA, COPY BLOCKS, MOVE AREA, MOVE BLOCKS | Statement. See [Copy and move areas](#copy-and-move-areas). |
| PUBLISH | End SET BLOCK, DELETE BLOCK or SET CHUNK with `PUBLISH 'channel' <message>`. Use `--in` for a message parameter. See [Feed](FEED.md#publish-a-message). |
| TAG | Append `TAG $n` to a write and pass its bytes with `--in`. See [Tag a write](FEED.md#tag-a-write). |
| ID, SHOW COMMIT | `--id <id>` before the statement, or `ID $n` with `--in`. See [Request IDs](TRANSACTIONS.md#request-ids). |
| CREATE TABLE, ALTER TABLE, DROP TABLE, RECOVER TABLE, SWAP TABLES, SHOW TABLES, DESCRIBE, SHOW STATUS, ENABLE FEATURE | Statement |
| CREATE INDEX, DROP INDEX | Statement. See [Find blocks by value](#find-blocks-by-value). |
| PROMOTE TABLE | Statement on a single follower address. See [Promote a follower](CONNECTION.md#promote-a-follower). |
| SHOW REPLICATION GROUP | Statement at [one address](CONNECTION.md#one-members-view). Use `group` to include roles observed across seeds. |
| ALTER REPLICATION GROUP ADD MEMBER, REMOVE MEMBER, REPLACE MEMBER and TRANSFER LEADERSHIP | [`group add`, `group remove`, `group replace` and `group transfer`](CONNECTION.md#change-a-group), or the statement with `--managed`. |
| CHECK TABLE | Statement. See [Check for damaged chunks](BACKUP.md#check-for-damaged-chunks). |
| MIGRATE, SHOW MIGRATIONS | `migrate <file>` and `migrations`, or the statement |
| BEGIN [READ ONLY, or TAG $n and ID $n], COMMIT, ROLLBACK | Shell lines. Use `--in <file> BEGIN TAG $1` to tag a transaction and `--id <id> BEGIN` to give it an ID. `transaction <file>` runs BEGIN and COMMIT on one connection. See [Transactions](TRANSACTIONS.md). |
| WATCH, ACK, UNWATCH | `watch <table>` starts the stream, sends ACK for a slot and sends UNWATCH on Ctrl-C. Repeat `--channel <name>` to filter by message channel. See [Feed](FEED.md). |
| WATCH AREA | `watch <table> --area-input` reads replacement statements from stdin. See [Feed](FEED.md#replace-the-watched-areas). |
| WATCH SLOT MEMBER | `watch <table> --slot <slot> --member <name> --ack-timeout-ms <ms>`. See [Join a slot group](FEED.md#join-a-slot-group). |
| WATCH CATALOG | `watch --catalog [--after epoch:revision]`. See [Feed](FEED.md#watch-the-catalog). |
| WATCH REPLICATION | `watch <table> --replication [--after epoch:revision]`. See [Feed](FEED.md#watch-replication). |
| CREATE SLOT, DROP SLOT, SHOW SLOTS | Statement. CREATE and DROP take IF EPOCH. SHOW SLOTS accepts ON and PREFIX. See [Feed](FEED.md). |
| APPLY, APPLY CATALOG, SHOW APPLIED CATALOG, APPLY GROUP | Statement with [a push input file where required](FEED.md#apply-replication-and-catalog-pushes). APPLY GROUP takes one push file for each table of a transaction. |
| CREATE USER, ALTER USER, DROP USER, GRANT, REVOKE, SHOW USERS | Statement. Use `--new-password-file` for `PASSWORD` or `ADD PASSWORD`. See [Users](USERS.md). |
| PING, FLUSH WAL, SHOW METRICS, BACKUP TO [SKIP DAMAGED], RESTORE TABLE [AS name] [ALLOW SPLIT], RELOAD TLS, SHOW CONNECTIONS, CANCEL, KILL CONNECTION | Statement. Ctrl-C sends CANCEL for a running one-shot statement. See [Backup](BACKUP.md). |
| BACKUP STREAM | `backup --stream <file>`, or `--out <file> BACKUP STREAM` in the shell. See [Backup](BACKUP.md#save-a-remote-backup). |
| HELLO, AUTH | Sent during connection setup using the connection and login options. Use `hello` to print the accepted greeting. See [Connection](CONNECTION.md#session-options). |

See the [statement and reply coverage table](statement-coverage.md) for individual option and reply forms.

## Area pages

LIMIT or AFTER selects a GET AREA or rectangular GET BLOCKS page and requires the server's `area_paging` capability.
A page bounds visited cells, including empty cells, so an empty chunk list can still have a continuation.
Continue the same selector strictly AFTER the returned coordinate while `more` is true.
The final page has `more = false` and `after = NULL`.
Use exactly two axes for a two-dimensional table and three for a three-dimensional table, including a third zero axis.
GET BLOCKS uses block coordinates for the selection and chunk coordinates for the AFTER cursor.
On a server that reports `area_within` in `hello`, AFTER can lie outside the area. The page starts at the first chunk of the area after it. An older server returns `INVALID_ARGUMENT`.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "GET AREA 10 0 TO 12 0 FROM world LIMIT 2"
chunk-cli --uri "$CHUNKDB_URI" --json "GET AREA 10 0 TO 12 0 FROM world LIMIT 2 AFTER 11 0"
```

```output
more = true
after = [11, 0]
(empty)
{"chunks":[],"more":false,"after":null}
```

The server can stop a page early to honor its configured response-byte limit.
Successful area replies are bounded by the negotiated encoded-byte and chunk-count limits while they are read, including framing, schema and cursor fields.
An oversized, truncated or malformed area reply closes the connection without printing a partial result.
Local decoded-array limits and schema mismatches preserve the connection for a narrower request or an explicit schema refresh.
Use the returned cursor rather than calculating it from the requested LIMIT or the last populated chunk.
Repeat the statement with AFTER followed by the displayed coordinates.
WITH SCHEMA adds a leading schema line; JSON returns `{schema_version, page}` with the complete page map.
Independent requests can observe intervening writes; pages in an open transaction use its snapshot and pending writes.
The CLI runs one page per statement and does not accumulate or retry earlier pages.
The original request deadline also covers area validation and output preparation; expiry closes the connection and ends an open transaction.

## Divide a round area

`AREA AROUND cx cy [cz] RADIUS r WITHIN x0 y0 [z0] TO x1 y1 [z1]` keeps only the chunks of a round area inside a box of chunks, corners included. It works in GET AREA, SCAN CHUNKS, AGGREGATE, SET, DELETE, COPY, MOVE and CHECK TABLE, and behind EXPLAIN. The server must report `area_within` in `hello`. Otherwise the CLI sends nothing.

```sh
chunk-cli --uri "$CHUNKDB_URI" "GET AREA AROUND 0 0 RADIUS 8 WITHIN -8 -8 TO -1 8 FROM world LIMIT 64 AFTER -3 0"
chunk-cli --uri "$CHUNKDB_URI" "GET AREA AROUND 0 0 RADIUS 8 WITHIN 0 -8 TO 8 8 FROM world LIMIT 64 AFTER -3 0"
```

Limits count only the chunks inside the box. If the box leaves no chunk, the statement selects nothing. AT of COPY and MOVE belongs to the corner of the whole round area, so all parts take the same AT.
To read the parts together, ask for a page of each part AFTER the same coordinate. Of the parts with `more = true` take the lowest `after`, keep the chunks up to it, and use it as the next AFTER for every part.
