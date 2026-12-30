# Back up server data

Request a backup as a user with `BACKUP` or `MANAGES USERS`.
For BACKUP TO, the server must have a backup directory configured, and the destination name must be unused or empty.
Set the variables in [Connection](CONNECTION.md) and use an unused `world` table name.

1. Store a block and ask the server to copy its data.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "CREATE TABLE world (kind u8) CHUNK 2 x 2"
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCK 0 0 IN world kind = 1"
chunk-cli --uri "$CHUNKDB_URI" "BACKUP TO 'snapshot'"
```

```output
OK
1
tables = 1
files = 9
bytes = 1232
cuts:
  1) table = world, epoch = <epoch>, revision = 1
```

The reply reports table cuts, file counts and copied bytes.
A cut identifies the last included revision, which orders committed changes within a table.
In a multi-table backup, the server captures each table's revision at one common cut.
On a member of a replication group the reply also has `replication` with the `group_id`, `member_id`, `term` and `index` of the last log entry that the backup holds. Compare `term` and `index` with `commit_term` and `commit_index` from `group` to see how old the copy is.
The backup includes table schemas, users and named migration history.

2. Restore one table of the copy while the server keeps serving with `RESTORE TABLE`, or restore the whole copy offline with the server's `chunkdb_restore` tool. See [online restore](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/server/backup-and-restore.md).
Restored tables receive fresh identities, so existing feed consumers need new positions.

A table can hold a part of a transaction that also changed other tables. RESTORE TABLE then reports `INVALID_ARGUMENT reason=split_transactions`. Restore the whole backup, or add `ALLOW SPLIT` to accept the part. The reply lists the transaction IDs as `split_transactions`.

```sh
chunk-cli --uri "$CHUNKDB_URI" "RESTORE TABLE world FROM 'snapshot' AS world_restored ALLOW SPLIT"
```

## Save a remote backup

`backup --stream <file>` saves the full catalog to a file on the CLI's filesystem. It uses the same table cuts as BACKUP TO and works without a configured backup directory on the server.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" backup --stream snapshot.ckst > /dev/null
head -c 4 snapshot.ckst
printf '\n'
```

```output
CKST
```

The CLI writes a temporary file beside the destination. On Windows, choose a directory with restricted access because the file inherits directory permissions. On Unix, the file is readable and writable only by its owner.
The CLI checks the file checksums, archive trailer and stream terminator, syncs the file and then renames it into place. If the stream fails validation or is interrupted, the existing destination is preserved.
The command prints the file path and byte count. With `--json` it prints `{file,bytes,tables,files}`. In the shell use `--out <file> BACKUP STREAM`. The CLI requires an output file before sending the statement. If the server refuses the stream with `reason=backup_stream_pipeline`, the connection closes.
Use the file as input to the offline `chunkdb_restore` tool.

## Check for damaged chunks

```sh
chunk-cli --uri "$CHUNKDB_URI" --json "CHECK TABLE world AREA -1 0 TO 1 2"
```

`CHECK TABLE` checks the image and WAL of each selected chunk with files, while the table serves. Use `CHUNK cx cy` for one chunk, `AREA cx0 cy0 TO cx1 cy1` for a rectangle, `AREA AROUND cx cy RADIUS r` for a radius, optionally with [WITHIN](COMMANDS.md#divide-a-round-area), or omit the selector for the whole table. Use three coordinates per point on a three-dimensional table. The statement needs ADMIN on the table or MONITOR and a read-write server.

The reply gives the checked count in `chunks` and lists each finding in `damaged` with its `chunk` coordinates, `file` relative to the table, diagnostic `code` and `detail`. An empty list means the check found no damage in the selection. From another connection, `SHOW CONNECTIONS` reports progress in `files_done` and `files_total` as chunk counts. Ctrl-C requests cancellation.

To take a server-side backup that omits damaged chunks, use an unused destination and opt in to skipping.

```sh
chunk-cli --uri "$CHUNKDB_URI" --json "BACKUP TO 'salvage' SKIP DAMAGED"
```

The `skipped` list reports the same damage fields plus each chunk's `table`. If it contains entries, those chunks will be absent from a restore of this backup. Use the server's [backup and restore guide](https://github.com/chunkdb/chunkdb/blob/main/docs/BACKUP.md) for offline tools.

## Monitor WAL archiving

```sh
chunk-cli --uri "$CHUNKDB_URI" --json "SHOW STATUS"
```

When the server runs with `--archive-dir` or `--archive-command`, the `archive` map reports the destination mode, the last published seal's time (`last_seal_ms`, zero before the first seal) and the table revisions at that seal. A positive `time_bound_ms` certifies commit times strictly below that value. Zero certifies only the table revision. `last_txn` is the last transaction ID at that seal, or zero before the first transaction. Every listed table has all commits through it. Check `error` for the last pass's failure and `staged_bytes` for data still waiting to ship. To restore to a revision or commit time, use the server's [offline restore with a WAL archive](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/server/archive-restore.md). Request IDs and transactions over several tables work while archiving is on.

Run `chunk-cli --uri "$CHUNKDB_URI" "FLUSH WAL"` to make the earlier acknowledged writes durable. If the reply reports a failed barrier and names a fenced table, run `chunk-cli --uri "$CHUNKDB_URI" "RECOVER TABLE world"` for that table or restart the writer before trying the barrier again.

## If it fails

- **Destination refused:** use a relative name under the server's backup directory, outside its live data directory.
- **Invalid path:** use `/` separators; roots, backslashes, `..` and symlinks below the backup directory are refused.
- **Missing restore source:** `RESTORE TABLE` reports `INVALID_ARGUMENT` and names the missing backup. Check its path relative to the server's backup directory.
- **Permission denied:** use a login with `BACKUP` or `MANAGES USERS`.

The path is resolved on the server, independently of your CLI working directory.
See [Backup](https://github.com/chunkdb/chunkdb/blob/main/docs/BACKUP.md) for setup, completion and restore rules.
