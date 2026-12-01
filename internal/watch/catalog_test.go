package watch

import (
	"bytes"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestParseCatalogWatchArgs(t *testing.T) {
	for _, args := range [][]string{{"--catalog"}, {"--catalog", "--json", "--no-reconnect"}, {"--json", "--catalog"}} {
		opts, err := parseWatchArgs(args, false)
		if err != nil || !opts.catalog || opts.statement != "WATCH CATALOG" || opts.table != "" {
			t.Fatal(args, opts, err)
		}
	}
	if opts, err := parseWatchArgs([]string{"--catalog", "--json"}, false); err != nil || !opts.json {
		t.Fatal(opts, err)
	}
	if opts, err := parseWatchArgs([]string{"--catalog", "--no-reconnect"}, true); err != nil || !opts.json || !opts.noReconnect {
		t.Fatal(opts, err)
	}
	if opts, err := parseWatchArgs([]string{"--catalog", "--after", strings.ToUpper(testwire.Epoch) + ":18446744073709551615"}, false); err != nil ||
		opts.statement != "WATCH CATALOG AFTER "+testwire.Epoch+" 18446744073709551615" {
		t.Fatal(opts, err)
	}
	for _, args := range [][]string{{"--catalog", "world"}, {"world", "--catalog"}, {"--catalog", "--slot", "s"}, {"--catalog", "--after", ""}, {"--catalog", "--after", testwire.Epoch + ":-1"}, {"--catalog", "--chunks"}, {"--catalog", "--area-input"}} {
		if _, err := parseWatchArgs(args, false); err == nil {
			t.Error("accepted", args)
		}
	}
	// The URI path table does not apply to a catalog watch.
	if !wantsCatalog([]string{"--json", "--catalog"}) || wantsCatalog([]string{"world", "--json"}) {
		t.Fatal("wantsCatalog")
	}
}

func catalogEntry(kind, action, name string, table chunkclient.Value, data chunkclient.Value) chunkclient.Value {
	return testwire.MapValue(testwire.BulkValue("kind"), testwire.BulkValue(kind), testwire.BulkValue("action"), testwire.BulkValue(action), testwire.BulkValue("name"), testwire.BulkValue(name), testwire.BulkValue("table"), table, testwire.BulkValue("data"), data)
}

func TestPrintCatalogEvent(t *testing.T) {
	null := chunkclient.Value{Kind: chunkclient.KindNull}
	flag := chunkclient.Value{Kind: chunkclient.KindBool}
	column := testwire.MapValue(testwire.BulkValue("id"), testwire.IntValue("1"), testwire.BulkValue("name"), testwire.BulkValue("payload"), testwire.BulkValue("type"), testwire.BulkValue("bytes(8)"),
		testwire.BulkValue("null"), flag, testwire.BulkValue("required"), flag, testwire.BulkValue("default"), testwire.BulkValue("ab"))
	data := testwire.MapValue(
		testwire.BulkValue("table"), testwire.BulkValue("world"), testwire.BulkValue("version"), testwire.IntValue("1"),
		testwire.BulkValue("columns"), testwire.ArrayValue(column),
		testwire.BulkValue("chunk"), testwire.ArrayValue(testwire.IntValue("2"), testwire.IntValue("2")),
		testwire.BulkValue("large"), testwire.ArrayValue(testwire.IntValue("8"), testwire.IntValue("8")), testwire.BulkValue("options"), testwire.MapValue(),
		testwire.BulkValue("epoch"), testwire.BulkValue(testwire.Epoch), testwire.BulkValue("dims"), testwire.IntValue("2"), testwire.BulkValue("chunk_columns"), testwire.ArrayValue(),
	)
	filters := testwire.MapValue(testwire.BulkValue("area"), null, testwire.BulkValue("column_ids"), null, testwire.BulkValue("columns"), null,
		testwire.BulkValue("no_before"), flag, testwire.BulkValue("chunks"), flag)
	events := testwire.ArrayValue(
		catalogEntry("table", "create", "world", null, data),
		catalogEntry("slot", "create", "consumer", testwire.BulkValue("world"), testwire.MapValue(testwire.BulkValue("owner"), null, testwire.BulkValue("filters"), filters)),
		catalogEntry("user", "drop", "bot", null, null),
	)
	var out bytes.Buffer
	if err := printCatalogEvent(&out, watchPush("catalog", testwire.IntValue("125"), testwire.BulkValue("admin"), events, null), false); err != nil {
		t.Fatal(err)
	}
	if want := "catalog revision 9 time_ms 125 user admin\n  create table world\n  create slot consumer on world\n  drop user bot\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
	// The whole-catalog event names no user.
	out.Reset()
	if err := printCatalogEvent(&out, watchPush("catalog", testwire.IntValue("125"), null, testwire.ArrayValue(), null), false); err != nil || out.String() != "catalog revision 9 time_ms 125\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
	out.Reset()
	if err := printCatalogEvent(&out, watchPush("catalog", testwire.IntValue("125"), null, events, null), true); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`{"type":"catalog","position":{"epoch":"` + testwire.Epoch + `","revision":9},"commit_time_ms":125,"user":null,"events":[`, `{"kind":"table","action":"create","name":"world","table":null,"data":{"table":"world","version":1,`, `"default":"6162"`, `"data":null}],"txn":null}`} {
		if !strings.Contains(out.String(), part) {
			t.Fatalf("JSON %q lacks %q", out.String(), part)
		}
	}

	out.Reset()
	if err := printCatalogEvent(&out, watchPush("progress"), false); err != nil || out.String() != "progress "+testwire.Epoch+":9\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
	out.Reset()
	if err := printCatalogEvent(&out, watchPush("resync", null, null), false); err != nil || !strings.HasPrefix(out.String(), "resync "+testwire.Epoch+":9; rebuild your catalog from the next snapshot") {
		t.Fatalf("%q %v", out.String(), err)
	}
	out.Reset()
	if err := printCatalogEvent(&out, watchPush("resync", null, null), true); err != nil || out.String() != `{"type":"resync","position":{"epoch":"`+testwire.Epoch+`","revision":9}}`+"\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
	// A future push kind is skipped; a table event does not belong to the stream.
	out.Reset()
	if err := printCatalogEvent(&out, watchPush("future"), false); err != nil || out.Len() != 0 {
		t.Fatalf("%q %v", out.String(), err)
	}
	if err := printCatalogEvent(&out, watchPush("change", testwire.IntValue("1"), null, testwire.IntValue("1"), testwire.ArrayValue()), false); err == nil || out.Len() != 0 {
		t.Fatalf("change accepted: %q %v", out.String(), err)
	}
	broken := watchPush("catalog", testwire.IntValue("125"), null, testwire.ArrayValue(catalogEntry("table", "create", "world", testwire.IntValue("1"), data)), null)
	if err := printCatalogEvent(&out, broken, false); err == nil || out.Len() != 0 {
		t.Fatalf("invalid table accepted: %q %v", out.String(), err)
	}
	for _, event := range []chunkclient.Value{
		catalogEntry("table", "create", "other", null, data),
		catalogEntry("table", "drop", "world", null, data),
		catalogEntry("slot", "alter", "consumer", testwire.BulkValue("world"), testwire.MapValue(testwire.BulkValue("owner"), null)),
		catalogEntry("user", "alter", "bot", null, testwire.MapValue(testwire.BulkValue("name"), testwire.BulkValue("bot"))),
	} {
		broken := watchPush("catalog", testwire.IntValue("125"), null, testwire.ArrayValue(event), null)
		if err := printCatalogEvent(&out, broken, true); err == nil || out.Len() != 0 {
			t.Fatalf("invalid catalog record accepted: %q %v", out.String(), err)
		}
	}
}

