# Apply named schema changes

A migration is a named unit of one or more schema or rights changes that the server applies once.
Set the variables in [Connection](CONNECTION.md) and use an unused `inventory` table name.

1. Give each unit a name. Separate statements in a multi-step unit with semicolons.

```sh docs-check-shell
cat > migrations.cql <<'CQL'
-- migrate: create_inventory
CREATE TABLE inventory (id u16, name text(32) NULL) CHUNK 2 x 2
-- migrate: add_stock
ALTER TABLE inventory ADD COLUMN stock u16 DEFAULT 0;
ALTER TABLE inventory ADD COLUMN warehouse text(16) NULL
CQL
chunk-cli --uri "$CHUNKDB_URI" migrate migrations.cql
```

```output
create_inventory applied
add_stock applied
```

2. Run the same file again.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" migrate migrations.cql
```

```output
create_inventory skipped
add_stock skipped
```

3. Inspect the history.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" migrations
```

```output
1)
  name = create_inventory
  applied_ms = <time-ms>
  user = admin
  statement = CREATE TABLE inventory (id u16, name text(32) NULL) CHUNK 2 x 2
  outcome = applied
  steps = [CREATE TABLE inventory (id u16, name text(32) NULL) CHUNK 2 x 2]
2)
  name = add_stock
  applied_ms = <time-ms>
  user = admin
  statement = ALTER TABLE inventory ADD COLUMN stock u16 DEFAULT 0; ALTER TABLE inventory ADD COLUMN warehouse text(16) NULL
  outcome = applied
  steps = [ALTER TABLE inventory ADD COLUMN stock u16 DEFAULT 0, ALTER TABLE inventory ADD COLUMN warehouse text(16) NULL]
```

`<time-ms>` replaces generated timestamps in checked output.
Run migrations before application statements, including when applications start concurrently.
Keep applied names and statement text unchanged.
Add a new named unit for later changes.

## File rules

- Names match `[a-z_][a-z0-9_]*` and contain 1–63 bytes.
- Blank lines and full-line `--` comments are ignored.
- Multiline statements join trimmed lines with one space; quoted values stay on one line.
- Interior spacing and case form part of the migration identity.
- Each unit takes up to 64 steps. Put `;` between steps and end the last step without it. Parameters outside quotes are refused.

Supported steps are CREATE/ALTER/DROP TABLE, GRANT/REVOKE and CREATE/DROP SLOT.
All steps in a multi-step unit have one table or grant target. CREATE TABLE can only be the first step, and DROP TABLE needs its own unit.
Each step requires its statement's rights even when skipped.
`migrations` lists one record per unit within your rights, including the full statement text, the recorded outcome `applied` and the ordered steps. `user` is `NULL` without `MANAGES USERS` when authentication is enabled.
If the server cannot parse an older recorded statement, `steps` is null and only `ADMIN` on `*` can see the record. Create partitioned slots separately with CREATE SLOT.
`steps` is `NULL` if the server cannot parse the recorded statement.

## If it fails

- **MIGRATION_MISMATCH:** an applied name has different text; restore the original step and add a new name.
- **File error:** fix the reported line before connecting.
- **Server error:** fix the failing unit. A validation failure leaves everything in that unit unapplied. Earlier committed units remain applied.

The command stops at the first error and prints the migration name and server code.
`MIGRATION_MISMATCH` exits 1; other errors use the [class exit codes](COMMANDS.md#errors).
`--json` prints `{name,status}` per unit or a history array for `migrations`.

Raw `MIGRATE 'name' <statement>[; <statement> ...]` also works.
Lowercase `migrate <file>` selects the file command.
See [Migration statements](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/migrations/migrate.md) for syntax and limits.
