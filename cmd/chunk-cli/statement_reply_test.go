package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

func TestStatementReplyWire(t *testing.T) {
	const null = "_\r\n"
	const number = ":9007199254740992\r\n"
	const epoch = "0123456789abcdef0123456789abcdef"
	progress := watchWireMap("files_done", ":1\r\n", "files_total", ":2\r\n", "bytes_done", ":3\r\n", "bytes_total", ":4\r\n")
	connection := func(progress string) string {
		return "*1\r\n" + watchWireMap("id", number, "user", null, "peer", watchWireBulk("peer"),
			"state", watchWireBulk("running"), "statement", watchWireBulk("RESTORE TABLE"), "progress", progress)
	}
	cut := watchWireMap("table", watchWireBulk("world"), "epoch", watchWireBulk(epoch), "revision", number)
	backup := func(tables string) string {
		return watchWireMap("tables", tables, "files", ":8\r\n", "bytes", ":632\r\n", "cuts", "*1\r\n"+cut)
	}
	restore := func(epochField string) string {
		return watchWireMap("table", watchWireBulk("new_world"), "epoch", watchWireBulk(epoch), "parent_epoch", epochField,
			"fork_revision", number, "files", ":3\r\n", "bytes", ":245\r\n")
	}
	users := func(grants string) string {
		return "*1\r\n" + watchWireMap("name", watchWireBulk("bot"), "manages_users", "#f\r\n",
			"requires_channel_binding", "#t\r\n", "verifiers", ":2\r\n", "grants", grants,
			"server_rights", "*1\r\n"+watchWireBulk("MONITOR"))
	}
	const firstStep = "ALTER TABLE w ADD COLUMN a u8"
	const secondStep = "ALTER TABLE w ADD COLUMN b u8"
	const migrationStatement = firstStep + "; " + secondStep
	migration := func(user string) string {
		return "*1\r\n" + watchWireMap("name", watchWireBulk("a"), "applied_ms", ":123\r\n", "user", user,
			"statement", watchWireBulk(migrationStatement), "outcome", watchWireBulk("applied"),
			"steps", "*2\r\n"+watchWireBulk(firstStep)+watchWireBulk(secondStep))
	}
	scan := func(row, cursor string) string {
		return watchWireMap("chunks", "*1\r\n"+row, "more", "#t\r\n", "after", cursor,
			"epoch", watchWireBulk(epoch), "position", null, "retained_deletion_floor", ":1\r\n")
	}
	const cursor = "*3\r\n:0\r\n:0\r\n:1\r\n"
	const scanRow = "*4\r\n:0\r\n:0\r\n:0\r\n" + number
	for _, tc := range []struct {
		statement, reply, text, json, broken, errorPart string
	}{
		{"PING", "+PONG\r\n", "PONG\n", "\"PONG\"\n", "+OK\r\n", "expected PONG"},
		{"FLUSH WAL", "+OK\r\n", "OK\n", "\"OK\"\n", null, "expected OK"},
		{"SET BLOCK 0 0 IN world n=1", number, "9007199254740992\n", "\"9007199254740992\"\n", null, "invalid revision"},
		{"COMPACT TOMBSTONES world BEFORE 2", ":2\r\n", "2\n", "2\n", ":-1\r\n", "invalid revision"},
		{"SHOW TABLES", "*1\r\n" + watchWireBulk("world"), "1) world\n", "[\"world\"]\n", "*1\r\n" + null, "invalid table name"},
		{"SHOW METRICS", watchWireBulk("chunkdb_metric 1\n"), "chunkdb_metric 1\n", "\"chunkdb_metric 1\\n\"\n", "+OK\r\n", "expected UTF-8 text"},
		{"CANCEL 0", watchWireMap("cancelled", "#f\r\n"), "cancelled = false\n", "{\"cancelled\":false}\n", watchWireMap("cancelled", ":0\r\n"), "invalid or missing cancelled"},
		{"KILL CONNECTION 0", watchWireMap("killed", "#f\r\n"), "killed = false\n", "{\"killed\":false}\n", watchWireMap("killed", "#f\r\n", "killed", "#t\r\n"), "duplicate killed"},
		{"MIGRATE 'a' DROP TABLE w", "+skipped\r\n", "skipped\n", "\"skipped\"\n", "+OK\r\n", "expected applied or skipped"},
		{"SHOW MIGRATIONS", migration(null),
			"1)\n  name = a\n  applied_ms = 123\n  user = NULL\n  statement = " + migrationStatement + "\n  outcome = applied\n  steps = [" + firstStep + ", " + secondStep + "]\n",
			`[{"name":"a","applied_ms":123,"user":null,"statement":"` + migrationStatement + `","outcome":"applied","steps":["` + firstStep + `","` + secondStep + `"]}]` + "\n",
			migration(":0\r\n"), "invalid or missing user"},
		{"SHOW CONNECTIONS", connection(progress), "1)\n  id = 9007199254740992\n  user = NULL\n  peer = peer\n  state = running\n  statement = RESTORE TABLE\n  progress:\n    files_done = 1\n    files_total = 2\n    bytes_done = 3\n    bytes_total = 4\n",
			`[{"id":"9007199254740992","user":null,"peer":"peer","state":"running","statement":"RESTORE TABLE","progress":{"files_done":1,"files_total":2,"bytes_done":3,"bytes_total":4}}]` + "\n",
			connection(watchWireMap("files_done", ":1\r\n")), "invalid or missing files_total"},
		{"SHOW USERS", users(watchWireMap("world", watchWireBulk("READ"))), "1)\n  name = bot\n  manages_users = false\n  requires_channel_binding = true\n  verifiers = 2\n  grants:\n    world = READ\n  server_rights = [MONITOR]\n",
			`[{"name":"bot","manages_users":false,"requires_channel_binding":true,"verifiers":2,"grants":{"world":"READ"},"server_rights":["MONITOR"]}]` + "\n",
			users(watchWireMap("world", ":1\r\n")), "invalid grant"},
		{"BACKUP TO 'snapshot'", backup(":1\r\n"), "tables = 1\nfiles = 8\nbytes = 632\ncuts:\n  1) table = world, epoch = " + epoch + ", revision = 9007199254740992\n",
			`{"tables":1,"files":8,"bytes":632,"cuts":[{"table":"world","epoch":"` + epoch + `","revision":"9007199254740992"}]}` + "\n",
			backup(":2\r\n"), "table count and cuts disagree"},
		{"RESTORE TABLE world FROM 'snapshot' AS new_world", restore(watchWireBulk(epoch)),
			"table = new_world\nepoch = " + epoch + "\nparent_epoch = " + epoch + "\nfork_revision = 9007199254740992\nfiles = 3\nbytes = 245\n",
			`{"table":"new_world","epoch":"` + epoch + `","parent_epoch":"` + epoch + `","fork_revision":"9007199254740992","files":3,"bytes":245}` + "\n",
			restore(watchWireBulk("bad")), "invalid or missing parent_epoch"},
		{"AGGREGATE CHUNK 0 0 FROM world COUNT(*), AVG(n)", watchWireMap("count(*)", ":1\r\n", "avg(n)", ",2.5\r\n"), "count(*) = 1\navg(n) = 2.5\n",
			`{"count(*)":1,"avg(n)":2.5}` + "\n", watchWireMap("count(*)", null, "avg(n)", ":2\r\n"), "invalid result for count(*)"},
		{"AGGREGATE BLOCKS 0 0 0 TO 1 1 1 FROM world MAX(n) WHERE tag = 'BY CHUNK' BY CHUNK", "*1\r\n" + scanRow, "1) [0, 0, 0, 9007199254740992]\n",
			`[[0,0,0,"9007199254740992"]]` + "\n", "*1\r\n*3\r\n:0\r\n:0\r\n:0\r\n", "row does not match"},
		{"SCAN CHUNKS FROM world WHERE n > 0 LIMIT 1", scan(scanRow, cursor),
			"chunks:\n  1) [0, 0, 0, 9007199254740992]\nmore = true\nafter = [0, 0, 1]\nepoch = " + epoch + "\nposition = NULL\nretained_deletion_floor = 1\n",
			`{"chunks":[[0,0,0,"9007199254740992"]],"more":true,"after":[0,0,1],"epoch":"` + epoch + `","position":null,"retained_deletion_floor":1}` + "\n",
			scan(scanRow, "*2\r\n:0\r\n:0\r\n"), "invalid after coordinate"},
		{"SCAN CHUNKS FROM world BLOCKS 0 0 0 TO 0 0 0 LIMIT 1", scan(scanRow, cursor),
			"chunks:\n  1) [0, 0, 0, 9007199254740992]\nmore = true\nafter = [0, 0, 1]\nepoch = " + epoch + "\nposition = NULL\nretained_deletion_floor = 1\n",
			`{"chunks":[[0,0,0,"9007199254740992"]],"more":true,"after":[0,0,1],"epoch":"` + epoch + `","position":null,"retained_deletion_floor":1}` + "\n",
			scan(scanRow, null), "after and more disagree"},
	} {
		t.Run(tc.statement, func(t *testing.T) {
			for _, form := range []struct {
				json                bool
				wire, want, failure string
			}{
				{false, tc.reply, tc.text, ""},
				{true, tc.reply, tc.json, ""},
				{false, tc.broken, "", tc.errorPart},
				{true, tc.broken, "", tc.errorPart},
			} {
				uri, done := fakeMigrationServer(t, []string{tc.statement}, []string{form.wire})
				args := []string{"--uri", uri}
				if form.json {
					args = append(args, "--json")
				}
				var out, failure bytes.Buffer
				code := run(append(args, tc.statement), strings.NewReader(""), &out, &failure)
				if form.failure == "" {
					if code != 0 || out.String() != form.want || failure.Len() != 0 {
						t.Fatalf("got %d, stdout %q, stderr %q; want %q", code, out.String(), failure.String(), form.want)
					}
				} else if code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), form.failure) {
					t.Fatalf("bad reply got %d, stdout %q, stderr %q; want %q", code, out.String(), failure.String(), form.failure)
				}
				waitSlotServer(t, done)
			}
		})
	}
}