func TestFoundationReservedCatalogFields(t *testing.T) {
	null := chunkclient.Value{Kind: chunkclient.KindNull}
	event := testwire.MapValue(testwire.BulkValue("kind"), testwire.BulkValue("future"), testwire.BulkValue("action"), null, testwire.BulkValue("name"), null, testwire.BulkValue("table"), null, testwire.BulkValue("data"), testwire.MapValue(testwire.BulkValue("future"), testwire.IntValue("9007199254740992")), testwire.BulkValue("extension"), testwire.ArrayValue(null))
	whole := chunkclient.Value{Kind: chunkclient.KindBool, Bool: false}
	push := watchPush("catalog", testwire.IntValue("1"), null, testwire.ArrayValue(event), null, whole, testwire.BulkValue("future-catalog-field"))
	var out bytes.Buffer
	if err := printWatchEvent(&out, push, true, nil, nil); err != nil ||
		!strings.Contains(out.String(), `"future":"9007199254740992"`) ||
		!strings.Contains(out.String(), `"extension":[null]`) ||
		!strings.Contains(out.String(), `"whole":false`) ||
		strings.Contains(out.String(), "future-catalog-field") {
		t.Fatal(out.String(), err)
	}
	broken := event
	broken.Map = append([]chunkclient.MapEntry{}, event.Map...)
	broken.Map[0].Value = testwire.IntValue("1")
	push.Items[5] = testwire.ArrayValue(broken)
	out.Reset()
	if err := printWatchEvent(&out, push, true, nil, nil); err == nil || err.Error() != "WATCH: invalid catalog kind" || out.Len() != 0 {
		t.Fatal("invalid catalog field printed", err, out.String())
	}
}
