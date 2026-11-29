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
`statement_timeout_ms` accepts unsigned milliseconds; other flag values are sent as bytes.
`default_tag` accepts at most 256 bytes.

HELLO reports applied options in `options` and unapplied options, including unknown names, in `not_applied`.
The server applies `client_name` and `statement_timeout_ms`. It applies `default_tag` when the data directory has `write_tags` enabled. Otherwise it reports `feature_disabled` for `default_tag` in `not_applied`. Reconnect after enabling the feature to apply the tag.
`features` lists supported protocol capabilities. For storage features and their raw masks, use `SHOW STATUS` with `MONITOR` or `ADMIN` on `*`.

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
It resumes `AFTER` the last completely printed change, chunk event, progress frontier or resync position.
Until an event is printed, the initial watch start position is used.
Table watches with `--area-input` resume with the last confirmed replacement areas.
Channel filters carry over to the next attachment.
Replication watches resume after the last fully printed commit, schema, collection, compaction or progress event. They stop on `resync` so you can rebuild from a new copy.
Catalog watches resume from the requested `--after` position or the last printed catalog event or progress. If the catalog snapshot is still pending, reconnecting requests the full catalog again.
An incomplete frame or failed output write never advances the position.
Each successful attachment prints another `start` event.

Five consecutive reconnect attempts use delays of 25, 50, 100, 200 and 400 milliseconds.
Printing a new frontier resets this limit.
`watch <table> --no-reconnect` exits on the first lost connection.
Only the first attach sends `TAKEOVER` when `--takeover` is given; a reconnect never takes the slot over.
`SLOT_BUSY` on a reconnect ends the watch with that error: another consumer holds the slot.
Other server refusals, malformed frames and output errors stop the watch without reconnecting.
Ctrl-C interrupts reconnection waits and closes an active watch with its final ACK and UNWATCH.

An ordinary watch can resume only while the server retains its position.
A `resync` event still requires rebuilding application state as described in [Feed](FEED.md).
Use a durable slot when the position must survive a server restart.
