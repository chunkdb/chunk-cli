package testwire

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func Script(t *testing.T, commands, replies []string) (string, <-chan error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer listener.Close()
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		r := bufio.NewReader(conn)
		if err := ExpectLine(r, "HELLO 3"); err != nil {
			done <- err
			return
		}
		hello := Map("protocol", ":3\r\n", "server_version", Bulk("2.0"), "max_line_bytes", ":1048576\r\n", "max_parameters", ":1024\r\n", "max_area_chunks", ":4096\r\n", "max_response_bytes", ":67108864\r\n", "max_scan_limit", ":4096\r\n", "server_signature", "_\r\n")
		if _, err := io.WriteString(conn, hello); err != nil {
			done <- err
			return
		}
		for i, command := range commands {
			if err := ExpectLine(r, command); err != nil {
				done <- err
				return
			}
			if _, err := io.WriteString(conn, replies[i]); err != nil {
				done <- err
				return
			}
		}
		line, err := r.ReadString('\n')
		if !errors.Is(err, io.EOF) || line != "" {
			done <- fmt.Errorf("unexpected later command %q, %v", line, err)
			return
		}
		done <- nil
	}()
	t.Cleanup(func() { listener.Close() })
	return "chunk://" + listener.Addr().String() + "/", done
}

func Serve(t *testing.T, flow func(net.Conn, *bufio.Reader) error, hello ...string) (string, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	t.Cleanup(cancel)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	done := make(chan error, 1)
	go func() {
		defer listener.Close()
		conn, err := listener.Accept()
		if err != nil {
			done <- err
			return
		}
		defer conn.Close()
		deadline, _ := ctx.Deadline()
		conn.SetDeadline(deadline)
		r := bufio.NewReader(conn)
		if err = ExpectLine(r, "HELLO 3"); err == nil {
			reply := Hello()
			if len(hello) != 0 {
				reply = hello[0]
			}
			_, err = io.WriteString(conn, reply)
		}
		if err == nil {
			err = flow(conn, r)
		}
		done <- err
	}()
	return "chunk://" + listener.Addr().String() + "/", done
}

type Exchange struct{ Command, Reply string }

// ServeExchanges assigns sessions in connection order. A watch can keep its
// stream open while the client checks metadata on another connection.
func ServeExchanges(t *testing.T, sessions [][]Exchange) (string, <-chan error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	done := make(chan error, 1)
	go func() {
		defer listener.Close()
		var workers sync.WaitGroup
		var first sync.Once
		var failure error
		fail := func(err error) {
			first.Do(func() {
				failure = err
				listener.Close()
			})
		}
		for _, session := range sessions {
			conn, err := listener.Accept()
			if err != nil {
				fail(err)
				break
			}
			workers.Go(func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(4 * time.Second))
				r := bufio.NewReader(conn)
				if len(session) == 0 || !strings.HasPrefix(session[0].Command, "HELLO 3") {
					session = append([]Exchange{{Command: "HELLO 3", Reply: Hello()}}, session...)
				}
				for _, exchange := range session {
					if exchange.Command == "" {
						if b, err := r.ReadByte(); !errors.Is(err, io.EOF) {
							fail(fmt.Errorf("expected client to disconnect without sending another statement, got %q: %v", b, err))
						}
						return
					}
					if err := ExpectLine(r, exchange.Command); err != nil {
						fail(err)
						return
					}
					if _, err := io.WriteString(conn, exchange.Reply); err != nil {
						fail(err)
						return
					}
				}
			})
		}
		workers.Wait()
		done <- failure
	}()
	return "chunk://" + listener.Addr().String() + "/", done
}

// ServeSlot performs the ordinary DESCRIBE connection followed by the
// dedicated stream connection, then lets a test check its wire commands.
func ServeSlot(t *testing.T, stream func(net.Conn, *bufio.Reader) error) (string, <-chan error) {
	t.Helper()
	return ServeWatch(t, "WATCH world SLOT 'consumer'", stream)
}

func ServeWatch(t *testing.T, statement string, stream func(net.Conn, *bufio.Reader) error, helloWire ...string) (string, <-chan error) {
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
			if err = ExpectLine(r, "HELLO 3"); err != nil {
				done <- err
				return
			}
			hello := Hello()
			if len(helloWire) != 0 {
				hello = helloWire[0]
			}
			if _, err = io.WriteString(conn, hello); err != nil {
				done <- err
				return
			}
			if i == 0 {
				if err = ExpectLine(r, "DESCRIBE world"); err != nil {
					done <- err
					return
				}
				describe := Map("table", Bulk("world"), "version", ":1\r\n", "chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n", "options", "%0\r\n", "columns", "*1\r\n"+SlotColumn())
				if _, err = io.WriteString(conn, describe); err != nil {
					done <- err
					return
				}
				continue
			}
			if err = ExpectLine(r, statement); err != nil {
				done <- err
				return
			}
			done <- stream(conn, r)
		}
	}()
	t.Cleanup(func() { listener.Close() })
	return "chunk://" + listener.Addr().String() + "/", done
}

func ExpectLine(r *bufio.Reader, want string) error {
	line, err := r.ReadString('\n')
	if err != nil || line != want+"\r\n" {
		return fmt.Errorf("expected %q, got %q: %v", want, line, err)
	}
	return nil
}

func Wait(t *testing.T, done <-chan error) {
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
