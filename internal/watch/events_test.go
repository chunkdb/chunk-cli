package watch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func foundationSchemaPush() string {
	return ">2\r\n" + testwire.Bulk("schema") + testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":1\r\n", "schema_version", ":1\r\n", "dims", ":2\r\n", "columns", "*1\r\n"+testwire.SlotColumn(), "chunk_columns", "*0\r\n", "future", "%0\r\n")
}

func foundationChunksPush(revision int) string {
	return ">9\r\n" + testwire.Bulk("chunks") + testwire.Bulk(testwire.Epoch) + fmt.Sprintf(":%d\r\n(18446744073709551615\r\n_\r\n:1\r\n*1\r\n*5\r\n:-2\r\n:3\r\n(18446744073709551615\r\n$2\r\nxy\r\n_\r\n_\r\n(18446744073709551615\r\n", revision)
}

func TestFoundationWatchACKWire(t *testing.T) {
	uri, done := testwire.ServeSlot(t, func(conn net.Conn, r *bufio.Reader) error {
		prefix := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":0\r\n") + foundationSchemaPush() + ">2\r\n" + testwire.Bulk("future") + "*1\r\n(18446744073709551616\r\n" + ">7\r\n" + testwire.Bulk("catalog") + testwire.Bulk(testwire.Epoch) + ":5\r\n:1\r\n_\r\n*0\r\n_\r\n" + ">5\r\n" + testwire.Bulk("resync") + testwire.Bulk(testwire.Epoch) + ":6\r\n_\r\n_\r\n"
		if _, err := io.WriteString(conn, prefix+foundationChunksPush(9)); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, "ACK 9"); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, ">4\r\n"+testwire.Bulk("progress")+testwire.Bulk(testwire.Epoch)+":11\r\n_\r\n"); err != nil {
			return err
		}
		return testwire.ExpectLine(r, "ACK 11")
	})
	var out bytes.Buffer
	err := Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, Options{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1, json: true, noReconnect: true}, cliout.Console{}, &out)
	if !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "future") || !strings.Contains(out.String(), `"txn":"18446744073709551615"`) || !strings.Contains(out.String(), `"version":"18446744073709551615"`) || !strings.Contains(out.String(), `"chunk_columns":[]`) || !strings.Contains(out.String(), `"type":"progress"`) {
		t.Fatal(out.String())
	}
	testwire.Wait(t, done)
}

func TestFoundationChunkOutputFailureDoesNotACK(t *testing.T) {
	for _, jsonOutput := range []bool{false, true} {
		for _, short := range []bool{false, true} {
			t.Run(fmt.Sprintf("json=%t/short=%t", jsonOutput, short), func(t *testing.T) {
				uri, done := testwire.ServeSlot(t, func(conn net.Conn, r *bufio.Reader) error {
					if _, err := io.WriteString(conn, "+OK "+testwire.Epoch+" 0\r\n"+foundationSchemaPush()+foundationChunksPush(9)); err != nil {
						return err
					}
					line, err := r.ReadString('\n')
					if line != "" || !errors.Is(err, io.EOF) {
						return fmt.Errorf("ACK after failed output: %q %v", line, err)
					}
					return nil
				})
				err := Run(context.Background(), connect.Options{URI: uri, Timeout: time.Second}, Options{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1, json: jsonOutput}, cliout.Console{}, &testwire.SlotOutput{FailType: "chunks", Short: short})
				if err == nil || short && !errors.Is(err, io.ErrShortWrite) || !short && !strings.Contains(err.Error(), "output failed") {
					t.Fatal(err)
				}
				testwire.Wait(t, done)
			})
		}
	}
}

