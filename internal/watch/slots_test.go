package watch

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
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

// Two changes leave a partial batch. A complete progress write reaches its
// threshold, while a failed/short progress write must never publish that ACK.
func TestSlotWatchProgressCompletesBatch(t *testing.T) {
	for _, jsonOutput := range []bool{false, true} {
		for _, outcome := range []string{"complete", "failed", "short"} {
			t.Run(fmt.Sprintf("json=%t/%s", jsonOutput, outcome), func(t *testing.T) {
				uri, done := testwire.ServeSlot(t, func(conn net.Conn, r *bufio.Reader) error {
					if _, err := io.WriteString(conn, "+OK "+testwire.Epoch+" 0\r\n"+testwire.SlotSchema(1)+testwire.SlotChange(1)+testwire.SlotChange(2)+testwire.Progress(2)); err != nil {
						return err
					}
					if outcome == "complete" {
						return testwire.ExpectLine(r, "ACK 2")
					}
					line, err := r.ReadString('\n')
					if err != io.EOF || line != "" {
						return fmt.Errorf("ACK before complete progress write: %q %v", line, err)
					}
					return nil
				})
				out := &testwire.SlotOutput{}
				if outcome != "complete" {
					out.FailType = "progress"
					out.Short = outcome == "short"
				}
				err := Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, Options{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 3, json: jsonOutput, noReconnect: true}, cliout.Console{}, out)
				if outcome == "complete" {
					if !errors.Is(err, io.EOF) {
						t.Fatal(err)
					}
				} else if err == nil || !(strings.Contains(err.Error(), "output failed") || strings.Contains(err.Error(), "short write")) {
					t.Fatal(err)
				}
				testwire.Wait(t, done)
			})
		}
	}
}

func TestSlotWatchCancelBeforeWriteReturnsDoesNotAcknowledge(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	uri, done := testwire.ServeSlot(t, func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, "+OK "+testwire.Epoch+" 0\r\n"+testwire.SlotChange(1)); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, "UNWATCH"); err != nil {
			return err
		}
		_, err := io.WriteString(conn, "+OK\r\n")
		return err
	})
	out := &testwire.SlotOutput{CancelAfterChange: cancel}
	if err := Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, Options{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 2}, cliout.Console{}, out); err != nil {
		t.Fatal(err)
	}
	testwire.Wait(t, done)
}

func TestPartitionedSlotWatchWire(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	watch, err := parseWatchArgs([]string{"world", "--slot", "consumer", "--partition", "0,2", "--no-reconnect"}, false)
	if err != nil {
		t.Fatal(err)
	}
	start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":0\r\n")
	uri, done := testwire.ServeWatch(t, "WATCH world SLOT 'consumer' PARTITION 0, 2", func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, start+testwire.Progress(1)); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, "ACK 1"); err != nil {
			return err
		}
		cancel()
		if err := testwire.ExpectLine(r, "UNWATCH"); err != nil {
			return err
		}
		_, err := io.WriteString(conn, "+OK\r\n")
		return err
	})
	var out bytes.Buffer
	if err := Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, &out); err != nil {
		t.Fatal(err)
	}
	testwire.Wait(t, done)
	if !strings.Contains(out.String(), "progress "+testwire.Epoch+":1") {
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

func TestSlotWatchAcknowledgesAfterPrinting(t *testing.T) {
	for _, json := range []bool{false, true} {
		t.Run(fmt.Sprint(json), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out := &testwire.SlotOutput{Blocked: make(chan struct{}), Release: make(chan struct{})}
			command := make(chan string, 1)
			uri, done := testwire.ServeSlot(t, func(conn net.Conn, r *bufio.Reader) error {
				_, err := io.WriteString(conn, "+OK "+testwire.Epoch+" 0\r\n"+testwire.SlotSchema(1)+testwire.SlotChange(1))
				if err != nil {
					return err
				}
				line, err := r.ReadString('\n')
				command <- line
				if err != nil || line != "ACK 1\r\n" {
					return fmt.Errorf("ACK: %q %v", line, err)
				}
				cancel()
				if err = testwire.ExpectLine(r, "UNWATCH"); err != nil {
					return err
				}
				_, err = io.WriteString(conn, "+OK\r\n")
				return err
			})
			result := make(chan error, 1)
			blocked := out.Blocked
			go func() {
				result <- Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, Options{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1, json: json}, cliout.Console{}, out)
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
			close(out.Release)
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			testwire.Wait(t, done)
		})
	}
}

func TestSlotWatchBatchesAndFlushesOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := &testwire.SlotOutput{Writes: make(chan string, 8)}
	uri, done := testwire.ServeSlot(t, func(conn net.Conn, r *bufio.Reader) error {
		_, err := io.WriteString(conn, "+OK "+testwire.Epoch+" 0\r\n"+testwire.SlotSchema(1)+testwire.SlotChange(1)+testwire.SlotSchema(2)+testwire.SlotChange(2))
		if err != nil {
			return err
		}
		if err = testwire.ExpectLine(r, "ACK 2"); err != nil {
			return err
		}
		if _, err = io.WriteString(conn, testwire.SlotChange(3)); err != nil {
			return err
		}
		if err = testwire.WaitOutput(out.Writes, "change revision 3 "); err != nil {
			return err
		}
		// Receiving output precedes the pending-state update. Wait for its
		// reader to process another schema frame before cancelling.
		if _, err = io.WriteString(conn, testwire.SlotSchema(4)); err != nil {
			return err
		}
		if err = testwire.WaitOutput(out.Writes, "schema "+testwire.Epoch+":4 "); err != nil {
			return err
		}
		cancel()
		if err = testwire.ExpectLine(r, "ACK 3"); err != nil {
			return err
		}
		if err = testwire.ExpectLine(r, "UNWATCH"); err != nil {
			return err
		}
		_, err = io.WriteString(conn, "+OK\r\n")
		return err
	})
	if err := Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, Options{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 2}, cliout.Console{}, out); err != nil {
		t.Fatal(err)
	}
	testwire.Wait(t, done)
}

func TestSlotWatchOutputFailureDoesNotAcknowledge(t *testing.T) {
	for _, json := range []bool{false, true} {
		for _, kind := range []string{"start", "schema", "change"} {
			for _, short := range []bool{false, true} {
				t.Run(fmt.Sprintf("json=%t/%s/short=%t", json, kind, short), func(t *testing.T) {
					uri, done := testwire.ServeSlot(t, func(conn net.Conn, r *bufio.Reader) error {
						if _, err := io.WriteString(conn, "+OK "+testwire.Epoch+" 0\r\n"+testwire.SlotSchema(1)+testwire.SlotChange(1)); err != nil {
							return err
						}
						line, err := r.ReadString('\n')
						if line != "" || err == nil {
							return fmt.Errorf("command after failed output: %q %v", line, err)
						}
						return nil
					})
					out := &testwire.SlotOutput{FailType: kind, Short: short}
					err := Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, Options{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1, json: json}, cliout.Console{}, out)
					if err == nil || (short && !errors.Is(err, io.ErrShortWrite)) || (!short && !strings.Contains(err.Error(), "output failed")) {
						t.Fatalf("output error: %v", err)
					}
					testwire.Wait(t, done)
				})
			}
		}
	}
}

func TestSlotWatchReportsAckError(t *testing.T) {
	uri, done := testwire.ServeSlot(t, func(conn net.Conn, r *bufio.Reader) error {
		if _, err := io.WriteString(conn, "+OK "+testwire.Epoch+" 0\r\n"+testwire.SlotChange(1)); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, "ACK 1"); err != nil {
			return err
		}
		_, err := io.WriteString(conn, "-ERR INVALID_ARGUMENT acknowledgement too high\r\n")
		return err
	})
	err := Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, Options{table: "world", statement: "WATCH world SLOT 'consumer'", slot: "consumer", ackEvery: 1}, cliout.Console{}, &bytes.Buffer{})
	var serverErr *chunkclient.ServerError
	if !errors.As(err, &serverErr) || serverErr.Code != "INVALID_ARGUMENT" {
		t.Fatalf("ACK error: %v", err)
	}
	testwire.Wait(t, done)
}

