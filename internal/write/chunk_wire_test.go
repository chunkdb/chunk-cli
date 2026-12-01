package write_test

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	stmt "github.com/chunkdb/chunk-cli/v2/internal/statement"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
	"github.com/chunkdb/chunk-cli/v2/internal/write"
)

func fileOption(t *testing.T, path string) stmt.Options {
	t.Helper()
	var opts stmt.Options
	if err := opts.AddIn(path); err != nil {
		t.Fatal(err)
	}
	return opts
}

func TestChunkModelRawReplacementAfterQuotaReduction(t *testing.T) {
	form := testwire.ModelForm(t)
	form = append(append(append([]byte{}, form[:111]...), bytes.Repeat([]byte{'x'}, 512)...), form[111:]...)
	binary.LittleEndian.PutUint32(form[68:], 524)
	binary.LittleEndian.PutUint32(form[76:], 623)
	binary.LittleEndian.PutUint32(form[88:], 660)
	binary.LittleEndian.PutUint32(form[107:], 512)
	file := filepath.Join(t.TempDir(), "chunk.bin")
	if err := os.WriteFile(file, form, 0600); err != nil {
		t.Fatal(err)
	}
	statement := `SET CHUNK 0 0 0 IN world $1`
	uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
		if err := testwire.ExpectLine(r, "DESCRIBE world"); err != nil {
			return err
		}
		describe := strings.ReplaceAll(testwire.ModelDescribe(), testwire.Bulk("text(8)"), testwire.Bulk("text(1024)"))
		describe = strings.Replace(describe, testwire.DescribeOptions(32), testwire.DescribeOptions(13), 1)
		if _, err := io.WriteString(conn, describe); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, statement); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, fmt.Sprintf("$%d", len(form))); err != nil {
			return err
		}
		body := make([]byte, len(form)+2)
		if _, err := io.ReadFull(r, body); err != nil {
			return err
		}
		if !bytes.Equal(body, append(append([]byte{}, form...), 13, 10)) {
			return fmt.Errorf("changed import bytes")
		}
		_, err := io.WriteString(conn, ":10\r\n")
		return err
	})
	client, err := testwire.Connect(connect.Options{URI: uri, Timeout: 2 * time.Second}, cliout.Console{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var out bytes.Buffer
	if err := stmt.Execute(client, nil, statement, fileOption(t, file), &out, cliout.Console{}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "10\n" {
		t.Fatal(out.String())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestChunkModelRawImportNumberedFormWire(t *testing.T) {
	const statement = "SET CHUNK 0 0 0 IN world $2 IF ABSENT PUBLISH 'events' $3 TAG $1"
	form := testwire.ModelForm(t)
	file := testwire.WriteMigrationFile(t, string(form))
	tag := testwire.WriteMigrationFile(t, "tag")
	payload := strings.Repeat("m", write.MaxMessageBytes)
	message := testwire.WriteMigrationFile(t, payload)
	uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
		if err := testwire.ExpectLine(r, "DESCRIBE world"); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, testwire.ModelDescribe()); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, statement); err != nil {
			return err
		}
		for _, frame := range [][]byte{[]byte("tag"), form, []byte(payload)} {
			if err := testwire.ExpectLine(r, fmt.Sprintf("$%d", len(frame))); err != nil {
				return err
			}
			body := make([]byte, len(frame)+2)
			if _, err := io.ReadFull(r, body); err != nil {
				return err
			}
			if !bytes.Equal(body[:len(frame)], frame) || string(body[len(frame):]) != "\r\n" {
				return fmt.Errorf("changed parameter bytes")
			}
		}
		_, err := io.WriteString(conn, ":10\r\n")
		return err
	})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "--in", "2=" + file, "--in", "3=" + message, "--in", tag, statement}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if code != 0 || out.String() != "10\n" || failure.Len() != 0 {
		t.Fatal(code, out.String(), failure.String())
	}
}

func TestChunkModelRawImportRejectsOversizedMessageBeforeRequest(t *testing.T) {
	const statement = "SET CHUNK 0 0 0 IN world $2 PUBLISH 'events' $1"
	form := testwire.WriteMigrationFile(t, string(testwire.ModelForm(t)))
	message := testwire.WriteMigrationFile(t, strings.Repeat("m", write.MaxMessageBytes+1))
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{}}})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "--in", message, "--in", "2=" + form, statement}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), "PUBLISH takes at most 16384 bytes") {
		t.Fatal(code, out.String(), failure.String())
	}
}

