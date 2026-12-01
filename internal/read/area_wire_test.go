package read_test

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	stmt "github.com/chunkdb/chunk-cli/v2/internal/statement"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestFilteredChunkReadsWire(t *testing.T) {
	coords := ":-1\r\n:2\r\n:0\r\n"
	form := testwire.Bulk(string(testwire.ModelForm(t)))
	entries := "*1\r\n*4\r\n" + coords + form
	page := testwire.Map("chunks", entries, "more", "#f\r\n", "after", "_\r\n")
	scan := testwire.Map("chunks", "*1\r\n*5\r\n"+coords+":9\r\n"+form, "more", "#f\r\n", "after", "_\r\n",
		"epoch", testwire.Bulk(testwire.Epoch), "position", ":9\r\n", "retained_deletion_floor", ":0\r\n")
	hello := strings.Replace(testwire.Hello(), "%8\r\n", "%9\r\n", 1) + testwire.Bulk("features") +
		"*2\r\n" + testwire.Bulk("area_paging") + testwire.Bulk("block_selection")
	const block = `"blocks":[{"x":-1,"y":2,"z":0,"values":{"n":7,"text":""}}]`
	for _, tc := range []struct{ statement, reply, prefix, block string }{
		{"GET AREA -1 2 0 TO -1 2 0 FROM world WHERE n = 7", entries, `[{"cx":-1,"cy":2,"cz":0,`, block},
		{"GET BLOCKS -1 2 0 TO -1 2 0 FROM world WITH SCHEMA LIMIT 1 WHERE n = 7", "*2\r\n:7\r\n" + page,
			`{"schema_version":7,"page":{"after":null,"chunks":[`, `"blocks":[{"values":{"n":7,"text":""},"x":-1,"y":2,"z":0}]`},
		{"SCAN CHUNKS FROM world BLOCKS -1 2 0 TO -1 2 0 WHERE n = 7 WITH DATA", scan, `{"chunks":[{"cx":-1,"cy":2,"cz":0,`, block},
	} {
		t.Run(tc.statement, func(t *testing.T) {
			uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
				if err := testwire.ExpectLine(r, "DESCRIBE world"); err != nil {
					return err
				}
				if err := testwire.ExpectLine(r, tc.statement); err != nil {
					return err
				}
				_, err := io.WriteString(conn, testwire.ModelDescribe()+tc.reply)
				return err
			}, hello)
			var out, failure bytes.Buffer
			code := cli.Run([]string{"--uri", uri, "--json", "--blocks", tc.statement}, strings.NewReader(""), &out, &failure)
			testwire.Wait(t, done)
			if code != 0 || failure.Len() != 0 || !strings.HasPrefix(out.String(), tc.prefix) || !strings.Contains(out.String(), tc.block) {
				t.Fatal(code, out.String(), failure.String())
			}
		})
	}
}

