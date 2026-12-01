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
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
	"github.com/chunkdb/chunk-cli/v2/internal/write"
)

func TestRawImportRefusesBeforeMutation(t *testing.T) {
	for _, mode := range []string{"ordinary", "out", "quoted", "transaction", "oversize", "dimension", "password", "leading-zero", "adjacent", "coordinate-in", "parameter-if", "out-leading-zero", "transaction-adjacent", "quoted-adjacent", "negative-zero", "negative-zeros", "negative-zero-adjacent", "out-negative-zero", "transaction-negative-zero"} {
		t.Run(mode, func(t *testing.T) {
			transaction := strings.HasPrefix(mode, "transaction")
			output := strings.HasPrefix(mode, "out")
			file := filepath.Join(t.TempDir(), "chunk.bin")
			data := []byte{0, 1, 13, 10, 255}
			if mode == "oversize" {
				data = bytes.Repeat([]byte{7}, 64*1024*1024+200)
			}
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
			table := "world"
			if strings.HasPrefix(mode, "quoted") {
				table = "\"my \"\"in\"\" table\""
			}
			statement := testwire.ImportSpelling(mode, table)
			cols := testwire.Column("id", "u8", 1) + testwire.Column("future_payload", "vector(7)", 2)
			count, dims := 2, 2
			if mode == "oversize" || mode == "dimension" {
				cols = testwire.Column("id", "u8", 1)
				count = 1
			}
			if mode == "dimension" {
				dims = 3
			}
			uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
				if transaction {
					if err := testwire.ExpectLine(r, "BEGIN"); err != nil {
						return err
					}
					io.WriteString(conn, "+OK\r\n")
				}
				if mode != "password" {
					if err := testwire.ExpectLine(r, "DESCRIBE "+table); err != nil {
						return err
					}
					io.WriteString(conn, testwire.Describe(testwire.Epoch, 1, cols, count, dims))
				}
				// This command gate proves that neither SET nor a parameter frame preceded PING.
				if err := testwire.ExpectLine(r, "PING"); err != nil {
					return err
				}
				io.WriteString(conn, "+PONG\r\n")
				if transaction {
					if err := testwire.ExpectLine(r, "ROLLBACK"); err != nil {
						return err
					}
					io.WriteString(conn, "+OK\r\n")
				}
				line, err := r.ReadString('\n')
				if !errors.Is(err, io.EOF) || line != "" {
					return fmt.Errorf("later frame %q: %v", line, err)
				}
				return nil
			})
			client, err := testwire.Connect(connect.Options{URI: uri, Timeout: 2 * time.Second}, cliout.Console{})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			var tx *Transaction
			var out bytes.Buffer
			if transaction {
				tx = &Transaction{}
				if err = Execute(client, tx, "BEGIN", Options{}, &out, cliout.Console{}); err != nil {
					t.Fatal(err)
				}
				out.Reset()
			}
			opts := Options{in: file}
			outputFile := filepath.Join(t.TempDir(), "out.bin")
			if output {
				opts.Out = outputFile
			}
			if mode == "password" {
				statement = "CREATE USER alice PASSWORD"
			}
			err = Execute(client, tx, statement, opts, &out, cliout.Console{})
			want := "future_payload"
			if mode == "oversize" {
				want = "schema size bound"
			}
			if mode == "dimension" {
				want = "expected 3 geometry axes"
			}
			if mode == "password" {
				want = "--in cannot be used with PASSWORD"
			}
			if err == nil || !strings.Contains(err.Error(), want) || out.Len() != 0 || client.Broken() != nil {
				t.Fatalf("refusal: %v, output %q, broken %v", err, out.String(), client.Broken())
			}
			if want == "future_payload" && !strings.Contains(err.Error(), "vector(7)") {
				t.Fatal("lost type", err)
			}
			if output {
				if _, err := os.Stat(outputFile); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("created output on refusal", err)
				}
			}
			if tx != nil && !tx.open {
				t.Fatal("local refusal ended transaction")
			}
			if _, err := client.Do("PING"); err != nil {
				t.Fatal("refusal broke live connection", err)
			}
			if tx != nil {
				if err = Execute(client, tx, "ROLLBACK", Options{}, &out, cliout.Console{}); err != nil || tx.open {
					t.Fatal("rollback", err)
				}
			}
			client.Close()
			testwire.Wait(t, done)
		})
	}
}

