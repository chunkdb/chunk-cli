package watch

import (
	"bytes"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestTransactionPushes(t *testing.T) {
	null := chunkclient.Value{Kind: chunkclient.KindNull}
	column := chunkclient.Column{ID: 1, Name: "v", Type: chunkclient.ColumnType{Kind: chunkclient.ColumnUnsigned, Size: 8}}
	schemas := map[watchSchemaKey][]chunkclient.Column{{testwire.Epoch, 1}: {column}}
	pair := func(table, epoch string) chunkclient.Value {
		return testwire.ArrayValue(testwire.BulkValue(table), testwire.BulkValue(epoch))
	}
	tables := testwire.ArrayValue(pair("other", testwire.SuccessorEpoch), pair("world", testwire.Epoch))
	push := func(kind string, txn chunkclient.Value, trailer ...chunkclient.Value) chunkclient.Value {
		items := []chunkclient.Value{testwire.IntValue("1"), null, testwire.IntValue("1"), testwire.ArrayValue(), null, txn}
		if kind == "change" {
			items = append(items, testwire.ArrayValue())
		}
		return watchPush(kind, append(items, trailer...)...)
	}
	seven := testwire.IntValue("7")
	for _, kind := range []string{"change", "chunks"} {
		for _, json := range []bool{false, true} {
			var out bytes.Buffer
			// The messages are empty when only the transaction adds a trailer.
			err := printWatchEvent(&out, push(kind, seven, testwire.ArrayValue(), tables), json, schemas, nil)
			want := "  txn = 7\n  txn table other epoch " + testwire.SuccessorEpoch + "\n"
			if json {
				want = `"txn_tables":[{"table":"other","epoch":"` + testwire.SuccessorEpoch + `"},{"table":"world","epoch":"` + testwire.Epoch + `"}]}`
			}
			if err != nil || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "messages") {
				t.Fatal(kind, err, out.String())
			}
			for name, bad := range map[string]chunkclient.Value{
				"empty messages alone": push(kind, seven, testwire.ArrayValue()),
				"tables without txn":   push(kind, null, testwire.ArrayValue(), tables),
				"bad epoch":            push(kind, seven, testwire.ArrayValue(), testwire.ArrayValue(pair("world", "x"))),
			} {
				if err := printWatchEvent(&out, bad, json, schemas, nil); err == nil {
					t.Fatal(kind, name)
				}
			}
		}
	}
}