func TestScaledAreaCoordinatesWire(t *testing.T) {
	const statement = "GET AREA -1 0 -1 TO 0 0 -1 FROM world SCALE 2 USING MAX"
	describe := testwire.Map("table", testwire.Bulk("world"), "version", ":7\r\n", "columns", "*1\r\n"+testwire.Column("n", "u8", 1),
		"chunk", "*3\r\n:4\r\n:4\r\n:4\r\n", "large", "*3\r\n:4\r\n:4\r\n:4\r\n", "options", testwire.DescribeOptions(1048576),
		"epoch", testwire.Bulk(testwire.Epoch), "revision", ":9\r\n", "dims", ":3\r\n", "chunk_columns", "*0\r\n")

	// CKCF has a directory followed by presence, fixed bytes, block spans and scale.
	// Only sample (1, 1, 1) is present in the 2 x 2 x 2 sample grid.
	var spans []byte
	for _, field := range []uint32{1, 1, 8, 0, 8, 0, 0} {
		spans = binary.LittleEndian.AppendUint32(spans, field)
	}
	sections := []struct {
		kind uint16
		body []byte
	}{
		{1, []byte{0x80}},
		{2, []byte{0, 0, 0, 0, 0, 0, 0, 7}},
		{6, spans},
		{7, []byte{2, 0, 0, 0, 1, 0, 0, 0}},
	}
	form := make([]byte, 36+12*len(sections))
	copy(form, "CKCF")
	binary.LittleEndian.PutUint16(form[4:], 1)
	binary.LittleEndian.PutUint64(form[8:], 9)
	binary.LittleEndian.PutUint64(form[16:], 7)
	binary.LittleEndian.PutUint64(form[24:], 123)
	binary.LittleEndian.PutUint16(form[32:], uint16(len(sections)))
	for i, section := range sections {
		directory := form[36+12*i:]
		binary.LittleEndian.PutUint16(directory, section.kind)
		binary.LittleEndian.PutUint32(directory[4:], uint32(len(form)))
		binary.LittleEndian.PutUint32(directory[8:], uint32(len(section.body)))
		form = append(form, section.body...)
	}
	bulk := testwire.Bulk(string(form))
	reply := "*2\r\n*4\r\n:-1\r\n:0\r\n:-1\r\n" + bulk + "*4\r\n:0\r\n:0\r\n:-1\r\n" + bulk
	for _, mode := range []struct {
		flags                []string
		first, second, scale string
	}{
		{nil, "block -2 2 -2\n", "block 2 2 -2\n", "present = 1 of 8 blocks"},
		{[]string{"--json"}, `"x":-2,"y":2,"z":-2,"values":{"n":7}`, `"x":2,"y":2,"z":-2,"values":{"n":7}`, `"block_count":8,"scale":2,"reduction":"MAX"`},
	} {
		uri, done := testwire.Script(t, []string{"DESCRIBE world", statement}, []string{describe, reply})
		var out, failure bytes.Buffer
		args := append([]string{"--uri", uri, "--blocks"}, mode.flags...)
		code := cli.Run(append(args, statement), strings.NewReader(""), &out, &failure)
		testwire.Wait(t, done)
		if code != 0 || failure.Len() != 0 || !strings.Contains(out.String(), mode.first) ||
			!strings.Contains(out.String(), mode.second) || strings.Count(out.String(), mode.scale) != 2 {
			t.Fatal(code, out.String(), failure.String())
		}
	}
}