func TestStatementReplyClassification(t *testing.T) {
	scan := classify(`SCAN CHUNKS FROM world WHERE n > limit AND tag = 'WITH DATA' COLUMNS (kind, columns) WITH DATA SINCE 3LIMIT 10 AFTER 0 1 0`)
	if scan.kind != statementScanChunks || !scan.scanWhere || scan.scanSince == nil || *scan.scanSince != 3 ||
		scan.scanAfter == nil || *scan.scanAfter != [3]int64{0, 1, 0} || strings.Join(scan.columns, ",") != "kind,columns" {
		t.Fatalf("data scan: %+v", scan)
	}
	if scan := classify(`SCAN CHUNKS FROM world WHERE tag = 'WITH DATA' AND columns`); scan.kind != statementScanIndex || !scan.scanWhere {
		t.Fatalf("metadata scan: %+v", scan)
	}
	for _, statement := range []string{
		"SET BLOCK 0 0IN world returning=42RETURNING returning, kind",
		"DELETE BLOCK 0 0FROM world RETURNING OLD returning, kind",
	} {
		got := classify(statement)
		if got.kind != statementReturning || got.table != "world" || strings.Join(got.columns, ",") != "returning,kind" {
			t.Errorf("%s: %+v", statement, got)
		}
	}
	if got := classify(`SET BLOCK 0 0 IN world returning = kind`); got.kind != statementOther {
		t.Fatalf("plain write: %+v", got)
	}
	if got := classify("GET BLOCK 0 0FROM world"); got.kind != statementGetBlock || got.table != "world" {
		t.Fatalf("compact block: %+v", got)
	}
}

