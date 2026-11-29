package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

func slotWireColumn() string {
	return watchWireMap("id", ":1\r\n", "name", watchWireBulk("v"), "type", watchWireBulk("u8"), "null", "#f\r\n", "required", "#f\r\n", "default", "_\r\n")
}
func slotWireSchema(revision uint64) string {
	return ">5\r\n" + watchWireBulk("schema") + watchWireBulk(watchEpoch) + fmt.Sprintf(":%d\r\n:1\r\n*1\r\n", revision) + slotWireColumn()
}
func slotWireChange(revision uint64) string {
	return ">7\r\n" + watchWireBulk("change") + watchWireBulk(watchEpoch) + fmt.Sprintf(":%d\r\n:123\r\n_\r\n:1\r\n*1\r\n*4\r\n:0\r\n:0\r\n_\r\n*1\r\n:7\r\n", revision)
}

// fakeSlotServer performs the ordinary DESCRIBE connection followed by the
// dedicated stream connection, then lets a test check its wire commands.
func fakeSlotServer(t *testing.T, stream func(net.Conn, *bufio.Reader) error) (string, <-chan error) {
	t.Helper()
	return fakeWatchServer(t, "WATCH world SLOT 'consumer'", stream)
}

func fakeWatchServer(t *testing.T, statement string, stream func(net.Conn, *bufio.Reader) error) (string, <-chan error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer listener.Close()
		for i := 0; i < 2; i++ {
			conn, err := listener.Accept()
			if err != nil {
				done <- err
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			r := bufio.NewReader(conn)
			if err = expectSlotLine(r, "HELLO 3"); err != nil {
				done <- err
				return
			}
			hello := watchWireMap("protocol", ":3\r\n", "server_version", watchWireBulk("2.0"), "max_line_bytes", ":1048576\r\n", "max_parameters", ":1024\r\n", "max_area_chunks", ":4096\r\n", "max_response_bytes", ":67108864\r\n", "max_scan_limit", ":4096\r\n", "server_signature", "_\r\n")
			if _, err = io.WriteString(conn, hello); err != nil {
				done <- err
				return
			}
			if i == 0 {
				if err = expectSlotLine(r, "DESCRIBE world"); err != nil {
					done <- err
					return
				}
				describe := watchWireMap("table", watchWireBulk("world"), "version", ":1\r\n", "chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n", "options", "%0\r\n", "columns", "*1\r\n"+slotWireColumn())
				if _, err = io.WriteString(conn, describe); err != nil {
					done <- err
					return
				}
				continue
			}
			if err = expectSlotLine(r, statement); err != nil {
				done <- err
				return
			}
			done <- stream(conn, r)
		}
	}()
	t.Cleanup(func() { listener.Close() })
	return "chunk://" + listener.Addr().String() + "/", done
}

func expectSlotLine(r *bufio.Reader, want string) error {
	line, err := r.ReadString('\n')
	if err != nil || line != want+"\r\n" {
		return fmt.Errorf("expected %q, got %q: %v", want, line, err)
	}
	return nil
}
func waitSlotServer(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("fake slot server did not finish")
	}
}

// slotOutput observes complete output writes and can stop or fail a selected
// write. A change includes its entire human block listing in one write.
type slotOutput struct {
	bytes.Buffer
	writes            chan string
	blockType         string
	blocked           chan struct{}
	release           chan struct{}
	failType          string
	short             bool
	cancelAfterChange context.CancelFunc
}

func (w *slotOutput) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func (w *slotOutput) Write(p []byte) (int, error) {
	s := string(p)
	kind := w.blockType
	if kind == "" {
		kind = "change"
	}
	if w.blocked != nil && (strings.HasPrefix(s, kind+" ") || strings.Contains(s, `"type":"`+kind+`"`)) {
		close(w.blocked)
		<-w.release
		w.blocked = nil
	}
	if w.failType != "" && (strings.HasPrefix(s, w.failType+" ") || strings.Contains(s, `"type":"`+w.failType+`"`)) {
		if w.short {
			return len(p) - 1, nil
		}
		return 0, errors.New("output failed")
	}
	n, err := w.Buffer.Write(p)
	if w.cancelAfterChange != nil && strings.HasPrefix(s, "change ") {
		w.cancelAfterChange()
	}
	if w.writes != nil {
		w.writes <- s
	}
	return n, err
}

