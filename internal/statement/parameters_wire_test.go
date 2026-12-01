package statement_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestInSendsEveryNumberedParameter(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	if err := os.WriteFile(first, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	uri, done := testwire.Script(t, []string{"ECHO $1 $2", "$5", "first", "$6", "second"}, []string{"", "", "", "", "+OK\r\n"})
	var out, failure bytes.Buffer
	if got := cli.Run([]string{"--uri", uri, "--in", first, "--in", "2=" + second, "ECHO $1 $2"}, strings.NewReader(""), &out, &failure); got != 0 {
		t.Fatal(got, out.String(), failure.String())
	}
	testwire.Wait(t, done)
}

func TestInNullAndEmptyParameterWire(t *testing.T) {
	const statement = "SET BLOCK 0 0 IN world empty = $2, missing = $1"
	file := testwire.WriteMigrationFile(t, "")
	uri, done := testwire.Script(t, []string{statement, "$-1", "$0", ""}, []string{"", "", "", ":9\r\n"})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "--in", "2=" + file, "--in-null", "1", statement}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if code != 0 || out.String() != "9\n" || failure.Len() != 0 {
		t.Fatal(code, out.String(), failure.String())
	}
}