func TestShellRejectsMalformedTransactionReply(t *testing.T) {
	for _, control := range []struct{ statement, reply, failure string }{
		{"BEGIN", "+PONG\r\n", "BEGIN: expected OK"},
		{"COMMIT", "#t\r\n", "COMMIT: invalid revision"},
		{"ROLLBACK", ":1\r\n", "ROLLBACK: expected OK"},
	} {
		statements, replies := []string{control.statement}, []string{control.reply}
		input, want := control.statement+"\n", "chunk> "
		if control.statement != "BEGIN" {
			statements = append([]string{"BEGIN"}, statements...)
			replies = append([]string{"+OK\r\n"}, replies...)
			input, want = "BEGIN\n"+input, "chunk> OK\nchunk*> "
		}
		uri, done := fakeMigrationServer(t, statements, replies)
		var out, failure bytes.Buffer
		code := run([]string{"--uri", uri, "shell"}, strings.NewReader(input), &out, &failure)
		if code != 1 || out.String() != want || !strings.Contains(failure.String(), control.failure) {
			t.Fatalf("%s: exit %d, output %q, stderr %q", control.statement, code, out.String(), failure.String())
		}
		waitSlotServer(t, done)
	}
}

func TestColumnDefaultAcceptsRoundTripFloat32(t *testing.T) {
	column := chunkclient.Column{
		Name:    "weight",
		Type:    chunkclient.ColumnType{Kind: chunkclient.ColumnFloat32},
		Default: chunkclient.Value{Kind: chunkclient.KindDouble, Text: "3.4028235e+38"},
	}
	if err := validateColumnDefaults("DESCRIBE", []chunkclient.Column{column}, true); err != nil {
		t.Fatal(err)
	}
	column.Default.Text = "1e39"
	if err := validateColumnDefaults("DESCRIBE", []chunkclient.Column{column}, true); err == nil {
		t.Fatal("accepted finite f32 overflow")
	}
}