func TestSlotWatchAdmissionRefusalAllowsNextACK(t *testing.T) {
	const statement = "WATCH world SLOT 'consumer'"
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{{Command: "DESCRIBE world", Reply: testwire.LegacyDescribe()}},
		{{Command: statement, Reply: "+OK " + testwire.Epoch + " 0\r\n" + testwire.SlotChange(1)},
			{Command: "ACK 1", Reply: "-ERR BUSY reason=user_admission_memory refused\r\n" + testwire.SlotChange(2)},
			{Command: "ACK 2", Reply: "-ERR BUSY reason=reply_budget terminal\r\n"}},
	})
	var out, failure bytes.Buffer
	err := Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, Options{table: "world", statement: statement, slot: "consumer", ackEvery: 1},
		cliout.Console{Out: &failure}, &out)
	testwire.Wait(t, done)
	if !connect.HasServerReason(err, "BUSY", "reply_budget") || !strings.Contains(failure.String(), "ACK: BUSY reason=user_admission_memory") || !strings.Contains(out.String(), "change revision 2 ") {
		t.Fatal(err, out.String(), failure.String())
	}
}

func TestWatchBlockedOutputCancellationSendsUnwatch(t *testing.T) {
	for _, slot := range []bool{false, true} {
		for _, json := range []bool{false, true} {
			t.Run(fmt.Sprintf("slot=%t/json=%t", slot, json), func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				out := &testwire.SlotOutput{Blocked: make(chan struct{}), Release: make(chan struct{})}
				blocked := out.Blocked
				unwatched := make(chan struct{})
				options := Options{table: "world", statement: "WATCH world", json: json, ackEvery: 1}
				if slot {
					options.statement += " SLOT 'consumer'"
					options.slot = "consumer"
				}
				uri, done := testwire.ServeWatch(t, options.statement, func(conn net.Conn, r *bufio.Reader) error {
					if _, err := io.WriteString(conn, "+OK "+testwire.Epoch+" 0\r\n"+testwire.SlotChange(1)); err != nil {
						return err
					}
					if err := testwire.ExpectLine(r, "UNWATCH"); err != nil {
						return err
					}
					close(unwatched)
					_, err := io.WriteString(conn, "+OK\r\n")
					return err
				})
				result := make(chan error, 1)
				go func() {
					result <- Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, options, cliout.Console{}, out)
				}()
				select {
				case <-blocked:
				case <-time.After(3 * time.Second):
					close(out.Release)
					t.Fatal("change output was not reached")
				}
				cancel()
				select {
				case <-unwatched:
				case <-time.After(time.Second):
					t.Error("UNWATCH waited for blocked stdout")
				}
				close(out.Release)
				select {
				case err := <-result:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("watch did not finish after stdout was released")
				}
				testwire.Wait(t, done)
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

func (s *failingWatchStream) Close() error { close(s.finished); return nil }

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
			change := watchPush("change", testwire.IntValue("123"), chunkclient.Value{Kind: chunkclient.KindNull}, testwire.IntValue("1"), testwire.ArrayValue(testwire.ArrayValue(testwire.IntValue("0"), testwire.IntValue("0"), chunkclient.Value{Kind: chunkclient.KindNull}, testwire.ArrayValue(testwire.IntValue("7")))))
			stream.pushes = []chunkclient.Value{change}
			if command == "ACK" {
				stream.pushes = append(stream.pushes, watchPush("resync"))
			}
			out := &testwire.SlotOutput{BlockType: kind, Blocked: make(chan struct{}), Release: make(chan struct{})}
			blocked := out.Blocked
			result := make(chan error, 1)
			go func() {
				result <- consumeWatch(ctx, Options{slot: "consumer", ackEvery: 2}, stream, out, map[watchSchemaKey][]chunkclient.Column{{version: 1}: {{Name: "v", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnUnsigned, Size: 8}}}}, nil)
			}()
			select {
			case <-blocked:
			case <-time.After(3 * time.Second):
				close(out.Release)
				t.Fatal("output was not reached")
			}
			cancel()
			select {
			case <-stream.finished:
			case <-time.After(time.Second):
				t.Error("final control write waited for stdout")
			}
			close(out.Release)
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