func TestRawImportExportKnownBytesAndUnrelatedParameters(t *testing.T) {
	for _, mode := range []string{"known", "transaction", "export", "generic", "verifier", "known-leading-zero", "known-adjacent", "known-coordinate-in", "known-parameter-if", "known-negative-zero", "known-negative-zeros", "known-negative-zero-adjacent"} {
		t.Run(mode, func(t *testing.T) {
			data := testwire.AdmissionForm()
			file := filepath.Join(t.TempDir(), "form.bin")
			os.WriteFile(file, data, 0600)
			statement := testwire.ImportSpelling(mode, "world")
			if mode == "export" {
				statement = "GET CHUNK 0 0 FROM world"
			}
			if mode == "generic" {
				statement = "SET BLOCK 0 0 IN world blob = $1"
			}
			if mode == "verifier" {
				statement = "CREATE USER alice VERIFIER $1"
			}
			uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
				if mode == "transaction" {
					if err := testwire.ExpectLine(r, "BEGIN"); err != nil {
						return err
					}
					io.WriteString(conn, "+OK\r\n")
				}
				if strings.HasPrefix(mode, "known") || mode == "transaction" {
					if err := testwire.ExpectLine(r, "DESCRIBE world"); err != nil {
						return err
					}
					io.WriteString(conn, testwire.Describe(testwire.Epoch, 1, testwire.Column("label", "text(8)", 1)+testwire.Column("blob", "bytes(8)", 2), 2, 2))
				}
				if err := testwire.ExpectLine(r, statement); err != nil {
					return err
				}
				if mode == "export" {
					io.WriteString(conn, testwire.Bulk(string(data)))
				} else {
					if err := testwire.ExpectLine(r, fmt.Sprintf("$%d", len(data))); err != nil {
						return err
					}
					body := make([]byte, len(data)+2)
					if _, err := io.ReadFull(r, body); err != nil {
						return err
					}
					if !bytes.Equal(body, append(append([]byte{}, data...), 13, 10)) {
						return fmt.Errorf("raw bytes changed %x", body)
					}
					switch mode {
					case "transaction":
						io.WriteString(conn, "_\r\n")
					case "verifier":
						io.WriteString(conn, "+OK\r\n")
					default:
						io.WriteString(conn, ":9\r\n")
					}
				}
				if mode == "transaction" {
					if err := testwire.ExpectLine(r, "ROLLBACK"); err != nil {
						return err
					}
					io.WriteString(conn, "+OK\r\n")
				}
				line, err := r.ReadString('\n')
				if !errors.Is(err, io.EOF) || line != "" {
					return fmt.Errorf("later request %q: %v", line, err)
				}
				return nil
			})
			client, err := testwire.Connect(connect.Options{URI: uri, Timeout: 2 * time.Second}, cliout.Console{})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			var tx *Transaction
			var out bytes.Buffer
			if mode == "transaction" {
				tx = &Transaction{}
				if err = Execute(client, tx, "BEGIN", Options{}, &out, cliout.Console{}); err != nil {
					t.Fatal(err)
				}
				out.Reset()
			}
			opts := Options{in: file}
			if mode == "export" {
				opts = Options{Out: file}
			}
			if err = Execute(client, tx, statement, opts, &out, cliout.Console{}); err != nil {
				t.Fatal(err)
			}
			if mode == "export" {
				got, err := os.ReadFile(file)
				if err != nil || !bytes.Equal(got, data) {
					t.Fatalf("raw export changed %x: %v", got, err)
				}
			} else if mode == "transaction" {
				if out.String() != "(applies at COMMIT)\n" || !tx.open {
					t.Fatal("transaction write", out.String())
				}
				if err = Execute(client, tx, "ROLLBACK", Options{}, &out, cliout.Console{}); err != nil {
					t.Fatal(err)
				}
			} else {
				want := "9\n"
				if mode == "verifier" {
					want = "OK\n"
				}
				if out.String() != want {
					t.Fatalf("output = %q, want %q", out.String(), want)
				}
			}
			client.Close()
			testwire.Wait(t, done)
		})
	}
}