func TestReturningCoordinateNamedColumnWire(t *testing.T) {
	const statement = "SET BLOCK 2 3 IN world x = 9 RETURNING x"
	schema := admissionDescribe(watchEpoch, 1, admissionColumn("x", "u8", 1), 1, 2)
	reply := watchWireMap("applied", "#t\r\n", "version", ":1\r\n", "rows", "*1\r\n*3\r\n:2\r\n:3\r\n:9\r\n")
	uri, done := fakeMigrationServer(t, []string{"DESCRIBE world", statement}, []string{schema, reply})
	var out, failure bytes.Buffer
	code := run([]string{"--uri", uri, "--json", statement}, strings.NewReader(""), &out, &failure)
	waitSlotServer(t, done)
	const want = `{"applied":true,"version":1,"rows":[{"x":2,"y":3,"values":{"x":9}}]}` + "\n"
	if code != 0 || out.String() != want || failure.Len() != 0 {
		t.Fatal(code, out.String(), failure.String())
	}
}

func TestApplyReplyWire(t *testing.T) {
	const payload = ">3\r\n$8\r\nprogress\r\n$32\r\n" + watchEpoch + "\r\n:8\r\n"
	file := migrationFile(t, payload)
	for _, tc := range []struct {
		reply, want string
		json        bool
	}{
		{"+applied\r\n", "applied\n", false},
		{"+skipped\r\n", "\"skipped\"\n", true},
		{"+OK\r\n", "", true},
	} {
		// Each bulk body is the original push, including its final CRLF.
		lines := strings.Split(payload, "\r\n")
		commands := append([]string{"APPLY $1", fmt.Sprintf("$%d", len(payload))}, lines...)
		replies := make([]string, len(commands))
		replies[len(replies)-1] = tc.reply
		uri, done := fakeMigrationServer(t, commands, replies)
		args := []string{"--uri", uri, "--in", file}
		if tc.json {
			args = append(args, "--json")
		}
		var stdout, stderr bytes.Buffer
		code := run(append(args, "APPLY $1"), strings.NewReader(""), &stdout, &stderr)
		waitSlotServer(t, done)
		if stdout.String() != tc.want || tc.want != "" && (code != 0 || stderr.Len() != 0) ||
			tc.want == "" && (code != 1 || !strings.Contains(stderr.String(), "APPLY: expected applied or skipped")) {
			t.Fatal(code, stdout.String(), stderr.String())
		}
	}
}