func TestSlotWatchCancelBeforeWriteReturnsDoesNotAcknowledge(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uri, done := fakeSlotServer(t, func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, "+OK "+watchEpoch+" 0\r\n"+slotWireChange(1)); err != nil {
			return err
		}
		if err := expectSlotLine(r, "UNWATCH"); err != nil {
			return err
		}
		_, err := io.WriteString(conn, "+OK\r\n")
		return err
	})
	out := &slotOutput{cancelAfterChange: cancel}
	if err := runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watchOptions{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 2}, console{}, out); err != nil {
		t.Fatal(err)
	}
	waitSlotServer(t, done)
}

func TestPartitionedSlotWatchWire(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	watch, err := parseWatchArgs([]string{"world", "--slot", "consumer", "--partition", "0,2"}, false)
	if err != nil {
		t.Fatal(err)
	}
	start := watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":0\r\n")
	uri, done := fakeWatchServer(t, "WATCH world SLOT 'consumer' PARTITION 0, 2", func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, start+fixtureProgressWire(1)); err != nil {
			return err
		}
		if err := expectSlotLine(r, "ACK 1"); err != nil {
			return err
		}
		cancel()
		if err := expectSlotLine(r, "UNWATCH"); err != nil {
			return err
		}
		_, err := io.WriteString(conn, "+OK\r\n")
		return err
	})
	var out bytes.Buffer
	if err := runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watch, console{}, &out); err != nil {
		t.Fatal(err)
	}
	waitSlotServer(t, done)
	if !strings.Contains(out.String(), "progress "+watchEpoch+":1") {
		t.Fatal(out.String())
	}
}

func TestWatchPartitionArguments(t *testing.T) {
	for _, bad := range []string{"", "0,", "-1", "256", "0,00", "x"} {
		if _, err := parseWatchArgs([]string{"world", "--slot", "consumer", "--partition", bad}, false); err == nil {
			t.Errorf("accepted partition %q", bad)
		}
	}
	if _, err := parseWatchArgs([]string{"world", "--partition", "1"}, false); err == nil {
		t.Fatal("accepted a partition without a slot")
	}
}

func TestShowSlotPartitionsWire(t *testing.T) {
	const null = "_\r\n"
	const statement = "SHOW SLOTS ON world"
	first := watchWireMap("partition", ":0\r\n", "acked", ":5\r\n", "attached", "#t\r\n",
		"peer", watchWireBulk("127.0.0.1:1234"), "last_ack_ms", ":11\r\n")
	slot := func(secondID string) string {
		second := watchWireMap("partition", secondID, "acked", ":2\r\n", "attached", "#f\r\n", "peer", null, "last_ack_ms", null)
		filters := watchWireMap("area", null, "columns", null, "column_ids", null, "no_before", "#f\r\n", "chunks", "#f\r\n", "areas", null)
		return "*1\r\n" + watchWireMap("table", watchWireBulk("world"), "name", watchWireBulk("consumer"), "epoch", watchWireBulk(watchEpoch),
			"acked", ":2\r\n", "revision", ":6\r\n", "lag_revisions", ":4\r\n", "retained_bytes", ":100\r\n",
			"attached", "#t\r\n", "peer", watchWireBulk("127.0.0.1:1234"), "last_ack_ms", ":11\r\n", "lost", "#f\r\n",
			"lost_reason", null, "filters", filters, "owner", null, "partitions", "*2\r\n"+first+second)
	}
	checkAdminReply(t, statement, slot(":1\r\n"),
		"partition = 0, acked = 5, attached = true, peer = 127.0.0.1:1234, last_ack_ms = 11\n    2) partition = 1, acked = 2, attached = false, peer = NULL, last_ack_ms = NULL",
		`"partitions":[{"partition":0,"acked":5,"attached":true,"peer":"127.0.0.1:1234","last_ack_ms":11},{"partition":1,"acked":2,"attached":false,"peer":null,"last_ack_ms":null}]`)
	checkBadAdminReply(t, statement, slot(":0\r\n"), "invalid partition number")
}

