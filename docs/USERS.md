# Give a user read access

Create a user and grant access to one table.
Set the variables in [Connection](CONNECTION.md) with a login that has `MANAGES USERS`.
Use unused `world` and `bot` names.

1. Create the table and the user's password file.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "CREATE TABLE world (kind u8) CHUNK 2 x 2"
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCK 1 1 IN world kind = 2"
printf '%s\n' 'bot-example-password' > bot.password
chunk-cli --uri "$CHUNKDB_URI" --new-password-file bot.password "CREATE USER bot PASSWORD"
chunk-cli --uri "$CHUNKDB_URI" "GRANT READ ON world TO bot"
```

```output
OK
1
OK
OK
```

The CLI computes a password verifier from `--new-password-file` or asks twice on a [supported terminal](CONNECTION.md#connect-to-chunkdb). Use the file option when input is redirected.
The same options work with `ALTER USER bot PASSWORD`.
`CREATE USER IF NOT EXISTS bot PASSWORD` keeps an existing user unchanged.
A user may change their own password.

2. Read as the new user.

```sh docs-check-shell
bot_uri=${CHUNKDB_URI/admin@/bot@}
chunk-cli --uri "$bot_uri" --password-file bot.password "GET BLOCK 1 1 FROM world"
status=0
chunk-cli --uri "$bot_uri" --password-file bot.password --json "SET BLOCK 1 1 IN world kind = 3" 2>&1 || status=$?
test "$status" -eq 1
```

```output
kind = 2
{"error":{"code":"PERMISSION_DENIED","class":"fatal","reason":"permission_denied","keys":{"reason":"permission_denied","right":"WRITE","table":"world"},"message":"WRITE on world; ask an administrator to grant this right"}}
```

`READ` permits reading and watching.
`WRITE` also permits mutation.
`ADMIN` also permits table, schema and slot administration.
Grants may use `*` for all tables or a scope such as `world_*` for a table name prefix. Grant MONITOR, BACKUP or REPLICATION on `*`.

3. Remove access and delete the example user.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "REVOKE READ ON world FROM bot"
chunk-cli --uri "$CHUNKDB_URI" "DROP USER bot"
```

```output
OK
OK
```

## Rotate a password

Logged in as the user, `ALTER USER bot ADD PASSWORD` adds a second password; the CLI computes its verifier with the salt and iteration count of the current one, which the login received.
Both passwords log in until `ALTER USER bot DROP OLD VERIFIER`, so clients can move to the new one first.
Another user, such as an administrator, cannot run ADD PASSWORD for bot: run `ALTER USER bot ADD VERIFIER $1` with a verifier computed from bot's salt instead, or `ALTER USER bot PASSWORD`.

## Limit a user's sessions

```sh
chunk-cli --uri "$CHUNKDB_URI" "ALTER USER bot LIMIT max_connections=4, statements_per_sec=100"
```

Set either limit on its own or both together as a user with MANAGES USERS. Use zero to remove a limit. An admission refusal reports `RATE_LIMITED` with `reason=max_connections` or `reason=statements_per_sec` and `retry_after_ms`.

## If it fails

- **NO_TABLE:** the table is absent or your user lacks a matching right.
- **PERMISSION_DENIED:** `right` names the required grant and `table` gives its scope.
- **AUTH_FAILED:** check the user's password file.

See [Users](https://github.com/chunkdb/chunkdb/blob/main/docs/USERS.md) for server rules and [Connection](CONNECTION.md) for login options.