func TestApplyCatalogReplyWire(t *testing.T) {
	const payload = ">3\r\n$8\r\nprogress\r\n$32\r\n" + watchEpoch + "\r\n:8\r\n"
	file := migrationFile(t, payload)
	position := watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", "(18446744073709551615\r\n", "later", "#t\r\n")
	for _, tc := range []struct {
		statement, reply, want, failure string
	}{
		{"APPLY CATALOG $1", position, `{"epoch":"` + watchEpoch + `","revision":"18446744073709551615","later":true}`, ""},
		{"apply catalog$1", "_\r\n", "", "APPLY CATALOG: expected a map"},
		{"SHOW APPLIED CATALOG", "_\r\n", "null", ""},
		{"SHOW APPLIED CATALOG", position, `{"epoch":"` + watchEpoch + `","revision":"18446744073709551615","later":true}`, ""},
		{"SHOW APPLIED CATALOG", watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", "#t\r\n"), "", "invalid or missing revision"},
	} {
		commands := []string{tc.statement}
		args := []string{"--json"}
		if strings.HasPrefix(strings.ToUpper(tc.statement), "APPLY") {
			commands = append(commands, fmt.Sprintf("$%d", len(payload)))
			commands = append(commands, strings.Split(payload, "\r\n")...)
			args = append(args, "--in", file)
		}
		replies := make([]string, len(commands))
		replies[len(replies)-1] = tc.reply
		uri, done := fakeMigrationServer(t, commands, replies)
		var out, failure bytes.Buffer
		code := run(append(args, "--uri", uri, tc.statement), strings.NewReader(""), &out, &failure)
		waitSlotServer(t, done)
		if tc.failure == "" && (code != 0 || out.String() != tc.want+"\n" || failure.Len() != 0) ||
			tc.failure != "" && (code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), tc.failure)) {
			t.Fatal(tc.statement, code, out.String(), failure.String())
		}
	}
}

func TestApplyGroupRefusalWire(t *testing.T) {
	const statement = "APPLY GROUP $1 $2"
	const wire = "-ERR INVALID_ARGUMENT reason=invalid_argument APPLY GROUP requires commit group replication, which is not available yet\r\n"
	first, second := migrationFile(t, "a"), migrationFile(t, "b")
	uri, done := fakeMigrationServer(t, []string{statement, "$1", "a", "$1", "b"}, []string{"", "", "", "", wire})
	var out, failure bytes.Buffer
	code := run([]string{"--uri", uri, "--json", "--in", first, "--in", "2=" + second, statement}, strings.NewReader(""), &out, &failure)
	waitSlotServer(t, done)
	if code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), `"code":"INVALID_ARGUMENT"`) ||
		!strings.Contains(failure.String(), "APPLY GROUP requires commit group replication") {
		t.Fatal(code, out.String(), failure.String())
	}
}

