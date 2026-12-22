package watch_test

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestReplicationWatchWire(t *testing.T) {
	const null = "_\r\n"
	const revision = "9007199254740992"
	formBytes := testwire.ModelForm(t)
	binary.LittleEndian.PutUint64(formBytes[8:], 9007199254740993)
	binary.LittleEndian.PutUint64(formBytes[24:], 124)
	formHex := hex.EncodeToString(formBytes)
	start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":1\r\n")
	identity := testwire.Bulk(testwire.Epoch)
	check := testwire.Map("name", testwire.Bulk("live"), "expression", testwire.Bulk("n = 1"))
	columnStep := testwire.Map("kind", testwire.Bulk("retype"), "column_id", ":1\r\n",
		"default", testwire.Bulk("a\x00\x00\x00\x00\x00\x00\x00"), "conversion", testwire.Bulk("exact"))
	checkStep := testwire.Map("kind", testwire.Bulk("add_check"), "check", check)
	bytesColumn := testwire.Map("id", ":2\r\n", "name", testwire.Bulk("text"), "type", testwire.Bulk("bytes(8)"),
		"null", "#t\r\n", "required", "#f\r\n", "default", testwire.Bulk("AB"))
	schema := ">2\r\n" + testwire.Bulk("schema") + testwire.Map(
		"epoch", identity, "revision", ":2\r\n", "schema_version", ":7\r\n", "dims", ":3\r\n",
		"columns", "*2\r\n"+testwire.Column("n", "u8", 1)+bytesColumn,
		"chunk_columns", "*2\r\n"+testwire.Column("flag", "bool", 1)+strings.Replace(testwire.Column("label", "text(8)", 2), testwire.Bulk("null")+"#f\r\n", testwire.Bulk("null")+"#t\r\n", 1),
		"checks", "*1\r\n"+check, "step", "*2\r\n"+columnStep+checkStep, "block_schema", testwire.Bulk("AB"), "chunk_schema", testwire.Bulk("\x00"))
	// feed_protocol.cpp emits parameter-encoded rows and opaque forms.
	rows := "*6\r\n:-1\r\n:0\r\n:3\r\n:" + revision + "\r\n" + testwire.Bulk("rows") +
		"*2\r\n*1\r\n*4\r\n:-2\r\n:0\r\n:3\r\n*2\r\n" + testwire.Bulk("A\x00\x00\x00\x00\x00\x00\x00") + null +
		"*2\r\n" + testwire.Bulk("\x01") + testwire.Bulk("z")
	form := "*6\r\n:0\r\n:0\r\n:3\r\n:9007199254740993\r\n" + testwire.Bulk("form") + testwire.Bulk(string(formBytes))
	empty := "*6\r\n:1\r\n:0\r\n:3\r\n:9007199254740993\r\n" + testwire.Bulk("form") + null
	header := ">10\r\n" + testwire.Bulk("replication") + identity
	commit := header + ":" + revision + "\r\n:123\r\n" + testwire.Bulk("replicator") + ":7\r\n*1\r\n" + rows + null + null + null
	transaction := header + ":9007199254740993\r\n:124\r\n" + null + ":7\r\n*2\r\n" + form + empty + testwire.Bulk("ab") + ":7\r\n*2\r\n*2\r\n" + testwire.Bulk("world") + identity + "*2\r\n" + testwire.Bulk("other") + testwire.Bulk(testwire.SuccessorEpoch)
	collect := ">4\r\n" + testwire.Bulk("collect") + identity + ":9007199254740994\r\n*1\r\n*5\r\n:1\r\n:0\r\n:3\r\n:9007199254740993\r\n:124\r\n"
	compact := ">5\r\n" + testwire.Bulk("compact") + identity + ":9007199254740995\r\n:" + revision + "\r\n" + null
	progress := ">3\r\n" + testwire.Bulk("progress") + identity + ":9007199254740996\r\n"
	resync := ">5\r\n" + testwire.Bulk("resync") + identity + ":9007199254740997\r\n" + null + null
	for _, mode := range []string{"text", "json"} {
		t.Run(mode, func(t *testing.T) {
			uri, done := testwire.Script(t, []string{"WATCH world REPLICATION AFTER " + testwire.Epoch + " 1"},
				[]string{start + schema + commit + transaction + collect + compact + progress + resync})
			args := []string{"--uri", uri, "watch", "world", "--replication", "--after", testwire.Epoch + ":1"}
			if mode == "json" {
				args = append(args, "--json")
			}
			var out, failure bytes.Buffer
			code := cli.Run(args, strings.NewReader(""), &out, &failure)
			testwire.Wait(t, done)
			if code != 1 || !strings.Contains(failure.String(), "rebuild the mirror from a new copy") {
				t.Fatal(code, failure.String(), out.String())
			}
			var expected []string
			if mode == "json" {
				expected = []string{
					`"type":"start"`, `"type":"schema"`, `"checks":[{"name":"live","expression":"n = 1"}]`,
					`"default":"6100000000000000","conversion":"exact"`, `"kind":"add_check"`, `"default":"4142"`,
					`"type":"replication"`, `"revision":"` + revision + `"`,
					`[-1,0,3,"` + revision + `","rows",[[[-2,0,3,["4100000000000000",null]]],["01","7a"]]]`,
					`[0,0,3,"9007199254740993","form","` + formHex + `"],[1,0,3,"9007199254740993","form",null]`,
					`"tag":null,"txn":null,"txn_tables":null`, `"block_schema":"4142","chunk_schema":"00"`,
					`"tag":"6162","txn":7,"txn_tables":[{"table":"world","epoch":"` + testwire.Epoch + `"},{"table":"other","epoch":"` + testwire.SuccessorEpoch + `"}]`, `"type":"collect"`, `[1,0,3,"9007199254740993",124]`,
					`"type":"compact"`, `"before":"` + revision + `"`, `"type":"progress"`,
					`"type":"resync"`, `"parent_epoch":null,"fork_revision":null`,
				}
			} else {
				expected = []string{"start " + testwire.Epoch + ":1", "schema " + testwire.Epoch + ":2", "replication " + testwire.Epoch + ":" + revision,
					"default = x'4142'", "tag = x'6162'\n  txn = 7\n  txn_tables:\n    1) table = world, epoch = " + testwire.Epoch, "x'4100000000000000'", "x'7a'", "x'" + formHex + "'", "collect " + testwire.Epoch + ":9007199254740994", "before = " + revision,
					"progress " + testwire.Epoch + ":9007199254740996", "resync " + testwire.Epoch + ":9007199254740997"}
			}
			for _, want := range expected {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in %q", want, out.String())
				}
			}
		})
	}
}