func TestChunkModelInvalidRawFormNeverSendsMutation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "chunk.bin")
	if err := os.WriteFile(file, []byte("not a checked form"), 0600); err != nil {
		t.Fatal(err)
	}
	uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
		if err := testwire.ExpectLine(r, "DESCRIBE world"); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, testwire.ModelDescribe()); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, "PING"); err != nil {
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
	err = stmt.Execute(client, nil, `SET CHUNK 0 0 0 IN world $1 IF ABSENT`, fileOption(t, file), &out, cliout.Console{})
	if err == nil || out.Len() != 0 || client.Broken() != nil {
		t.Fatal(err, out.String())
	}
	if _, err := client.Do("PING"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestChunkModelRawSchemaMismatchNeverSendsMutation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "chunk.bin")
	if err := os.WriteFile(file, testwire.ModelForm(t), 0600); err != nil {
		t.Fatal(err)
	}
	uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
		if err := testwire.ExpectLine(r, "DESCRIBE world"); err != nil {
			return err
		}
		if _, err := io.WriteString(conn, strings.Replace(testwire.ModelDescribe(), testwire.Bulk("version")+":7\r\n", testwire.Bulk("version")+":8\r\n", 1)); err != nil {
			return err
		}
		if err := testwire.ExpectLine(r, "PING"); err != nil {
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
	err = stmt.Execute(client, nil, `SET CHUNK 0 0 0 IN world $1 IF ABSENT`, fileOption(t, file), &out, cliout.Console{})
	if err == nil || out.Len() != 0 || client.Broken() != nil {
		t.Fatal(err, out.String())
	}
	var failure bytes.Buffer
	if code := cliout.PrintError(&failure, err, true); code != 2 ||
		!strings.Contains(failure.String(), `"code":"SCHEMA_MISMATCH","class":"reread","reason":"schema_mismatch","keys":{"actual":7,"current":8,"reason":"schema_mismatch","table":"world"}`) {
		t.Fatal("lost structured local schema mismatch", code, failure.String())
	}
	if _, err := client.Do("PING"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRawImportInvalidParametersKeepGenericValidation(t *testing.T) {
	for _, parameter := range []string{"$2", "$1x", "$1$3", "$", "'$1'", "$1 IF VERSION -1", "$1 IF VERSION 18446744073709551616", "$1 IF VERSION 0.0", "$1 IF VERSION '0'", "$1 IF VERSION x'00'"} {
		t.Run(parameter, func(t *testing.T) {
			statement := "SET CHUNK 0 0 IN world " + parameter
			data := []byte{0, 255, 13, 10}
			file := filepath.Join(t.TempDir(), "input.bin")
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
			framed := parameter == "$2" || parameter == "$1x" || strings.HasPrefix(parameter, "$1 IF VERSION")
			uri, done := testwire.Serve(t, func(conn net.Conn, r *bufio.Reader) error {
				if framed {
					// A non-chunk parameter stays on the original Do validation path.
					if err := testwire.ExpectLine(r, statement); err != nil {
						return err
					}
					if err := testwire.ExpectLine(r, fmt.Sprintf("$%d", len(data))); err != nil {
						return err
					}
					body := make([]byte, len(data)+2)
					if _, err := io.ReadFull(r, body); err != nil {
						return err
					}
					if !bytes.Equal(body, append(append([]byte{}, data...), 13, 10)) {
						return fmt.Errorf("generic parameter changed: %x", body)
					}
					io.WriteString(conn, "-ERR SYNTAX invalid parameter\r\n")
				}
				// Gap, absent and quoted parameters fail request framing locally.
				// Neither path may send DESCRIBE or break the ordinary connection.
				if err := testwire.ExpectLine(r, "PING"); err != nil {
					return err
				}
				io.WriteString(conn, "+PONG\r\n")
				line, err := r.ReadString('\n')
				if line != "" || !errors.Is(err, io.EOF) {
					return fmt.Errorf("later request %q: %v", line, err)
				}
				return nil
			})
			client, err := testwire.Connect(connect.Options{URI: uri, Timeout: 2 * time.Second}, cliout.Console{})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			var out bytes.Buffer
			opts := stmt.Options{}
			if err := opts.AddIn(file); err != nil {
				t.Fatal(err)
			}
			err = stmt.Execute(client, nil, statement, opts, &out, cliout.Console{})
			want := "the statement names"
			if framed {
				want = "SYNTAX invalid parameter"
			}
			if err == nil || !strings.Contains(err.Error(), want) || out.Len() != 0 || client.Broken() != nil {
				t.Fatalf("generic validation: %v; output %q; broken %v", err, out.String(), client.Broken())
			}
			if _, err := client.Do("PING"); err != nil {
				t.Fatal(err)
			}
			client.Close()
			testwire.Wait(t, done)
		})
	}
}