func expectTagFrame(r *bufio.Reader, payload string) error {
	if err := testwire.ExpectLine(r, fmt.Sprintf("$%d", len(payload))); err != nil {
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
	uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
		for _, exchange := range []struct{ statement, reply string }{{begin, "+OK\r\n"}, {write, "_\r\n"}} {
			if err := testwire.ExpectLine(r, exchange.statement); err != nil {
				return err
			}
			if err := expectTagFrame(r, tag); err != nil {
				return err
			}
			if _, err := io.WriteString(conn, exchange.reply); err != nil {
				return err
			}
		}
		if err := testwire.ExpectLine(r, "COMMIT"); err != nil {
			return err
		}
		_, err := io.WriteString(conn, ":8\r\n")
		return err
	})
	// Set the statement's input options directly so the test can use a temp
	// directory regardless of spaces in its platform-specific path.
	client, err := testwire.Connect(connect.Options{URI: uri}, cliout.Console{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var out bytes.Buffer
	txn := &Transaction{}
	for _, statement := range []string{begin, write, "COMMIT"} {
		var opts Options
		if statement != "COMMIT" {
			opts.in = tagFile
		}
		if err := Execute(client, txn, statement, opts, &out, cliout.Console{}); err != nil {
			t.Fatal(err)
		}
	}
	testwire.Wait(t, done)
	if txn.open || out.String() != "OK\n(applies at COMMIT)\n8\n" {
		t.Fatal(txn.open, out.String())
	}
}

func TestTaggedReturningAndRawChunkWire(t *testing.T) {
	form := testwire.ModelForm(t)
	dir := t.TempDir()
	formFile, tagFile := filepath.Join(dir, "chunk.bin"), filepath.Join(dir, "tag.bin")
	if err := os.WriteFile(formFile, form, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tagFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const replace = "SET CHUNK 0 0 0 IN world $1 IF VERSION 9 TAG $2"
	const returning = testwire.TaggedDeleteReturning
	uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
		for _, statement := range []string{replace, returning} {
			if err := testwire.ExpectLine(r, "DESCRIBE world"); err != nil {
				return err
			}
			if _, err := io.WriteString(conn, testwire.ModelDescribe()); err != nil {
				return err
			}
			if err := testwire.ExpectLine(r, statement); err != nil {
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
				response = testwire.Map("applied", "#t\r\n", "version", ":11\r\n",
					"rows", "*1\r\n*4\r\n:0\r\n:0\r\n:0\r\n"+testwire.Bulk("wet"))
			}
			if _, err := io.WriteString(conn, response); err != nil {
				return err
			}
		}
		return nil
	})
	client, err := testwire.Connect(connect.Options{URI: uri}, cliout.Console{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var out bytes.Buffer
	if err := Execute(client, nil, replace, Options{in: formFile, inMore: map[int]string{2: tagFile}}, &out, cliout.Console{}); err != nil {
		t.Fatal(err)
	}
	if err := Execute(client, nil, returning, Options{in: tagFile, JSON: true}, &out, cliout.Console{}); err != nil {
		t.Fatal(err)
	}
	testwire.Wait(t, done)
	const want = "10\n" + `{"applied":true,"version":11,"rows":[{"x":0,"y":0,"z":0,"values":{"text":"wet"}}]}` + "\n"
	if strings.TrimSpace(out.String()) != strings.TrimSpace(want) {
		t.Fatal(out.String())
	}
}

func TestOversizeTagFileStaysLocal(t *testing.T) {
	dir := t.TempDir()
	oversize, other := filepath.Join(dir, "oversize"), filepath.Join(dir, "other")
	if err := os.WriteFile(oversize, make([]byte, write.MaxTagBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte{7}, 0o600); err != nil {
		t.Fatal(err)
	}
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: "PING", Reply: "+PONG\r\n"}}})
	client, err := testwire.Connect(connect.Options{URI: uri}, cliout.Console{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var output bytes.Buffer
	txn := &Transaction{}
	for _, test := range []struct {
		statement string
		opts      Options
	}{
		{"BEGIN TAG $1", Options{in: oversize}},
		{"SET BLOCK 0 0 IN world v=$2TAG$1", Options{in: oversize, inMore: map[int]string{2: other}}},
		{"DELETE BLOCK 0 0 FROM world TAG $1", Options{in: oversize}},
		{"SET CHUNK 0 0 IN world $1 TAG $2", Options{in: other, inMore: map[int]string{2: oversize}}},
	} {
		err := Execute(client, txn, test.statement, test.opts, &output, cliout.Console{})
		if err == nil || !strings.Contains(err.Error(), "TAG takes at most 256 bytes") || txn.open || output.Len() != 0 {
			t.Fatalf("%s: %v, transaction open %t, output %q", test.statement, err, txn.open, output.String())
		}
	}
	if err := Execute(client, txn, "PING", Options{}, &output, cliout.Console{}); err != nil || output.String() != "PONG\n" {
		t.Fatal(err, output.String())
	}
	testwire.Wait(t, done)
}
