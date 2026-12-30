# Watch changes

A watch streams committed block changes; `watch --catalog` streams [catalog changes](#watch-the-catalog).
A durable slot retains changes until your consumer acknowledges them.
A revision orders commits within a table, and an epoch identifies that table's lifetime.
Set the variables in [Connection](CONNECTION.md) and use unused `world` and `consumer` names.

## Watch changes with a durable slot

1. Create the table, write a block and create a slot.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "CREATE TABLE world (kind u8) CHUNK 2 x 2"
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCK 1 1 IN world kind = 1"
chunk-cli --uri "$CHUNKDB_URI" "CREATE SLOT 'consumer' ON world AREA 0 0 TO 0 0"
```

```output
OK
1
OK
```

2. Start watching and wait for the `start` line before writing in another terminal.

```sh docs-check-watch
chunk-cli --uri "$CHUNKDB_URI" watch world --slot consumer --ack-every 10 --area 0,0,0,0
```

```output
start <epoch>:1
schema <epoch>:2 version 1
change revision 2 time_ms <time-ms> user admin
  block 1 1: {kind = 1} -> {kind = 6}
```

The stream may include periodic `progress <epoch>:<revision>` lines before or after the illustrated change, including while idle.

3. In the other terminal, write the change shown above.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCK 1 1 IN world kind = 6"
```

```output
2
```

After the complete change prints, press Ctrl-C.
The CLI flushes its completed partial acknowledgement batch and sends `UNWATCH`.
`<epoch>` and `<time-ms>` replace generated identities and timestamps in checked output.

4. Inspect the acknowledgement and remove the example slot.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "SHOW SLOTS ON world"
chunk-cli --uri "$CHUNKDB_URI" "DROP SLOT 'consumer' ON world"
```

```output
1)
  table = world
  name = consumer
  epoch = <epoch>
  acked = 2
  revision = 2
  lag_revisions = 0
  retained_bytes = 0
  attached = false
  peer = NULL
  last_ack_ms = NULL
  lost = false
  lost_reason = NULL
  filters:
    area = [0, 0, 0, 0]
    areas:
      1) [0, 0, 0, 0]
    column_ids = NULL
    columns = NULL
    no_before = false
    chunks = false
    channels = NULL
  owner = admin
  partitions:
    1) partition = 0, acked = 2, attached = false, peer = NULL, last_ack_ms = NULL
OK
```

## Watch without a slot

After the durable slot example, start a watch on the same table. Wait for the `start` line before writing in another terminal with the same connection variables.

```sh docs-check-watch
chunk-cli --uri "$CHUNKDB_URI" watch world
```

```output
start <epoch>:2
change revision 3 time_ms <time-ms> user admin
  block 1 1: {kind = 6} -> {kind = 3}
```

In the other terminal, write the change shown above.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "SET BLOCK 1 1 IN world kind = 3"
```

```output
3
```

After the change prints, press Ctrl-C to stop the watch. The [world example script](../examples/world.sh) applies a migration, fills a chunk, and watches an update.

## Options

- `--area` uses inclusive chunk coordinates. Repeat it to watch up to 64 areas with the same axes.
- Three-axis tables use `--area cx0,cy0,cz0,cx1,cy1,cz1`; the third axis remains explicit when zero.
- Without `--slot` or `--after`, watching begins after completed writes.
- `--after <epoch:revision>` resumes from a retained position.
- `--slot` resumes from its saved acknowledgement and acknowledges only completely printed eligible events.
- `--ack-every` requires a slot; its default is 1, counting change, chunks and progress events.
- `--columns a,b` projects block columns in the requested order; chunk metadata remains complete. `--no-before` omits before rows.
- `--channel <name>` selects commits by the channel of their published message. Repeat it to match any of up to 64 names.
- `--chunks` streams committed chunk versions and binary forms, including a nullable form for deletion.
- Chunk-column changes appear in chunk change metadata; binary chunk forms retain the complete chunk-column row.
- `--takeover` requires a slot and replaces its active consumer on the first attach, as soon as that consumer's WATCH has succeeded. Reconnects never take the slot over.
- `--ack-timeout-ms <ms>` requires a slot and a positive mutation acknowledgement deadline.
- `--json` prints one JSON object per line, including before/after rows and event metadata.

Slot names match `[a-z_][a-z0-9_]*` and contain 1–63 bytes.