func TestAreaPageRequiresCapabilityBeforeRequest(t *testing.T) {
	uri, done := testwire.Serve(t, func(conn net.Conn, reader *bufio.Reader) error {
		if err := testwire.ExpectLine(reader, "PING"); err != nil {
			return err
		}
		_, err := io.WriteString(conn, "+PONG\r\n")
		return err
	})
	client, err := testwire.Connect(connect.Options{URI: uri, Timeout: 2 * time.Second}, cliout.Console{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var out bytes.Buffer
	err = stmt.Execute(client, nil, "GET AREA 0 0 TO 1 0 FROM world LIMIT 1", stmt.Options{}, &out, cliout.Console{})
	if err == nil || !strings.Contains(err.Error(), "does not support area_paging") || out.Len() != 0 {
		t.Fatal(out.String(), err)
	}
	if _, err := client.Do("PING"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAreaReplyBudgetRefusesPartialBodyAndCloses(t *testing.T) {
	for _, mode := range []string{"plain", "page", "compressed"} {
		t.Run(mode, func(t *testing.T) {
			statement := "GET AREA 0 0 0 TO 1 0 0 FROM world"
			prefix := "*1\r\n*4\r\n:0\r\n:0\r\n:0\r\n$33554432\r\n"
			if mode != "plain" {
				statement += " LIMIT 1"
				prefix = "%3\r\n$6\r\nchunks\r\n" + prefix
			}
			if mode == "compressed" {
				statement = "GET AREA-1-2 TO 0 0 FROM world LIMIT 1"
				prefix = "%3\r\n$6\r\nchunks\r\n*1\r\n*3\r\n:-1\r\n:-2\r\n$33554432\r\n"
			}
			hello := testwire.Map("protocol", ":3\r\n", "server_version", testwire.Bulk("test"), "max_line_bytes", ":1048576\r\n", "max_parameters", ":1024\r\n", "max_area_chunks", ":2\r\n", "max_response_bytes", ":80\r\n", "max_scan_limit", ":4096\r\n", "server_signature", "_\r\n", "features", "*1\r\n"+testwire.Bulk("area_paging"), "limits", testwire.Map("max_area_chunks", ":2\r\n", "max_area_response_bytes", ":80\r\n"))
			uri, done := testwire.Serve(t, func(conn net.Conn, reader *bufio.Reader) error {
				if err := testwire.ExpectLine(reader, "DESCRIBE world"); err != nil {
					return err
				}
				if err := testwire.ExpectLine(reader, statement); err != nil {
					return err
				}
				if _, err := io.WriteString(conn, testwire.ModelDescribe()+prefix); err != nil {
					return err
				}
				_, err := reader.ReadByte()
				if !errors.Is(err, io.EOF) {
					return fmt.Errorf("expected a closed refused connection, got %v", err)
				}
				return nil
			}, hello)
			client, err := testwire.Connect(connect.Options{URI: uri, Timeout: 2 * time.Second}, cliout.Console{})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			var out bytes.Buffer
			err = stmt.Execute(client, nil, statement, stmt.Options{}, &out, cliout.Console{})
			if err == nil || !strings.Contains(err.Error(), "negotiated") || out.Len() != 0 || client.Broken() == nil {
				t.Fatal(out.String(), err)
			}
			if _, err := client.Do("PING"); err == nil || !strings.Contains(err.Error(), "unusable") {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

type areaFailedOutput struct{}

func (areaFailedOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestAreaLocalRefusalsPreserveConnection(t *testing.T) {
	for _, kind := range []string{"decoded-arrays", "schema", "output"} {
		t.Run(kind, func(t *testing.T) {
			statement := "GET AREA 0 0 0 TO 0 0 0 FROM world LIMIT 1 WITH SCHEMA"
			describe := testwire.ModelDescribe()
			reply := "*2\r\n:7\r\n" + testwire.Map("chunks", "*0\r\n", "more", "#f\r\n", "after", "_\r\n")
			if kind == "schema" {
				reply = strings.Replace(reply, ":7\r\n", ":8\r\n", 1)
			}
			if kind == "decoded-arrays" {
				statement = "GET AREA 0 0 TO 12 0 FROM world COLUMNS v"
				column := testwire.Map("id", ":1\r\n", "name", testwire.Bulk("v"), "type", testwire.Bulk("text(1)"), "null", "#t\r\n", "required", "#f\r\n", "default", "_\r\n")
				describe = testwire.Map("table", testwire.Bulk("world"), "version", ":7\r\n", "chunk", "*2\r\n:4096\r\n:256\r\n", "large", "*2\r\n:1\r\n:1\r\n", "options", testwire.Map(), "columns", "*1\r\n"+column)
				form := testwire.SparseAreaForm(1 << 20)
				var rows strings.Builder
				rows.WriteString("*13\r\n")
				for i := 0; i < 13; i++ {
					fmt.Fprintf(&rows, "*3\r\n:%d\r\n:0\r\n%s", i, testwire.Bulk(string(form)))
				}
				reply = rows.String()
			}
			hello := strings.Replace(testwire.Hello(), "%8\r\n", "%9\r\n", 1) + testwire.Bulk("features") + "*1\r\n" + testwire.Bulk("area_paging")
			uri, done := testwire.Serve(t, func(conn net.Conn, reader *bufio.Reader) error {
				if err := testwire.ExpectLine(reader, "DESCRIBE world"); err != nil {
					return err
				}
				if err := testwire.ExpectLine(reader, statement); err != nil {
					return err
				}
				if _, err := io.WriteString(conn, describe+reply); err != nil {
					return err
				}
				if err := testwire.ExpectLine(reader, "PING"); err != nil {
					return err
				}
				_, err := io.WriteString(conn, "+PONG\r\n")
				return err
			}, hello)
			client, err := testwire.Connect(connect.Options{URI: uri, Timeout: 2 * time.Second}, cliout.Console{})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			var out bytes.Buffer
			var writer io.Writer = &out
			if kind == "output" {
				writer = areaFailedOutput{}
			}
			err = stmt.Execute(client, nil, statement, stmt.Options{Blocks: kind == "decoded-arrays"}, writer, cliout.Console{})
			if err == nil || client.Broken() != nil || out.Len() != 0 {
				t.Fatal(err, client.Broken(), out.Len())
			}
			switch kind {
			case "decoded-arrays":
				var limit *chunkclient.DecodeLimitError
				if !errors.As(err, &limit) {
					t.Fatal(err)
				}
			case "schema":
				var server *chunkclient.ServerError
				if !errors.As(err, &server) || server.Code != "SCHEMA_MISMATCH" {
					t.Fatal(err)
				}
			case "output":
				if !errors.Is(err, io.ErrClosedPipe) {
					t.Fatal(err)
				}
			}
			if _, err := client.Do("PING"); err != nil {
				t.Fatal("local refusal closed connection", err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