func TestFoundationWatchNestedExtensionsAndChunkMetadata(t *testing.T) {
	null := chunkclient.Value{Kind: chunkclient.KindNull}
	column := testwire.MapValue(testwire.BulkValue("id"), testwire.IntValue("1"), testwire.BulkValue("name"), testwire.BulkValue("value"), testwire.BulkValue("type"), testwire.BulkValue("decimal(20)"), testwire.BulkValue("null"), chunkclient.Value{Kind: chunkclient.KindBool}, testwire.BulkValue("required"), chunkclient.Value{Kind: chunkclient.KindBool}, testwire.BulkValue("default"), null, testwire.BulkValue("future"), testwire.ArrayValue(null))
	schema := chunkclient.Value{Kind: chunkclient.KindPush, Items: []chunkclient.Value{testwire.BulkValue("schema"), testwire.MapValue(testwire.BulkValue("epoch"), testwire.BulkValue(testwire.Epoch), testwire.BulkValue("revision"), testwire.IntValue("9"), testwire.BulkValue("schema_version"), testwire.IntValue("1"), testwire.BulkValue("dims"), testwire.IntValue("3"), testwire.BulkValue("columns"), testwire.ArrayValue(column), testwire.BulkValue("chunk_columns"), testwire.ArrayValue(column), testwire.BulkValue("future"), testwire.ArrayValue(null)), null}}
	schemas := map[watchSchemaKey][]chunkclient.Column{}
	metadata := map[watchSchemaKey]watchSchemaMetadata{}
	fetch := func(watchSchemaKey) (*chunkclient.Schema, error) { t.Fatal("schema push not cached"); return nil, nil }
	var out bytes.Buffer
	if err := printWatchEvent(&out, schema, true, schemas, fetch, metadata); err != nil || !strings.Contains(out.String(), `"dims":3`) || !strings.Contains(out.String(), `"chunk_columns":[{"id":1,"name":"value","type":"decimal(20)"`) {
		t.Fatal(err, out.String())
	}
	block := testwire.ArrayValue(testwire.ArrayValue(testwire.IntValue("-9007199254740992"), testwire.IntValue("1"), null), testwire.IntValue("0"), testwire.IntValue("2"), null, testwire.ArrayValue(testwire.BulkValue("raw"), null), null)
	chunk := testwire.ArrayValue(testwire.IntValue("-2"), testwire.IntValue("0"), testwire.IntValue("2"), null, testwire.ArrayValue(testwire.BulkValue("meta"), null), null)
	messages := testwire.ArrayValue(testwire.ArrayValue(testwire.BulkValue("world.updated"), testwire.BulkValue("\x00\xff")))
	event := watchPush("change", testwire.IntValue("1"), null, testwire.IntValue("1"), testwire.ArrayValue(block), testwire.BulkValue("\x00\xff"),
		chunkclient.Value{Kind: chunkclient.KindBigNumber, Text: "18446744073709551615"}, testwire.ArrayValue(chunk), messages, testwire.ArrayValue(testwire.ArrayValue(testwire.BulkValue("world"), testwire.BulkValue(testwire.Epoch))), testwire.BulkValue("future-change-field"))
	out.Reset()
	if err := printWatchEvent(&out, event, true, schemas, fetch, metadata); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"x":["-9007199254740992",1],"y":0,"z":2`, `"after":{"value":"726177"}`, `"chunk_changes":[{"cx":-2,"cy":0,"cz":2,"before":null,"after":{"value":"6d657461"}}]`, `"tag":"00ff","txn":"18446744073709551615"`, `"messages":[{"channel":"world.updated","message":"00ff"}]`, `"txn_tables":[{"table":"world","epoch":"` + testwire.Epoch + `"}]`} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(want, out.String())
		}
	}
	if strings.Contains(out.String(), "future-change-field") {
		t.Fatal("unknown change field printed", out.String())
	}
	out.Reset()
	if err := printWatchEvent(&out, event, false, schemas, fetch, metadata); err != nil || !strings.Contains(out.String(), "chunk metadata -2 0 2: (absent) -> {value = x'6d657461'}") {
		t.Fatal(err, out.String())
	}
	bad := event
	bad.Items = append([]chunkclient.Value{}, event.Items...)
	bad.Items[8] = chunkclient.Value{Kind: chunkclient.KindBigNumber, Text: "18446744073709551616"}
	out.Reset()
	if err := printWatchEvent(&out, bad, true, schemas, fetch, metadata); err == nil || out.Len() != 0 {
		t.Fatal("invalid transaction id produced output", err, out.String())
	}
}

func TestNormalizeSchemaPushDims(t *testing.T) {
	push := func(dims string) chunkclient.Value {
		return chunkclient.Value{Kind: chunkclient.KindPush, Items: []chunkclient.Value{testwire.BulkValue("schema"), testwire.MapValue(testwire.BulkValue("epoch"), testwire.BulkValue(testwire.Epoch), testwire.BulkValue("revision"), testwire.IntValue("1"), testwire.BulkValue("schema_version"), testwire.IntValue("1"), testwire.BulkValue("dims"), testwire.IntValue(dims), testwire.BulkValue("columns"), testwire.ArrayValue(), testwire.BulkValue("chunk_columns"), testwire.ArrayValue())}}
	}
	for dims, want := range map[string]int{"2": 2, "3": 3} {
		if _, metadata, err := normalizeSchemaPush(push(dims)); err != nil || metadata.dims != want {
			t.Fatalf("dims %s: got %+v, %v", dims, metadata, err)
		}
	}
	for _, dims := range []string{"0", "1", "4", "-3", "4294967298", "18446744073709551615"} {
		if _, _, err := normalizeSchemaPush(push(dims)); err == nil || err.Error() != "WATCH: invalid schema dimensions" {
			t.Errorf("dims %s: got %v, want invalid schema dimensions", dims, err)
		}
	}
}

const epochB = "fedcba9876543210fedcba9876543210"

const epochC = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type epochWatchFrames struct{ statement, events, verification string }

// The initial description and WATCH attach are explicitly gated. Each
// metadata request uses the real CLI constructor and RESP decoder.
func epochWatchFixture(t *testing.T, ctx context.Context, initial, fallback, startEpoch, eventEpoch string, modern, resync, slot bool, frames ...epochWatchFrames) (string, <-chan struct{}, chan<- struct{}, <-chan error, *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reached := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 8)
	var count atomic.Int32
	var workers sync.WaitGroup
	var mu sync.Mutex
	var sockets []net.Conn
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			sockets = append(sockets, conn)
			mu.Unlock()
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer conn.Close()
				deadline, _ := ctx.Deadline()
				conn.SetDeadline(deadline)
				r := bufio.NewReader(conn)
				if err := testwire.ExpectLine(r, "HELLO 3"); err != nil {
					done <- err
					return
				}
				if _, err := io.WriteString(conn, testwire.Hello()); err != nil {
					done <- err
					return
				}
				line, err := r.ReadString('\n')
				if err != nil {
					done <- err
					return
				}
				if line == "DESCRIBE world\r\n" {
					body := initial
					if n := count.Add(1); n == 2 && len(frames) != 0 && frames[0].verification != "" {
						body = frames[0].verification
					} else if n > 1 {
						body = fallback
					}
					_, err := io.WriteString(conn, body)
					if err != nil {
						done <- err
					}
					return
				}
				statement := "WATCH world"
				if slot {
					statement += " SLOT 'consumer'"
				}
				if resync {
					statement += " AFTER " + testwire.Epoch + " 0"
				}
				if len(frames) != 0 {
					statement = frames[0].statement
				}
				if line != statement+"\r\n" {
					done <- fmt.Errorf("WATCH attach got %q", line)
					return
				}
				close(reached)
				select {
				case <-release:
				case <-ctx.Done():
					done <- ctx.Err()
					return
				}
				start := "+OK " + startEpoch + " 0\r\n"
				if modern {
					start = testwire.Map("epoch", testwire.Bulk(startEpoch), "revision", ":0\r\n")
				}
				event := strings.Replace(testwire.SlotChange(1), testwire.Epoch, eventEpoch, 1)
				if modern {
					event = strings.Replace(event, ">7\r\n", ">10\r\n", 1) + "_\r\n_\r\n*0\r\n"
				}
				if resync {
					event = ">3\r\n" + testwire.Bulk("resync") + testwire.Bulk(eventEpoch) + ":0\r\n" + event
				}
				if len(frames) != 0 {
					event = frames[0].events
				}
				if _, err := io.WriteString(conn, start+event); err != nil {
					done <- err
					return
				}
				line, err = r.ReadString('\n')
				if errors.Is(err, io.EOF) && line == "" {
					done <- nil
					return
				}
				if err != nil || line != "UNWATCH\r\n" {
					done <- fmt.Errorf("unexpected control/ACK %q: %v", line, err)
					return
				}
				_, err = io.WriteString(conn, "+OK\r\n")
				done <- err
			}()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		mu.Lock()
		for _, c := range sockets {
			c.Close()
		}
		mu.Unlock()
		workers.Wait()
	})
	return "chunk://" + listener.Addr().String() + "/", reached, release, done, &count
}

func TestWatchEpochConstructorReplacement(t *testing.T) {
	for _, modern := range []bool{false, true} {
		for _, jsonOutput := range []bool{false, true} {
			t.Run(fmt.Sprintf("modern=%t/json=%t", modern, jsonOutput), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
				defer cancel()
				initial := testwire.Describe(testwire.Epoch, 1, testwire.Column("old", "u8", 1), 1, 2)
				fallback := testwire.Describe(epochB, 1, testwire.Column("new", "u8", 1), 1, 2)
				uri, reached, release, done, count := epochWatchFixture(t, ctx, initial, fallback, epochB, epochB, modern, false, false)
				out := &testwire.SlotOutput{Writes: make(chan string, 8)}
				result := make(chan error, 1)
				go func() {
					result <- Run(ctx, connect.Options{URI: uri, Timeout: 2 * time.Second}, Options{table: "world", statement: "WATCH world", json: jsonOutput}, cliout.Console{}, out)
				}()
				select {
				case <-reached:
				case <-ctx.Done():
					t.Fatal("WATCH constructor did not attach", ctx.Err())
				}
				close(release)
				for {
					select {
					case body := <-out.Writes:
						if strings.HasPrefix(body, "change ") || strings.Contains(body, "\"type\":\"change\"") {
							cancel()
							goto completed
						}
					case <-ctx.Done():
						t.Fatal("epoch-B change did not print", ctx.Err())
					}
				}
			completed:
				select {
				case err := <-result:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("WATCH did not finish after complete output")
				}
				testwire.Wait(t, done)
				if count.Load() != 2 || strings.Contains(out.String(), "old") || !strings.Contains(out.String(), "new") {
					t.Fatalf("replacement descriptions=%d: %s", count.Load(), out.String())
				}
				if jsonOutput {
					want := "\"after\":{\"new\":7}"
					if !strings.Contains(out.String(), want) {
						t.Fatal(out.String())
					}
				} else if !strings.Contains(out.String(), "  block 0 0: (absent) -> {new = 7}\n") {
					t.Fatal(out.String())
				}
			})
		}
	}
}

func TestWatchEpochLegacyAndUnknownAfter(t *testing.T) {
	for _, mode := range []string{"empty-epoch", "unknown-after"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			initialEpoch, startEpoch, name := "", epochB, "old"
			resync := false
			if mode == "unknown-after" {
				initialEpoch = epochB
				startEpoch = testwire.Epoch
				name = "new"
				resync = true
			}
			initial := testwire.Describe(initialEpoch, 1, testwire.Column(name, "u8", 1), 1, 2)
			uri, reached, release, done, count := epochWatchFixture(t, ctx, initial, "", startEpoch, epochB, true, resync, false)
			statement := "WATCH world"
			if resync {
				statement += " AFTER " + testwire.Epoch + " 0"
			}
			out := &testwire.SlotOutput{Writes: make(chan string, 8)}
			result := make(chan error, 1)
			go func() {
				result <- Run(ctx, connect.Options{URI: uri, Timeout: 2 * time.Second}, Options{table: "world", statement: statement}, cliout.Console{}, out)
			}()
			select {
			case <-reached:
			case <-ctx.Done():
				t.Fatal("WATCH attach", ctx.Err())
			}
			close(release)
			for {
				select {
				case body := <-out.Writes:
					if strings.HasPrefix(body, "change ") {
						cancel()
						goto completed
					}
				case <-ctx.Done():
					t.Fatal("change did not print", ctx.Err())
				}
			}
		completed:
			select {
			case err := <-result:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("legacy/resync cancellation")
			}
			testwire.Wait(t, done)
			if count.Load() != 1 || !strings.HasPrefix(out.String(), "start "+startEpoch+":0\n") || !strings.Contains(out.String(), "{"+name+" = 7}") {
				t.Fatalf("description authority: %d %s", count.Load(), out.String())
			}
			if resync && !strings.Contains(out.String(), "resync "+epochB+":0;") {
				t.Fatal("lost legal resync", out.String())
			}
		})
	}
}

func TestWatchEpochFallbackRefusalHasNoOutputCacheOrACK(t *testing.T) {
	for _, mode := range []string{"epoch", "version"} {
		t.Run(mode, func(t *testing.T) {
			fallbackEpoch, version := epochC, 1
			if mode == "version" {
				fallbackEpoch = epochB
				version = 2
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			initial := testwire.Describe(testwire.Epoch, 1, testwire.Column("old", "u8", 1), 1, 2)
			fallback := testwire.Describe(fallbackEpoch, version, testwire.Column("wrong", "u8", 1), 1, 2)
			uri, reached, release, done, count := epochWatchFixture(t, ctx, initial, fallback, epochB, epochB, true, false, true)
			var out bytes.Buffer
			result := make(chan error, 1)
			go func() {
				result <- Run(ctx, connect.Options{URI: uri, Timeout: 2 * time.Second}, Options{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1}, cliout.Console{}, &out)
			}()
			select {
			case <-reached:
			case <-ctx.Done():
				t.Fatal("WATCH attach", ctx.Err())
			}
			close(release)
			select {
			case err := <-result:
				if err == nil || !strings.Contains(err.Error(), mode) {
					t.Fatalf("wrong fallback accepted: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("fallback refusal waited", ctx.Err())
			}
			testwire.Wait(t, done)
			if count.Load() != 2 || out.String() != "start "+epochB+":0\n" {
				t.Fatalf("bad fallback output %d %q", count.Load(), out.String())
			}
			// Independently prove the cache publication boundary; the wire gate above
			// also refused every ACK, parameter or other control frame after failure.
			cols := []chunkclient.Column{{Name: "old", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnUnsigned, Size: 8}}}
			schemas := map[watchSchemaKey][]chunkclient.Column{{testwire.Epoch, 1}: cols}
			meta := map[watchSchemaKey]watchSchemaMetadata{{testwire.Epoch, 1}: {dims: 2}}
			push := watchPush("change", testwire.IntValue("1"), chunkclient.Value{Kind: chunkclient.KindNull}, testwire.IntValue("1"), testwire.ArrayValue(testwire.ArrayValue(testwire.IntValue("0"), testwire.IntValue("0"), chunkclient.Value{Kind: chunkclient.KindNull}, testwire.ArrayValue(testwire.IntValue("7")))))
			push.Items[1] = testwire.BulkValue(epochB)
			out.Reset()
			err := printWatchEvent(&out, push, false, schemas, func(key watchSchemaKey) (*chunkclient.Schema, error) {
				return &chunkclient.Schema{Epoch: fallbackEpoch, Version: uint64(version), Columns: cols, Dims: 3}, nil
			}, meta)
			if err == nil || out.Len() != 0 || len(schemas) != 1 || len(meta) != 1 {
				t.Fatalf("fallback published: %v %q %v %v", err, out.String(), schemas, meta)
			}
		})
	}
}

func epochColumnValue(name string) chunkclient.Value {
	return testwire.MapValue(testwire.BulkValue("id"), testwire.IntValue("1"), testwire.BulkValue("name"), testwire.BulkValue(name), testwire.BulkValue("type"), testwire.BulkValue("u8"), testwire.BulkValue("null"), chunkclient.Value{Kind: chunkclient.KindBool}, testwire.BulkValue("required"), chunkclient.Value{Kind: chunkclient.KindBool}, testwire.BulkValue("default"), chunkclient.Value{Kind: chunkclient.KindNull})
}

func TestWatchEpochSchemaPushesKeepDimensionsAndMetadata(t *testing.T) {
	null := chunkclient.Value{Kind: chunkclient.KindNull}
	schemas := map[watchSchemaKey][]chunkclient.Column{}
	meta := map[watchSchemaKey]watchSchemaMetadata{}
	fetch := func(watchSchemaKey) (*chunkclient.Schema, error) { t.Fatal("owned schema missed"); return nil, nil }
	modern := func(epoch, name, metadata string, dims int) chunkclient.Value {
		return chunkclient.Value{Kind: chunkclient.KindPush, Items: []chunkclient.Value{testwire.BulkValue("schema"), testwire.MapValue(testwire.BulkValue("epoch"), testwire.BulkValue(epoch), testwire.BulkValue("revision"), testwire.IntValue("0"), testwire.BulkValue("schema_version"), testwire.IntValue("1"), testwire.BulkValue("dims"), testwire.IntValue(fmt.Sprint(dims)), testwire.BulkValue("columns"), testwire.ArrayValue(epochColumnValue(name)), testwire.BulkValue("chunk_columns"), testwire.ArrayValue(epochColumnValue(metadata)))}}
	}
	for _, legacyA := range []bool{false, true} {
		schemas = map[watchSchemaKey][]chunkclient.Column{}
		meta = map[watchSchemaKey]watchSchemaMetadata{}
		a := modern(testwire.Epoch, "old", "old_meta", 2)
		if legacyA {
			a = watchPush("schema", testwire.IntValue("1"), testwire.ArrayValue(epochColumnValue("old")))
		}
		for _, s := range []chunkclient.Value{a, modern(epochB, "new", "new_meta", 3)} {
			if err := printWatchEvent(io.Discard, s, true, schemas, fetch, meta); err != nil {
				t.Fatal(err)
			}
		}
		// An unqualified legacy description must not override either exact owner.
		schemas[watchSchemaKey{version: 1}] = []chunkclient.Column{{Name: "unqualified", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnUnsigned, Size: 8}}}
		meta[watchSchemaKey{version: 1}] = watchSchemaMetadata{dims: 2}
		for _, epoch := range []string{testwire.Epoch, epochB} {
			dims, name, metadata := 2, "old", "old_meta"
			if epoch == epochB {
				dims, name, metadata = 3, "new", "new_meta"
			}
			coordinates := []chunkclient.Value{testwire.IntValue("0"), testwire.IntValue("0")}
			if dims == 3 {
				coordinates = append(coordinates, testwire.IntValue("2"))
			}
			block := append(append([]chunkclient.Value{}, coordinates...), null, testwire.ArrayValue(testwire.IntValue("7")))
			changes := testwire.ArrayValue()
			if epoch == epochB || !legacyA {
				entry := append(append([]chunkclient.Value{}, coordinates...), null, testwire.ArrayValue(testwire.IntValue("8")))
				changes = testwire.ArrayValue(testwire.ArrayValue(entry...))
			}
			event := watchPush("change", testwire.IntValue("1"), null, testwire.IntValue("1"), testwire.ArrayValue(testwire.ArrayValue(block...)), null, null, changes)
			event.Items[1] = testwire.BulkValue(epoch)
			var out bytes.Buffer
			if err := printWatchEvent(&out, event, true, schemas, fetch, meta); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "\"after\":{\""+name+"\":7}") || strings.Contains(out.String(), "unqualified") {
				t.Fatal("layout alias", out.String())
			}
			if epoch == epochB && !strings.Contains(out.String(), "\"z\":2") {
				t.Fatal("dimensions aliased", out.String())
			}
			if changes.Items != nil && !strings.Contains(out.String(), "\"after\":{\""+metadata+"\":8}") {
				t.Fatal("chunk metadata alias", out.String())
			}
		}
	}
}

func TestWatchEpochLegacyPushUsesParsedPosition(t *testing.T) {
	schemas := map[watchSchemaKey][]chunkclient.Column{}
	meta := map[watchSchemaKey]watchSchemaMetadata{}
	push := watchPush("schema", testwire.IntValue("1"), testwire.ArrayValue(epochColumnValue("v")))
	push.Items[1] = testwire.BulkValue(strings.ToUpper(testwire.Epoch))
	if err := printWatchEvent(io.Discard, push, false, schemas, nil, meta); err != nil {
		t.Fatal(err)
	}
	if len(schemas) != 1 || schemas[watchSchemaKey{testwire.Epoch, 1}][0].Name != "v" || meta[watchSchemaKey{testwire.Epoch, 1}].dims != 2 {
		t.Fatalf("parsed owner missing: %v %v", schemas, meta)
	}
}

func TestWatchMessagesWire(t *testing.T) {
	start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":0\r\n")
	commit := testwire.Bulk(testwire.Epoch) + ":1\r\n:123\r\n_\r\n:1\r\n*0\r\n" + testwire.Bulk("\x00\xfe") + "_\r\n"
	change := ">11\r\n" + testwire.Bulk("change") + commit + "*0\r\n"
	chunks := ">10\r\n" + testwire.Bulk("chunks") + commit
	messages := "*1\r\n*2\r\n" + testwire.Bulk("inventory.changed") + testwire.Bulk("\x00\xff")
	for _, tc := range []struct {
		name, statement, push string
		json, valid           bool
	}{
		{"change text", "WATCH world", change + messages, false, true},
		{"change JSON", "WATCH world", change + messages, true, true},
		{"chunks text", "WATCH world CHUNKS", chunks + messages, false, true},
		{"chunks JSON", "WATCH world CHUNKS", chunks + messages, true, true},
		{"invalid pair", "WATCH world", change + "*1\r\n*2\r\n" + testwire.Bulk("Bad") + "_\r\n", false, false},
		{"null messages", "WATCH world", change + "_\r\n", true, false},
		{"map messages", "WATCH world CHUNKS", chunks + "%0\r\n", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri, done := testwire.ServeWatch(t, tc.statement, func(conn net.Conn, _ *bufio.Reader) error {
				_, err := io.WriteString(conn, start+tc.push)
				return err
			})
			var stdout bytes.Buffer
			err := Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second},
				Options{table: "world", statement: tc.statement, json: tc.json, noReconnect: true}, cliout.Console{}, &stdout)
			testwire.Wait(t, done)
			want := "  message inventory.changed: x'00ff'\n"
			if tc.valid && !tc.json && !strings.Contains(stdout.String(), "  tag = x'00fe'\n") {
				t.Fatal(stdout.String())
			}
			if tc.json {
				want = `"messages":[{"channel":"inventory.changed","message":"00ff"}]`
				if tc.valid && !strings.Contains(stdout.String(), `"tag":"00fe","txn":null`) {
					t.Fatal(stdout.String())
				}
			}
			if tc.valid {
				if !errors.Is(err, io.EOF) || strings.Count(stdout.String(), want) != 1 {
					t.Fatal(err, stdout.String())
				}
			} else if err == nil || !strings.Contains(err.Error(), "invalid message") || strings.Count(stdout.String(), "\n") != 1 {
				t.Fatal(err, stdout.String())
			}
		})
	}
	t.Run("slot acknowledgement", func(t *testing.T) {
		uri, done := testwire.ServeSlot(t, func(conn net.Conn, r *bufio.Reader) error {
			if _, err := io.WriteString(conn, start+change+messages); err != nil {
				return err
			}
			return testwire.ExpectLine(r, "ACK 1")
		})
		var out bytes.Buffer
		err := Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, Options{
			table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1, json: true, noReconnect: true,
		}, cliout.Console{}, &out)
		testwire.Wait(t, done)
		if !errors.Is(err, io.EOF) || !strings.Contains(out.String(), `"messages":[{"channel":"inventory.changed","message":"00ff"}]`) {
			t.Fatal(err, out.String())
		}
	})
	t.Run("slot output failure", func(t *testing.T) {
		uri, done := testwire.ServeSlot(t, func(conn net.Conn, r *bufio.Reader) error {
			if _, err := io.WriteString(conn, start+change+messages); err != nil {
				return err
			}
			if line, err := r.ReadString('\n'); line != "" || !errors.Is(err, io.EOF) {
				return fmt.Errorf("unexpected slot write after output failure: %q, %v", line, err)
			}
			return nil
		})
		out := &testwire.SlotOutput{FailType: "change"}
		err := Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, Options{
			table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1, json: true, noReconnect: true,
		}, cliout.Console{}, out)
		testwire.Wait(t, done)
		if err == nil || err.Error() != "output failed" || strings.Contains(out.String(), `"messages"`) {
			t.Fatal(err, out.String())
		}
	})
}

func TestWatchProjectionEpochBinding(t *testing.T) {
	for _, mode := range []string{"start-race", "resync", "schema-then-rename", "unprojected-schema-then-add", "schema-then-drop", "two-schemas-then-rename", "same-epoch-rename"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			unprojected := mode == "unprojected-schema-then-add"
			metadata := testwire.Column("owner", "text(8)", 1) + testwire.Column("counter", "u8", 2)
			describe := func(epoch string, version int, columns string, count int) string {
				return strings.Replace(testwire.Describe(epoch, version, columns, count, 2), testwire.Bulk("chunk_columns")+"*0\r\n", testwire.Bulk("chunk_columns")+"*2\r\n"+metadata, 1)
			}
			schemaPush := func(version int, columns string) string {
				return ">2\r\n" + testwire.Bulk("schema") + testwire.Map("epoch", testwire.Bulk(epochB), "revision", ":0\r\n", "schema_version", fmt.Sprintf(":%d\r\n", version), "dims", ":2\r\n", "columns", columns, "chunk_columns", "*2\r\n"+metadata)
			}
			initial := describe(testwire.Epoch, 1, testwire.Column("n", "u8", 1)+testwire.Column("label", "text(8)", 2), 2)
			// The fallback description answers the lookup for the change below.
			startEpoch, eventEpoch, version, events := epochB, epochB, 1, ""
			columns, count := testwire.Column("unused", "u8", 1)+testwire.Column("n", "u8", 3)+testwire.Column("label", "text(8)", 4)+testwire.Column("later", "u8", 5), 4
			renamed := testwire.Column("unused", "u8", 1) + testwire.Column("n", "u8", 3) + testwire.Column("caption", "text(8)", 4) + testwire.Column("later", "u8", 5)
			projected := "*2\r\n" + testwire.Column("label", "text(8)", 4) + testwire.Column("n", "u8", 3)
			want := map[string]any{"label": "chosen", "n": float64(7)}
			var wantErr string
			switch mode {
			case "start-race":
				wantErr = "WATCH: table epoch or schema changed while resolving COLUMNS, restart the watch"
			case "resync":
				startEpoch = testwire.Epoch
				events = ">5\r\n" + testwire.Bulk("resync") + testwire.Bulk(epochB) + ":0\r\n_\r\n_\r\n"
			case "schema-then-rename":
				version, columns = 2, renamed
				events = schemaPush(1, projected)
				want = map[string]any{"caption": "chosen", "n": float64(7)}
			case "unprojected-schema-then-add":
				version, columns = 2, renamed
				events = schemaPush(1, "*3\r\n"+testwire.Column("unused", "u8", 1)+testwire.Column("n", "u8", 3)+testwire.Column("label", "text(8)", 4))
				want = map[string]any{"unused": float64(2), "n": float64(7), "caption": "chosen", "later": float64(11)}
			case "schema-then-drop":
				// The pushed projection owns the epoch; its column 4 is gone
				// even though another column now has the requested name.
				version = 2
				columns = testwire.Column("unused", "u8", 1) + testwire.Column("n", "u8", 3) + testwire.Column("label", "text(8)", 6) + testwire.Column("later", "u8", 5)
				events = schemaPush(1, projected)
				wantErr = "WATCH: projected column 4 no longer exists"
			case "two-schemas-then-rename":
				// The newest accepted push in the epoch binds the projection.
				version = 3
				columns = testwire.Column("unused", "u8", 1) + testwire.Column("n", "u8", 3) + testwire.Column("older", "text(8)", 4) + testwire.Column("newer", "text(8)", 6)
				events = schemaPush(1, projected) + schemaPush(2, "*2\r\n"+testwire.Column("label", "text(8)", 6)+testwire.Column("n", "u8", 3))
				want = map[string]any{"newer": "chosen", "n": float64(7)}
			case "same-epoch-rename":
				// IDs bound by the initial description survive a rename that
				// moves the requested name to a new column.
				startEpoch, eventEpoch, version = testwire.Epoch, testwire.Epoch, 2
				columns, count = testwire.Column("n", "u8", 1)+testwire.Column("caption", "text(8)", 2)+testwire.Column("label", "text(8)", 3), 3
				want = map[string]any{"caption": "chosen", "n": float64(7)}
			}
			fallback := describe(eventEpoch, version, columns, count)
			verification := initial
			wantDescriptions := int32(3)
			if mode == "start-race" {
				verification, wantDescriptions = fallback, 2
			} else if unprojected {
				verification, wantDescriptions = "", 2
			} else if startEpoch != testwire.Epoch {
				// The table changed after the opening schema was verified.
				startEpoch = testwire.Epoch
				events = ">5\r\n" + testwire.Bulk("resync") + testwire.Bulk(epochB) + ":0\r\n_\r\n_\r\n" + events
			}
			args := []string{"world", "--columns", "label,n", "--json", "--no-reconnect"}
			if unprojected {
				args = []string{"world", "--json", "--no-reconnect"}
			}
			watch, err := parseWatchArgs(args, false)
			if err != nil {
				t.Fatal(err)
			}
			row := "*2\r\n" + testwire.Bulk("chosen") + ":7\r\n"
			if unprojected {
				row = "*4\r\n:2\r\n:7\r\n" + testwire.Bulk("chosen") + ":11\r\n"
			}
			events += ">10\r\n" + testwire.Bulk("change") + testwire.Bulk(eventEpoch) + fmt.Sprintf(":1\r\n:123\r\n_\r\n:%d\r\n*1\r\n*4\r\n:0\r\n:1\r\n_\r\n", version) + row + "_\r\n_\r\n*1\r\n*4\r\n:0\r\n:1\r\n_\r\n*2\r\n" + testwire.Bulk("kept") + ":9\r\n"
			uri, reached, release, done, described := epochWatchFixture(t, ctx, initial, fallback, startEpoch, eventEpoch, true, false, false, epochWatchFrames{watch.statement, events, verification})
			out := &testwire.SlotOutput{Writes: make(chan string, 8)}
			result := make(chan error, 1)
			go func() {
				result <- Run(ctx, connect.Options{URI: uri, Timeout: 2 * time.Second}, watch, cliout.Console{}, out)
			}()
			select {
			case <-reached:
			case err := <-result:
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			close(release)
			if wantErr != "" {
				select {
				case err := <-result:
					if err == nil || err.Error() != wantErr {
						t.Fatalf("got %v, want %s", err, wantErr)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				testwire.Wait(t, done)
				if described.Load() != wantDescriptions || strings.Contains(out.String(), `"type":"change"`) {
					t.Fatalf("descriptions %d, output %s", described.Load(), out.String())
				}
				return
			}
			var change string
			for change == "" {
				select {
				case body := <-out.Writes:
					if strings.Contains(body, `"type":"change"`) {
						change = body
					}
				case err := <-result:
					t.Fatalf("projected epoch fallback: %v; output %s", err, out.String())
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			cancel()
			select {
			case err := <-result:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("WATCH did not stop")
			}
			testwire.Wait(t, done)
			event := testwire.ReadJSON[struct {
				Blocks       []struct{ After map[string]any }
				ChunkChanges []struct{ After map[string]any } `json:"chunk_changes"`
			}](t, change)
			if described.Load() != wantDescriptions || len(event.Blocks) != 1 || !reflect.DeepEqual(event.Blocks[0].After, want) || len(event.ChunkChanges) != 1 || !reflect.DeepEqual(event.ChunkChanges[0].After, map[string]any{"owner": "kept", "counter": float64(9)}) {
				t.Fatalf("descriptions %d, change %s", described.Load(), change)
			}
		})
	}
}

func watchTestColumns() []chunkclient.Column {
	return []chunkclient.Column{{Name: "id", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnUnsigned, Size: 64}}, {Name: "name", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnText, Size: 16}, Null: true}, {Name: "flags", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnBits, Size: 5}}, {Name: "blob", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnBytes, Size: 8}}}
}

func TestWatchFormatting(t *testing.T) {
	columns := watchTestColumns()
	row := testwire.ArrayValue(testwire.IntValue("18446744073709551615"), testwire.BulkValue("it’s 'door'"), testwire.BulkValue(string([]byte{13})), testwire.BulkValue(string([]byte{0, 255})))
	event := watchPush("change", testwire.IntValue("123"), testwire.BulkValue("admin"), testwire.IntValue("7"), testwire.ArrayValue(testwire.ArrayValue(testwire.IntValue("-2"), testwire.ArrayValue(testwire.IntValue("9223372036854775807"), testwire.IntValue("1")), chunkclient.Value{Kind: chunkclient.KindNull}, row)))
	schemas := map[watchSchemaKey][]chunkclient.Column{}
	calls := 0
	fetch := func(key watchSchemaKey) (*chunkclient.Schema, error) {
		version := key.version
		calls++
		if version != 7 {
			t.Fatal(version)
		}
		return &chunkclient.Schema{Epoch: testwire.Epoch, Version: version, Columns: columns}, nil
	}
	var human bytes.Buffer
	if err := printWatchEvent(&human, event, false, schemas, fetch); err != nil {
		t.Fatal(err)
	}
	want := "change revision 9 time_ms 123 user admin\n  block -2 [9223372036854775807,1]: (absent) -> {id = 18446744073709551615, name = 'it’s ''door''', flags = b'10110', blob = x'00ff'}\n"
	if human.String() != want {
		t.Fatalf("got %q, want %q", human.String(), want)
	}
	var output bytes.Buffer
	if err := printWatchEvent(&output, event, true, schemas, fetch); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("schema fetched %d times", calls)
	}
	decoder := json.NewDecoder(&output)
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		t.Fatal(err)
	}
	blocks := object["blocks"].([]any)
	after := blocks[0].(map[string]any)["after"].(map[string]any)
	if after["id"] != "18446744073709551615" || after["flags"] != "10110" || after["blob"] != "00ff" {
		t.Fatalf("values: %+v", after)
	}
	if before := blocks[0].(map[string]any)["before"]; before != nil {
		t.Fatal(before)
	}
	human.Reset()
	if err := printWatchEvent(&human, watchPush("resync"), false, schemas, fetch); err != nil || !strings.Contains(human.String(), "--after "+testwire.Epoch+":9") {
		t.Fatalf("resync %q %v", human.String(), err)
	}
}

func TestWatchRejectsMalformedEvents(t *testing.T) {
	bad := []chunkclient.Value{chunkclient.Value{Kind: chunkclient.KindPush, Items: []chunkclient.Value{testwire.IntValue("1")}}, watchPush("resync", testwire.IntValue("1")), watchPush("schema", testwire.IntValue("1"), testwire.ArrayValue()), watchPush("change", testwire.IntValue("0"), testwire.IntValue("1"), testwire.IntValue("1"), testwire.ArrayValue())}
	for _, event := range bad {
		if err := printWatchEvent(&bytes.Buffer{}, event, false, map[watchSchemaKey][]chunkclient.Column{}, func(watchSchemaKey) (*chunkclient.Schema, error) { return nil, fmt.Errorf("no schema") }); err == nil {
			t.Fatalf("accepted %+v", event)
		}
	}
	_, _, err := watchRow(testwire.ArrayValue(testwire.BulkValue("wrong")), []chunkclient.Column{{Name: "id", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnUnsigned, Size: 8}}})
	if err == nil {
		t.Fatal("accepted wrong value type")
	}
}

func TestWatchDrainedSchemaHistory(t *testing.T) {
	schemas := map[watchSchemaKey][]chunkclient.Column{}
	metadata := map[watchSchemaKey]watchSchemaMetadata{}
	for i := 1; i <= 1000; i++ {
		column := epochColumnValue([]string{"a", "b"}[i%2])
		push := watchPush("schema", testwire.IntValue(fmt.Sprint(i)), testwire.ArrayValue(column))
		if err := printWatchEvent(io.Discard, push, false, schemas, nil, metadata); err != nil {
			t.Fatal(err)
		}
		if len(schemas) > watchSchemaLimit || len(metadata) != len(schemas) {
			t.Fatalf("after %d versions: %d schemas, %d metadata", i, len(schemas), len(metadata))
		}
	}
	for key := range schemas {
		if _, found := metadata[key]; !found || key.version <= 1000-watchSchemaLimit {
			t.Fatalf("unexpected layout %+v", key)
		}
	}
	event := watchPush("change", testwire.IntValue("1"), chunkclient.Value{Kind: chunkclient.KindNull}, testwire.IntValue("1"), testwire.ArrayValue())
	fetch := func(key watchSchemaKey) (*chunkclient.Schema, error) {
		return &chunkclient.Schema{Epoch: key.epoch, Version: 1000}, nil
	}
	var out bytes.Buffer
	if err := printWatchEvent(&out, event, false, schemas, fetch, metadata); err == nil || !strings.Contains(err.Error(), "need schema version 1,") || out.Len() != 0 {
		t.Fatal(err, out.String())
	}
}

func TestWatchSchemaVersions(t *testing.T) {
	columnMap := func(typ string) chunkclient.Value {
		return chunkclient.Value{Kind: chunkclient.KindMap, Map: []chunkclient.MapEntry{{Key: testwire.BulkValue("id"), Value: testwire.IntValue("1")}, {Key: testwire.BulkValue("name"), Value: testwire.BulkValue("value")}, {Key: testwire.BulkValue("type"), Value: testwire.BulkValue(typ)}, {Key: testwire.BulkValue("null"), Value: chunkclient.Value{Kind: chunkclient.KindBool}}, {Key: testwire.BulkValue("required"), Value: chunkclient.Value{Kind: chunkclient.KindBool}}, {Key: testwire.BulkValue("default"), Value: chunkclient.Value{Kind: chunkclient.KindNull}}}}
	}
	schemas := map[watchSchemaKey][]chunkclient.Column{}
	fetch := func(watchSchemaKey) (*chunkclient.Schema, error) { t.Fatal("schema push was ignored"); return nil, nil }
	for version, typ := range []string{"text(16)", "bits(5)"} {
		var out bytes.Buffer
		if err := printWatchEvent(&out, watchPush("schema", testwire.IntValue(fmt.Sprint(version+1)), testwire.ArrayValue(columnMap(typ))), false, schemas, fetch); err != nil || !strings.Contains(out.String(), "version ") {
			t.Fatalf("schema %q %v", out.String(), err)
		}
	}
	for version, value := range []string{"door", string([]byte{13})} {
		event := watchPush("change", testwire.IntValue("1"), chunkclient.Value{Kind: chunkclient.KindNull}, testwire.IntValue(fmt.Sprint(version+1)), testwire.ArrayValue(testwire.ArrayValue(testwire.IntValue("0"), testwire.IntValue("0"), chunkclient.Value{Kind: chunkclient.KindNull}, testwire.ArrayValue(testwire.BulkValue(value)))))
		var out bytes.Buffer
		if err := printWatchEvent(&out, event, false, schemas, fetch); err != nil {
			t.Fatal(err)
		}
		want := []string{"value = 'door'", "value = b'10110'"}[version]
		if !strings.Contains(out.String(), want) {
			t.Fatal(out.String())
		}
	}
}

func TestWatchRejectsOutOfRangeValues(t *testing.T) {
	cases := []struct {
		typ   string
		value chunkclient.Value
	}{
		{"u8", testwire.IntValue("256")}, {"i8", testwire.IntValue("128")}, {"i8", testwire.IntValue("-129")},
		{"bits(5)", testwire.BulkValue("")}, {"bits(5)", testwire.BulkValue("xx")}, {"bits(5)", testwire.BulkValue(string([]byte{128}))},
		{"text(2)", testwire.BulkValue("abc")}, {"text(2)", testwire.BulkValue(string([]byte{255}))}, {"bytes(2)", testwire.BulkValue("abc")},
		{"f32", chunkclient.Value{Kind: chunkclient.KindDouble, Text: "1e40"}},
	}
	for _, tc := range cases {
		typ, err := chunkclient.ParseColumnType(tc.typ)
		if err != nil {
			t.Fatal(err)
		}
		if err := cliout.ValidateColumnValue(tc.value, chunkclient.Column{Name: "v", Type: typ}); err == nil {
			t.Errorf("accepted %s %+v", tc.typ, tc.value)
		}
	}
	if _, _, err := watchCoordinate(testwire.ArrayValue(testwire.IntValue("0"), testwire.IntValue("4294967296"))); err == nil {
		t.Fatal("accepted oversized offset")
	}
	for _, args := range [][]string{{"world", "--area", ""}, {"world", "--after", ""}} {
		if _, err := parseWatchArgs(args, false); err == nil {
			t.Errorf("accepted empty flag %q", args)
		}
	}
}
