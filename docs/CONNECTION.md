# Connect to chunkdb

Supply your server address, user and password before sending statements.
Start a server using [Quick start](https://github.com/chunkdb/chunkdb/blob/main/docs/QUICK_START.md).

1. Set the connection variables.

```sh
export CHUNKDB_URI=chunk://admin@127.0.0.1:4242/
export CHUNKDB_PASSWORD='your-admin-password'
```

For a fresh Docker quick-start server, use the `Generated password` from `docker logs chunkdb-quickstart`.

2. Check the connection.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" PING
```

```output
PONG
```

3. To use a password file, write its first line and connect.

```sh docs-check-shell
printf '%s\n' "$CHUNKDB_PASSWORD" > admin.password
chunk-cli --uri "$CHUNKDB_URI" --user admin --password-file admin.password PING
```

```output
PONG
```

`--user` overrides the URI's user.
The CLI tries `--password-file` first. It uses the URI password only if the URI user matches the selected user, then tries `CHUNKDB_PASSWORD`.
With no password supplied, the CLI prompts without echo on Linux, macOS, DragonFly BSD, FreeBSD, NetBSD, OpenBSD and native Windows consoles.
For redirected input or a Windows terminal without console access, use `--password-file` or `CHUNKDB_PASSWORD`.
A URI path such as `/world` selects the table for `watch` when it names none.
URI credentials use percent escapes for `:`, `@`, `/`, `?`, `#` and `%`. An unescaped `/`, `?` or `#` in the password is refused.
An error about a URI says what to correct and repeats no part of the URI. A failed connection names the host and port.
The CLI uses SCRAM-SHA-256 to prove password knowledge without sending the password itself.
User names match `[a-z_][a-z0-9_]*`; another name fails before connecting.
A login fails when the server asks for fewer than 4096 or more than 1000000 PBKDF2 iterations; a chunkdb server issues counts in that range.

## TLS

Use `chunks://` for a TLS server and `chunk://` for plain TCP.
TLS protects statements and replies.
For a certificate with a different name, set `--tls-server-name <name>`.
`--tls-ca <file>` verifies the server with the PEM CA certificates in that file, such as a private CA or a self-signed server certificate, instead of the system roots.
`--tls-insecure` accepts an untrusted certificate, including local self-signed certificates.
On a server with a TLS listener, an administrator can run `chunk-cli --uri "$CHUNKDB_URI" "RELOAD TLS"` after replacing its certificate and key files.

Over `chunks://` the CLI binds the login to the TLS connection, so a login relayed by something that ends TLS in between fails with `AUTH_FAILED reason=channel_binding`, even with `--tls-insecure`.
Set `--channel-binding off` when a load balancer in front of the server ends TLS.
`--channel-binding require` also refuses to connect over `chunk://` or without a user.

The default network timeout is `5s`.
Use `--timeout 10s` to change it.
The CLI timeout for an ordinary request covers the exchange. The server separately enforces deadlines for incoming parameter frames and for progress while sending replies.
An incomplete parameter frame can return `PROTOCOL reason=protocol` before closure. A stalled reply closes the connection.
One-shot statements and interactive shell statements are not retried, except for [leadership refusals with `--managed`](#refused-and-uncertain-writes).
[Transaction files](TRANSACTIONS.md#transaction-files) retry known retryable errors unless `--no-retry` is set.

## Session options

Use repeated `--hello-option key=value` flags before the command.
For example, `--hello-option client_name=importer` names the connection.
`statement_timeout_ms` accepts unsigned milliseconds. `block_value_lookup` accepts `true` or `false`. Other values are sent as bytes. `default_tag` accepts at most 256 bytes.
Use `--default-tag-file tag.bin` for a binary tag, including bytes that cannot be passed in an argument.

Run `chunk-cli --uri "$CHUNKDB_URI" --json hello` to print the handshake reply for that connection, including applied `options`, `not_applied` reasons, `features`, and `limits`. In JSON the applied binary `default_tag` uses hex.
To diagnose a declined lookup option, run `chunk-cli --uri "$CHUNKDB_URI" --hello-option block_value_lookup=true --json hello` and check `not_applied`. Statement commands with that option require the server to apply it.
The server applies `client_name` and `statement_timeout_ms`. It applies `default_tag` when the data directory has `write_tags` enabled. Otherwise it reports `feature_disabled` for `default_tag` in `not_applied`. Reconnect after enabling the feature to apply the tag.
`features` lists supported protocol capabilities. For storage features and their raw masks, use `SHOW STATUS` with `MONITOR` or `ADMIN` on `*`.
Set `--hello-option block_value_lookup=true` to require explicit scan permission for large rectangular GET BLOCKS WHERE without a usable index. See [Find blocks by value](COMMANDS.md#find-blocks-by-value) and the server's [HELLO capabilities](https://github.com/chunkdb/chunkdb/blob/main/docs/protocol/hello-features.md).

## Managed replication groups

Use `group` with MONITOR or ADMIN on `*` to inspect a managed group, including during an election.
Supply up to eight distinct seeds in the URI and repeated `--endpoint` flags. Each seed uses the same login and TLS options.

```sh
GROUP_URI='chunks://admin@a.example:4242,b.example:4242/'
chunk-cli --uri "$GROUP_URI" group
chunk-cli --uri 'chunks://admin@a.example/' --endpoint b.example --json group
chunk-cli --uri "$GROUP_URI" --managed shell
chunk-cli --uri "$GROUP_URI" --managed watch world
```

The result includes the members from `SHOW REPLICATION GROUP`, `writes_fenced`, and the reported `term`, `leader_id` and `leader_endpoint` when available. If the seeds know different member lists, `group` prints the one with the highest `configuration_index`.
In `voters`, `incoming_voters`, `learners` and `joining`, `role` is the member's own report for that term or `unknown` if unavailable. During a replacement two entries can share a `member_id`, so tell them apart by `identity`.
In the text output each change of the members that is not complete is one line of `pending_changes`:

```text
pending_changes:
  1) change = replace c (0c9d2f0e4b7a4c1f8e5d3a6b7c8d9e0f) with d (4e1f7a90b2c34d5e8f60718293a4b5c6), joint, from configuration 1841
```

Stop no member while a change has another state than `waiting`. The line ends with the `configuration_index` before the change. With `--json` a change has the fields `kind`, `state`, `member_id`, `identity`, `successor_id`, `successor_identity` and `from_configuration`. An earlier server and a member that does not lead do not report `pending_changes`.
A member that takes a copy of the leader's directory has one line in `copies`, from the leader or from the member that `group` prints:

```text
copies:
  1) copy = c (4e1f7a90b2c34d5e8f60718293a4b5c6), copying, 734003200 of 2147483648 bytes, 812 of 2400 files, no movement for 140 ms, 0 failed tries
```

Without a copy the section is missing. With `--json` the member and each entry of `progress` have `copy` as the server sends it: `state`, `bytes`, `total_bytes`, `files`, `total_files`, `failed_tries` and `idle_ms`. It is null if the member takes no copy or, in `progress`, has not told the leader, and missing on an earlier server. [Meaning of the numbers](https://github.com/chunkdb/chunkdb/blob/main/docs/protocol/replication-group.md#progress-of-a-copy)
A seed that still waits for its group does not hide the others. If no seed is a member, `group` prints that server with its `reason` and `detail`.

`--managed` routes statements and watches to a member that reports itself as the leader with `writes_fenced` false in the highest observed term. No routing table or MONITOR grant is needed for leader discovery.
The CLI checks the group ID and genesis across logins. The members can change under an open shell or watch. A seed that the group has removed reports the role `removed`, and the CLI does not take its term as the term of the group. Take such an address out of your seeds. A verified TLS seed may supply a leader address outside the seed list. The CLI checks that address with a fresh TLS login and verifies the member ID. With `--tls-insecure` only the supplied seeds are used.
A member that joins with an empty directory knows no users yet and refuses the login with `reason=no_group_users`. The CLI asks the other members, and this one again after ten seconds, or when it leads the group. If every server that it can reach refuses the login, the command fails at once with `AUTH_FAILED`, and each server was asked once. In a shell or a watch, a member that took the login before and refuses it now also ends the search, because the password has changed. If every server bans the address, the error is `RATE_LIMITED`. If the only servers that answer know no users yet, the error has their answer.
If no serving leader is available, discovery retries up to five times, waiting 25, 50, 100, 200 and 400 milliseconds. With [`--retry-id`](TRANSACTIONS.md#request-ids), the search before a request with an ID or a [group command](#change-a-group) is sent goes on for up to that time. Ctrl-C interrupts these waits.
An open shell stays on its member after an election, so its reads can lag behind the new leader until a refused write or a lost connection moves it. To read from a chosen member, connect to its address without `--managed`. To see your own writes there, use [`--after-position`](#read-after-a-write).
`IF VERSION` works with `--managed` because members of a group share table epochs and versions.

### Change a group

These commands need ADMIN on `*`. The CLI finds the leader by itself.

```sh
chunk-cli --uri "$GROUP_URI" group transfer --to b
chunk-cli --uri "$GROUP_URI" --retry-id 30s group replace a --with d --at-configuration 1841
```

```text
member b leads in term 5 at chunks://b.example:4242/
member d has the vote of a, and a is out of the group
```

| Command | Effect |
|---|---|
| `group add <member>` | Gives a learner a vote. |
| `group remove <member>` | Takes a voter or a learner out for good. |
| `group replace <member> --with <member>` | Moves the vote to a learner that has caught up. |
| `group replace <member>` | Admits the new server that waits under the same member ID. It takes the vote once it has a copy of the data. |
| `group transfer [--to <member>]` | Lets another voter lead. Without `--to` the leader chooses. |

`--at-configuration <index>` makes a change only while this is the `configuration_index` that `group` prints. Otherwise the leader refuses it with `configuration_changed`. `--json` prints the change or, for a transfer, `leader_id`, `leader_endpoint` and `term`.

A refusal prints the `reason` of the server and what to do, and exits 1. An unknown outcome exits 5. Run `group` then to see what the group did. With `--retry-id <duration>` the CLI repeats the command itself, but only if it does nothing twice: a change with `--at-configuration`, or a transfer with `--to`. It never repeats a transfer without `--to` on another leader, because that would move the leadership again.

A repeat can find that the members changed since the first try. The CLI then compares the `identity` of the members with those from before the first try, because a voter and its replacement share a `member_id`. It reports success if the change was made, a refusal if it was not, and an unknown outcome if the members do not tell.

Both forms of `replace` and the errors are explained in [Replace a lost member](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/server/replication-group.md#replace-a-lost-member).

### Refused and uncertain writes

With `--managed`, writes and all changes of tables, indexes, slots, users, features and members go to the leader. The CLI treats these replies differently:

| Reply | What the CLI does |
|---|---|
| `INVALID_ARGUMENT` with `reason=not_leader`, `stale_term` or `no_quorum` | The statement was not applied. The CLI finds the serving leader and sends it once more with the same parameters. A second refusal is reported. |
| `INVALID_ARGUMENT reason=replication_fenced` | The group does not accept this statement. The CLI reports it without retrying. |
| `OUTCOME_UNKNOWN`, or a connection lost before the reply | The write may have applied or may still apply. The CLI sends it again only with [`--retry-id`](TRANSACTIONS.md#request-ids) and an ID. Otherwise a one-shot command exits 5. |

After an unknown outcome, read the affected data from the serving leader before deciding whether to write again. Check the committed members after an uncertain membership change. The [managed write example](../examples/managed-write.sh) handles these exit codes.

A transaction file refused for leadership runs once more from `BEGIN` on the new leader, unless `--no-retry` is set.
In the shell, a refusal inside a transaction or a lost connection reconnects without resending. Enter `ROLLBACK` at `chunk!>` before running another statement.
See [Watch reconnection](#watch-reconnection) for stream positions and `--no-reconnect`.

### One member's view

`chunk-cli --json hello` at one address can report `replication.role` as `unknown` on a managed server. Check `replication.group` for its state, `writes_fenced`, and the member identity and role when available.
Run `chunk-cli --json "SHOW REPLICATION GROUP"` at one address with MONITOR or ADMIN on `*`.

- `standalone` reports only the state.
- `waiting` and `joining` are servers that look for their group, or that a group admits. `reason` and `detail` say what they wait for. They refuse other statements.
- `bootstrapped` is a member. It includes `writes_fenced`, `group_id`, `member_id`, `identity`, `genesis`, `configuration_index` and the voters. `identity` belongs to one data directory, so a member with a new disk has a new one. `configuration_index` rises with each committed change of the members. The committed term and index appear together when they are known. A member also lists `learners` and `incoming_voters`. Large integers print as exact decimal strings in JSON.
- `role` is `leader`, `follower`, `candidate`, `learner`, `joining`, `removed` or `fenced`. A `joining` member still copies its first directory and serves no data. A `fenced` member has failed and needs a restart.
- Each member entry has `member_id`, `identity` and `endpoint`. A member that takes the vote of another one also has `replaces` with the identity of that voter. `wants_vote` of a learner tells whether it gets a vote by itself once it has caught up.
- `durable_index` and `applied_durable_index` are the synced ends of the log and of the tables. The leader adds `progress`, `failures_tolerated`, `joining` and `pending_changes`. `progress` has the `identity`, `connected`, `matched_index`, `applied_index`, `needs_snapshot`, `entry_version` and `known_features` of each other member. The last two are NULL if the member has not told this leader. `failures_tolerated` is the number of voters that can fail now before writes stop. `joining` lists the servers that wait to replace the member with the same ID.
- `entry_version` and `known_features` say what the program of the member knows, `log_entry_version` and `log_features` what its log and directory need. Compare them on every member before you go back to an old program. [Meaning of the numbers](https://github.com/chunkdb/chunkdb/blob/main/docs/protocol/replication-group.md#versions-of-the-members)
- `peer_secret_digests` has a digest of each peer secret that the member accepts, first the one that it sends. Members with the same secret show the same digest. Only a user with ADMIN on `*` gets it.

The CLI prints states, roles and fields that it does not know as they are, and sends no statement to such a server.

## Read after a write

A read on a follower can be older than a write that the leader has just confirmed. Print the position of the write and require it for the read. The server must report `read_positions`, and only the members of a replication group have positions.

```sh
chunk-cli --uri "$GROUP_URI" --managed --json --position "SET BLOCK 0 0 IN world id = 7"
```

```text
{"position":"1:a0123456789abcdef0123456789abcde:3:17","position_index":17,"reply":42}
```

```sh
chunk-cli --uri "$FOLLOWER_URI" --after-position "1:a0123456789abcdef0123456789abcde:3:17" "GET BLOCK 0 0 FROM world"
chunk-cli --uri "$GROUP_URI" --managed --after-latest "GET BLOCK 0 0 FROM world"
chunk-cli --uri "$GROUP_URI" --managed --read-own-writes shell
```

`--position` prints the position after the reply. With `--json` it wraps the reply in one object. The position is null when the server reports none, as a standalone server does. In the shell it works on a line of its own if you started the shell with `--position` or `--read-own-writes`. Keep the text as it is. Among positions of one group, the highest `position_index` is the latest.

`--after-position` runs a read on any member once it has everything up to the position. `--after-latest` runs it on the leader after every write acknowledged so far. `--within` bounds the wait. It is one second by default and must be shorter than half of `--timeout`. Both also apply to the `BEGIN` of a transaction file, or of the shell on its own line. An `AFTER` clause that you write in the statement works the same way. Give it a `WITHIN` below `--timeout`.

`--read-own-writes` lets the shell carry the highest position by itself. Every later read and `BEGIN` requires it, also after the shell has moved to another leader. `PING`, `SHOW STATUS`, `SHOW METRICS` and `SHOW REPLICATION GROUP` do not wait.

| Case | What the CLI does |
|---|---|
| `TIMEOUT reason=position_timeout` or `BUSY reason=read_wait_budget` | It reports the error. The read did not run. Ask another member or wait longer. A change of a whole table, such as `ALTER TABLE`, holds up the reads of all tables on that member. |
| `--after-latest` on a member that does not lead | With `--managed` it finds the leader and sends the read once more. Otherwise it reports the leader that the server named. |
| Lost reply or `OUTCOME_UNKNOWN` of a write in the shell | The position of that write is unknown. With `--read-own-writes` the next read asks for the latest state. It shows the write if it was applied by then. A pending write can still appear later. |
| `INVALID_ARGUMENT reason=position_group` | The position belongs to another group than this server, for example after a restore, or the server is standalone. Start a new shell to go on with the restored group. |
| A write, `COMMIT` or a statement in a transaction | It takes no position. The leader that runs a write has every earlier one, and a transaction reads its snapshot. |
| Watches, slots, migrations and `backup --stream` | They take none of these options. A watch delivers every later change in order. |
| A server without `read_positions` | The CLI refuses the options before it sends the statement. |

## Several addresses for one table

Put comma-separated addresses in the URI authority, or append addresses with repeated `--endpoint <host[:port]>` flags.
Give every endpoint the same scheme and login. Each omitted port defaults to 4242. Enclose IPv6 addresses in brackets.
You can list up to eight distinct addresses. The CLI checks the URI addresses first, followed by the flags in order.

```sh
chunk-cli --uri 'chunks://bot@db-a.example:4242,db-b.example:4242/world' shell
chunk-cli --uri 'chunks://bot@db-a.example/' --endpoint db-b.example --table world shell
chunk-cli --uri 'chunks://bot@db-a.example,db-b.example/' watch world --after "$position"
```

Without `--managed`, a table watch with several addresses routes by its named table. When omitted, the watch takes its table from `--table` or the URI path.
Other commands use `--table`, then the URI path, then the table named by a data statement, DESCRIBE, CREATE INDEX or DROP INDEX.
The shell requires an explicit routing table. A transaction file can infer it from its statements. Data statements on a routed connection must name the same table.
Use a single address for transactions spanning several tables.
Read and write at one direct address for `IF VERSION`. A different primary can report the same number for another table epoch. Without `--managed`, the CLI rejects routed version guards, including parameterized ones.
Routed connections reject node-local commands, including from the shell. With `--managed`, `SHOW REPLICATION GROUP` and WATCH CATALOG are also available. Use a single address for `hello`, SHOW CONNECTIONS, CANCEL, KILL CONNECTION, SHOW STATUS, SHOW APPLIED CATALOG, SHOW REPLICATION GROUP, SHOW METRICS, RELOAD TLS, FLUSH WAL, BACKUP, RESTORE TABLE, RECOVER TABLE, PROMOTE TABLE, APPLY and WATCH CATALOG.
A single-address URI keeps its direct connection behavior.

For each address the CLI logs in with HELLO 3 and checks the advertised `failover` capability and replication metadata.
For TLS it verifies each endpoint's hostname unless `--tls-server-name` supplies a common name.
Discovery skips unreachable and read-only endpoints and requires one serving primary for the chosen table.
The directory role can be `mixed` or `unknown`. `SHOW STATUS` must report the target as `ok` and `primary` with an epoch.
If SHOW STATUS is denied and HELLO reported a known directory role, the CLI uses `DESCRIBE` with table READ rights and checks the table's epoch, completed revision, follower option and fence.
Multi-address replication watches need REPLICATION and one of those discovery grants. With an unknown directory role, discovery requires MONITOR or ADMIN on `*` for SHOW STATUS. At a single address, REPLICATION alone can open a replication watch.
Discovery skips peers that report migration, feature or feed recovery. Connection and statement admission limits leave the sweep inconclusive.
Authentication refusals, certificate verification failures and malformed probe replies stop discovery.
Two writable observations can overlap during promotion. Discovery repeats the sweep and sends statements only after it finds a unique primary. Fence the former primary before promoting a follower.

`--timeout` bounds network work for each address probe, including login and the serving-state check.
When no primary is found or a sweep is inconclusive or ambiguous, discovery makes up to five more sweeps with delays of 25, 50, 100, 200 and 400 milliseconds. Ctrl-C interrupts discovery.
Transaction files use their existing attempt limit, including `--no-retry`, and watches use their reconnect limit below.

After a lost connection or `INVALID_ARGUMENT reason=follower`, the shell prints the failed statement's error and rediscovers the primary.
If a transaction was interrupted, the `chunk!>` prompt requires an explicit `ROLLBACK` before further statements can run. ROLLBACK clears the shell's interrupted state. A lost COMMIT reply still leaves the outcome unknown.
A one-shot statement or transaction file makes one discovery sweep after either failure and exits with the original error.
The CLI does not resend a failed statement on the newly discovered connection. A lost reply to a potentially applied write still exits 5 in a one-shot command or transaction file.
Before issuing a new conditional write after promotion, reread its version in the new epoch.

## Promote a follower

Fence writes on the former primary and stop incoming replication. Connect directly to the follower with ADMIN on the table. The server needs the `table_lineage` feature and exclusive writer access.

```sh
chunk-cli --uri "$FOLLOWER_URI" --json 'PROMOTE TABLE world'
```

The reply gives `table`, the durable new `epoch`, the previous `parent_epoch` and the applied `fork_revision`. Confirm the new table role and epoch with SHOW STATUS. An `OUTCOME_UNKNOWN stage=table_promotion` calls for recovery and a role and epoch check before any retry. See [manual promotion](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/tables/manual-promotion.md).

## If it fails

- **Connection refused:** check the URI, host, port and server availability.
- **TLS error:** check the URI scheme and certificate settings.
- **Connection closed or reset before the reply:** use `chunks://` for a TLS server.
- **INVALID_ARGUMENT reason=not_leader:** the address is a member of a managed group that does not lead it. Add `--managed` to write through the leader.
- **AUTH_REQUIRED:** supply a user and password.
- **AUTH_FAILED:** check the user and the password from `--password-file`, the URI or `CHUNKDB_PASSWORD`. With `reason=no_group_users` the server has not checked them, because it does not know the users of its group yet. Use another member. On the last failed login attempt, `reason=auth_failure_limit` closes the connection and `login_reason` identifies the underlying failure.

Without a user, the connection succeeds only when the server disables authentication.
For example, omitting the user from the connection URI prints this error and exits 1:

```sh docs-check-error
chunk-cli --uri "${CHUNKDB_URI/admin@/}" PING
```

```output
error: connecting failed: AUTH_REQUIRED reason=auth_required log in with a user name and password: name the user in the URI, such as chunk://admin@host:4242/, and give the client the password (clients use HELLO 3 USER <name> $1 with a SCRAM-SHA-256 client-first message) (log in with --user or chunk://user:password@host/)
```
Failed commands preserve the server's error code and metadata.
See [error exit codes](COMMANDS.md#errors) before deciding whether to retry.
See [Commands](COMMANDS.md) for all options.

## Watch reconnection

`watch` reconnects after a transport failure using the same login, TLS settings, filters, slot and partition selection.
With `--managed`, table, replication and catalog watches rediscover the leader on each attach and after a leadership refusal.
Table routing rediscovers the table's primary on each attach. Both modes reconnect after a terminal `INTERNAL reason=watch_feed_failed` reply.
With `--managed`, a slot watch that was attached once [follows the leader](FEED.md#follow-the-leader-of-a-group) from the saved position of the slot, with the limits described there.
With table routing, a slot watch that receives `INTERNAL reason=slot_watch_failed` reattaches only if discovery reports a different primary address or table epoch. If discovery finds the same primary, the watch exits with the original error.
Ordinary watches, and manual slot watches without `--managed`, resume `AFTER` the last completely printed change, chunk event, progress frontier or resync position.
Until then, it keeps the requested `--after`. Without that option, an ordinary watch retains its initial start, while a slot watch reopens from the server's saved position so it can still receive a pending resync.
The CLI stops if a manual slot has moved ahead of your checkpoint in the same epoch, if another consumer advanced it or its epoch or partition count changed before the first event, or if a disconnect leaves a gap at an area replacement. Rebuild your copy before resuming.
Projected watches and checks of multiple partition positions can briefly need a second connection to the same endpoint. See [Feed](FEED.md).
Channel filters carry over to the next attachment.
Replication watches resume after the last fully printed commit, schema, collection, compaction or progress event. They stop on `resync` so you can rebuild from a new copy.
Catalog watches print `resync` and request a fresh snapshot on every automatic reconnect because the login's permissions may have changed.
Slot group members rejoin using the server's saved partition positions and receive a new assignment. See [Join a slot group](FEED.md#join-a-slot-group).
An incomplete frame or failed output write never advances the position.
Each successful attachment prints another `start` event.

Except for such a slot watch, five consecutive reconnect attempts use delays of 25, 50, 100, 200 and 400 milliseconds.
Printing a new frontier resets this limit.
`watch <table> --no-reconnect` stops after the first loss.
Discovery and schema lookup preserve `--takeover`. Once the first WATCH is handed to the connection, further attempts omit `TAKEOVER`.
`SLOT_LOST` ends the watch with the server's error. So does `SLOT_BUSY`, except when a slot watch moves in a managed group.
Refused area replacements and admission limits on ACKs are reported on stderr while the stream continues. A missing slot, malformed frame or output error stops the watch.
Ctrl-C interrupts reconnection waits and closes an active watch with its final ACK and UNWATCH.

An ordinary watch can resume only while the server retains its position.
A promoted table has a new epoch. The server can resume from the parent epoch's exact fork only when retained history proves continuity.
A `resync` event still requires rebuilding application state as described in [Feed](FEED.md).
Use a durable slot when the position must survive a server restart. Promotion requires recreating slots on the new primary.