For `--columns`, the CLI checks the table epoch and schema version again on the same endpoint after WATCH opens. Allow a second connection for this check. If the layout changes during setup, restart the watch. If a historical layout is no longer available for decoding, rebuild from a fresh snapshot.

With a manual slot, save the position through which your copy is complete. A slot start alone can precede a required resync. Without `--after`, reconnects before the first printed change, chunks, progress or resync event leave the resume position to the server. The CLI still stops if another consumer has advanced a held partition since the first start, or if the table epoch or partition count has changed.
If the slot starts ahead of your saved position in the same epoch, the CLI stops before acknowledging later changes. Rebuild your copy before resuming.
Creating and dropping slots requires `ADMIN`.
Watching requires `READ`; watching another user's slot also requires `ADMIN` on `*`.

CREATE SLOT stores AREA, COLUMNS, NO BEFORE, CHUNKS and CHANNEL filters.
Use comma-separated AREA clauses to save up to 64 areas with the same axes.
`OWNER <user>` sets the slot's owner; it defaults to the user running CREATE SLOT, and the user need not exist yet.
Under `--auth none`, CREATE SLOT without OWNER records no owner.
CREATE SLOT IF NOT EXISTS with another OWNER returns `INVALID_ARGUMENT reason=slot_filters`.
Omitted watch filters inherit the slot's saved filters; explicit filters must match or return `INVALID_ARGUMENT reason=slot_filters`.
Changing filters requires a different slot.
`SHOW SLOTS` includes typed filters, stable column IDs, nullable loss reasons and the owner.
Use `SHOW SLOTS ON world PREFIX 'consumer'` to narrow a listing. For standalone CREATE SLOT and DROP SLOT, append `IF EPOCH 'epoch'` immediately after the table name to require that table incarnation.
The `areas` list contains all saved areas in coordinate order and is `NULL` for a whole-table slot. The `area` field holds the bounds when exactly one area is saved and is `NULL` otherwise.
`filters.channels` lists distinct saved channel names in lexical order, or `NULL` when the slot has no channel filter.
`partitions` lists each partition's acknowledgement and attachment details. A slot created without `PARTITIONS` has one entry, numbered 0.
When exactly one watch is attached, `peer` gives its `[address]:port` as shown by `SHOW CONNECTIONS`. Otherwise it is `NULL`.
`last_ack_ms` is the time in milliseconds since the latest accepted ACK among the attached watches. It is `NULL` until an attached watch has acknowledged a position.
The server shows `peer` to the watch's user and to clients allowed to list all connections, and returns `NULL` to other viewers.
The owner is shown to that user, to users who manage users and to everyone on a server started with `--auth none`, and is `NULL` otherwise.
A renamed column displays its current name; a dropped column retains its ID with a null name and loses the filtered slot.

Change and chunks JSON events include `tag` as hex bytes or null and `txn`, the transaction ID of a commit that wrote several tables or null. Changes also include `chunk_changes`. When a write publishes a message, `messages` follows those fields and carries the channel and hex payload.
A commit that wrote several tables adds `txn_tables`, a list of `{table,epoch}` for every table it changed. Each table's own watch sends its part with the same `txn`. Text output prints `txn = 7` and a `txn table` line for each.
If an open slot watch loses its history, the error carries `reason=slot_watch_failed` and `slot_reason` identifies the loss, such as `slot_dropped` after DROP SLOT. Opening an already-lost slot reports the loss in `reason`.
Schema events carry dimensions, block columns and chunk columns. Schema events and catalog table records show `DEFAULT COMMIT_TIME` columns as `"default":"COMMIT_TIME"` in JSON.
Progress advances the completed frontier without a mutation.
Progress is ACK-eligible, but never starts or extends the oldest unacknowledged mutation's deadline.
Schema, resync, catalog and unknown events are not ACK-eligible.
If a statement quota or memory admission limit rejects an ACK during streaming, the CLI reports the refusal on stderr and continues. A later cumulative ACK can cover those events. Until then, expect possible replay.
Unknown push kinds are fully decoded and ignored without consuming an ordinary reply.
Resync includes nullable `parent_epoch` and `fork_revision` for lineage checks.

## Share a slot among consumers

Pick a partition count when you create the slot, then assign disjoint sets of partitions to watches.

```sh
chunk-cli --uri "$CHUNKDB_URI" "CREATE SLOT 'workers' ON world PARTITIONS 4"
chunk-cli --uri "$CHUNKDB_URI" watch world --slot workers --partition 0,1
chunk-cli --uri "$CHUNKDB_URI" watch world --slot workers --partition 2,3
```

