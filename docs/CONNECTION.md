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
Password precedence is `--password-file`, URI password, `CHUNKDB_PASSWORD`, then a terminal prompt without echo.
A URI path such as `/world` selects the table for `watch` when it names none.
URI credentials use percent escapes for `:`, `@`, `/` and `%`.
An error about a URI that does not parse shows it with the password replaced by `xxxxx`.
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
One-shot statements and interactive shell statements are not retried.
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

The result includes the `SHOW REPLICATION GROUP` roster, write and election fences, and the reported `term`, `leader_id` and `leader_endpoint` when available.
In `voters`, `incoming_voters` and `learners`, `role` is the member's own report for that term or `unknown` if unavailable.
Use `chunk-cli --uri 'chunks://admin@a.example/' 'SHOW REPLICATION GROUP'` for one server's own view.

`--managed` routes statements and watches to a member that reports itself as the leader with both fences clear in the highest observed term. No routing table or MONITOR grant is needed for leader discovery.
The CLI checks the group ID, genesis and roster digest across logins. A verified TLS seed may supply a leader address outside the seed list. The CLI checks that address with a fresh TLS login and verifies the member ID. With `--tls-insecure` only the supplied seeds are used.
If no serving leader is available, discovery retries up to five times, waiting 25, 50, 100, 200 and 400 milliseconds. Ctrl-C interrupts these waits.

On servers that accept membership changes, an administrator can add a provisioned learner with `chunk-cli --uri "$GROUP_URI" --managed "ALTER REPLICATION GROUP ADD MEMBER 'd'"`. A committed change prints `OK`.
The server can still reject application writes with `INVALID_ARGUMENT reason=replication_fenced`. The CLI reports this refusal without retrying.

Outside a transaction, `INVALID_ARGUMENT` with `reason=not_leader`, `stale_term` or `no_quorum` triggers a fresh login and a retry of the refused statement with the same parameters. The same five waits bound rediscovery and resubmission together.
The CLI never resends a write after losing the reply or receiving `OUTCOME_UNKNOWN`. A one-shot command with an unknown outcome exits 5. Check the committed roster after an uncertain membership change.
The shell reconnects after transport loss. If a transaction was interrupted, enter `ROLLBACK` at `chunk!>` before running another statement. A transaction file exits on a leadership refusal.
See [Watch reconnection](#watch-reconnection) for stream positions and `--no-reconnect`.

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
Routed connections reject node-local commands, including from the shell. Use a single address for `hello`, SHOW CONNECTIONS, CANCEL, KILL CONNECTION, SHOW STATUS, SHOW APPLIED CATALOG, SHOW METRICS, RELOAD TLS, FLUSH WAL, BACKUP, RESTORE TABLE, RECOVER TABLE, PROMOTE TABLE, APPLY and WATCH CATALOG.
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
- **AUTH_REQUIRED:** supply a user and password.
- **AUTH_FAILED:** check the user and the password from `--password-file`, the URI or `CHUNKDB_PASSWORD`. On the last failed login attempt, `reason=auth_failure_limit` closes the connection and `login_reason` identifies the underlying failure.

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
A slot watch that receives `INTERNAL reason=slot_watch_failed` reattaches only if discovery reports a different primary address, table epoch, group member or election term. If discovery finds the same primary, the watch exits with the original error.
For ordinary and manual slot watches, it resumes `AFTER` the last completely printed change, chunk event, progress frontier or resync position.
Until an event is printed, it keeps the requested `--after` position or, with no `--after`, the initial table watch start position.
Table watches with `--area-input` resume with the last confirmed replacement areas.
Channel filters carry over to the next attachment.
Replication watches resume after the last fully printed commit, schema, collection, compaction or progress event. They stop on `resync` so you can rebuild from a new copy.
Catalog watches resume from the requested `--after` position or the last printed catalog event or progress. If the catalog snapshot is still pending, reconnecting requests the full catalog again.
Slot group members rejoin using the server's saved partition positions and receive a new assignment. See [Join a slot group](FEED.md#join-a-slot-group).
An incomplete frame or failed output write never advances the position.
Each successful attachment prints another `start` event.

Five consecutive reconnect attempts use delays of 25, 50, 100, 200 and 400 milliseconds.
Printing a new frontier resets this limit.
`watch <table> --no-reconnect` stops after the first loss.
Discovery and schema lookup preserve `--takeover`. Once the first WATCH is handed to the connection, further attempts omit `TAKEOVER`.
`SLOT_BUSY` and `SLOT_LOST` end the watch with the server's error.
Other server refusals, including a missing slot, stop the watch. Malformed frames and output errors also stop it.
Ctrl-C interrupts reconnection waits and closes an active watch with its final ACK and UNWATCH.

An ordinary watch can resume only while the server retains its position.
A promoted table has a new epoch. The server can resume from the parent epoch's exact fork only when retained history proves continuity.
A `resync` event still requires rebuilding application state as described in [Feed](FEED.md).
Use a durable slot when the position must survive a server restart. Promotion requires recreating slots on the new primary.
