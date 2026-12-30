# chunk-cli

[![CI](https://github.com/chunkdb/chunk-cli/actions/workflows/ci.yml/badge.svg)](https://github.com/chunkdb/chunk-cli/actions/workflows/ci.yml)

`chunk-cli` is the command-line client for [chunkdb](https://github.com/chunkdb/chunkdb), a database for grid data. Run a CQL statement from your terminal or open an interactive shell. You need a chunkdb server that supports protocol 3. Installing from source requires Git and Go 1.25.6 or later.

## Install

```sh
git clone https://github.com/chunkdb/chunk-cli.git
cd chunk-cli
go install ./cmd/chunk-cli
```

Add Go's binary directory to your `PATH` if `chunk-cli` is unavailable.

## Quick start

On a fresh server, set `CHUNKDB_URI` and `CHUNKDB_PASSWORD` for an administrator as shown in [Connection](docs/CONNECTION.md).

```sh docs-check-shell
cat > world.cql <<'CQL'
-- migrate: create_world_cli
CREATE TABLE world_cli (kind u8, name text(16) NULL) CHUNK 2 x 2
CQL
chunk-cli --uri "$CHUNKDB_URI" migrate world.cql
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCK 0 0 IN world_cli kind = 1, name = 'grass'"
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCK 1 1 IN world_cli kind = 2, name = 'door'"
chunk-cli --uri "$CHUNKDB_URI" "GET BLOCK 1 1 FROM world_cli"
chunk-cli --uri "$CHUNKDB_URI" "GET AREA 0 0 TO 0 0 FROM world_cli"
```

```output
create_world_cli applied
1
2
kind = 2
name = 'door'
chunk 0 0
  version = 2
  schema_version = 1
  commit_time_ms = <time-ms>
  present = 2 of 4 blocks
```

A block is a grid cell with named values. A chunk groups nearby blocks under one version. This table uses chunks of two by two blocks. `GET BLOCK` uses block coordinates and `GET AREA` uses chunk coordinates. The two writes print the resulting chunk versions, and `<time-ms>` stands for the server's commit timestamp in milliseconds.

## Managed replication groups

List seed addresses in the URI or add them with repeated `--endpoint` flags.

```sh
GROUP_URI='chunks://admin@a.example:4242,b.example:4242/'
chunk-cli --uri "$GROUP_URI" --json group
chunk-cli --uri "$GROUP_URI" --managed shell
chunk-cli --uri 'chunks://admin@a.example/' --endpoint b.example --managed watch world_cli
chunk-cli --uri "$GROUP_URI" group transfer --to b
```

`group` prints the members, their observed roles and the reported leader. `group add`, `remove`, `replace` and `transfer` [change the group](docs/CONNECTION.md#change-a-group). Use `--managed` to connect to the serving leader. The shell and watches reconnect after a leader change. Use `--read-own-writes shell`, or `--position` and `--after-position`, to [read your own writes](docs/CONNECTION.md#read-after-a-write) on any member. See [Connection](docs/CONNECTION.md#managed-replication-groups) for write refusals, uncertain writes and watch resumption, or run the [managed write example](examples/managed-write.sh).

## Repeat a write safely

Give a write its own random ID, and let the CLI repeat it when the reply is lost. The server applies it once.

```sh
chunk-cli --uri "$CHUNKDB_URI" --id "$(uuidgen)" --retry-id 30s "SET BLOCK 1 1 IN world_cli kind = 3"
```

Without `--retry-id` the CLI never repeats a write whose outcome is unknown. See [Request IDs](docs/TRANSACTIONS.md#request-ids) or run the [request ID example](examples/request-id.sh).

## Guides

- [Connection](docs/CONNECTION.md) covers login, TLS and connection errors.
- [Commands](docs/COMMANDS.md) covers options, output, the shell and chunk files.
- [Transactions](docs/TRANSACTIONS.md) covers reads and writes on one connection.
- [Feed](docs/FEED.md) covers watching changes and resuming a durable consumer.
- [Users](docs/USERS.md) covers passwords and table rights.
- [Migrations](docs/MIGRATIONS.md) covers named schema changes.
- [Backup](docs/BACKUP.md) covers copying server data.
- [CQL statement families](https://github.com/chunkdb/chunkdb/blob/main/docs/cql/statement-families.md) shows the server's statement syntax.
