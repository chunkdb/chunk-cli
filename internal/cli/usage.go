package cli

import (
	"fmt"
	"io"
)

func printUsage(w io.Writer) {
	fmt.Fprint(w, `chunk-cli `+version+`

Usage:
  chunk-cli [options] <CQL statement>
  chunk-cli [options] shell
  chunk-cli [options] transaction <file>
  chunk-cli [options] watch [<table>] [watch options]
  chunk-cli [options] watch --catalog [--after <epoch:revision>] [--json] [--no-reconnect]
  chunk-cli [options] backup --stream <file>
  chunk-cli [options] migrate <file>
  chunk-cli [options] migrations
  chunk-cli [options] hello
  chunk-cli [options] group [show]
  chunk-cli [options] group add <member> [--at-configuration <index>]
  chunk-cli [options] group remove <member> [--at-configuration <index>]
  chunk-cli [options] group replace <member> [--with <member>] [--at-configuration <index>]
  chunk-cli [options] group transfer [--to <member>]
  chunk-cli version | help

Options:
  --uri <chunk[s]://user:password@host[:port][,host[:port]...]/[table]>
  --endpoint <host[:port]>  append another endpoint to the URI (repeatable)
  --managed                 discover the managed group leader from these addresses
  --table <name>            routing table for a multi-address connection
  --user <name>             the user to log in as (preferred over the URI's)
  --password-file <file>    the login password, from the file's first line
                            (also CHUNKDB_PASSWORD or a supported terminal prompt)
  --timeout <duration>      (default 5s)
  --no-retry                run a transaction file once
  --tls-insecure
  --tls-server-name <name>
  --tls-ca <file>           verify the server with these PEM CA certificates
  --channel-binding <auto|off|require>
                            bind the login to the TLS connection (default auto);
                            off for TLS that ends at a load balancer
  --hello-option <key=value> repeatable HELLO session option
  --default-tag-file <file>  send the file bytes as the HELLO default_tag
  --json                    print replies as JSON
  --blocks                  print the values of every present block of a chunk
  --in <file>               send parameter $1; SET CHUNK needs known column types
  --in <n>=<file>           send parameter $n; repeat for several, from $1 on
  --in-null <n>             send NULL as parameter $n
  --id <id>                 request ID of SET BLOCK, DELETE BLOCK, SET CHUNK,
                            a transaction file or SHOW COMMIT (1 to 64 bytes)
  --retry-id <duration>     repeat a request with an ID for this long when its
                            outcome is unknown (default: never); with --managed
                            also the time to find a leader before it is sent.
                            A group command needs no ID: it is repeated with
                            --at-configuration or --to
  --after-position <position>
                            run a read or a transaction file once the server has
                            everything up to this position
  --after-latest            run it on the leader after every acknowledged write
  --within <duration>       the longest wait for either (default 1s)
  --position                print the position of the reply, in --json as
                            {"position", "position_index", "reply"}
  --read-own-writes         make each read of the shell see its earlier writes,
                            also after a change of the leader
  --out <file>              save reply bytes (such as GET CHUNK or BACKUP STREAM)
  --new-password-file <file>
                            the password of CREATE USER <name> PASSWORD and
                            ALTER USER <name> [ADD] PASSWORD (asked for on a terminal)

Watch options:
  --catalog                 stream table, user and slot changes (WATCH CATALOG)
  --replication             stream replication events (takes --after, --json, --no-reconnect)
  --slot <name>             durable consumer slot
  --partition <p[,p...]>     hold selected partitions (requires --slot)
  --member <name>            join a slot group (requires --slot and --ack-timeout-ms)
  --ack-every <n>           acknowledge every n printed eligible events (default 1)
  --area <cx0,cy0,cx1,cy1>   inclusive chunk rectangle; three-axis tables take
                            cx0,cy0,cz0,cx1,cy1,cz1
                            (repeat for several areas)
  --area-input              read WATCH AREA statements from stdin
  --columns <a,b>           projected columns
  --channel <name>          only commits published on this channel (repeat for several)
  --no-before               omit before rows
  --chunks                  stream committed chunk forms
  --after <epoch:revision>  resume from a retained position
  --takeover                replace the slot's consumer (requires --slot)
  --ack-timeout-ms <ms>      mutation ACK deadline (requires --slot)
  --json                    one JSON object per event
  --no-reconnect            stop a watch after losing its connection

Group options:
  --at-configuration <index> make the change only while this is the
                            configuration_index of the group
  --with <member>           the learner that takes the vote of the replaced member;
                            without it a new server that waits under the same ID
  --to <member>             the voter that leads next (default: the leader chooses)
  --json                    print the result as JSON

Examples:
  chunk-cli "CREATE TABLE world (id u16, name text(32) NULL) CHUNK 16 x 16"
  chunk-cli "SET BLOCK 10 4 IN world id = 7, name = 'door'"
  chunk-cli "GET BLOCK 10 4 FROM world"
  chunk-cli "EXPLAIN GET BLOCKS FROM world WHERE id = 7"
  chunk-cli --blocks "GET CHUNK 0 0 FROM world"
  chunk-cli --out chunk.bin "GET CHUNK 0 0 FROM world"
  chunk-cli --in chunk.bin 'SET CHUNK 1 0 IN world $1 IF ABSENT'
  chunk-cli --in a.bin --in 2=b.bin 'SET CHUNKS IN world (0 0 $1), (1 0 $2 IF ABSENT)'
  chunk-cli "SET AREA 0 0 TO 3 3 IN world id = 1 WHERE id = 0 RETURNING OLD id"
  chunk-cli "COPY BLOCKS 0 0 TO 9 4 FROM plans INTO world AT -5 30 CLEAR ABSENT"
  chunk-cli "MOVE BLOCKS -5 30 TO 4 34 IN world AT -3 31"
  chunk-cli --id "$(uuidgen)" --retry-id 30s "SET BLOCK 10 4 IN world id = 8"
  chunk-cli --uri chunks://admin@db.example:4242/ shell
  chunk-cli --uri chunks://admin@a.example,b.example/ group
  chunk-cli --uri chunks://admin@a.example,b.example/ --retry-id 30s group replace c --with d --at-configuration 1841
  chunk-cli --uri chunks://admin@a.example,b.example/ --managed shell
  chunk-cli --new-password-file bot.password "CREATE USER bot PASSWORD"
  chunk-cli "GRANT READ ON world TO bot"
`)
}