Run the two watches in separate terminals. Each watch acknowledges all the partitions it holds after printing eligible events. If you omit `--partition`, the watch holds every partition. A commit that touches several partitions can reach multiple watches at the same revision with different chunks. Use `SHOW SLOTS ON world` to see each partition's acknowledgement, attachment, peer and time since its last ACK. The slot retains history from the lowest acknowledgement, so a partition left behind can cause the entire slot to be lost.

For a manual watch, `--after` applies to every partition you select. When a slot can span several partitions, the CLI checks their saved acknowledgements with SHOW SLOTS on a second connection to the same endpoint. If your copy has a different checkpoint for each partition, resume them separately.

## Join a slot group

For server-assigned partitions, use a slot with at least two partitions. Give each watch a unique member name and an ACK timeout from 1 through 2147483647 milliseconds.

```sh
chunk-cli --uri "$CHUNKDB_URI" watch world --slot workers --member worker_a --ack-timeout-ms 30000
chunk-cli --uri "$CHUNKDB_URI" watch world --slot workers --member worker_b --ack-timeout-ms 30000 --json
```

Use member watches or manual watches on a slot at any one time. `--member` excludes `--partition`, `--after` and `--takeover`. The start event includes the assigned `partitions` and an opaque `generation` that the CLI sends with every ACK. On `rebalance`, the CLI prints the lowest saved position of its previous partitions and rejoins with the same name and timeout. The new start event shows the new assignment. `--no-reconnect` exits at rebalance. Unacknowledged changes may replay.

After a transport loss, the server can reserve the member name until its timeout. Without `--managed`, if you get `SLOT_BUSY reason=member_busy`, wait for the reservation to expire before starting that member again. See [member groups](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/feed/member-groups.md).

## Follow the leader of a group