func TestSlotWatchAcknowledgesAfterPrinting(t *testing.T) {
	for _, json := range []bool{false, true} {
		t.Run(fmt.Sprint(json), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out := &slotOutput{blocked: make(chan struct{}), release: make(chan struct{})}
			command := make(chan string, 1)
			uri, done := fakeSlotServer(t, func(conn net.Conn, r *bufio.Reader) error {
				_, err := io.WriteString(conn, "+OK "+watchEpoch+" 0\r\n"+slotWireSchema(1)+slotWireChange(1))
				if err != nil {
					return err
				}
				line, err := r.ReadString('\n')
				command <- line
				if err != nil || line != "ACK 1\r\n" {
					return fmt.Errorf("ACK: %q %v", line, err)
				}
				cancel()
				if err = expectSlotLine(r, "UNWATCH"); err != nil {
					return err
				}
				_, err = io.WriteString(conn, "+OK\r\n")
				return err
			})
			result := make(chan error, 1)
			blocked := out.blocked
			go func() {
				result <- runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watchOptions{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1, json: json}, console{}, out)
			}()
			select {
			case <-blocked:
			case <-time.After(3 * time.Second):
				t.Fatal("change output was not reached")
			}
			select {
			case line := <-command:
				t.Fatalf("acknowledged before change output completed: %q", line)
			default:
			}
			close(out.release)
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			waitSlotServer(t, done)
		})
	}
}

func TestSlotWatchBatchesAndFlushesOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := &slotOutput{writes: make(chan string, 8)}
	uri, done := fakeSlotServer(t, func(conn net.Conn, r *bufio.Reader) error {
		_, err := io.WriteString(conn, "+OK "+watchEpoch+" 0\r\n"+slotWireSchema(1)+slotWireChange(1)+slotWireSchema(2)+slotWireChange(2))
		if err != nil {
			return err
		}
		if err = expectSlotLine(r, "ACK 2"); err != nil {
			return err
		}
		if _, err = io.WriteString(conn, slotWireChange(3)); err != nil {
			return err
		}
		if err = waitSlotOutput(out.writes, "change revision 3 "); err != nil {
			return err
		}
		// Receiving output precedes the pending-state update. Wait for its
		// reader to process another schema frame before cancelling.
		if _, err = io.WriteString(conn, slotWireSchema(4)); err != nil {
			return err
		}
		if err = waitSlotOutput(out.writes, "schema "+watchEpoch+":4 "); err != nil {
			return err
		}
		cancel()
		if err = expectSlotLine(r, "ACK 3"); err != nil {
			return err
		}
		if err = expectSlotLine(r, "UNWATCH"); err != nil {
			return err
		}
		_, err = io.WriteString(conn, "+OK\r\n")
		return err
	})
	if err := runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, watchOptions{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 2}, console{}, out); err != nil {
		t.Fatal(err)
	}
	waitSlotServer(t, done)
}

func TestSlotWatchOutputFailureDoesNotAcknowledge(t *testing.T) {
	for _, json := range []bool{false, true} {
		for _, kind := range []string{"start", "schema", "change"} {
			for _, short := range []bool{false, true} {
				t.Run(fmt.Sprintf("json=%t/%s/short=%t", json, kind, short), func(t *testing.T) {
					uri, done := fakeSlotServer(t, func(conn net.Conn, r *bufio.Reader) error {
						if _, err := io.WriteString(conn, "+OK "+watchEpoch+" 0\r\n"+slotWireSchema(1)+slotWireChange(1)); err != nil {
							return err
						}
						line, err := r.ReadString('\n')
						if line != "" || err == nil {
							return fmt.Errorf("command after failed output: %q %v", line, err)
						}
						return nil
					})
					out := &slotOutput{failType: kind, short: short}
					err := runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second}, watchOptions{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1, json: json}, console{}, out)
					if err == nil || (short && !errors.Is(err, io.ErrShortWrite)) || (!short && !strings.Contains(err.Error(), "output failed")) {
						t.Fatalf("output error: %v", err)
					}
					waitSlotServer(t, done)
				})
			}
		}
	}
}

