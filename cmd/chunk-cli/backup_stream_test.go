package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

func backupContainerFixture() (inventory, payload, tableManifest, trailer []byte) {
	inventory = []byte("CKST")
	inventory = binary.LittleEndian.AppendUint16(inventory, 1)
	inventory = binary.LittleEndian.AppendUint16(inventory, 0)
	inventory = binary.LittleEndian.AppendUint64(inventory, 123)
	inventory = binary.LittleEndian.AppendUint32(inventory, 1)
	inventory = binary.LittleEndian.AppendUint32(inventory, 2)
	inventory = binary.LittleEndian.AppendUint32(inventory, 5)
	inventory = append(inventory, "world"...)
	inventory = append(inventory, []byte("0123456789abcdef")...)
	inventory = binary.LittleEndian.AppendUint64(inventory, 7)
	inventory = binary.LittleEndian.AppendUint32(inventory, uint32(len("chunkdb.manifest")))
	inventory = append(inventory, "chunkdb.manifest"...)
	payload = []byte{0, '\r', '\n', '$', 255}
	inventory = binary.LittleEndian.AppendUint64(inventory, uint64(len(payload)))
	inventory = binary.LittleEndian.AppendUint32(inventory, crc32.ChecksumIEEE(payload))
	path := "tables/world/table.manifest"
	tableManifest = binary.LittleEndian.AppendUint32(nil, uint32(len(path)))
	tableManifest = append(tableManifest, path...)
	tableManifest = binary.LittleEndian.AppendUint64(tableManifest, 0)
	tableManifest = binary.LittleEndian.AppendUint32(tableManifest, 0)
	digest := crc32.Update(crc32.ChecksumIEEE(inventory), crc32.IEEETable, tableManifest)
	trailer = binary.LittleEndian.AppendUint32([]byte("CKBE"), digest)
	return inventory, payload, tableManifest, trailer
}

func TestBackupStreamPublicationWire(t *testing.T) {
	inventory, payload, tableManifest, trailer := backupContainerFixture()
	frame := func(data []byte) string { return watchWireBulk(string(data)) }
	const start = "+BACKUP STREAM\r\n"
	const end = "$0\r\n\r\n"
	prefix := start + frame(inventory[:17]) + frame(inventory[17:])
	files := frame(payload) + frame(tableManifest)
	body := files + frame(trailer)
	for _, tc := range []struct {
		name, wire, message, reason string
		code                        int
	}{
		{"complete", prefix + body + end, "", "", 0},
		{"server error", "-ERR BUSY reason=reply_budget backup unavailable\r\n", "backup unavailable", "reply_budget", 4},
		{"oversized bulk", start + "$65409\r\n", "invalid backup bulk length", "", 1},
		{"bad bulk ending", start + "$1\r\na!\n", "invalid backup bulk terminator", "", 1},
		{"bad file checksum", prefix + frame([]byte("wrong")) + frame(tableManifest) + frame(trailer) + end, "file \"chunkdb.manifest\" checksum mismatch", "", 1},
		{"bad trailer", prefix + files + frame([]byte("CKBEbad!")) + end, "trailer checksum mismatch", "", 1},
		{"early terminator", prefix + files + end, "read backup trailer", "", 1},
		{"missing terminator", prefix + body, "read backup stream terminator", "", 1},
		{"truncated terminator", prefix + body + "$0\r\n", "read backup stream terminator", "", 1},
		{"trailing payload", prefix + body + frame([]byte("x")) + end, "trailing bytes after backup trailer", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "remote backup.bin")
			if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			uri, done := retryFixture(t, [][]retryExchange{{{"BACKUP STREAM", tc.wire}}})
			var stdout, stderr bytes.Buffer
			code := run([]string{"--uri", uri, "--json", "backup", "--stream", target}, strings.NewReader(""), &stdout, &stderr)
			waitSlotServer(t, done)
			if code != tc.code {
				t.Fatal(code, stdout.String(), stderr.String())
			}
			data, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			want := []byte("old")
			if tc.code == 0 {
				want = bytes.Join([][]byte{inventory, payload, tableManifest, trailer}, nil)
				pathJSON, err := json.Marshal(target)
				if err != nil {
					t.Fatal(err)
				}
				if stdout.String() != fmt.Sprintf("{\"file\":%s,\"bytes\":%d,\"tables\":1,\"files\":2}\n", pathJSON, len(want)) || stderr.Len() != 0 {
					t.Fatal(stdout.String(), stderr.String())
				}
				if info, err := os.Stat(target); err != nil || info.Mode().Perm()&0077 != 0 {
					t.Fatal("backup file is not private", info, err)
				}
			} else {
				var diagnostic struct {
					Error struct{ Message, Reason string }
				}
				if err := json.Unmarshal(stderr.Bytes(), &diagnostic); err != nil || stdout.Len() != 0 ||
					!strings.Contains(diagnostic.Error.Message, tc.message) || diagnostic.Error.Reason != tc.reason {
					t.Fatal(err, stdout.String(), stderr.String())
				}
			}
			if !bytes.Equal(data, want) {
				t.Fatalf("destination bytes: %x, want %x", data, want)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
				t.Fatal("temporary backup left behind", entries, err)
			}
		})
	}
}

