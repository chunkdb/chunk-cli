# Statement and reply coverage

This audit covers chunkdb `fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228` from `origin/main`. The [CQL parser][parser] defines accepted grammar. The [CQL reference][reference] documents semantic restrictions, and the [wire reference][wire] and server reply writers define the response shapes. CLI links point to the entry point or decoder.

**Statement** means `chunk-cli [options] "<CQL>"` or a line in `chunk-cli shell`. [The statement executor][exec] sends the original CQL. Use the stream and transaction commands where the server keeps state on a connection. Coordinates below take two or three axes as required by the table. Options through the generic command retain server syntax and ordering rules.

The baseline predates EXPLAIN, area writes, COPY, MOVE, SET CHUNKS, request IDs, commits over several tables, APPLY GROUP over several tables, ALLOW SPLIT, the present replication groups and AFTER. Their rows describe servers that report the named HELLO feature.

Use a single endpoint for all `IF VERSION` guards and connection IDs. See [address selection](CONNECTION.md#several-addresses-for-one-table).

## Statements

| Server statement and options | CLI helper |
| --- | --- |
| `GET BLOCK point FROM table`, `COLUMNS`, `WITH VERSION`, `WITH SCHEMA` in either order | Statement → [block][block] and [metadata][metadata] |
| `GET BLOCKS (point), ... FROM table`, `COLUMNS`, `WITH VERSION`, `WITH SCHEMA` | Statement → [point list][points] |
| `GET BLOCKS FROM table WHERE condition`, `COLUMNS`, `LIMIT`, `AFTER 'cursor'`, `ALLOW SCAN` | Statement, `--in` for WHERE parameters → [lookup page][lookup] |
| `GET AREA first TO last FROM table` or `GET AREA AROUND center RADIUS r [WITHIN first TO last] FROM table`, `COLUMNS`, `WHERE`, `WITH SCHEMA`, `LIMIT`, `AFTER chunk_coord`, `SCALE factor USING MAX/MIN/MODE/FIRST/ANY` | Statement, `--blocks` for individual rows/samples → [area output][area] |
| `GET BLOCKS first TO last FROM table`, the same trailing options as GET AREA plus `ALLOW SCAN` with WHERE | Statement → [area output][area]. Endpoints are block coordinates and the cursor is a chunk coordinate. `--hello-option block_value_lookup=true` opts into indexed admission for larger rectangular filters. |
| `GET CHUNK chunk_coord FROM table [COLUMNS ...]` | Statement. `--blocks` prints rows and `--out file` saves the form → [chunk output][chunk] and [export][exec] |
| `SET BLOCK point IN table assignments` with literals, `$n` or expressions<br>`IF VERSION n`, `IF VERSION $n` or `IF condition`<br>`RETURNING [OLD/NEW] *` or column list<br>`PUBLISH 'channel' text/hex/$n`<br>`TAG $n` | Statement, `--in` or `--in-null` for parameters → [executor][exec] and [RETURNING][returning] |
| `DELETE BLOCK point FROM table`, same IF/PUBLISH/TAG clauses<br>`RETURNING [OLD] *` or column list | Statement → [executor][exec] and [RETURNING][returning] |
| `SET CHUNK chunk_coord IN table [COLUMNS ...] $n`, `IF ABSENT` or `IF VERSION n`, `PUBLISH`, `TAG $n` | Statement with numbered `--in` → [checked form import][import] |
| `SET CHUNK ... META assignments` or `SET CHUNK ... BLOCKS (SET point assignments), (DELETE point), ...`<br>same IF/PUBLISH/TAG clauses | Statement → [executor][exec] |
| `AGGREGATE CHUNK`, `AREA ... TO ...`, `AREA AROUND ... RADIUS ... [WITHIN ... TO ...]` or `BLOCKS ... TO ...`, `FROM table` and `COUNT(*)`, `SUM/MIN/MAX/AVG(column)` list<br>`WHERE` and `BY CHUNK` | Statement → [aggregate output][aggregate] |
| `SCAN CHUNKS FROM table`, `AREA ... TO ...` or `AREA AROUND ... RADIUS ... [WITHIN ... TO ...]` immediately after the table, or `BLOCKS ... TO ...` in the option list<br>`LIMIT`, `AFTER chunk_coord`, `SINCE revision`, `WITH DATA`, `COLUMNS name,...` or `COLUMNS (name,...)`, `WHERE` | Statement → [scan page][scan] and [forms/tombstones][scan-data]. COLUMNS requires WITH DATA, as does SINCE combined with WHERE or BLOCKS. |
| `EXPLAIN` before GET AREA, GET BLOCKS with TO or WHERE, SCAN CHUNKS or AGGREGATE | Statement on a server with `explain`, `--in` for WHERE parameters → [read plan][read-plan] |
| `COMPACT TOMBSTONES table BEFORE revision`<br>`SHOW TABLE STATS table` | Statement → [statement reply dispatch][dispatch] |
| `CREATE TABLE [IF NOT EXISTS] table (definitions)`<br>2D/3D `CHUNK` and `LARGE` geometry, `CHUNK COLUMNS`, inline and table `CHECK [name] (condition)`, `WITH` options | Statement → [executor][exec]. Types are `uN`, `iN`, `bool`, `f32`, `f64`, `bits(N)`, `text(N)` and `bytes(N)`. Definition options are `NULL`, `REQUIRED` and `DEFAULT literal/COMMIT_TIME` as allowed by the column domain. |
| `ALTER TABLE table ADD [CHUNK] COLUMN [IF NOT EXISTS] definition`<br>`DROP [CHUNK] COLUMN [IF EXISTS] column`<br>`RENAME [CHUNK] COLUMN old TO new`<br>`ADD CHECK [name] (condition)`<br>`DROP CHECK [IF EXISTS] name` | Statement → [executor][exec] |
| `ALTER TABLE table ALTER COLUMN col TYPE type [USING CLAMP/DEFAULT/TRUNCATE]`<br>`ALTER COLUMN col SET DEFAULT literal/COMMIT_TIME`, `DROP DEFAULT`, `SET/DROP NULL`, `SET/DROP REQUIRED`<br>`SET option = value`<br>`RENAME TO table` | Statement → [executor][exec] |
| `CREATE TABLE ... WITH` and `ALTER TABLE ... SET` options | Statement → [executor][exec]. Options are `durability_mode`, `checkpoint_updates`, `checkpoint_wal_bytes`, `wal_group_commit_updates`, `checkpoint_compression`, `var_max_chunk_bytes`, `feed_buffer_bytes`, `slot_max_bytes`, `expire_column` and `max_disk_bytes`. `follower = 'epoch'` applies to standalone CREATE TABLE. |
| `CREATE INDEX [IF NOT EXISTS] name ON table (column [PREFIX n])`<br>`DROP INDEX [IF EXISTS] name ON table` | Statement → [executor][exec]. Inspect the definitions with DESCRIBE. |
| `DROP TABLE [IF EXISTS] table`<br>`SWAP TABLES first, second`<br>`ENABLE FEATURE name` (bare word or quoted) | Statement → [executor][exec] |
| `SHOW TABLES`<br>`DESCRIBE table`<br>`SHOW STATUS` | Statement → [table list/status][dispatch] and [schema output][schema] |
| `RECOVER TABLE table`<br>`CHECK TABLE table [CHUNK point / AREA first TO last / AREA AROUND center RADIUS r [WITHIN first TO last]]`<br>`PROMOTE TABLE table` | Raw Exec only: operator statements run as quoted CQL. See [Backup](BACKUP.md#check-for-damaged-chunks) and [Connection](CONNECTION.md#promote-a-follower) → [reply dispatch][dispatch] |
| `MIGRATE 'name' statement [; statement ...]` and `SHOW MIGRATIONS` | Statement, [`migrate file`][migrations] or [`migrations`][migrations-list]. Steps are CREATE/ALTER/DROP TABLE, CREATE/DROP SLOT, GRANT and REVOKE, subject to the server’s migration restrictions. |
| `SET AREA first TO last`, `SET AREA AROUND center RADIUS r [WITHIN first TO last]` or `SET BLOCKS first TO last`, `IN table column = expression [, ...]`<br>`DELETE` over the same selections `FROM table`<br>`WHERE`, `RETURNING [OLD/NEW]`, `TAG $n` | Statement on a server with `area_writes` → [counts and versions][area-write] and [typed rows][returning] |
| `COPY` over the same selections `FROM source INTO target AT point`<br>`MOVE` over the same selections `IN table AT point`<br>`CLEAR ABSENT`, `WHERE`, `RETURNING [OLD/NEW]`, `TAG $n` | Statement on a server with `area_copy` → [counts and versions][area-write] and [typed rows][returning] of the target table |
| `SET CHUNKS IN table (cx cy [cz] $n [IF VERSION v / IF ABSENT]), ... [TAG $n]` | Statement on a server with `area_writes`, with one `--in n=file` for each form → [checked chunk imports][import] and [counts and versions][area-write] |
| `ID $n` as the last clause of SET BLOCK, DELETE BLOCK, SET CHUNK and BEGIN<br>`SHOW COMMIT $1` | `--id id`, or the clause with `--in`, on a server with `request_ids` → [ID clause][request-id]. [`--retry-id`][repeat] repeats after an unknown outcome. |
| `AFTER POSITION 'position' [WITHIN ms] statement`<br>`AFTER LATEST [WITHIN ms] statement` | `--after-position position` or `--after-latest`, with `--within duration`, before a read or BEGIN, or the clause in the statement, on a server with `read_positions` → [AFTER clause][after]. [`--read-own-writes`](CONNECTION.md#read-after-a-write) keeps the position of a shell. |
| `BEGIN`, `BEGIN READ ONLY`, `BEGIN [TAG $n] [ID $n]`<br>`COMMIT`<br>`ROLLBACK` | [Shell on one connection][txn]. `--in file BEGIN TAG $1` or `--id id BEGIN` in the shell. [`transaction file`][txn-file] runs a unit with ordinary or READ ONLY BEGIN, or with `--id`. |
| `CREATE SLOT [IF NOT EXISTS] 'name' ON table [IF EPOCH 'epoch']`<br>`OWNER`, `PARTITIONS`, `AREA bounds [, AREA bounds ...]`, `COLUMNS` (bare/parenthesized), `CHANNEL 'name' [, ...]`, `NO BEFORE`, `CHUNKS` | Statement → [executor][exec]. See [Feed](FEED.md) |
| `DROP SLOT [IF EXISTS] 'name' ON table [IF EPOCH 'epoch']`<br>`SHOW SLOTS [ON table] [PREFIX 'name']` | Statement → [slot listing][slots] |
| `WATCH table` with `AFTER epoch revision`, `AREA bounds [, AREA bounds ...]`, `COLUMNS` (bare/parenthesized), `CHANNEL`, `NO BEFORE`, `CHUNKS` | [`watch table`][watch] with `--after epoch:revision`, repeatable `--area` and `--channel`, `--columns`, `--no-before`, `--chunks` |
| `WATCH table SLOT 'name'`, `PARTITION p[, ...]`, `TAKEOVER`, `ACK TIMEOUT ms`, matching explicit filters or inherited filters | [`watch table --slot`][watch] with `--partition`, `--takeover`, `--ack-timeout-ms` and filter flags |
| `WATCH table SLOT 'name' MEMBER 'name' ACK TIMEOUT ms`, matching explicit filters or inherited filters | [`watch table --slot ... --member ... --ack-timeout-ms ...`][watch] |
| `WATCH AREA bounds [, AREA bounds ...]` | [`watch table --area-input`][watch-area] reads replacements from stdin of an ordinary watch |
| `ACK revision [GENERATION 'generation']`<br>`UNWATCH` | [`watch --slot`][consume] acknowledges printed eligible events, with generation for members. Ctrl-C sends UNWATCH on that stream and drains it through OK. |
| `WATCH CATALOG [AFTER epoch revision]`<br>`WATCH table REPLICATION [AFTER epoch revision]` | [`watch --catalog` / `watch table --replication`][watch], with `--after` |
| `SHOW REPLICATION GROUP` | Statement → [managed group status][group]. `group` adds roles observed across seeds. |
| `ALTER REPLICATION GROUP ADD MEMBER 'id' [AT CONFIGURATION n]`<br>`ALTER REPLICATION GROUP REMOVE MEMBER 'id' [AT CONFIGURATION n]`<br>`ALTER REPLICATION GROUP REPLACE MEMBER 'id' [WITH 'successor'] [AT CONFIGURATION n]`<br>`ALTER REPLICATION GROUP TRANSFER LEADERSHIP [TO 'id']` | [`group add`, `remove`, `replace` and `transfer`][group-command], or the statement with [`--managed`](CONNECTION.md#managed-replication-groups) → [executor][exec]. A transfer without a name is not repeated on another leader. |
| `APPLY $1`<br>`APPLY CATALOG $1`<br>`SHOW APPLIED CATALOG` | Statement at one endpoint, with `--in push.resp` for APPLY → [reply dispatch][dispatch]. See [Feed](FEED.md). |
| `APPLY GROUP $1 [$2 ...]` | Statement at one endpoint with a push file for each parameter, on a server with `replication_apply_group`, and `replication_apply_tables` for pushes of several epochs → [reply dispatch][dispatch]. The baseline [refuses it][apply-unavailable]. See [Feed](FEED.md). |
| `CREATE USER [IF NOT EXISTS] name VERIFIER literal/$n [MANAGES USERS] [REQUIRE CHANNEL BINDING]`<br>`ALTER USER name VERIFIER literal/$n`, `ADD VERIFIER literal/$n`, `DROP OLD VERIFIER`, `[NO] MANAGES USERS`, `[NO] REQUIRE CHANNEL BINDING`, `LIMIT max_connections=n, statements_per_sec=n` (either or both)<br>`DROP USER [IF EXISTS] name` | Statement. [`PASSWORD` / `ADD PASSWORD`][password] sends the corresponding verifier |
| `GRANT rights ON scope TO user`<br>`REVOKE rights ON scope FROM user`<br>`SHOW USERS` | Statement → [executor][exec]. READ/WRITE/ADMIN support table, prefix followed by `*`, or `*`. MONITOR/BACKUP/REPLICATION use `ON *`. |
| `PING`<br>`SHOW METRICS`<br>`SHOW CONNECTIONS`<br>`CANCEL id`<br>`KILL CONNECTION id` | Statement → [reply dispatch][dispatch]. IDs are positional unsigned connection IDs. |
| `FLUSH WAL`<br>`RELOAD TLS`<br>`BACKUP TO 'path' [SKIP DAMAGED]`<br>`RESTORE TABLE table FROM 'backup' [AS name] [ALLOW SPLIT]` | Raw Exec only: operator actions use quoted CQL at one endpoint. See [Backup](BACKUP.md) and [Connection](CONNECTION.md) → [reply dispatch][dispatch] |
| `BACKUP STREAM` | [`backup --stream file`][backup] or `--out file BACKUP STREAM` as a statement |
| `HELLO 3 [USER name $1] [WITH option = value, ...]`<br>`AUTH $1` | [Connection setup][login] carries SCRAM, TLS channel binding and `--hello-option` for `client_name`, `statement_timeout_ms`, `block_value_lookup`, `positions`, `default_tag` and future options. `--default-tag-file` sends binary tags. `hello` displays the [accepted greeting][hello-output]. |

## Replies

The server writes replies through [Protocol][protocol-source], [command handlers][command-source] and [RETURNING][returning-source]. The push writers include [table feeds][feed-source], [catalog feeds][catalog-source] and [slot members][slot-source].

The [RESP reader][resp] decodes simple strings, errors, signed integers, big numbers, doubles (including non-finite values), booleans, nulls, bulk bytes, arrays, maps and pushes. The [common formatter][output] renders values in text and JSON. JSON keeps exact integers by writing values beyond the safe integer range as decimal strings. Unknown metadata fields are tolerated and unknown HELLO feature names remain visible in `hello`.

| Server reply shape | CLI decoder or renderer |
| --- | --- |
| Attribute `\|n` before a reply with `position` and `position_index`, sent with the HELLO option `positions` | [Attribute reader][attribute]. `--position` prints it with the reply. Other names are ignored. |
| `+SCRAM server-first`<br>successful HELLO/AUTH map with `protocol`, `server_version`, `max_line_bytes`, `max_parameters`, `max_area_chunks`, `max_response_bytes`, `max_scan_limit`, nullable `server_signature`, `connection_id`, `features`, `options`, `not_applied`, `idle_timeout_ms`, `limits`, `replication` | [Login][login] consumes the challenge and verifies the server signature. [HELLO reader][hello-reader] and [extensions][hello-extensions] check negotiated metadata. [`hello`][hello-output] prints the accepted map. |
| HELLO nested maps include applied `options`, `not_applied` names with `{reason}`, `replication {role,read_only,group?}`, and `limits {max_area_chunks,max_area_response_bytes,txn_max_written_chunks,txn_max_read_chunks,max_watches,max_returning_rows,max_expression_nodes,max_message_bytes,request_id_window_ms,request_id_max_bytes}` | [HELLO extensions][hello-extensions] and [output][hello-output]. |
| HELLO group state, `writes_fenced`, `group_id`, `member_id`, `identity`, `genesis` and `configuration_index`, `term`, `role`, `leader_id` and `leader_endpoint`. SHOW REPLICATION GROUP also includes `voters`, optional `incoming_voters` and `learners`, the optional unsigned 64-bit pairs `commit_term`, `commit_index` and `last_term`, `last_index`, `applied_index`, `voted_for`, `durable_index`, `applied_durable_index`, `progress`, `joining`, `failures_tolerated`, `pending_changes`, `entry_version`, `known_features`, `log_entry_version`, `log_features`, `copy` and `peer_secret_digests`. A server without a group reports `member_id`, `endpoint`, `reason` and `detail`. Unknown states, roles and fields print as they are. Member entries have `member_id`, `identity`, `endpoint` and optional `replaces`. `progress` entries have `member_id`, `identity`, `connected`, `matched_index`, `applied_index` and `needs_snapshot`. | [Group decoder][group] and [formatter][output]. |
| TRANSFER LEADERSHIP `{leader_id,leader_endpoint,term}` | [Group decoder][group] and [group command][group-command]. |
| `+OK`, `+PONG`, `+applied`, `+skipped` | [Common validators][admin] and [formatter][output]. BEGIN/ROLLBACK use [the shell transaction][txn], and UNWATCH drains to OK. |
| Committed revision for writes without RETURNING<br>retained deletion floor for COMPACT<br>null for staged writes<br>nullable revision for COMMIT | [Statement dispatch][dispatch] and [shell transaction][txn]. |
| COMMIT `{txn,versions}` after writes in several tables or BEGIN ID, with nullable revisions by table name<br>SHOW COMMIT null or the same map with `durability` | [Commit decoder][commit-reply] and [formatter][output]. |
| Area write, COPY, MOVE and SET CHUNKS `{chunks,blocks,versions}` with `[cx,cy(,cz),version]` entries, null versions in a transaction, and `rows` with RETURNING | [Area write decoder][area-write] and [RETURNING renderer][returning]. |
| GET BLOCK row or null<br>`[version,row_or_null]`, `[schema_version,row_or_null]` or `[version,schema_version,row_or_null]` with metadata | [Typed block output][block] and [metadata][metadata]. Versions can be null even with values. |
| GET BLOCKS point-list entries in request order, including duplicates and nulls<br>WITH VERSION wraps each entry, WITH SCHEMA wraps the whole list | [Point-list output][points]. |
| GET BLOCKS by value `{rows,more,after}`, with `[x,y(,z),values...]` rows and a nullable opaque bulk cursor | [Value lookup output][lookup]. |
| GET CHUNK null or bulk CKCF. Full, 2D/3D, projected, transaction-private, retained empty/tombstone form, chunk-column section and unknown sections | [Checked CKCF decoder][form] → [chunk output][chunk]. Includes producing version/time, schema version, presence, typed metadata/rows and explicit third world axis where active. |
| GET AREA / rectangular GET BLOCKS list of `[cx,cy(,cz),form]`, or `{chunks,more,after}` with chunk-coordinate cursor<br>WITH SCHEMA wraps either as `[schema_version,entries_or_page]` | [Typed area output][area], [page][page] and [metadata][metadata]. Empty pages may have continuations. |
| Partial forms in WHERE or BLOCKS reads, and SCALE forms with reduction, sample dimensions and sample-coordinate origin | [Area output][area] and [CKCF decoder][form]. Clipping/filtering changes presence. The projection and private flags are independent. Section 7 encodes downsampling. |
| EXPLAIN `{statement,table,access,index,residual,reason,detail,allow_scan,refused}`, with a nullable index of `{name,column,prefix,ranges}` | [Plan validator][read-plan] and [plan output][read-plan-output]. |
| AGGREGATE map keyed by function or BY CHUNK `[cx,cy(,cz),results...]` rows<br>count, exact sums, doubles and nullable reductions | [Aggregate validator][aggregate] and [formatter][output]. |
| SCAN CHUNKS `{chunks,more,epoch,position,retained_deletion_floor}`, plus `after` with WHERE/BLOCKS<br>rows `[cx,cy(,cz),version]` or with data appended (CKCF or null tombstone) | [Scan validator][scan] and [data renderer][scan-data]. `position` and filtered cursors are nullable. |
| SET/DELETE BLOCK RETURNING `{applied,version,rows}` with `[x,y(,z),values...]`<br>empty rows on refusal, nullable version on never-written/transaction-private state<br>null rows when an ID answers an earlier commit | [RETURNING renderer][returning]. CLI JSON puts selected columns in each row's `values` object beside the coordinates. |
| DESCRIBE `{table,version,columns,chunk,large,options,epoch,revision,dims,chunk_columns}`<br>optional `checks`, `indexes`, `fenced`<br>stable column IDs and typed defaults including COMMIT_TIME | [Schema output][schema] and [schema metadata reader][schema-reader]. |
| Index definitions `{name,column,prefix,state}`<br>building records add `chunks_done` and `chunks_total`. The prefix may be null. | [Index decoder][index-reader] and [index output][index-output]. |
| SHOW TABLES bulk-name array<br>SHOW USERS maps with `name`, `manages_users`, `requires_channel_binding`, `verifiers`, `grants`, `server_rights`<br>SHOW METRICS bulk Prometheus text | [Administrative validators][admin] and [formatter][output]. |
| SHOW CONNECTIONS maps with `id`, `user`, `peer`, `state`, `statement`, nullable `progress` (file and byte counters, with `chunks_done` and `chunks_total` for an index build)<br>CANCEL and KILL Boolean maps with optional `reason=self_kill` | [Administrative validators][admin] and [formatter][output]. |
| SHOW TABLE STATS map with epoch/frontier, geometry, present block/population/tombstone counts, floors, load/cache/history/transaction counts, files and byte counts by class, slot/watch/feed counts and nullable WAL archive occupancy/state | [Stats decoder][stats] and [formatter][output]. |
| SHOW STATUS version, uptime, read-only, directory and table feature maps, activation status, fences, table roles, epochs, `applied_catalog` and optional archive detail with `last_txn` | [Status validator][status] and [formatter][output]. |
| SHOW MIGRATIONS records `{name,applied_ms,user,statement,outcome,steps}`, nullable user and steps | [Migration list][migrations-list] and [administrative validators][admin]. |
| CHECK TABLE `{chunks,damaged}` with `{chunk,file,code,detail}` records<br>BACKUP TO `{tables,files,bytes,cuts}` with `{table,epoch,revision}` cuts and, with SKIP DAMAGED, damage records that also name the table. On a replication group member also `replication {group_id,member_id,term,index}` | [Administrative validators][admin] and [formatter][output]. |
| BACKUP STREAM `+BACKUP STREAM` then bounded nonempty bulk payloads plus an empty bulk terminator | [Stream writer][backup] validates archive headers, checksums, trailer and terminator before publishing the local file. Prints file and summary. |
| RESTORE TABLE `{table,epoch,parent_epoch,fork_revision,files,bytes}`, with `split_transactions` when ALLOW SPLIT let a part through<br>PROMOTE TABLE `{table,epoch,parent_epoch,fork_revision}` | [Administrative validators][admin] and [formatter][output]. |
| SHOW SLOTS array of `{table,name,epoch,acked,revision,lag_revisions,retained_bytes,attached,peer,last_ack_ms,lost,lost_reason,filters,owner,partitions}`<br>`filters` has `area,areas,column_ids,columns,no_before,chunks,channels`<br>each partition has `partition,acked,attached,peer,last_ack_ms` | [Slots decoder][slots] and [formatter][output]. |
| WATCH/REPLICATION/CATALOG start and WATCH AREA receipt `{epoch,revision}`<br>slot member start adds `generation` and `partitions`<br>ACK succeeds without a reply<br>UNWATCH returns OK after queued pushes | [Watch start][start-watch], [position reader][position], [stream controls][consume] and [member assignment][member]. |
| `[schema,{epoch,revision,schema_version,dims,columns,chunk_columns}]` | [Schema push normalizer][watch-schema] and [event renderer][watch-event]. |
| `[change,epoch,revision,commit_time_ms,user,schema_version,blocks,tag,txn,chunk_changes,(messages),(txn_tables)]`<br>rows `[x,y(,z),before,after]` and chunk-column changes `[cx,cy(,cz),before,after]`<br>overflow world axes are `[chunk,offset]` pairs | [Event renderer][watch-event] and [row, metadata and message decoders][watch-events]. |
| `[chunks,epoch,revision,commit_time_ms,user,schema_version,chunks,tag,txn,(messages),(txn_tables)]`<br>items `[cx,cy(,cz),version,form_or_null]`<br>tag is bulk/null, messages are bulk channel/payload pairs, txn_tables are table/epoch pairs | [Chunk push output][chunk-push] prints producing version and the bytes in hex, preserving null deletions. |
| `[progress,epoch,revision]`<br>`[resync,epoch,revision,parent_epoch,fork_revision]` (catalog lineage is null)<br>`[rebalance,epoch,revision]` for a slot member<br>`INVALID_ARGUMENT reason=not_leader` ends a slot watch, which goes on at the next leader with a `resumed` line | [Event renderer][watch-event], [catalog stream][catalog] and [slot rebalance][rebalance]. |
| `[catalog,epoch,revision,commit_time_ms,user,events,txn,whole,marker]` with `snapshot/delta/incomplete` marker<br>entries `{kind,action,name,table,data}` carry table/user/slot records or null on drop | [Catalog decoder][catalog], [inventory marker][inventory], [resume position][catalog-resume] and [record validator][catalog-record]. JSON includes [typed schema data and hex histories][schema-json]. |
| Replication `[replication,epoch,revision,commit_time_ms,user,schema_version,chunks,tag,txn,txn_tables]` with nullable tag, transaction ID and table/epoch pairs<br>chunk entries carry coordinates, version, kind and form/null or `[blocks,chunk_row]`<br>row values are raw parameters | [Replication output][replication] renders parameter and form bytes in hex. |
| Replication `schema` extends its map with `checks`, `step` and binary `block_schema` and `chunk_schema`<br>`[collect,epoch,revision,chunks]` includes producing version/time<br>`[compact,epoch,revision,before]` | [Replication schema decoder][replication-schema] and [replication output][replication]. |
| APPLY CATALOG `{epoch,revision}`<br>SHOW APPLIED CATALOG and SHOW STATUS `applied_catalog` use the same map or null | [Reply dispatch][dispatch], [position validator][position] and [status validator][status]. |

### Errors

Errors use `-ERR CODE key=value ... message` with percent-escaped values. The [wire reader][error-reader] decodes keys and the [CLI formatter][error-output] preserves unknown keys, emits JSON under `--json` and uses the [code-based exit classification][error-classes]. See the [server error writer][server-error] and [terminal reply table][terminal] for reason-specific connection closure. `reason` is emitted on every current server error. Other fields depend on the cause.

| Code or family | Additional wire keys and handling |
| --- | --- |
| PROTOCOL, AUTH_REQUIRED, AUTH_FAILED, RATE_LIMITED | `login_reason` on final login refusal, `retry_after_ms` for auth bans and per-user admission. Check [terminal reasons][terminal-reader]. |
| PERMISSION_DENIED | `right` and `table`, including an empty scope. |
| VERSION_MISMATCH, CONDITION_FAILED, SCHEMA_MISMATCH | `current` is common to these errors. SET CHUNKS adds `chunk`. Schema errors also carry `actual` and `table`. Exit 2. |
| CONFLICT | `reason` identifies the conflict of a transaction, or of a single COPY or MOVE. Exit 3. |
| CHECK_FAILED | `check` names the failed constraint. |
| INVALID_ARGUMENT | `option` or `feature` for the corresponding failures and `columns` on a missing lookup index. `id_reused`, `id_transcript`, `group_*` and `split_transactions` arrive in `reason`. |
| OUT_OF_RANGE | `bound` and `limit` for RETURNING<br>`chunk`, `required` (when known), `limit` on an oversized area entry. |
| RESYNC_REQUIRED | `floor`, `epoch` and, when known, `current` for lost scan history. |
| BUSY, DISK_FULL | `table` when scoped, `available` or `used` and `limit` for configured disk admission. Exit 4. |
| OUTCOME_UNKNOWN | `stage`, sometimes `table`. Exit 5. |
| CANCELLED, TIMEOUT | `applied=false` when refused by statement control before its decision. A slot ACK timeout uses `reason=ack_timeout`. `position_timeout` adds `applied_index`. |
| SLOT_BUSY, SLOT_LOST, KILLED | Slot loss on an open watch can add `slot_reason`. Terminal slot failures can also carry `stage` under OUTCOME_UNKNOWN. |
| SYNTAX, UNKNOWN_COMMAND, NO_TABLE, TABLE_EXISTS, MIGRATION_MISMATCH, INTERNAL | `reason` and diagnostic text. Terminal watch failures can add slot detail. |
| Future codes and keys | Printed by the same reader and formatter. Unrecognized codes use exit 1. |

## Example

Use an unused table name and the connection settings from [Connection](CONNECTION.md).
A column named `x` appears inside `values` so the block coordinate keeps its own `x` field.

```sh docs-check-shell
chunk-cli --uri "$CHUNKDB_URI" "CREATE TABLE audit_example (x u8) CHUNK 1 x 1"
chunk-cli --uri "$CHUNKDB_URI" --json "SET BLOCK 2 3 IN audit_example x = 9 RETURNING x"
```

```output
OK
{"applied":true,"version":1,"rows":[{"x":2,"y":3,"values":{"x":9}}]}
```

[parser]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/src/cql.cpp#L1251
[reference]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/docs/cql/statement-families.md
[wire]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/docs/PROTOCOL.md
[protocol-source]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/src/protocol.cpp#L40
[command-source]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/src/engine_cql.cpp
[returning-source]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/src/returning.cpp#L144
[feed-source]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/src/feed_protocol.cpp
[catalog-source]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/src/catalog_feed.cpp#L39
[slot-source]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/src/slot_watch.cpp#L765
[apply-unavailable]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/src/engine_cql.cpp#L2250
[server-error]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/src/protocol.cpp#L48
[terminal]: https://github.com/chunkdb/chunkdb/blob/fdd41264a10fd3e9084c2c3a6d0d3efc9ac86228/docs/protocol/connection-closing-replies.md
[exec]: ../internal/statement/execute.go#L26
[block]: ../internal/read/chunk.go#L16
[metadata]: ../internal/read/read_metadata.go#L15
[points]: ../internal/read/block_points.go#L45
[lookup]: ../internal/read/block_values.go#L73
[area]: ../internal/read/area_response.go#L52
[chunk]: ../internal/read/chunk.go#L51
[returning]: ../internal/statement/returning.go#L15
[import]: ../internal/write/chunk.go#L32
[aggregate]: ../internal/statement/aggregate.go#L16
[scan]: ../internal/read/chunk_scan.go#L38
[scan-data]: ../internal/read/chunk_scan.go#L151
[dispatch]: ../internal/statement/reply.go#L13
[schema]: ../internal/output/schema.go#L15
[migrations]: ../internal/statement/migrations.go#L186
[txn]: ../internal/statement/transaction.go#L59
[txn-file]: ../internal/statement/transaction_file.go#L67
[slots]: ../internal/chunkclient/features.go#L196
[watch]: ../internal/watch/options.go#L122
[watch-area]: ../internal/watch/area_input.go#L44
[consume]: ../internal/watch/watch.go#L445
[password]: ../internal/connect/password.go#L88
[backup]: ../internal/backup/stream.go#L13
[login]: ../internal/chunkclient/client.go#L220
[hello-output]: ../internal/connect/connection.go#L435
[resp]: ../internal/chunkclient/resp.go#L169
[output]: ../internal/output/value.go#L140
[hello-reader]: ../internal/chunkclient/client.go#L308
[hello-extensions]: ../internal/chunkclient/hello_options.go#L95
[group]: ../internal/chunkclient/replication_group.go
[group-command]: ../internal/cli/group.go
[after]: ../internal/connect/read_position.go
[attribute]: ../internal/chunkclient/read_position.go
[admin]: ../internal/chunkclient/statement_reply.go#L72
[form]: ../internal/chunkclient/chunk_section_values.go#L56
[page]: ../internal/read/area_page.go#L276
[schema-reader]: ../internal/chunkclient/schema.go#L220
[stats]: ../internal/chunkclient/features.go#L128
[status]: ../internal/chunkclient/features.go#L23
[start-watch]: ../internal/watch/member.go#L26
[position]: ../internal/chunkclient/watch.go#L86
[member]: ../internal/chunkclient/watch_member.go#L21
[watch-schema]: ../internal/watch/events.go#L528
[watch-event]: ../internal/watch/events.go#L64
[watch-events]: ../internal/watch/events.go#L462
[chunk-push]: ../internal/watch/events.go#L581
[catalog]: ../internal/watch/catalog.go#L73
[catalog-resume]: ../internal/watch/catalog.go#L46
[rebalance]: ../internal/watch/member.go#L85
[inventory]: ../internal/watch/catalog.go#L15
[catalog-record]: ../internal/chunkclient/statement_reply.go#L367
[schema-json]: ../internal/output/schema.go#L137
[replication]: ../internal/watch/replication.go#L14
[replication-schema]: ../internal/watch/replication.go#L248
[error-reader]: ../internal/chunkclient/resp.go#L382
[error-output]: ../internal/output/errors.go#L12
[error-classes]: ../internal/chunkclient/errors.go#L74
[terminal-reader]: ../internal/chunkclient/errors.go#L111
[migrations-list]: ../internal/statement/migrations.go#L219
[area-write]: ../internal/chunkclient/commit_reply.go
[commit-reply]: ../internal/chunkclient/commit_reply.go
[request-id]: ../internal/statement/requests.go
[repeat]: ../internal/connect/repeat.go
[index-reader]: ../internal/chunkclient/indexes.go#L15
[read-plan]: ../internal/chunkclient/read_plan.go
[read-plan-output]: ../internal/output/read_plan.go
[index-output]: ../internal/output/schema.go#L85
