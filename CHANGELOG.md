# Changelog

All notable changes to this project will be documented in this file.

The current CLI uses chunkdb 2.0 protocol 3; see the server’s [compatibility policy](https://github.com/chunkdb/chunkdb/blob/main/docs/COMPATIBILITY.md).

## 2.0.0 - 2026-12-23

Version 2 works with chunkdb 2.x servers only. The "Breaking" section lists what to change in an application that used 1.x, and [Upgrade to chunkdb 2.0](https://github.com/chunkdb/chunkdb/blob/main/docs/UPGRADING.md) describes the server side.

### Added
- Take WITHIN after AREA AROUND in every statement with a round area, and refuse it before sending when the server does not report `area_within`. Check GET AREA and GET BLOCKS pages after a cursor outside the area, which servers with this feature accept. Earlier builds refused such a page. Part of chunkdb/chunkdb#490.
- Print how a read finds its blocks with EXPLAIN, in text and JSON. Check the plan, refuse the statement before sending when the server does not report `explain`, and keep index bounds that are not UTF-8. Part of chunkdb/chunkdb#493.
- Update or delete blocks over AREA, AREA AROUND and BLOCKS and replace several chunks with SET CHUNKS. Print chunk and block counts, chunk versions and typed RETURNING rows, and check every chunk form before sending.
- Print the position of a reply with `--position`, and run a read or a transaction file on any member after that position with `--after-position`, or on the leader after every acknowledged write with `--after-latest`. `--within` bounds the wait. `--read-own-writes` lets the shell carry the position by itself, also after a change of the leader. The server must report `read_positions`. Part of chunkdb/chunkdb#486.
- Copy blocks to another position or table with COPY and move them inside a table with MOVE, over AREA, AREA AROUND and BLOCKS. Print the counts, versions and typed RETURNING rows of the target table, route COPY by its target table, and refuse both before sending when the server does not report `area_copy`. Part of chunkdb/chunkdb#492.
- Give a write, a transaction or a transaction file a request ID with `--id`, look its result up with SHOW COMMIT, and repeat it after an unknown outcome with `--retry-id <duration>`. The CLI still never repeats a write by default.
- Apply commits over several tables with APPLY GROUP, and schema, collect and compact pushes with APPLY. Print `split_transactions` of RESTORE TABLE ... ALLOW SPLIT and the mode, durable positions and member progress of SHOW REPLICATION GROUP.
- Inspect managed replication groups with `group` and use `--managed` to route statements and watches to the serving leader. Reconnect after elections, send a statement refused for leadership once more to the new leader, and never resend a write whose outcome is unknown. Part of chunkdb/chunkdb#155.
- Prompt for passwords without echo on native Windows consoles. Display managed replication state at login and validate `SHOW REPLICATION GROUP` replies, including learners and pending voters.
- Print the accepted greeting with `hello`, take binary HELLO tags with `--default-tag-file`, and send NULL parameter frames with `--in-null <n>`. Part of chunkdb/chunkdb#151.
- Print typed rows and cursors for GET BLOCKS WHERE by value, including full-width pages. Reject duplicate page keys and accept trailing row extensions. Support ALLOW SCAN and the boolean HELLO option for large rectangular lookups. Route index statements by their named table and display index definitions and build progress. Part of chunkdb/chunkdb#151.
- Join a durable slot as a member with `watch --member`, print the assignment, qualify ACKs by generation and reuse the returned connection to refresh projections and rejoin after rebalance. Part of chunkdb/chunkdb#151.
- Print the `replication` cut of BACKUP TO on a replication group member: the group, the member and the last log entry that the backup holds. Part of chunkdb/chunkdb#485.

- Validate and print `last_txn` of the WAL archive in SHOW STATUS, the last transaction that the last seal covers. Request IDs and transactions over several tables work while archiving is on, so the CLI no longer knows the reason `archive_enabled`. Part of chunkdb/chunkdb#488.
- With `--managed`, search for a leader for up to the time of `--retry-id` before a request with an ID is sent. Earlier builds gave up after about a second of an election. Part of chunkdb/chunkdb#488.

- Change a replication group with `group add`, `group remove`, `group replace` and `group transfer`, in text or `--json`. `--at-configuration` makes a change only for the members that you have read. Each refusal says what to do. `--retry-id` bounds the search for a leader and repeats a command after an unknown outcome if that does nothing twice. The identities of the members then tell whether the first try came through. Part of chunkdb/chunkdb#485.
- `group` prints each change of the members that is not complete as one line, the versions and peer secret digests of a member, and whether a learner wants a vote. `--json` has all fields. Kinds, states and fields of later servers print as they are. Part of chunkdb/chunkdb#489.
- `group` prints one line for each member that copies the directory of the leader: the state, the bytes and files that are here and in all, the time without movement and the failed tries. `--json` has all fields in `copy`. Part of chunkdb/chunkdb#489.
- Let `watch --managed --slot` follow the leader. It goes on from the saved position after a failover, a transfer or a lost connection, prints `resumed` because changes can come again, and sends an ACK again that was on its way. Slot members join again on the next leader. Part of chunkdb/chunkdb#483.

### Fixed
- Find the leader with `--managed` while a member joins. That member knows no users yet and refuses the login, which ended the command with AUTH_FAILED. The error no longer blames the password if the server reports `reason=no_group_users`. Part of chunkdb/chunkdb#489.
- Accept the files of request IDs in `backup --stream`. The CLI refused every backup that had them.

### Changed
- Print a server that still looks for its group with its `reason` and `detail`, skip it in discovery, and accept unknown states, roles and fields of SHOW REPLICATION GROUP. Part of chunkdb/chunkdb#485.
- Follow a replication group whose members change. Check the group ID and genesis across logins, tell members apart by `identity`, print the member list with the highest `configuration_index` in `group`, and ignore the term of a removed member. Print `replaces`, `failures_tolerated` and the `identity`, `connected` and `applied_index` of each member in `progress`. Managed groups need a server that reports member identities: `roster_digest` and `peer_user` are gone.
- Refuse the `REPLICATION` statements, which only the members of a group send to each other, before sending. Part of chunkdb/chunkdb#488. Part of chunkdb/chunkdb#485.
- Print the transaction and table versions of a COMMIT that wrote several tables. Earlier builds reported such a commit as an error.
- Print `txn` and `txn_tables` of commits over several tables in change, chunks and replication events, and accept tags in replication events.
- Refuse area writes, request IDs, APPLY GROUP, maintenance pushes and ALTER REPLICATION GROUP before sending when the server does not report the feature.
- Keep the transaction prompt after a refused COMMIT or ROLLBACK. Require one endpoint or `--managed` for `IF VERSION` and reject unexpected extra columns on unprojected GET BLOCK reads.
- Check projected watch layouts and manual slot positions before streaming, preserve pending slot resyncs and stop on uncovered area replacements. Continue watching after an area or ACK admission refusal and bound the schema history kept in memory.
- Report the v2 module version in help and version output, with `2.0.0-dev` for development builds.
- Organize CLI code and tests by command subject and share a fixture for tests that start a server. Part of chunkdb/chunkdb#151.
- Rebuild the catalog from a fresh snapshot on automatic reconnect. Show declined lookup options in `hello` and bound `PUBLISH` files before sending writes. Part of chunkdb/chunkdb#151.
- Validate catalog apply positions and display catalog snapshot markers, binary schema histories, building index progress, and exact lost-history floors. Validate binary SET CHUNK input at its numbered parameter even when PUBLISH or TAG uses a lower number. Part of chunkdb/chunkdb#151.
- Accept binary tags on shell BEGIN, reject tag files above 256 bytes locally, preserve typed RETURNING output and chunk import checks with TAG, and print tags in text change events. Part of chunkdb/chunkdb#151.
- Validate PROMOTE TABLE lineage, WAL archive bytes and availability in SHOW TABLE STATS, and commit-time bounds in SHOW STATUS. Part of chunkdb/chunkdb#151.
- Accept ordered endpoint lists in the URI or with repeated `--endpoint` flags. Discover the serving primary for a table, reconnect the shell and table watches after failover, and preserve the error from any failed write. An interrupted shell transaction requires ROLLBACK before the shell accepts further statements. Node-local commands require a single endpoint. Part of chunkdb/chunkdb#155.
- Validate and display `present_blocks` in SHOW TABLE STATS and saved channel filters in SHOW SLOTS and WATCH CATALOG. Part of chunkdb/chunkdb#151.
- Stream single-table replication events with `watch --replication`, preserving exact row bytes and chunk forms as hex. Report whether a catalog snapshot includes every table identity. Part of chunkdb/chunkdb#151.
- Select durable slot partitions with `watch --partition` and validate per-partition acknowledgement details in `SHOW SLOTS`. Part of chunkdb/chunkdb#151.
- Validate WAL archive status, table byte counters, migration unit history and damage reports from `CHECK TABLE` and `BACKUP TO ... SKIP DAMAGED`. Print `DEFAULT COMMIT_TIME` in table descriptions and accept it in watch schemas. Part of chunkdb/chunkdb#151.
- Print typed GET BLOCKS and GET AREA WHERE replies, including paged block selections. Validate AGGREGATE BLOCKS and filtered SCAN CHUNKS BLOCKS replies. Part of chunkdb/chunkdb#151.
- Resume catalog watches with `--after` and replace an ordinary watch's areas with `--area-input`. Print messages published by writes in change and chunks events. Part of chunkdb/chunkdb#151.
- Send named multi-step migration units and show their full statement in the ledger. Validate `applied` and `skipped` replies to APPLY. Part of chunkdb/chunkdb#151.
- With servers that return migration steps, `migrations` and `SHOW MIGRATIONS` show each unit's outcome and ordered steps. Text output uses a multiline record when the steps are present. Part of chunkdb/chunkdb#161.
- Save BACKUP STREAM to a local file with `backup --stream <file>`, publishing it only after verifying the archive checksums, trailer and terminator. Part of chunkdb/chunkdb#151.
- Preserve disk and budget error details in text and JSON, including exact byte counts. Validate multi-area slot filters and document the frozen table state. Part of chunkdb/chunkdb#151.
- `watch --catalog` streams WATCH CATALOG with one line per table, user and slot change; `DESCRIBE` prints a table's `checks` and `fenced` reason; `SHOW STATUS`, `SHOW TABLE STATS` and `SHOW SLOTS` check the types of their 2.0 fields; COMMANDS.md lists the CLI form of every statement. Part of chunkdb/chunkdb#151.
- Ctrl-C during a one-shot statement sends CANCEL for it from a second connection; `--tls-ca <file>` verifies `chunks://` servers with the PEM CA certificates in the file. Part of chunkdb/chunkdb#151.
- `GET AREA ... SCALE` chunks print their scale and reduction and count samples; `SET BLOCK` and `DELETE BLOCK ... RETURNING` print typed rows; transaction files may open with `BEGIN READ ONLY`. Part of chunkdb/chunkdb#151.
- `SCAN CHUNKS ... WHERE ... WITH DATA` prints the page's `after` coordinate and accepts empty filtered pages; tests cover IF conditions, computed values and WHERE on AGGREGATE and SCAN CHUNKS. Part of chunkdb/chunkdb#151.
- `watch --area` may repeat to watch several areas with the same axes in one stream. Part of chunkdb/chunkdb#151.
- `--in <n>=<file>` supplies the binary parameter `$n`, and `--in` may repeat; `--json` errors carry the server's `reason`; exit codes are tested for every server code. Part of chunkdb/chunkdb#151.
- `watch` takes its table from the URI path when none is named, as in `chunk://host:4242/world`. Part of chunkdb/chunkdb#151.
- Connection, URI and login errors name the next step: the `chunk://user@host:4242/` form, `chunk://` versus `chunks://` after a reset, and the password sources after `AUTH_FAILED`. Part of chunkdb/chunkdb#152.
- Render GET AREA pages with exact continuation cursors, enforce negotiated reply bounds while reading, and bound aggregate decoded output arrays (chunkdb/chunkdb#136).
- Decode checked chunk forms with three-axis coordinates, chunk columns, producing timestamps and retained scan deletions, while bounding decoded output and binary imports (chunkdb/chunkdb#133).
- Bind logins over `chunks://` to their TLS connection (`tls-exporter` on TLS 1.3, `tls-server-end-point` on TLS 1.2); `--channel-binding auto|off|require` selects the mode, and `CREATE USER <name> PASSWORD REQUIRE CHANNEL BINDING` is passed on. Part of chunkdb/chunkdb#162.
- `CREATE SLOT ... OWNER <user>` sets a slot's owner, and `SHOW SLOTS` validates and prints its nullable `owner`.
- Decode extensible protocol metadata and feed events, negotiate HELLO options, classify errors by code, and preserve exact integers in JSON. Part of chunkdb/chunkdb#69.
- `ALTER USER <name> ADD PASSWORD` adds a second password with the salt of the current one, from a login as that user, for rotation with DROP OLD VERIFIER; `CREATE USER IF NOT EXISTS <name> PASSWORD` computes the verifier too. Part of chunkdb/chunkdb#151.
- `SCAN CHUNKS FROM table AREA ...` and `AREA AROUND ...` print typed `WITH DATA` pages and refuse a chunk outside the area. Part of chunkdb/chunkdb#151.
- Validate statement replies in text and JSON, including aggregate results, scan pages, user and connection listings, catalog records, backups, and restores. The shell help lists all statements and their CLI forms. Part of chunkdb/chunkdb#151.

### Documentation
- Map the server's CQL statements, options, and reply shapes to their CLI forms. Document how to send table and catalog replication pushes. Part of chunkdb/chunkdb#151.
- Show how to read several tables at one transaction snapshot, explain when independent block edits can commit, and document immediate slot takeover and common backup cuts. Part of chunkdb/chunkdb#151.
- Follow the server's rights and statements: BACKUP TO takes `BACKUP` or `MANAGES USERS` and RESTORE TABLE restores one table online, `migrations` lists the records within your rights, transactions list every statement they allow, and the shell rolls back a conflict itself. Part of chunkdb/chunkdb#151.
- CONNECTION.md says `statement_timeout_ms` is applied, COMMANDS.md says `--uri` defaults to `chunk://127.0.0.1:4242/`, and the watch synopsis lists `--columns`, `--no-before`, `--chunks`, `--takeover`, `--ack-timeout-ms` and `--no-reconnect`. Part of #45.
- Add a checked AGGREGATE example with a BY CHUNK JSON reply to the command reference. Part of chunkdb/chunkdb#151.
- Replace the README start with a checked world example: a named migration for `world_cli`, two writes, block and area reads, and a watched change; `examples/world.sh` applies the same migration, so it reruns cleanly and does not clash with the server quick start's `world` table. Part of chunkdb/chunkdb#152.
- Clarify CLI commands and user guides with checked input and output examples (#6).
- Correct the world example description and link feed recovery to the server procedure (#6).
- Rewrite the CLI README and user guides for chunkdb 2.0, with a short start and runnable feature examples (#6).

### Breaking
- JSON `RETURNING` rows put the selected columns in a nested `values` object alongside the coordinates. Part of chunkdb/chunkdb#151.
- The Go module path is `github.com/chunkdb/chunk-cli/v2` for 2.x; 1.x installs keep `github.com/chunkdb/chunk-cli/cmd/chunk-cli@<1.x-version>`
- Use chunkdb 2.0 protocol 3: one CQL statement per invocation or line in the shell, with HELLO 3 on each connection.
- Typed chunk forms carry schema versions; users authenticate with passwords through SCRAM-SHA-256.

### Fixed
- Honor structured connection-closing reasons, preserve the underlying `login_reason` on the final failed login, and end the shell successfully after a self-kill. Part of chunkdb/chunkdb#151.
- Print `--blocks` coordinates for scaled area samples at the origin of each group in block coordinates. Part of chunkdb/chunkdb#353.
- Report locally detected schema mismatches with `current`, `actual`, `table` and `reason=schema_mismatch`, including when decoding a chunk read. Part of chunkdb/chunkdb#353.
- Close the backup connection on `INVALID_ARGUMENT reason=backup_stream_pipeline` and report terminal shell errors once using the statement's output mode. Part of chunkdb/chunkdb#353.
- Decode point-list `GET BLOCKS` rows by column type and preserve request order, nulls, duplicates, and version wrappers. Printable byte values now print as hex. Part of chunkdb/chunkdb#353.
- Update the checked SHOW SLOTS transcript for the server's `filters.channels` field. Part of chunkdb/chunkdb#151.
- A connection lost or timed out after a statement was sent exits 5, the `unknown_outcome` status, and `--json` reports class `unknown_outcome`, since the statement may have applied; inside a transaction only `COMMIT` does, because the server rolls back the statements before it. A lost login still exits 1. Part of #45.
- Transaction-file retries wait the error's `retry_after_ms`, at most 10 seconds, when it has one, and `reread` errors (`VERSION_MISMATCH`, `CONDITION_FAILED`, `SCHEMA_MISMATCH`) are not retried, since the same statements fail the same way. Part of #45.
- A watch reconnect never sends `TAKEOVER`: only the first attach takes the slot over when `--takeover` is given, and `SLOT_BUSY` on a reconnect ends the watch with that error. Part of #45.
- Reply lines are capped at 1 MiB, as in the Go library. Part of #45.
- User names are checked as `[a-z_][a-z0-9_]*` before login, so a name with `$`, `'` or `"` fails before connecting instead of changing HELLO. Part of #45.
- Errors about a connection URI or `--endpoint` repeat no part of it, on stderr and in `--json` output. An unescaped `/`, `?` or `#` in the password is refused, and the error says how to write it. A failed connection still names the host and port. Part of #45.
- A login refuses a server-first message whose iteration count is outside 4096 to 1000000, the range a chunkdb server issues. Part of #45.
- `watch --area` accepts six inclusive bounds for three-axis tables, `cx0,cy0,cz0,cx1,cy1,cz1`, and refuses any other count
- `watch --columns` decodes rows in the requested column order from the first change; within a table epoch the projection follows column IDs across renames, and a reconnect requests the projected columns by their current names.
- A DESCRIBE chunk or large-chunk dimension of 2147483648 is refused as an invalid size, as larger ones already were; a chunk form entry whose block or length does not fit an `int` is refused on 32-bit platforms.
- Print never-written chunks as (null), or JSON null, while retaining versioned empty forms and refusing NULL binary exports. (#6).
- Connection errors explain how to check a refused endpoint, TLS mismatch or timeout while preserving the underlying error
- Raw MIGRATE statements reach the server when the keyword is not lowercase or is followed by a quoted name; malformed file markers report their line instead of merging steps
- Ctrl-C sends UNWATCH while watch output or a schema lookup is blocked; changes printed after cancellation begins are not acknowledged
- final ACK and UNWATCH write failures are reported instead of the resulting stream read error
- `--ack-every` without `--slot` reports the missing requirement
- Accept redacted migration users, decode SCAN CHUNKS WITH DATA when projection, cursor, or limit clauses follow WITH DATA, and print binary schema defaults by column type in JSON. Part of chunkdb/chunkdb#151.

### Added
- Filter a table watch by published message channel with repeatable `watch --channel <name>` flags. Part of chunkdb/chunkdb#151.
- Retry transaction files on known retryable errors and resume watches after connection loss, with bounded backoff and flags to disable retries or reconnection (#25).
- Table examples start from an empty server catalog; DESCRIBE includes per-table feed and durable-slot limits. (#6).
- `examples/world.sh` creates and fills a typed table, reads an area and watches an update; its integration test runs the script against a server
- `migrate <file>` applies named schema steps once, prints applied/skipped results and stops on the first error; `migrations` lists their history, with JSON output supported by both commands
- `watch <table> --slot <name>` resumes a durable slot and acknowledges only fully printed changes; `--ack-every <n>` batches acknowledgements (default 1), and Ctrl-C flushes a partial batch before UNWATCH. `CREATE SLOT`, `DROP SLOT` and `SHOW SLOTS` work as statements and in the shell
- `watch <table>` streams committed before/after changes, schema updates and resync positions, with inclusive chunk `--area`, `--after epoch:revision`, and NDJSON `--json`; Ctrl-C sends UNWATCH and waits for its acknowledgement
- replies print for people: a block as `column = value` lines, values as CQL
  literals (`NULL`, `'text'`, `x'bytes'`, `b'bits'`), maps as `key = value`
  lines, arrays as numbered rows; `GET CHUNK` and `GET AREA` print a summary
  of each chunk, decoded with the table's columns, and with `--blocks` the
  values of every present block
- `--json` prints each reply as one line of JSON
- `--out <file>` writes a reply's bytes (a `GET CHUNK` chunk form) to a file,
  `--in <file>` sends a file as the parameter `$1` of `SET CHUNK`; in the
  shell these options, `--json` and `--blocks` may start a line
- `CREATE USER <name> PASSWORD [MANAGES USERS]` and `ALTER USER <name>
  PASSWORD` read the new password from `--new-password-file <file>` or ask
  for it on the terminal, and send its verifier as `VERIFIER $1`
- `AUTH_REQUIRED` explains how to log in
- transactions in the shell: `BEGIN`, `COMMIT` and `ROLLBACK` run on the
  shell's connection and the prompt turns `chunk*>` while one is open;
  writes inside print `(applies at COMMIT)`, `COMMIT` prints the version of
  the written chunks, and a `CONFLICT` says the transaction ended without
  writing. A one-shot `BEGIN`, `COMMIT` or `ROLLBACK` fails and points to
  the shell

Historical release notes: [1.x and the protocol 3 transition](docs/releases/1.x.md).