const backupStreamPipelineRefusal = "-ERR INVALID_ARGUMENT reason=backup_stream_pipeline BACKUP STREAM requires a connection without pipelined input\r\n"

func TestBackupStreamRefusalWire(t *testing.T) {
	uri, done := rawAdmissionServer(t, func(conn net.Conn, r *bufio.Reader) error {
		if err := expectSlotLine(r, "PING"); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, "+PONG\r\n"); err != nil {
			return err
		}
		if err := expectSlotLine(r, "BACKUP STREAM"); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, backupStreamPipelineRefusal); err != nil {
			return err
		}
		if _, err := r.ReadByte(); !errors.Is(err, io.EOF) {
			return fmt.Errorf("expected the client to close the refused backup connection, got %v", err)
		}
		return nil
	})
	client, err := connect(globalOptions{URI: uri, Timeout: time.Second}, console{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var out bytes.Buffer
	txn := &shellTxn{}
	if err := execute(client, txn, "BACKUP STREAM", statementOptions{}, &out, console{}); err == nil ||
		!strings.Contains(err.Error(), "needs an output file") || client.Broken() != nil || out.Len() != 0 {
		t.Fatal(err, client.Broken(), out.String())
	}
	if err := execute(client, txn, "PING", statementOptions{}, &out, console{}); err != nil || out.String() != "PONG\n" {
		t.Fatal(err, out.String())
	}
	out.Reset()
	dir := t.TempDir()
	target := filepath.Join(dir, "backup.ckst")
	if err := os.WriteFile(target, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	err = execute(client, txn, "BACKUP STREAM", statementOptions{out: target}, &out, console{})
	var server *chunkclient.ServerError
	if !errors.As(err, &server) || server.Code != "INVALID_ARGUMENT" || server.Keys["reason"] != "backup_stream_pipeline" ||
		client.Broken() != server || out.Len() != 0 {
		t.Fatal(err, client.Broken(), out.String())
	}
	if _, err := client.Do("PING"); err == nil || !strings.Contains(err.Error(), "unusable") {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "old" {
		t.Fatal(string(data), err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	waitSlotServer(t, done)
}

func TestShellBackupStreamRefusalReportsOnce(t *testing.T) {
	uri, done := rawAdmissionServer(t, func(conn net.Conn, r *bufio.Reader) error {
		if err := expectSlotLine(r, "BACKUP STREAM"); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, backupStreamPipelineRefusal); err != nil {
			return err
		}
		if line, err := r.ReadString('\n'); line != "" || !errors.Is(err, io.EOF) {
			return fmt.Errorf("shell sent another statement after the refusal: %q, %v", line, err)
		}
		return nil
	})
	var out, failure bytes.Buffer
	input := "--json --out " + filepath.Join(t.TempDir(), "backup.ckst") + " BACKUP STREAM\nPING\n"
	code := run([]string{"--uri", uri, "shell"}, strings.NewReader(input), &out, &failure)
	waitSlotServer(t, done)
	const want = `{"error":{"code":"INVALID_ARGUMENT","class":"fatal","reason":"backup_stream_pipeline","keys":{"reason":"backup_stream_pipeline"},"message":"BACKUP STREAM requires a connection without pipelined input"}}`
	if code != 1 || out.String() != "chunk> " || failure.String() != want+"\n" {
		t.Fatal(code, out.String(), failure.String())
	}
}
