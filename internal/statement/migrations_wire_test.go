package statement_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestMigrationUnitWire(t *testing.T) {
	const first = "ALTER TABLE w ADD COLUMN name text(16) DEFAULT 'a; b'"
	const second = "ALTER TABLE w ADD COLUMN n u8"
	file := testwire.WriteMigrationFile(t, "-- migrate: unit\n"+first+";\n"+second+"\n")
	uri, done := testwire.Script(t, []string{"MIGRATE 'unit' " + first + "; " + second}, []string{"+applied\r\n"})
	var out, stderr bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "--json", "migrate", file}, strings.NewReader(""), &out, &stderr)
	if code != 0 || out.String() != "{\"name\":\"unit\",\"status\":\"applied\"}\n" || stderr.Len() != 0 {
		t.Fatal(code, out.String(), stderr.String())
	}
	testwire.Wait(t, done)
}

func TestMigrateFakeServer(t *testing.T) {
	file := testwire.WriteMigrationFile(t, "-- migrate: a\nCREATE TABLE w (id u8)\n-- migrate: b\nALTER TABLE w ADD COLUMN n u8\n-- migrate: c\nDROP TABLE w")
	for _, tc := range []struct {
		name         string
		replies      []string
		json         bool
		code         int
		out, failure string
	}{
		{"applied_skipped", []string{"+applied\r\n", "+skipped\r\n", "+applied\r\n"}, false, 0, "a applied\nb skipped\nc applied\n", ""},
		{"json", []string{"+skipped\r\n", "+applied\r\n", "+skipped\r\n"}, true, 0, "{\"name\":\"a\",\"status\":\"skipped\"}\n{\"name\":\"b\",\"status\":\"applied\"}\n{\"name\":\"c\",\"status\":\"skipped\"}\n", ""},
		{"conflict_stops", []string{"+applied\r\n", "-ERR CONFLICT b differs\r\n"}, false, 3, "a applied\n", "migration \"b\": CONFLICT b differs"},
		{"wrong_status_stops", []string{"+applied\r\n", "+OK\r\n"}, false, 1, "a applied\n", "migration \"b\": expected applied or skipped"},
		{"wrong_type_stops", []string{"$7\r\napplied\r\n"}, false, 1, "", "migration \"a\": expected applied or skipped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			commands := []string{"MIGRATE 'a' CREATE TABLE w (id u8)", "MIGRATE 'b' ALTER TABLE w ADD COLUMN n u8", "MIGRATE 'c' DROP TABLE w"}
			uri, done := testwire.Script(t, commands[:len(tc.replies)], tc.replies)
			args := []string{"--uri", uri}
			if tc.json {
				args = append(args, "--json")
			}
			args = append(args, "migrate", file)
			var out, failure bytes.Buffer
			if code := cli.Run(args, strings.NewReader(""), &out, &failure); code != tc.code || out.String() != tc.out || !strings.Contains(failure.String(), tc.failure) {
				t.Fatalf("got %d, %q, %q", code, out.String(), failure.String())
			}
			testwire.Wait(t, done)
		})
	}
}

func TestMigrationsFakeServer(t *testing.T) {
	const statement = "DROP TABLE w"
	record := func(timestamp, user string) string {
		return "*1\r\n" + testwire.Map("name", testwire.Bulk("a"), "applied_ms", timestamp, "user", user,
			"statement", testwire.Bulk(statement), "outcome", testwire.Bulk("applied"), "steps", "*1\r\n"+testwire.Bulk(statement))
	}
	const recordPrefix = "1)\n  name = a\n  applied_ms = 123\n  user = "
	const recordSuffix = "\n  statement = " + statement + "\n  outcome = applied\n  steps = [" + statement + "]\n"
	for _, tc := range []struct{ reply, want, failure string }{
		{"*0\r\n", "(empty)\n", ""},
		{record(":123\r\n", testwire.Bulk("")), recordPrefix + recordSuffix, ""},
		{record(":123\r\n", "_\r\n"), recordPrefix + "NULL" + recordSuffix, ""},
		{"+OK\r\n", "", "expected an array"},
		{"*1\r\n+OK\r\n", "", "expected a record map"},
		{"*1\r\n%0\r\n", "", "invalid or missing name"},
		{record(testwire.Bulk("123"), testwire.Bulk("")), "", "invalid or missing applied_ms"},
	} {
		uri, done := testwire.Script(t, []string{"SHOW MIGRATIONS"}, []string{tc.reply})
		var out, failure bytes.Buffer
		code := cli.Run([]string{"--uri", uri, "migrations"}, strings.NewReader(""), &out, &failure)
		wantCode := 0
		if tc.failure != "" {
			wantCode = 1
		}
		if code != wantCode || out.String() != tc.want || !strings.Contains(failure.String(), tc.failure) {
			t.Fatalf("got %d, %q, %q", code, out.String(), failure.String())
		}
		testwire.Wait(t, done)
	}
}

func TestMigrateValidatesBeforeConnecting(t *testing.T) {
	badFile := testwire.WriteMigrationFile(t, "-- migrate: a\nDROP TABLE w\n-- migrate: b\nPING")
	for _, args := range [][]string{{"migrate"}, {"migrate", "a", "b"}, {"migrations", "a"}, {"migrate", badFile}, {"--in", "x", "migrate", badFile}, {"--blocks", "migrations"}, {"--out", "x", "migrations"}, {"--new-password-file", "x", "migrations"}, {"migrate", filepath.Join(t.TempDir(), "missing")}} {
		var out, failure bytes.Buffer
		code := cli.Run(append([]string{"--uri", "http://invalid/"}, args...), strings.NewReader(""), &out, &failure)
		if code != 1 || strings.Contains(failure.String(), "unsupported scheme") {
			t.Fatalf("%v connected: %d, %q", args, code, failure.String())
		}
	}
}

func TestMigrateStatementDispatch(t *testing.T) {
	for _, keyword := range []string{"MIGRATE", "Migrate", "MiGrAtE", "migrate"} {
		t.Run(keyword, func(t *testing.T) {
			statement := keyword + " 'a' CREATE TABLE w (id u8)"
			uri, done := testwire.Script(t, []string{statement}, []string{"+applied\r\n"})
			var out, failure bytes.Buffer
			code := cli.Run([]string{"--uri", uri, keyword, "'a'", "CREATE", "TABLE", "w", "(id u8)"}, strings.NewReader(""), &out, &failure)
			if code != 0 || out.String() != "applied\n" || failure.Len() != 0 {
				t.Fatalf("statement dispatch: %d, %q, %q", code, out.String(), failure.String())
			}
			testwire.Wait(t, done)
		})
	}
}

func TestUppercaseMigrateDoesNotOpenFile(t *testing.T) {
	file := testwire.WriteMigrationFile(t, "-- migrate: a\nDROP TABLE world")
	statement := "MIGRATE " + file
	uri, done := testwire.Script(t, []string{statement}, []string{"-ERR SYNTAX expected quoted migration name\r\n"})
	var out, failure bytes.Buffer
	code := cli.Run([]string{"--uri", uri, "MIGRATE", file}, strings.NewReader(""), &out, &failure)
	if code != 1 || out.Len() != 0 || !strings.Contains(failure.String(), "SYNTAX expected quoted migration name") {
		t.Fatalf("uppercase dispatch: %d, %q, %q", code, out.String(), failure.String())
	}
	testwire.Wait(t, done)
}