func TestFrozenStatusWire(t *testing.T) {
	flags := []string{"enabled", "*0\r\n", "compat", ":0\r\n", "ro_compat", ":0\r\n", "incompat", ":0\r\n"}
	reason := "its slots' durable frontier stopped because storage failed"
	table := watchWireMap(append([]string{"name", watchWireBulk("world"), "state", watchWireBulk("frozen"), "reason", watchWireBulk(reason)}, flags...)...)
	wire := watchWireMap("directory", watchWireMap(flags...), "tables", "*1\r\n"+table, "activation_pending", "#f\r\n")
	for _, json := range []bool{false, true} {
		uri, done := fakeMigrationServer(t, []string{"SHOW STATUS"}, []string{wire})
		args := []string{"--uri", uri}
		want := "state = frozen\n    reason = " + reason
		if json {
			args = append(args, "--json")
			want = `"state":"frozen","reason":"` + reason + `"`
		}
		var stdout, stderr bytes.Buffer
		code := run(append(args, "SHOW STATUS"), strings.NewReader(""), &stdout, &stderr)
		waitSlotServer(t, done)
		if code != 0 || !strings.Contains(stdout.String(), want) || stderr.Len() != 0 {
			t.Fatal(code, stdout.String(), stderr.String())
		}
	}
}

func TestAppliedCatalogStatusWire(t *testing.T) {
	flags := watchWireMap("compat", ":0\r\n", "ro_compat", ":0\r\n", "incompat", ":0\r\n", "enabled", "*0\r\n")
	status := func(position string) string {
		return watchWireMap("version", watchWireBulk("2.0"), "uptime_ms", ":1\r\n", "read_only", "#f\r\n",
			"directory", flags, "tables", "*0\r\n", "fenced", "*0\r\n", "activation_pending", "#f\r\n",
			"applied_catalog", position)
	}
	for _, position := range []string{"_\r\n", watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":8\r\n")} {
		uri, done := fakeMigrationServer(t, []string{"SHOW STATUS"}, []string{status(position)})
		var out, failure bytes.Buffer
		code := run([]string{"--uri", uri, "--json", "SHOW STATUS"}, strings.NewReader(""), &out, &failure)
		waitSlotServer(t, done)
		want := `"applied_catalog":null`
		if position != "_\r\n" {
			want = `"applied_catalog":{"epoch":"` + watchEpoch + `","revision":8}`
		}
		if code != 0 || !strings.Contains(out.String(), want) || failure.Len() != 0 {
			t.Fatal(code, out.String(), failure.String())
		}
	}
	checkBadAdminReply(t, "SHOW STATUS", status(watchWireMap("epoch", watchWireBulk("bad"), "revision", ":8\r\n")), "invalid or missing epoch")
}

func TestAggregateReplyExtensionWire(t *testing.T) {
	const statement = "AGGREGATE CHUNK 0 0 FROM world COUNT(*), MAX(n)"
	reply := watchWireMap("count(*)", ":1\r\n", "future", "#t\r\n", "max(n)", ":2\r\n")
	checkAdminReply(t, statement, reply, "count(*) = 1\nfuture = true\nmax(n) = 2", `{"count(*)":1,"future":true,"max(n)":2}`)
	checkBadAdminReply(t, statement, watchWireMap("count(*)", ":1\r\n", "future", "#t\r\n"), "missing result for max(n)")
	checkBadAdminReply(t, statement, watchWireMap("count(*)", ":1\r\n", "count(*)", ":1\r\n", "max(n)", ":2\r\n"), "duplicate or out-of-order result")
}

func TestPublishReplyForms(t *testing.T) {
	for _, statement := range []string{
		"SET BLOCK 0 0 IN world n = 1 RETURNING NEW n PUBLISH 'events' $1",
		"DELETE BLOCK 0 0 FROM world RETURNING OLD n PUBLISH 'events' x'00'",
	} {
		info := classify(statement)
		if info.kind != statementReturning || strings.Join(info.columns, ",") != "n" {
			t.Fatal(statement, info)
		}
	}
	for _, statement := range []string{
		"SET CHUNK -1 0 IN world COLUMNS n $1 IF ABSENT PUBLISH 'events' $2",
		"SET CHUNK -1 0 IN world COLUMNS n $1PUBLISH'events'$2",
	} {
		if shape, ok := rawChunkShapeOf(statement); !ok || shape.table != "world" || strings.Join(shape.columns, ",") != "n" {
			t.Fatal(statement, shape, ok)
		}
	}
}
