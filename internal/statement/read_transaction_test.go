package statement

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/read"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestAreaSemanticFailureClosesConnection(t *testing.T) {
	for _, inTxn := range []bool{false, true} {
		for _, defect := range []string{"cursor", "envelope", "form"} {
			t.Run(fmt.Sprintf("transaction=%t/%s", inTxn, defect), func(t *testing.T) {
				statement := "GET AREA 0 0 0 TO 1 0 0 FROM world LIMIT 2 WITH SCHEMA"
				page := testwire.Map("chunks", "*0\r\n", "more", "#t\r\n", "after", "_\r\n")
				if defect == "form" {
					page = testwire.Map("chunks", "*1\r\n*4\r\n:0\r\n:0\r\n:0\r\n"+testwire.Bulk("invalid form"), "more", "#f\r\n", "after", "_\r\n")
				}
				reply := "*2\r\n:7\r\n" + page
				if defect == "envelope" {
					reply = "*1\r\n:7\r\n"
				}
				hello := strings.Replace(testwire.Hello(), "%8\r\n", "%9\r\n", 1) + testwire.Bulk("features") + "*1\r\n" + testwire.Bulk("area_paging")
				uri, done := testwire.Serve(t, func(conn net.Conn, reader *bufio.Reader) error {
					if inTxn {
						if err := testwire.ExpectLine(reader, "BEGIN"); err != nil {
							return err
						}
						if _, err := io.WriteString(conn, "+OK\r\n"); err != nil {
							return err
						}
						if err := testwire.ExpectLine(reader, "SET BLOCK 0 0 0 IN world n=1"); err != nil {
							return err
						}
						if _, err := io.WriteString(conn, "_\r\n"); err != nil {
							return err
						}
					}
					if err := testwire.ExpectLine(reader, "DESCRIBE world"); err != nil {
						return err
					}
					if err := testwire.ExpectLine(reader, statement); err != nil {
						return err
					}
					if _, err := io.WriteString(conn, testwire.ModelDescribe()+reply); err != nil {
						return err
					}
					if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
						return fmt.Errorf("malformed socket was reused: %v", err)
					}
					return nil
				}, hello)
				client, err := testwire.Connect(connect.Options{URI: uri, Timeout: 2 * time.Second}, cliout.Console{})
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				var txn *Transaction
				if inTxn {
					txn = &Transaction{}
				}
				var out bytes.Buffer
				if inTxn {
					if err := Execute(client, txn, "BEGIN", Options{}, &out, cliout.Console{}); err != nil {
						t.Fatal(err)
					}
					if err := Execute(client, txn, "SET BLOCK 0 0 0 IN world n=1", Options{}, &out, cliout.Console{}); err != nil {
						t.Fatal(err)
					}
				}
				out.Reset()
				err = Execute(client, txn, statement, Options{}, &out, cliout.Console{})
				if !read.IsMalformedAreaReply(err) || client.Broken() == nil || out.Len() != 0 || inTxn && txn.open {
					t.Fatal(out.String(), err, client.Broken(), txn)
				}
				if inTxn {
					if err := Execute(client, txn, "COMMIT", Options{}, &out, cliout.Console{}); err == nil {
						t.Fatal("malformed read allowed COMMIT")
					}
				} else if _, err := client.Do("PING"); err == nil {
					t.Fatal("malformed connection reused")
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestGetChunkNullTransactionAndExport(t *testing.T) {
	describe := testwire.Map("table", testwire.Bulk("world"), "version", ":1\r\n", "chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n", "options", "%0\r\n", "columns", "*1\r\n"+testwire.SlotColumn())
	t.Run("transaction", func(t *testing.T) {
		uri, done := testwire.Script(t, []string{"DESCRIBE world", "GET CHUNK 0 0 FROM world"}, []string{describe, "_\r\n"})
		client, err := testwire.Connect(connect.Options{URI: uri, Timeout: time.Second}, cliout.Console{})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = Execute(client, &Transaction{open: true}, "GET CHUNK 0 0 FROM world", Options{}, &out, cliout.Console{})
		_ = client.Close()
		if serverErr := <-done; serverErr != nil {
			t.Fatal(serverErr)
		}
		if err != nil || out.String() != "(null)\n" {
			t.Fatalf("read confused with queued write: %q, %v", out.String(), err)
		}
	})
	t.Run("export", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "chunk.bin")
		original := []byte("existing form")
		if err := os.WriteFile(file, original, 0600); err != nil {
			t.Fatal(err)
		}
		uri, done := testwire.Script(t, []string{"GET CHUNK 0 0 FROM world"}, []string{"_\r\n"})
		client, err := testwire.Connect(connect.Options{URI: uri, Timeout: time.Second}, cliout.Console{})
		if err != nil {
			t.Fatal(err)
		}
		err = Execute(client, nil, "GET CHUNK 0 0 FROM world", Options{Out: file}, &bytes.Buffer{}, cliout.Console{})
		_ = client.Close()
		if serverErr := <-done; serverErr != nil {
			t.Fatal(serverErr)
		}
		saved, readErr := os.ReadFile(file)
		if err == nil || !strings.Contains(err.Error(), "--out needs a reply of bytes") || readErr != nil || !bytes.Equal(saved, original) {
			t.Fatalf("export: %v, %v, %q", err, readErr, saved)
		}
	})
}