func TestSlotWatchReportsAckError(t *testing.T) {
	uri, done := fakeSlotServer(t, func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, "+OK "+watchEpoch+" 0\r\n"+slotWireChange(1)); err != nil {
			return err
		}
		if err := expectSlotLine(r, "ACK 1"); err != nil {
			return err
		}
		_, err := io.WriteString(conn, "-ERR INVALID_ARGUMENT acknowledgement too high\r\n")
		return err
	})
	err := runWatch(t.Context(), globalOptions{URI: uri, Timeout: time.Second}, watchOptions{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1}, console{}, &bytes.Buffer{})
	var serverErr *chunkclient.ServerError
	if !errors.As(err, &serverErr) || serverErr.Code != "INVALID_ARGUMENT" {
		t.Fatalf("ACK error: %v", err)
	}
	waitSlotServer(t, done)
}

func waitSlotOutput(writes <-chan string, want string) error {
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case line, ok := <-writes:
			if !ok {
				return fmt.Errorf("output ended before %q", want)
			}
			if strings.Contains(line, want) {
				return nil
			}
		case <-deadline.C:
			return fmt.Errorf("output did not contain %q", want)
		}
	}
}

func TestWatchBlockedOutputCancellationSendsUnwatch(t *testing.T) {
	for _, slot := range []bool{false, true} {
		for _, json := range []bool{false, true} {
			t.Run(fmt.Sprintf("slot=%t/json=%t", slot, json), func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				out := &slotOutput{blocked: make(chan struct{}), release: make(chan struct{})}
				blocked := out.blocked
				unwatched := make(chan struct{})
				options := watchOptions{table: "world", statement: "WATCH world", json: json, ackEvery: 1}
				if slot {
					options.statement += " SLOT 'consumer'"
					options.slot = "consumer"
				}
				uri, done := fakeWatchServer(t, options.statement, func(conn net.Conn, r *bufio.Reader) error {
					if _, err := io.WriteString(conn, "+OK "+watchEpoch+" 0\r\n"+slotWireChange(1)); err != nil {
						return err
					}
					if err := expectSlotLine(r, "UNWATCH"); err != nil {
						return err
					}
					close(unwatched)
					_, err := io.WriteString(conn, "+OK\r\n")
					return err
				})
				result := make(chan error, 1)
				go func() {
					result <- runWatch(ctx, globalOptions{URI: uri, Timeout: time.Second}, options, console{}, out)
				}()
				select {
				case <-blocked:
				case <-time.After(3 * time.Second):
					close(out.release)
					t.Fatal("change output was not reached")
				}
				cancel()
				select {
				case <-unwatched:
				case <-time.After(time.Second):
					t.Error("UNWATCH waited for blocked stdout")
				}
				close(out.release)
				select {
				case err := <-result:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("watch did not finish after stdout was released")
				}
				waitSlotServer(t, done)
			})
		}
	}
}

// failingWatchStream allows control writes to fail independently of reads,
// without relying on when a kernel reports a TCP reset.
type failingWatchStream struct {
	pushes      []chunkclient.Value
	failure     error
	failCommand string
	finished    chan struct{}
}

func (s *failingWatchStream) ReadWatch() (chunkclient.Value, error) {
	if len(s.pushes) != 0 {
		push := s.pushes[0]
		s.pushes = s.pushes[1:]
		return push, nil
	}
	<-s.finished
	return chunkclient.Value{}, net.ErrClosed
}
func (s *failingWatchStream) AckWatch(uint64) error {
	if s.failCommand == "ACK" {
		return s.failure
	}
	return nil
}
func (s *failingWatchStream) EndWatch() error { close(s.finished); return s.failure }
func (s *failingWatchStream) Close() error    { close(s.finished); return nil }

