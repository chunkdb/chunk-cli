package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

func TestCLIWatchThreeAxisArea(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (kind u8) CHUNK 2 x 2 x 2")
	uri, proxy := watchProxy(t, s)
	p := startWatchProcess(t, uri, "--area", "0,0,1,0,0,1")
	trace := fixtureStart(t, p, false)
	if !strings.Contains(proxy.text(), "AREA 0 0 1 TO 0 0 1") {
		t.Fatalf("WATCH frame: %q", proxy.text())
	}
	// Chunk 0 0 0 shares cx and cy with the area but lies outside it on z.
	s.ok(t, "SET BLOCK 1 1 1 IN world kind = 4")
	revision := fixtureVersion(t, s.ok(t, "SET BLOCK 1 1 3 IN world kind = 7"))
	_, block := trace.waitMutation(t, p, "change", revision, 1)
	if !strings.Contains(block, "block 1 1 3: (absent) -> {kind = 7}") {
		t.Fatal(block)
	}
	trace.stop(t, p, revision, 1)
}

func TestCLIWatchSeveralAreas(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (kind u8) CHUNK 2 x 2")
	s.ok(t, "CREATE SLOT 'two_areas' ON world AREA 3 3 TO 3 3, AREA 0 0 TO 0 0")
	if got := s.ok(t, "--json", "SHOW SLOTS ON world"); !strings.Contains(got, `"area":null,"areas":[[0,0,0,0],[3,3,3,3]]`) {
		t.Fatal(got)
	}
	uri, proxy := watchProxy(t, s)
	p := startWatchProcess(t, uri, "--area", "0,0,0,0", "--area", "3,3,3,3")
	trace := fixtureStart(t, p, false)
	if !strings.Contains(proxy.text(), "AREA 0 0 TO 0 0, AREA 3 3 TO 3 3") {
		t.Fatalf("WATCH frame: %q", proxy.text())
	}
	// Chunk 1 1 lies between the areas and is not watched.
	s.ok(t, "SET BLOCK 2 2 IN world kind = 4")
	revision := fixtureVersion(t, s.ok(t, "SET BLOCK 6 7 IN world kind = 7"))
	_, block := trace.waitMutation(t, p, "change", revision, 1)
	if !strings.Contains(block, "block 6 7: (absent) -> {kind = 7}") {
		t.Fatal(block)
	}
	trace.stop(t, p, revision, 1)
}

func TestCLIWatchAreaReplacement(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (kind u8) CHUNK 2 x 2")
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	p := startWatchCommandWithInput(t, s.uri, "", reader, "world", "--area", "0,0,0,0", "--area-input", "--json")
	if line := p.line(t); !strings.Contains(line, `"type":"start"`) {
		t.Fatal(line)
	}
	original := fixtureVersion(t, s.ok(t, "SET BLOCK 0 0 IN world kind = 1"))
	for {
		line := p.line(t)
		if strings.Contains(line, `"type":"change"`) && strings.Contains(line, fmt.Sprintf(`"revision":%d`, original)) {
			if !strings.Contains(line, `"x":0,"y":0`) {
				t.Fatal(line)
			}
			break
		}
	}
	if _, err := io.WriteString(writer, "WATCH AREA 1 0 TO 1 0, AREA 3 0 TO 3 0\n"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for {
		line := p.line(t)
		if strings.Contains(line, `"type":"area"`) {
			break
		}
	}
	s.ok(t, "SET BLOCK 0 0 IN world kind = 2")
	s.ok(t, "SET BLOCK 6 0 IN world kind = 3")
	for {
		line := p.line(t)
		if strings.Contains(line, `"type":"change"`) {
			if !strings.Contains(line, `"x":6,"y":0`) {
				t.Fatal("unexpected change after replacement", line)
			}
			break
		}
	}
	p.interrupt(t)
}
