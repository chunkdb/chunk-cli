# Write several blocks together

Use the shell to publish several changes in one transaction.
A transaction reads several tables at a common snapshot and publishes all of its writes together on the same connection.
Its first executable statement, including PING or DESCRIBE, captures the snapshot of the tables you can read.
Set the variables in [Connection](CONNECTION.md) and use unused `world` and `palette` names.

1. Create the tables and give the palette an initial value.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "CREATE TABLE world (kind u8) CHUNK 2 x 2"
chunk-cli --uri "$CHUNKDB_URI" "CREATE TABLE palette (kind u8) CHUNK 2 x 2"
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCK 0 0 IN palette kind = 5"
```

```output
OK
OK
1
```

2. Begin, read the palette, write two blocks in world, and commit.

```sh
chunk-cli --uri "$CHUNKDB_URI" shell
```

```cql docs-check
BEGIN
GET BLOCK 0 0 FROM palette
SET BLOCK 0 0 IN world kind = 4
SET BLOCK 1 1 IN world kind = 5
COMMIT
GET BLOCK 1 1 FROM world
```

```output
OK
kind = 5
(applies at COMMIT)
(applies at COMMIT)
1
kind = 5
```

The `chunk*>` prompt means a transaction is open.
If a syntax error, statement quota or memory admission limit prevents COMMIT or ROLLBACK from running, the prompt stays `chunk*>`. Correct the statement or wait for the limit to clear, then retry the control statement or roll back.
If the transaction state is ambiguous, the CLI closes the connection. A lost COMMIT reply or `OUTCOME_UNKNOWN` requires checking what was committed before replaying writes.
Writes print `(applies at COMMIT)` until `COMMIT` publishes them.
A revision orders committed changes within the table; committed chunks share that revision.
A commit without writes prints `(nothing written)`.
A commit that wrote several tables prints its transaction and a revision for each table, as in `txn = 7` and `versions:`. JSON prints `{"txn":7,"versions":{"palette":12,"world":42}}`. A table whose writes changed nothing has a null revision.

## If it fails

| Error | When | What to do |
| --- | --- | --- |
| `CONFLICT reason=chunk_changed` | COMMIT with writes finds that a block you read or edited now differs, or a whole-chunk dependency has a newer revision | Run the transaction again from `BEGIN` |
| `CONFLICT reason=snapshot_busy` | A table you use was busy or its revision advanced while the server captured the snapshot | Run the transaction again from `BEGIN` |
| `INVALID_ARGUMENT` on a write to a second table or on its COMMIT | The server is older, or lacks the `commit_groups` feature | Write one table per transaction, or run `ENABLE FEATURE 'commit_groups'` |
| One-shot transaction refused | You send `BEGIN`, `COMMIT` or `ROLLBACK` outside the shell | Use `shell` |
| Statement refused | You use an unsupported statement inside a transaction | Roll back before running it |

A `CONFLICT` discards the transaction's writes. The shell sends `ROLLBACK` for conflicts during a statement before COMMIT. A conflict from COMMIT has already closed the transaction.
Interactive shell transactions are retried manually.
Transaction files use the bounded retries described below.
An ordinary statement error prints to stderr, and the shell continues.
Independent edits to different blocks in the same chunk can both commit.
GET CHUNK, SET CHUNK, GET AREA, GET BLOCKS, AGGREGATE and expressions that read chunk columns depend on the affected chunks' revisions.

`ROLLBACK`, leaving the shell or losing the connection discards uncommitted writes.
Transactions allow GET BLOCK, GET CHUNK, GET AREA, GET BLOCKS, AGGREGATE, SET BLOCK, DELETE BLOCK, SET CHUNK, [area writes and SET CHUNKS](COMMANDS.md#write-areas-and-several-chunks), [COPY and MOVE](COMMANDS.md#copy-and-move-areas), DESCRIBE, PING, SHOW CONNECTIONS, CANCEL and KILL CONNECTION.
`BEGIN READ ONLY` refuses writes and also allows SCAN CHUNKS without SINCE.
Conditional `IF VERSION` writes and other statements are refused inside a transaction.
Earlier relaxed writes used as inputs have their own durability boundary. Run FLUSH WAL after writing those inputs and before BEGIN when they need to survive a crash.
See [Transactions](https://github.com/chunkdb/chunkdb/blob/main/docs/TRANSACTIONS.md) for snapshot and conflict rules.

## Request IDs

An ID lets the server recognize a request that it already applied. Use a new random ID for each write or transaction. The server must report `request_ids` in `hello`.

```sh
chunk-cli --uri "$CHUNKDB_URI" --id "$(uuidgen)" --retry-id 30s "SET BLOCK 0 0 IN world kind = 4"
chunk-cli --uri "$CHUNKDB_URI" --id "$(uuidgen)" --retry-id 30s transaction changes.cql
```

`--id` adds `ID $n` as the last clause of SET BLOCK, DELETE BLOCK, SET CHUNK or BEGIN. In the shell, put it before the statement, as in `--id order-17 BEGIN`. For a binary ID, write the clause yourself and pass the file with `--in`.

`--retry-id <duration>` repeats the request with the same ID after `OUTCOME_UNKNOWN` or a lost reply. It is off by default. The CLI connects again for each repeat and stops when the duration ends, or at half of the server's `limits.request_id_window_ms`. If the outcome is still unknown, it exits 5. With several addresses for one table it repeats only on the same primary. With `--managed` it follows the leader.

With `--managed`, the search for a leader before the request is sent can also take this long, so the command waits for the end of an election. This time does not shorten the time for repeats. If no leader appears, nothing was sent and the CLI exits 1.

- A repeated write prints the first revision. With RETURNING, `rows` is null.
- A repeated transaction file prints the replies of the run that applied and the result of its commit.
- `INVALID_ARGUMENT reason=id_reused` means that the ID belongs to another request.
- In a shell transaction with an ID, a conflict leaves the transaction open. Send the remaining statements and COMMIT to get the result of an earlier commit, or ROLLBACK.

Look up a result later with the same login:

```sh
chunk-cli --uri "$CHUNKDB_URI" --json --id order-17 "SHOW COMMIT"
```

It prints `txn`, `versions` and `durability`, or `NULL` for an unknown ID. The server forgets old IDs after the window, or earlier when they exceed `limits.request_id_max_bytes`. Stop repeating before that. See [request IDs](https://github.com/chunkdb/chunkdb/blob/main/docs/protocol/request-ids.md) and the [example script](../examples/request-id.sh).

## Tag a transaction

In the shell, use `--in tag.bin BEGIN TAG $1` to choose a tag for a read-write transaction. Plain BEGIN captures the session's `default_tag`, if set. Any explicit TAG on a write in that transaction must match the tag chosen at BEGIN, including whether a tag was supplied. BEGIN READ ONLY ignores the default. For a transaction file, set the default with `--hello-option default_tag=...`. See [Tag a write](FEED.md#tag-a-write).

## Transaction files

Put one CQL statement per line in a file, then run it as one transaction.
Blank lines and lines starting with `--` are ignored.
An outer `BEGIN` and `COMMIT` pair is optional; `BEGIN READ ONLY` in its place reads one snapshot without a read set and refuses writes; nested transaction controls are refused.

```sh docs-check-shell
cat > changes.cql <<'CQL'
SET BLOCK 0 0 IN world kind = 6
SET BLOCK 1 1 IN world kind = 7
CQL
chunk-cli --uri "$CHUNKDB_URI" transaction changes.cql
```

```output
OK
(applies at COMMIT)
(applies at COMMIT)
2
```

`chunk-cli --uri "$CHUNKDB_URI" --in changes.cql transaction` reads the same file.
Use `transaction -` or `--in - transaction` to read it from standard input.
`--in` selects the statement file for this command; binary parameter files and per-line CLI options are not supported inside it.
`--json` applies to every reply.
Replies are printed only after a successful commit, so failed attempts produce no output.

The entire file is read before connecting and runs again from `BEGIN` for `rerun` and `backoff` error classes.
A `reread` error is not retried: the same statements would fail the same way.
Each attempt uses a new connection, so an unfinished transaction is discarded before another attempt.
There are at most six attempts; each waits the error's `retry_after_ms`, at most 10 seconds, when it has one, otherwise 25, 50, 100, 200 and 400 milliseconds.
With `--managed`, a [leadership refusal](CONNECTION.md#refused-and-uncertain-writes) also runs the file once more on the serving leader.
`--no-retry` runs the file once.
`--id <id>` runs the file under BEGIN ID, and [`--retry-id`](#request-ids) also repeats it after an unknown outcome.
The final error preserves its code and exit class and reports the number of attempts.
A connection failure or `OUTCOME_UNKNOWN` is reported without replay because the commit may have applied; a connection lost after `COMMIT` was sent exits 5.