func TestWatchCancelReportsFinalWriteError(t *testing.T) {
	for _, command := range []string{"ACK", "UNWATCH"} {
		t.Run(command, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			kind := "change"
			if command == "ACK" {
				kind = "resync"
			}
			stream := &failingWatchStream{failure: errors.New("final control write failed"), failCommand: command, finished: make(chan struct{})}
			change := watchPush("change", watchInt("123"), chunkclient.Value{Kind: chunkclient.KindNull}, watchInt("1"), watchArray(watchArray(watchInt("0"), watchInt("0"), chunkclient.Value{Kind: chunkclient.KindNull}, watchArray(watchInt("7")))))
			stream.pushes = []chunkclient.Value{change}
			if command == "ACK" {
				stream.pushes = append(stream.pushes, watchPush("resync"))
			}
			out := &slotOutput{blockType: kind, blocked: make(chan struct{}), release: make(chan struct{})}
			blocked := out.blocked
			result := make(chan error, 1)
			go func() {
				result <- consumeWatch(ctx, watchOptions{slot: "consumer", ackEvery: 2}, stream, out, map[watchSchemaKey][]chunkclient.Column{{version: 1}: {{Name: "v", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnUnsigned, Size: 8}}}}, nil)
			}()
			select {
			case <-blocked:
			case <-time.After(3 * time.Second):
				close(out.release)
				t.Fatal("output was not reached")
			}
			cancel()
			select {
			case <-stream.finished:
			case <-time.After(time.Second):
				t.Error("final control write waited for stdout")
			}
			close(out.release)
			select {
			case err := <-result:
				if !errors.Is(err, stream.failure) || !strings.Contains(err.Error(), command+":") {
					t.Fatalf("final %s error: %v", command, err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("watch did not finish")
			}
		})
	}
}

func TestMultiAreaSlotWire(t *testing.T) {
	const null = "_\r\n"
	const first = "*4\r\n:-1\r\n:0\r\n:0\r\n:0\r\n"
	const second = "*4\r\n:3\r\n:3\r\n:3\r\n:3\r\n"
	for _, tc := range []struct {
		json  bool
		areas string
		want  string
		exit  int
	}{
		{false, first + second, "area = NULL\n    areas:\n      1) [-1, 0, 0, 0]\n      2) [3, 3, 3, 3]", 0},
		{true, first + second, `"area":null,"areas":[[-1,0,0,0],[3,3,3,3]]`, 0},
		{true, first + "*2\r\n:3\r\n:3\r\n", "invalid", 1},
		{false, second + first, "unordered area bounds", 1},
	} {
		filters := watchWireMap("area", null, "areas", "*2\r\n"+tc.areas, "column_ids", null, "columns", null,
			"no_before", "#f\r\n", "chunks", "#f\r\n")
		slot := watchWireMap("table", watchWireBulk("world"), "name", watchWireBulk("consumer"), "epoch", watchWireBulk(watchEpoch),
			"acked", ":0\r\n", "retained_bytes", ":0\r\n", "lost", "#f\r\n", "filters", filters)
		uri, done := fakeMigrationServer(t, []string{"SHOW SLOTS ON world"}, []string{"*1\r\n" + slot})
		args := []string{"--uri", uri}
		if tc.json {
			args = append(args, "--json")
		}
		var stdout, stderr bytes.Buffer
		code := run(append(args, "SHOW SLOTS ON world"), strings.NewReader(""), &stdout, &stderr)
		waitSlotServer(t, done)
		if code != tc.exit || code == 0 && (!strings.Contains(stdout.String(), tc.want) || stderr.Len() != 0) ||
			code != 0 && (!strings.Contains(stderr.String(), tc.want) || stdout.Len() != 0) {
			t.Fatal(code, stdout.String(), stderr.String())
		}
	}
}