func TestMalformedReplicationWatchWire(t *testing.T) {
	start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":1\r\n")
	prefix := ">10\r\n" + testwire.Bulk("replication") + testwire.Bulk(testwire.Epoch) + ":2\r\n:123\r\n_\r\n:1\r\n"
	for _, tc := range []struct {
		name, push, want string
	}{
		{"reserved", prefix + "*0\r\n_\r\n_\r\n*0\r\n", "invalid replication txn_tables"},
		{"version", prefix + "*1\r\n*5\r\n:0\r\n:0\r\n:1\r\n" + testwire.Bulk("form") + "_\r\n_\r\n_\r\n_\r\n", "invalid chunk version"},
		{"parameter", prefix + "*1\r\n*5\r\n:0\r\n:0\r\n:2\r\n" + testwire.Bulk("rows") + "*2\r\n*1\r\n*3\r\n:0\r\n:0\r\n*1\r\n:7\r\n_\r\n_\r\n_\r\n_\r\n", "expected parameter bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri, done := testwire.Script(t, []string{"WATCH world REPLICATION"}, []string{start + tc.push})
			var out, failure bytes.Buffer
			code := cli.Run([]string{"--uri", uri, "watch", "world", "--replication", "--json"}, strings.NewReader(""), &out, &failure)
			testwire.Wait(t, done)
			if code != 1 || strings.Count(out.String(), "\n") != 1 || !strings.Contains(failure.String(), tc.want) ||
				!strings.Contains(failure.String(), `"code":"CLIENT_ERROR","class":"fatal"`) {
				t.Fatal(code, out.String(), failure.String())
			}
		})
	}
}
