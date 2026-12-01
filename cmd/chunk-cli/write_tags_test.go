package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const taggedDeleteReturning = "DELETE BLOCK 0 0 0 FROM world RETURNING OLD text PUBLISH 'changed' 'done' TAG $1"

func expectTagFrame(r *bufio.Reader, payload string) error {
	if err := expectSlotLine(r, fmt.Sprintf("$%d", len(payload))); err != nil {
		return err
	}
	frame := make([]byte, len(payload)+2)
	if _, err := io.ReadFull(r, frame); err != nil {
		return err
	}
	if string(frame) != payload+"\r\n" {
		return fmt.Errorf("unexpected parameter frame %q", frame)
	}
	return nil
}

func TestTaggedBeginAndWriteWire(t *testing.T) {
	const begin = "BEGIN TAG $1"
	const write = "SET BLOCK 0 0 IN world v = 7 TAG $1"
	const tag = "\x00\xff"
	tagFile := filepath.Join(t.TempDir(), "tag.bin")
	if err := os.WriteFile(tagFile, []byte(tag), 0o600); err != nil {
		t.Fatal(err)
	}
	uri, done := rawAdmissionServer(t, func(conn net.Conn, r *bufio.Reader) error {
		for _, exchange := range []struct{ statement, reply string }{{begin, "+OK\r\n"}, {write, "_\r\n"}} {
			if err := expectSlotLine(r, exchange.statement); err != nil {
				return err
			}
			if err := expectTagFrame(r, tag); err != nil {
				return err
			}
			if _, err := io.WriteString(conn, exchange.reply); err != nil {
				return err
			}
		}
		if err := expectSlotLine(r, "COMMIT"); err != nil {
			return err
		}
		_, err := io.WriteString(conn, ":8\r\n")
		return err
	})
	// Set the statement's input options directly so the test can use a temp
	// directory regardless of spaces in its platform-specific path.
	client, err := connect(globalOptions{URI: uri}, console{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var out bytes.Buffer
	txn := &shellTxn{}
	for _, statement := range []string{begin, write, "COMMIT"} {
		var opts statementOptions
		if statement != "COMMIT" {
			opts.in = tagFile
		}
		if err := execute(client, txn, statement, opts, &out, console{}); err != nil {
			t.Fatal(err)
		}
	}
	waitSlotServer(t, done)
	if txn.open || out.String() != "OK\n(applies at COMMIT)\n8\n" {
		t.Fatal(txn.open, out.String())
	}
}

func TestTaggedReturningAndRawChunkWire(t *testing.T) {
	form := outputModelForm(t)
	dir := t.TempDir()
	formFile, tagFile := filepath.Join(dir, "chunk.bin"), filepath.Join(dir, "tag.bin")
	if err := os.WriteFile(formFile, form, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tagFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const replace = "SET CHUNK 0 0 0 IN world $1 IF VERSION 9 TAG $2"
	const returning = taggedDeleteReturning
	uri, done := rawAdmissionServer(t, func(conn net.Conn, r *bufio.Reader) error {
		for _, statement := range []string{replace, returning} {
			if err := expectSlotLine(r, "DESCRIBE world"); err != nil {
				return err
			}
			if _, err := io.WriteString(conn, modelDescribeWire()); err != nil {
				return err
			}
			if err := expectSlotLine(r, statement); err != nil {
				return err
			}
			if statement == replace {
				if err := expectTagFrame(r, string(form)); err != nil {
					return err
				}
			}
			if err := expectTagFrame(r, ""); err != nil {
				return err
			}
			response := ":10\r\n"
			if statement == returning {
				response = watchWireMap("applied", "#t\r\n", "version", ":11\r\n",
					"rows", "*1\r\n*4\r\n:0\r\n:0\r\n:0\r\n"+watchWireBulk("wet"))
			}
			if _, err := io.WriteString(conn, response); err != nil {
				return err
			}
		}
		return nil
	})
	client, err := connect(globalOptions{URI: uri}, console{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var out bytes.Buffer
	if err := execute(client, nil, replace, statementOptions{in: formFile, inMore: map[int]string{2: tagFile}}, &out, console{}); err != nil {
		t.Fatal(err)
	}
	if err := execute(client, nil, returning, statementOptions{in: tagFile, json: true}, &out, console{}); err != nil {
		t.Fatal(err)
	}
	waitSlotServer(t, done)
	const want = "10\n" + `{"applied":true,"version":11,"rows":[{"x":0,"y":0,"z":0,"values":{"text":"wet"}}]}` + "\n"
	if strings.TrimSpace(out.String()) != strings.TrimSpace(want) {
		t.Fatal(out.String())
	}
}

func TestOversizeTagFileStaysLocal(t *testing.T) {
	dir := t.TempDir()
	oversize, other := filepath.Join(dir, "oversize"), filepath.Join(dir, "other")
	if err := os.WriteFile(oversize, make([]byte, maxWriteTagBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte{7}, 0o600); err != nil {
		t.Fatal(err)
	}
	uri, done := retryFixture(t, [][]retryExchange{{{"PING", "+PONG\r\n"}}})
	client, err := connect(globalOptions{URI: uri}, console{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var output bytes.Buffer
	txn := &shellTxn{}
	for _, test := range []struct {
		statement string
		opts      statementOptions
	}{
		{"BEGIN TAG $1", statementOptions{in: oversize}},
		{"SET BLOCK 0 0 IN world v=$2TAG$1", statementOptions{in: oversize, inMore: map[int]string{2: other}}},
		{"DELETE BLOCK 0 0 FROM world TAG $1", statementOptions{in: oversize}},
		{"SET CHUNK 0 0 IN world $1 TAG $2", statementOptions{in: other, inMore: map[int]string{2: oversize}}},
	} {
		err := execute(client, txn, test.statement, test.opts, &output, console{})
		if err == nil || !strings.Contains(err.Error(), "TAG takes at most 256 bytes") || txn.open || output.Len() != 0 {
			t.Fatalf("%s: %v, transaction open %t, output %q", test.statement, err, txn.open, output.String())
		}
	}
	if err := execute(client, txn, "PING", statementOptions{}, &output, console{}); err != nil || output.String() != "PONG\n" {
		t.Fatal(err, output.String())
	}
	waitSlotServer(t, done)
}

func TestWriteTagParameterDoesNotMatchChunkFormNamedTag(t *testing.T) {
	for _, statement := range []string{
		"SET CHUNK 0 0 IN tag $1",
		"SET CHUNK 0 0 IN world COLUMNS tag $1",
		"SET CHUNK 0 0 IN world COLUMNS v,tag $1",
	} {
		if index, _ := writeTagParameter(statement); index != 0 {
			t.Fatalf("%s treated the chunk form as tag $%d", statement, index)
		}
		if _, ok := rawChunkShapeOf(statement); !ok {
			t.Fatalf("%s bypassed chunk-form validation", statement)
		}
	}
}
