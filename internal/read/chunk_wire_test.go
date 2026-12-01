package read_test

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	stmt "github.com/chunkdb/chunk-cli/v2/internal/statement"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestChunkModelReadWire(t *testing.T) {
	form := testwire.ModelForm(t)
	get := `GET CHUNK -1 2 0 FROM world`
	scan := `SCAN CHUNKS FROM world SINCE 3 WITH DATA`
	uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
		for _, statement := range []string{get, scan} {
			if err := testwire.ExpectLine(r, "DESCRIBE world"); err != nil {
				return err
			}
			if err := testwire.ExpectLine(r, statement); err != nil {
				return err
			}
			if _, err := io.WriteString(conn, testwire.ModelDescribe()); err != nil {
				return err
			}
			reply := testwire.Bulk(string(form))
			if statement == scan {
				reply = testwire.Map("chunks", "*2\r\n*5\r\n:-1\r\n:2\r\n:0\r\n:9\r\n"+testwire.Bulk(string(form))+"*5\r\n:0\r\n:0\r\n:1\r\n:10\r\n_\r\n", "more", "#f\r\n", "epoch", testwire.Bulk(testwire.Epoch), "position", ":10\r\n", "retained_deletion_floor", ":3\r\n")
			}
			if _, err := io.WriteString(conn, reply); err != nil {
				return err
			}
		}
		return nil
	})
	client, err := testwire.Connect(connect.Options{URI: uri, Timeout: 2 * time.Second}, cliout.Console{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for _, statement := range []string{get, scan} {
		var out bytes.Buffer
		if err := stmt.Execute(client, nil, statement, stmt.Options{JSON: true, Blocks: true}, &out, cliout.Console{}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), `"chunk_columns":{"flag":true,"label":null}`) || !strings.Contains(out.String(), `"z":0`) {
			t.Fatal(out.String())
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestGetChunkNull(t *testing.T) {
	describe := testwire.Map("table", testwire.Bulk("world"), "version", ":1\r\n", "chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n", "options", "%0\r\n", "columns", "*1\r\n"+testwire.SlotColumn())
	for _, tc := range []struct {
		name    string
		options stmt.Options
		want    string
	}{
		{"human", stmt.Options{}, "(null)\n"},
		{"blocks", stmt.Options{Blocks: true}, "(null)\n"},
		{"json", stmt.Options{JSON: true}, "null\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri, done := testwire.Script(t, []string{"DESCRIBE world", "GET CHUNK 0 0 FROM world"}, []string{describe, "_\r\n"})
			client, err := testwire.Connect(connect.Options{URI: uri, Timeout: time.Second}, cliout.Console{})
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = stmt.Execute(client, nil, "GET CHUNK 0 0 FROM world", tc.options, &out, cliout.Console{})
			_ = client.Close()
			if serverErr := <-done; serverErr != nil {
				t.Fatal(serverErr)
			}
			if err != nil || out.String() != tc.want {
				t.Fatalf("got %q, %v; want %q", out.String(), err, tc.want)
			}
		})
	}
}

func TestGetChunkVersionedEmpty(t *testing.T) {
	describe := testwire.Map("table", testwire.Bulk("world"), "version", ":1\r\n", "chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n", "options", "%0\r\n", "columns", "*1\r\n"+testwire.SlotColumn())
	descriptor := make([]byte, 28)
	for i, value := range []uint32{1, 1, 8, 0, 4, 0, 0} {
		binary.LittleEndian.PutUint32(descriptor[4*i:], value)
	}
	form := testwire.ChunkForm(1, 7, []uint16{1, 2, 6}, [][]byte{{0}, {0, 0, 0, 0}, descriptor})
	uri, done := testwire.Script(t, []string{"DESCRIBE world", "GET CHUNK 0 0 FROM world"}, []string{describe, testwire.Bulk(string(form))})
	client, err := testwire.Connect(connect.Options{URI: uri, Timeout: time.Second}, cliout.Console{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = stmt.Execute(client, nil, "GET CHUNK 0 0 FROM world", stmt.Options{JSON: true, Blocks: true}, &out, cliout.Console{})
	_ = client.Close()
	if serverErr := <-done; serverErr != nil {
		t.Fatal(serverErr)
	}
	if err != nil || !strings.Contains(out.String(), `"version":7`) || !strings.Contains(out.String(), `"present":0`) {
		t.Fatalf("empty form lost: %q, %v", out.String(), err)
	}
}
