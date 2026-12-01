package integration

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
)

// Check the server's current capability names and named fields. Extra
// capabilities and map entries can appear without changing protocol 3.
func TestFoundationServerContract(t *testing.T) {
	for _, tls := range []bool{false, true} {
		t.Run(fmt.Sprintf("TLS=%t", tls), func(t *testing.T) {
			s := startServer(t, tls)
			uri, err := chunkuri.Parse(s.uri)
			if err != nil {
				t.Fatal(err)
			}
			client, err := chunkclient.Dial(chunkclient.Config{URI: uri, Timeout: 5 * time.Second, TLSInsecure: tls, SessionOptions: map[string]chunkclient.Value{
				"client_name": {Kind: chunkclient.KindBulk, Bulk: []byte("foundation-cli")}, "statement_timeout_ms": {Kind: chunkclient.KindInteger, Text: "1000"}, "future_option": {Kind: chunkclient.KindBulk, Bulk: []byte("future")},
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			info, err := client.Hello(chunkclient.Login{User: adminUser, Password: adminPassword})
			if err != nil || info.ConnectionID == 0 || string(info.Options["client_name"].Bulk) != "foundation-cli" ||
				info.NotApplied["future_option"] != "unknown_option" || info.MaxParameters != 65535 || info.MaxScanLimit != 1024 ||
				info.Limits["max_message_bytes"] != 16384 || info.Replication == nil || info.Replication.ReadOnly {
				t.Fatalf("HELLO: %+v %v", info, err)
			}
			for _, feature := range strings.Fields("protocol_foundation read_metadata statement_timeout write_tags secondary_indexes watch_channel replication_watch slot_partitions slot_members messages block_batches failover") {
				if !info.Supports(feature) {
					t.Errorf("HELLO omitted %s in %v", feature, info.Features)
				}
			}
			if timeout, err := info.Options["statement_timeout_ms"].Uint64(); err != nil || timeout != 1000 {
				t.Fatal(info.Options, err)
			}
			status, err := client.Do("SHOW STATUS")
			if err != nil {
				t.Fatal(err)
			}
			if err := chunkclient.ValidateStatus(status); err != nil {
				t.Fatal(err)
			}
			s.ok(t, "CREATE TABLE world (id u64) CHUNK 2 x 2")
			schema, err := client.Describe("world")
			if err != nil || schema.Revision == nil || schema.Dims != 2 || !chunkclient.ValidEpoch(schema.Epoch) {
				t.Fatalf("DESCRIBE: %+v %v", schema, err)
			}
			if out := s.ok(t, "--json", "GET BLOCK 0 0 FROM world WITH SCHEMA WITH VERSION"); out != "{\"version\":null,\"schema_version\":1,\"values\":null}\n" {
				t.Fatal(out)
			}
			version := strings.TrimSpace(s.ok(t, "SET BLOCK 0 0 IN world id = 18446744073709551615"))
			if out := s.ok(t, "--json", "GET BLOCK 0 0 FROM world WITH VERSION WITH SCHEMA"); out != "{\"version\":"+version+",\"schema_version\":1,\"values\":{\"id\":\"18446744073709551615\"}}\n" {
				t.Fatal(out)
			}
			if out := s.ok(t, "--json", "GET AREA 4 4 TO 4 4 FROM world WITH SCHEMA"); out != "{\"schema_version\":1,\"entries\":[]}\n" {
				t.Fatal(out)
			}
			code, out, failure := s.cli(t, "", "--json", "SET BLOCK 0 0 IN world id = 7 IF VERSION 0")
			if code != 2 || out != "" || !strings.Contains(failure, `"class":"reread"`) || !strings.Contains(failure, `"code":"VERSION_MISMATCH"`) {
				t.Fatal(code, out, failure)
			}
			s.ok(t, "MIGRATE 'foundation_step' CREATE TABLE migration_example (id u8) CHUNK 2 x 2")
			code, out, failure = s.cli(t, "", "--json", "MIGRATE 'foundation_step' CREATE TABLE migration_example (id u16) CHUNK 2 x 2")
			assertFoundationFatalError(t, code, out, failure, "MIGRATION_MISMATCH", "migration_mismatch")
			s.ok(t, "ENABLE FEATURE 'write_tags'")
			s.ok(t, "CREATE SLOT 'consumer' ON world AREA 0 0 TO 0 0 COLUMNS id NO BEFORE CHUNKS CHANNEL 'foundation.event'")
			slots, err := client.Do("SHOW SLOTS ON world")
			if err != nil {
				t.Fatal(err)
			}
			if err := chunkclient.ValidateSlots(slots); err != nil {
				t.Fatal(err)
			}
			filters, _ := slots.Items[0].Lookup("filters")
			chunks, _ := filters.Lookup("chunks")
			before, _ := filters.Lookup("no_before")
			channels, _ := filters.Lookup("channels")
			partitions, _ := slots.Items[0].Lookup("partitions")
			if !chunks.Bool || !before.Bool || len(channels.Items) != 1 || string(channels.Items[0].Bulk) != "foundation.event" || len(partitions.Items) != 1 {
				t.Fatal(filters)
			}
			watchURI, proxy := watchProxy(t, s)
			p := startWatchProcessTrusted(t, watchURI, s.tlsCert, "--slot", "consumer", "--json")
			trace := fixtureStart(t, p, true)
			code, out, failure = s.cli(t, "", "--json", "watch", "world", "--slot", "consumer")
			assertFoundationFatalError(t, code, out, failure, "SLOT_BUSY", "slot_attached")
			writeReply, err := client.Do("SET BLOCK 0 0 IN world id = 7 PUBLISH 'foundation.event' x'00ff' TAG $1", []byte{0, 255})
			if err != nil {
				t.Fatal(err)
			}
			revision, err := writeReply.Uint64()
			if err != nil {
				t.Fatal(err)
			}
			written := fmt.Sprint(revision)
			line, _ := trace.waitMutation(t, p, "chunks", revision, 1)
			if !strings.Contains(line, `"version":`+written) || !strings.Contains(line, `"chunks":[{"cx":0,"cy":0,`) ||
				!strings.Contains(line, `"tag":"00ff","txn":null,"messages":[{"channel":"foundation.event","message":"00ff"}]`) {
				t.Fatal(line)
			}
			trace.awaitACK(t, proxy, p.lines, revision, 1)
			trace.stop(t, p, revision, 1)
			if got := fmt.Sprint(slotAcked(t, s)); got != written {
				t.Fatal("ACK frontier", got, written)
			}

			s.ok(t, "CREATE SLOT 'workers' ON world PARTITIONS 2")
			assignment, err := client.Do("WATCH world SLOT 'workers' MEMBER 'worker_a' ACK TIMEOUT 30000")
			if err != nil {
				t.Fatal(err)
			}
			epoch, startRevision, err := chunkclient.WatchPositionMap(assignment)
			generation, _ := assignment.Lookup("generation")
			assigned, _ := assignment.Lookup("partitions")
			if err != nil || epoch != schema.Epoch || startRevision != revision || generation.Kind != chunkclient.KindBulk ||
				len(generation.Bulk) == 0 || assigned.Kind != chunkclient.KindArray || len(assigned.Items) != 2 {
				t.Fatalf("WATCH MEMBER: %+v %v", assignment, err)
			}
			for i, value := range assigned.Items {
				if number, err := value.Uint64(); err != nil || number != uint64(i) {
					t.Fatalf("WATCH MEMBER partitions: %+v", assigned)
				}
			}
		})
	}
}

func assertFoundationFatalError(t *testing.T, code int, out, failure, expected, reason string) {
	t.Helper()
	var response struct {
		Error struct {
			Code, Class, Reason string
			Keys                map[string]any
		}
	}
	if err := json.Unmarshal([]byte(failure), &response); err != nil || code != 1 || out != "" || response.Error.Code != expected ||
		response.Error.Class != "fatal" || response.Error.Reason != reason || response.Error.Keys["reason"] != reason {
		t.Fatalf("%s must preserve fatal code and metadata: exit %d stdout %q stderr %q", expected, code, out, failure)
	}
	t.Logf("Native fatal error: %s", strings.TrimSpace(failure))
}
