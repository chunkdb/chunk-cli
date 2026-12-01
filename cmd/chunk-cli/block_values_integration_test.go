package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServerLookupAndTaggedReturningProjections(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "ENABLE FEATURE 'secondary_indexes'")
	s.ok(t, "ENABLE FEATURE 'messages'")
	s.ok(t, "ENABLE FEATURE 'write_tags'")
	s.ok(t, "CREATE TABLE world (n u8, text text(8)) CHUNK 2 x 1 x 1")
	s.ok(t, "CREATE INDEX by_n ON world (n)")
	s.ok(t, "SET BLOCK 0 0 0 IN world n = 2, text = 'wet'")
	if got := s.ok(t, "--json", projectedBlockLookup); got != `{"rows":[[0,0,0,"wet",2]],"more":false,"after":null}`+"\n" {
		t.Fatal(got)
	}
	if got := s.ok(t, "--json", rectangularBlockPage); got != `{"chunks":[],"more":true,"after":[-1,0,0]}`+"\n" {
		t.Fatal(got)
	}
	tagFile := filepath.Join(t.TempDir(), "tag")
	if err := os.WriteFile(tagFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := s.ok(t, "--json", "--in", tagFile, taggedDeleteReturning)
	if !strings.HasPrefix(got, `{"applied":true,"version":`) || !strings.HasSuffix(got, `,"rows":[{"x":0,"y":0,"z":0,"values":{"text":"wet"}}]}`+"\n") {
		t.Fatal(got)
	}
}
