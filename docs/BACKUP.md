# Back up server data

Request a backup as a user with `BACKUP` or `MANAGES USERS`.
For BACKUP TO, the server must have a backup directory configured, and the destination name must be unused or empty.
Use the connection variables from the [README](../README.md) and an unused `world` table name.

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
The backup includes table schemas, users and named migration history.

2. Restore one table of the copy while the server keeps serving with `RESTORE TABLE`, or the whole copy offline with `chunkdb_restore`; see [Backup](https://github.com/chunkdb/chunkdb/blob/main/docs/BACKUP.md).
Restored tables receive fresh identities, so existing feed consumers need new positions.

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

The CLI writes a private temporary file beside the destination. It checks the file checksums, archive trailer and stream terminator, syncs the file and then renames it into place. If the stream fails validation or is interrupted, the existing destination is preserved.
The command prints the file path and byte count. With `--json` it prints `{file,bytes,tables,files}`. In the shell use `--out <file> BACKUP STREAM`.
Use the file as input to the offline `chunkdb_restore` tool.

## If it fails

- **Destination refused:** use a relative name under the server's backup directory, outside its live data directory.
- **Invalid path:** use `/` separators; roots, backslashes, `..` and symlinks below the backup directory are refused.
- **Permission denied:** use a login with `BACKUP` or `MANAGES USERS`.

The path is resolved on the server, independently of your CLI working directory.
See [Backup](https://github.com/chunkdb/chunkdb/blob/main/docs/BACKUP.md) for setup, completion and restore rules.