In a [managed replication group](CONNECTION.md#managed-replication-groups) every member keeps the slot, and the leader delivers it. With `--managed`, a slot watch moves to the next leader by itself after a failover, a transfer of the leadership or a lost connection.

```sh
chunk-cli --uri "$GROUP_URI" --managed watch world --slot consumer
```

```text
start 0123456789abcdef0123456789abcdef:41
change revision 42 time_ms 1767225600000 user admin
  block 0 0: (absent) -> {id = 7}
start 0123456789abcdef0123456789abcdef:42
resumed 0123456789abcdef0123456789abcdef:42 at member b, later changes can come again
```

- The watch goes on after the last ACK that the group has saved. After a `resumed` line, changes that were printed but not acknowledged are printed again. No change is left out. With `--json` the line is `{"type":"resumed","position":{...},"member_id":"b"}`.
- An ACK on its way to the old leader can be lost. The watch does not print its changes again and sends the ACK to the new leader. A slot member prints them again, because its partitions can be others now.
- If the server reports `TIMEOUT` with `reason=ack_timeout`, the consumer was too slow. The watch exits with that error and does not move.
- Once attached, the watch looks for a leader for up to 30 seconds, and a slot member for one ACK timeout longer, because a leader keeps the place of a lost member for that long. Then it exits with the last error. `--no-reconnect` exits at once.
- It never takes the slot over from another consumer. If another consumer moved the slot ahead, or the table is another one now, the watch exits. Rebuild your copy then.

## Replace the watched areas

Start an ordinary table watch with `--area-input` to send WATCH AREA controls on the same connection. Type or pipe one control per line. End of input leaves the watch running.

```sh
chunk-cli --uri "$CHUNKDB_URI" watch world --area 0,0,0,0 --area-input
```

```cql
WATCH AREA 1 0 TO 1 0, AREA 3 0 TO 3 0
```

The reply is `area <epoch>:<revision>` after the old areas' pushes and before changes for the new areas. With `--json` it is `{"type":"area","position":{"epoch":"…","revision":…}}`.
A rejected filter, statement quota or memory admission refusal prints an error to stderr. The old areas stay active and you can submit another replacement. Area replacement keeps any channel filter.
The `area` reply confirms the new filter. Only printed events or progress establish coverage through that position. A disconnect before coverage stops the watch with a rebuild error. Otherwise it resumes with the last confirmed areas.

## Publish a message

SET BLOCK, DELETE BLOCK and SET CHUNK take `PUBLISH 'channel' <message>` before an optional final `TAG`. The message can be text, bytes or a binary parameter. A write with PUBLISH commits even if its data stay the same. A transaction can publish one message at COMMIT.

```sh
chunk-cli --uri "$CHUNKDB_URI" --in message.bin "SET BLOCK 0 0 IN world kind = 1 PUBLISH 'world.updated' \$1"
```

Use `--in 2=message.bin` and `PUBLISH 'world.updated' $2` when a binary SET CHUNK uses `$1` for the chunk form.
The CLI reads at most one byte beyond the message limit and rejects oversized files before sending the statement. The limit is 16384 bytes or the advertised `limits.max_message_bytes` if lower.
The write returns its usual reply. A change or chunks event with a message prints a `message <channel>: x'hex'` line. JSON adds `messages` with `{channel,message}` objects and hex-encoded payloads.
For area watches, the server drops the message if the commit has no data in the watched areas.

## Watch selected message channels

```sh
chunk-cli --uri "$CHUNKDB_URI" watch world --channel world.updated --channel world.deleted
```

Channel names use 1–63 bytes and match `[a-z_][a-z0-9_.]*`.
Matching commits keep their messages and the rows selected by the other watch filters.
Skipped commits can still advance progress.

To retain the filter in a slot, create it with a CHANNEL list, then attach using its name.

```sh
chunk-cli --uri "$CHUNKDB_URI" "CREATE SLOT 'updates' ON world CHANNEL 'world.updated', 'world.deleted'"
chunk-cli --uri "$CHUNKDB_URI" watch world --slot updates
```

The watch inherits the slot's channels when you omit `--channel`. An explicit list must match the saved set, regardless of order or repeats. The same filter applies to every partition of a slot.

## Tag a write

After an administrator enables `write_tags`, append `TAG $n` as the final write clause and pass the tag file with `--in`. The CLI accepts up to 256 bytes and rejects larger tag files before sending the statement. A zero-byte file supplies an empty tag.

```sh
printf 'import-42' > tag.bin
chunk-cli --uri "$CHUNKDB_URI" --in tag.bin 'SET BLOCK 0 0 IN world kind = 3 TAG $1'
```

For a session-wide default, use `--hello-option default_tag=import-42` or `--default-tag-file tag.bin`. An explicit tag overrides the default. Text change and chunks events print tagged commits as `tag = x'...'`. JSON uses a hex string for a tag and null when there is no tag. See [write tags](https://github.com/chunkdb/chunkdb/blob/main/docs/protocol/write-tags.md) and [transaction tags](TRANSACTIONS.md#tag-a-transaction).

## Watch replication

```sh
chunk-cli --uri "$CHUNKDB_URI" watch world --replication --json
```

This watches one table using `REPLICATION` on `*`. Use `--after <epoch:revision>` to resume from a retained position. The stream includes `replication` commits with row or chunk-form data, `schema` changes with checks and ordered steps, and `collect`, `compact` and `progress` events. Rows keep their server parameter encoding. Text prints parameter bytes and chunk forms as hex literals. JSON prints them as hex strings and keeps null values, signed coordinates and exact revisions.
A tagged commit has `tag` in the same form. A commit over several tables has `txn` and `txn_tables`.

On `resync`, the command prints the event and exits with status 1. Start from a new copy of the table. The JSON output is for inspection or processing. `APPLY $1` expects a raw RESP3 replication or progress push.
See the server's [WATCH REPLICATION reference](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/feed/watch-replication.md) for the fields and how to capture around a backup cut.

## Watch the catalog

`watch --catalog` streams changes to tables, users and slots with WATCH CATALOG.
It needs `MONITOR` or `ADMIN` on `*`; users and slot owners appear only with `MANAGES USERS`.

```sh
chunk-cli --uri "$CHUNKDB_URI" watch --catalog
```

```text
start <epoch>:<revision>
catalog revision <revision> time_ms <time-ms> whole = true marker = snapshot
  create table world
  create user admin
  create slot consumer on world
catalog revision <revision> time_ms <time-ms> whole = false marker = delta user admin
  drop slot consumer on world
```

Without `--after`, the first event is a snapshot of the visible catalog. Start your copy from it.
Each later event prints one `action kind name` line per change, with `on <table>` for a slot, and names the user whose statement made it.
`--json` prints each event with the `data` of each change: the DESCRIBE map of a table, the SHOW USERS map of a user, and a slot's filters and owner.
Catalog slot records include the same `filters.channels` as SHOW SLOTS. On the first resume from a position saved before that field was added, the server sends a resync and a fresh snapshot.
`whole` is true when a snapshot contains every table identity. When the server sends a `marker`, it distinguishes `snapshot`, `delta` and `incomplete` in both text and JSON. JSON renders the table record's binary `block_schema` and `chunk_schema` histories as hex strings when present.
An authorized catalog watch can also see user records change when a DROP TABLE removes grants or a RENAME TO moves them.
On `resync`, discard your previous view and rebuild from a complete snapshot. Every automatic reconnect requests a fresh snapshot without AFTER and prints `resync` before the new data.
Use `--after <epoch:revision>` manually only for a catalog initialized from a complete snapshot under the same user and unchanged visibility, including MANAGES USERS. After an incomplete snapshot or a change in permissions, omit `--after` even if you have seen later deltas or progress.
With `catalog_revision` enabled, an exact current position can resume after a restart. Otherwise the server requests a rebuild and sends a fresh snapshot.
See the server's [WATCH CATALOG reference](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/feed/watch-catalog.md) for the event rules.

## Apply replication and catalog pushes

Use a login with REPLICATION and a single receiver address. Each input file contains one complete RESP3 push captured by a replication consumer. The `watch` text and JSON output are display formats.

```sh
chunk-cli --uri "$RECEIVER_URI" --in table-push.resp 'APPLY $1'
```

`APPLY` accepts replication, schema, collect, compact and progress pushes of one table and prints `applied` or `skipped`. Schema, collect and compact pushes need a receiver that reports `replication_apply_maintenance`. The server uses the push epoch to find the follower.

Run `APPLY CATALOG` outside a transaction on an exclusive writer with the `catalog_revision` and `catalog_apply` directory features enabled. Creating followers during replay also requires `feed_slots`. A new receiver or a new source epoch starts with a complete catalog push marked `snapshot` from the source. Start WATCH CATALOG without AFTER to obtain it. If the source sends `incomplete`, request a fresh snapshot. After applying the complete snapshot, send later catalog deltas and progress in stream order.

```sh
chunk-cli --uri "$RECEIVER_URI" --in catalog-snapshot.resp 'APPLY CATALOG $1'
chunk-cli --uri "$RECEIVER_URI" --json 'SHOW APPLIED CATALOG'
```

`APPLY CATALOG` prints the saved `epoch` and `revision`. After a disconnect or apply error, stop forwarding later pushes and query `SHOW APPLIED CATALOG` on the receiver. If it returns a saved position for a complete view and the source user and visibility are unchanged, resume WATCH CATALOG with AFTER using that epoch and revision. In the CLI the equivalent is `watch --catalog --after <epoch:revision>`. Otherwise, or if the source sends resync, obtain a complete snapshot before sending more deltas or progress. An authorized `SHOW STATUS` also includes the saved position under `applied_catalog`.

`APPLY GROUP` applies one commit whole, given the push of each table that its `txn_tables` lists.

```sh
chunk-cli --uri "$RECEIVER_URI" --in world-push.resp --in 2=palette-push.resp 'APPLY GROUP $1 $2'
```

It prints `applied` or `skipped`. The receiver must report `replication_apply_group`, and `replication_apply_tables` for several tables. `reason=group_incomplete` means that the push of a listed table is missing.
See the server's [APPLY reference](https://github.com/chunkdb/chunkdb/blob/main/docs/reference/feed/apply.md) for accepted messages, feature requirements and resume rules.

## If it fails

- **resync:** rebuild state using [Resume a consumer](https://github.com/chunkdb/chunkdb/blob/main/docs/FEED_RESUME.md).
- **SLOT_LOST:** rebuild consumer state and replace the slot.
- **Connection lost:** the CLI makes up to five consecutive [reconnection attempts](CONNECTION.md#watch-reconnection). Use `--no-reconnect` to stop on the first loss.
- **Blocked output:** cancellation sends `UNWATCH`, but exit waits for the output write to return.

A crash can repeat printed changes whose acknowledgements are not durable yet.
Changes finishing output after cancellation starts are not acknowledged.
Stdout does not confirm downstream storage.
For exactly-once processing, use a client that stores data and position together before acknowledging.

See [Change feed](https://github.com/chunkdb/chunkdb/blob/main/docs/CHANGE_FEED.md) for recovery rules.
