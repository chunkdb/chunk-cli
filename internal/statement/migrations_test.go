package statement

import (
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestParseMigrations(t *testing.T) {
	text := "-- comment\r\n\r\n-- migrate: create_world\r\n  create  TABLE world (\r\n id u8,\r\n name text(32) DEFAULT 'it''s; $1  here') CHUNK 2 x 2\r\n-- migrate: checkpoint\r\nALTER TABLE world SET checkpoint_ms = 512\r\n"
	got, err := parseMigrations(strings.NewReader(text))
	want := []MigrationStep{{"create_world", "create  TABLE world ( id u8, name text(32) DEFAULT 'it''s; $1  here') CHUNK 2 x 2"}, {"checkpoint", "ALTER TABLE world SET checkpoint_ms = 512"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, %v", got, err)
	}
	for _, statement := range []string{"CREATE TABLE w (id u8)", "ALTER TABLE w ADD COLUMN id u8", "DROP TABLE w", "GRANT READ ON w TO bot", "REVOKE READ ON w FROM bot", "CREATE SLOT 'reader' ON w", "DROP SLOT 'reader' ON w"} {
		if _, err := parseMigrations(strings.NewReader("-- migrate: _1\n" + statement)); err != nil {
			t.Errorf("%q: %v", statement, err)
		}
	}
	for _, name := range []string{"a", "_", "_0", strings.Repeat("a", 63)} {
		if !validMigrationName(name) {
			t.Errorf("rejected %q", name)
		}
	}
}

func TestParseMigrationsRejectsInvalidFiles(t *testing.T) {
	for _, text := range []string{
		"", "-- comment", "CREATE TABLE w (id u8)", "-- migrate: a", "-- migrate: A\nDROP TABLE w", "-- migrate: 0a\nDROP TABLE w",
		"-- migrate: " + strings.Repeat("a", 64) + "\nDROP TABLE w", "-- migrate: x' DROP TABLE w\nDROP TABLE w",
		"-- migrate: a\nDROP TABLE w\n-- migrate: a\nDROP TABLE w", "-- migrate: a\nPING", "-- migrate: a\nMIGRATE 'b' DROP TABLE w",
		"-- migrate: a\nCREATE USER bot VERIFIER $1", "-- migrate: a\nALTER TABLE w ADD COLUMN text text(8) DEFAULT $1",
		"-- migrate: a\nDROP TABLE w; DROP TABLE z", "-- migrate: a\nALTER TABLE w ADD COLUMN t text(8) DEFAULT 'a\nb'",
		"-- migrate: a\nALTER TABLE w ADD COLUMN a u8;", "-- migrate: a\nALTER TABLE w ADD COLUMN a u8;; ALTER TABLE w ADD COLUMN b u8",
		"-- migrate: a\nALTER TABLE w ADD COLUMN a u8; PING", "-- migrate: a\n" + strings.Repeat("ALTER TABLE w ADD COLUMN a u8; ", 64) + "ALTER TABLE w ADD COLUMN b u8",
		"-- migrate: a\nDROP TA\rBLE w", "-- migrate: a\nDROP TABLE w\x00", "-- migrate: a\nDROP TABLE " + strings.Repeat("a", 65536),
	} {
		if _, err := parseMigrations(strings.NewReader(text)); err == nil {
			t.Errorf("accepted invalid file %q", text[:min(len(text), 100)])
		}
	}
	if _, err := parseMigrations(errorMigrationReader{}); err == nil || !strings.Contains(err.Error(), "broken input") {
		t.Fatalf("reader error: %v", err)
	}
}

type errorMigrationReader struct{}

func (errorMigrationReader) Read([]byte) (int, error) { return 0, errors.New("broken input") }

func TestMigratePreservesServerError(t *testing.T) {
	uri, done := testwire.Script(t, []string{"MIGRATE 'a' DROP TABLE w"}, []string{"-ERR CONFLICT a differs\r\n"})
	client, err := testwire.Connect(connect.Options{URI: uri, Timeout: time.Second}, cliout.Console{In: strings.NewReader(""), Out: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	err = RunMigrations(client, []MigrationStep{{"a", "DROP TABLE w"}}, io.Discard, false)
	var serverErr *chunkclient.ServerError
	if !errors.As(err, &serverErr) || serverErr.Code != "CONFLICT" {
		t.Fatalf("lost server error: %v", err)
	}
	client.Close()
	testwire.Wait(t, done)
}

func TestParseMigrationsRejectsNearMarkers(t *testing.T) {
	for _, marker := range []string{"--migrate: b", "--  migrate:b", "-- MIGRATE: b", "-- Migrate: b", "-- MiGrAtE: b", "--\tmigrate: b", "-- migrate : b", "-- migrate b"} {
		t.Run(marker, func(t *testing.T) {
			_, err := parseMigrations(strings.NewReader("-- migrate: a\nCREATE TABLE first (id u8)\n" + marker + "\nCREATE TABLE second (id u8)"))
			if err == nil || !strings.Contains(err.Error(), "line 3:") || !strings.Contains(err.Error(), "-- migrate: <name>") {
				t.Fatalf("near marker must fail at its own line: %v", err)
			}
		})
	}
	steps, err := parseMigrations(strings.NewReader("-- migration: explanation\n-- migrated data previously\n-- migrate: a\nCREATE TABLE first (id u8)"))
	if err != nil || len(steps) != 1 || steps[0].name != "a" {
		t.Fatalf("ordinary comments: %#v, %v", steps, err)
	}
}
