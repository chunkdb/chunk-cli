package output_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestBudgetErrorWire(t *testing.T) {
	for _, tc := range []struct {
		wire, want, class string
		code              int
	}{
		{"DISK_FULL reason=min_free_disk available=4 limit=9007199254740992", `"available":4,"limit":"9007199254740992"`, "backoff", 4},
		{"DISK_FULL reason=max_disk_bytes table=world used=5 limit=4", `"limit":4,"reason":"max_disk_bytes","table":"world","used":5`, "backoff", 4},
		{"DISK_FULL reason=disk_full", `"reason":"disk_full"`, "backoff", 4},
		{"BUSY reason=reply_budget", `"reason":"reply_budget"`, "backoff", 4},
		{"BUSY reason=input_budget", `"reason":"input_budget"`, "backoff", 4},
		{"BUSY reason=large_chunk_cache_full", `"reason":"large_chunk_cache_full"`, "backoff", 4},
		{"CONFLICT reason=history_limit", `"reason":"history_limit"`, "rerun", 3},
	} {
		for _, json := range []bool{false, true} {
			uri, done := testwire.Script(t, []string{"SET BLOCK 0 0 IN world n = 1"}, []string{"-ERR " + tc.wire + " refused\r\n"})
			args := []string{"--uri", uri}
			if json {
				args = append(args, "--json")
			}
			var stdout, stderr bytes.Buffer
			code := cli.Run(append(args, "SET BLOCK 0 0 IN world n = 1"), strings.NewReader(""), &stdout, &stderr)
			testwire.Wait(t, done)
			if code != tc.code || stdout.Len() != 0 || json && (!strings.Contains(stderr.String(), tc.want) ||
				!strings.Contains(stderr.String(), `"class":"`+tc.class+`"`)) || !json && (!strings.HasSuffix(stderr.String(), " refused\n") ||
				!strings.Contains(stderr.String(), "reason=")) {
				t.Fatal(code, stdout.String(), stderr.String())
			}
		}
	}
}

func TestLostScanHistoryWire(t *testing.T) {
	const statement = "SCAN CHUNKS FROM world SINCE 1"
	const message = "requested scan history is no longer retained"
	for _, tc := range []struct {
		wire, text, json string
	}{
		{"floor=7 epoch=" + testwire.Epoch, "epoch=" + testwire.Epoch + " floor=7",
			`"epoch":"` + testwire.Epoch + `","floor":7`},
		{"floor=18446744073709551614 epoch=" + testwire.Epoch + " current=18446744073709551615",
			"current=18446744073709551615 epoch=" + testwire.Epoch + " floor=18446744073709551614",
			`"current":"18446744073709551615","epoch":"` + testwire.Epoch + `","floor":"18446744073709551614"`},
	} {
		wire := "-ERR RESYNC_REQUIRED reason=history_lost " + tc.wire + " " + message + "\r\n"
		for _, json := range []bool{false, true} {
			uri, done := testwire.Script(t, []string{statement}, []string{wire})
			args := []string{"--uri", uri}
			want := "error: RESYNC_REQUIRED " + tc.text + " reason=history_lost " + message + "\n"
			if json {
				args = append(args, "--json")
				want = `{"error":{"code":"RESYNC_REQUIRED","class":"fatal","reason":"history_lost","keys":{` +
					tc.json + `,"reason":"history_lost"},"message":"` + message + `"}}` + "\n"
			}
			var out, failure bytes.Buffer
			code := cli.Run(append(args, statement), strings.NewReader(""), &out, &failure)
			testwire.Wait(t, done)
			if code != 1 || out.Len() != 0 || failure.String() != want {
				t.Fatal(code, out.String(), failure.String())
			}
		}
	}
}

func TestErrorFutureKeyRemainsStringWire(t *testing.T) {
	const statement = "SCAN CHUNKS FROM world SINCE 1"
	const wire = "-ERR RESYNC_REQUIRED reason=history_lost floor=7 epoch=" + testwire.Epoch +
		" future_key=2 requested scan history is no longer retained\r\n"
	uri, done := testwire.Script(t, []string{statement}, []string{wire})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "--json", statement}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), `"floor":7,"future_key":"2"`) {
		t.Fatal(code, out.String(), failure.String())
	}
}

func TestParameterFrameDeadlineWire(t *testing.T) {
	const statement = "SET BLOCK 0 0 IN world n = 1 PUBLISH 'orders' $1"
	const wire = "-ERR PROTOCOL reason=protocol incomplete parameter frame\r\n"
	message := filepath.Join(t.TempDir(), "message.bin")
	if err := os.WriteFile(message, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{{Command: statement, Reply: ""}, {Command: "$1", Reply: ""}, {Command: "x", Reply: wire}}})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "--json", "--in", message, statement}, strings.NewReader(""), &out, &failure)
	testwire.Wait(t, done)
	if code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), `"code":"PROTOCOL","class":"fatal","reason":"protocol"`) {
		t.Fatal(code, out.String(), failure.String())
	}
}

func TestFoundationCLIErrorExitCodes(t *testing.T) {
	for code, exit := range map[string]int{"VERSION_MISMATCH": 2, "CONDITION_FAILED": 2, "SCHEMA_MISMATCH": 2, "CONFLICT": 3, "BUSY": 4, "DISK_FULL": 4, "RATE_LIMITED": 4, "OUTCOME_UNKNOWN": 5, "SLOT_BUSY": 1, "MIGRATION_MISMATCH": 1, "CANCELLED": 1, "TIMEOUT": 1, "KILLED": 1, "FUTURE_ERROR": 1, "PROTOCOL": 1, "AUTH_REQUIRED": 1, "AUTH_FAILED": 1, "PERMISSION_DENIED": 1, "SYNTAX": 1, "INVALID_ARGUMENT": 1, "OUT_OF_RANGE": 1, "NO_TABLE": 1, "TABLE_EXISTS": 1, "BAD_REQUEST": 1, "SLOT_LOST": 1, "RESYNC_REQUIRED": 1, "CHECK_FAILED": 1, "UNKNOWN_COMMAND": 1, "INTERNAL": 1} {
		t.Run(code, func(t *testing.T) {
			uri, done := testwire.Script(t, []string{"SHOW TABLES"}, []string{"-ERR " + code + " reason=why current=18446744073709551615 future=a%20b%3Dc malformed=%Q0 backoff CONFLICT\r\n"})
			var out, failure bytes.Buffer
			if got := cli.Run([]string{"--uri", uri, "--json", "SHOW TABLES"}, strings.NewReader(""), &out, &failure); got != exit || out.Len() != 0 {
				t.Fatal(got, out.String(), failure.String())
			}
			var envelope struct {
				Error struct {
					Code, Class, Message string
					Reason               *string
					Keys                 map[string]any
				}
			}
			if err := json.Unmarshal(failure.Bytes(), &envelope); err != nil {
				t.Fatal(err, failure.String())
			}
			if envelope.Error.Code != code || envelope.Error.Class != (&chunkclient.ServerError{Code: code}).RetryClass() || envelope.Error.Reason == nil || *envelope.Error.Reason != "why" || envelope.Error.Message != "backoff CONFLICT" || envelope.Error.Keys["current"] != "18446744073709551615" || envelope.Error.Keys["future"] != "a b=c" || envelope.Error.Keys["malformed"] != "%Q0" {
				t.Fatal(failure.String())
			}
			testwire.Wait(t, done)
		})
	}
}
