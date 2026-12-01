package integration

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
	watchcmd "github.com/chunkdb/chunk-cli/v2/internal/watch"
)

func slotAcked(t *testing.T, s *testServer) uint64 {
	t.Helper()
	var rows []struct {
		Table         string `json:"table"`
		Name          string `json:"name"`
		Epoch         string `json:"epoch"`
		Acked         uint64 `json:"acked"`
		RetainedBytes uint64 `json:"retained_bytes"`
		Lost          bool   `json:"lost"`
	}
	out := s.ok(t, "--json", "SHOW SLOTS ON world")
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 || rows[0].Table != "world" || rows[0].Name != "consumer" || len(rows[0].Epoch) != 32 || rows[0].Lost {
		t.Fatalf("SHOW SLOTS: %q %v", out, err)
	}
	return rows[0].Acked
}

func TestCLIWatchSlotsIntegration(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (id u8) CHUNK 2 x 2")
	createdFrontier := fixtureTableFrontier(t, s)
	if out := s.ok(t, "CREATE SLOT 'consumer' ON world"); out != "OK\n" {
		t.Fatal(out)
	}
	show := s.ok(t, "SHOW SLOTS ON world")
	if !strings.Contains(show, "name = consumer") || !strings.Contains(show, "lost = false") || slotAcked(t, s) != createdFrontier {
		t.Fatal(show)
	}
	uri, proxy := watchProxy(t, s)
	p := startWatchProcess(t, uri, "--slot", "consumer")
	trace := fixtureStart(t, p, false)
	if trace.frontier != createdFrontier {
		t.Fatalf("slot start %d; created at %d", trace.frontier, createdFrontier)
	}
	version := strings.TrimSpace(s.ok(t, "SET BLOCK 0 0 IN world id = 7"))
	revision := fixtureVersion(t, version)
	header, block := trace.waitMutation(t, p, "change", revision, 1)
	if trace.schemas != 1 || !strings.Contains(header, "change revision "+version+" ") || block != "  block 0 0: (absent) -> {id = 7}" {
		t.Fatalf("output: %q %q; schemas %d", header, block, trace.schemas)
	}
	trace.awaitACK(t, proxy, p.lines, revision, 1)
	trace.stop(t, p, revision, 1)
	if err := fixtureBatchACKs(proxy.text(), trace.eligible, 1); err != nil {
		t.Fatal(err)
	}
	if slotAcked(t, s) != revision || !strings.Contains(proxy.text(), "ACK "+version+"\r\n") || !strings.HasSuffix(proxy.text(), "UNWATCH\r\n") {
		t.Fatalf("acknowledgement: %q", proxy.text())
	}
	t.Logf("SHOW SLOTS:\n%s", s.ok(t, "SHOW SLOTS ON world"))
	resumedURI, resumedProxy := watchProxy(t, s)
	resumed := startWatchProcess(t, resumedURI, "--slot", "consumer", "--json")
	var event struct {
		Type     string            `json:"type"`
		Position watchcmd.Position `json:"position"`
	}
	replay := fixtureStart(t, resumed, true)
	if replay.frontier != revision || replay.epoch != trace.epoch {
		t.Fatalf("resumed position: %v", replay.raw)
	}
	nextVersion := strings.TrimSpace(s.ok(t, "SET BLOCK 0 0 IN world id = 8"))
	nextRevision := fixtureVersion(t, nextVersion)
	line, _ := replay.waitMutation(t, resumed, "change", nextRevision, 1)
	if err := json.Unmarshal([]byte(line), &event); err != nil || event.Type != "change" || fmt.Sprint(event.Position.Revision) != nextVersion || !strings.Contains(line, `"before":{"id":7}`) || !strings.Contains(line, `"after":{"id":8}`) || replay.schemas != 1 {
		t.Fatalf("resumed change: %s %v", line, err)
	}
	replay.awaitACK(t, resumedProxy, resumed.lines, nextRevision, 1)
	replay.stop(t, resumed, nextRevision, 1)
	after := event.Position
	withAfter := startWatchProcess(t, s.uri, "--slot", "consumer", "--after", after.Epoch+":"+fmt.Sprint(after.Revision))
	afterTrace := fixtureStart(t, withAfter, false)
	if afterTrace.raw[0] != "start "+after.Epoch+":"+fmt.Sprint(after.Revision) {
		t.Fatal(afterTrace.raw)
	}
	afterTrace.stop(t, withAfter, nextRevision, 1)
	if out := s.ok(t, "DROP SLOT 'consumer' ON world"); out != "OK\n" {
		t.Fatal(out)
	}
	if out := s.ok(t, "SHOW SLOTS ON world"); out != "(empty)\n" {
		t.Fatal(out)
	}
	code, out, errout := s.cli(t, "CREATE SLOT 'consumer' ON world\nSHOW SLOTS ON world\nDROP SLOT 'consumer' ON world\nquit\n", "shell")
	if code != 0 || errout != "" || !strings.Contains(out, "name = consumer") || strings.Count(out, "OK\n") != 2 {
		t.Fatalf("shell slot statements: %d %q %q", code, out, errout)
	}
}

func TestCLIWatchTakeoverAfterStart(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (kind u8) CHUNK 2 x 2")
	s.ok(t, "CREATE SLOT 'consumer' ON world")
	old := startWatchProcess(t, s.uri, "--slot", "consumer", "--no-reconnect")
	initial := fixtureStart(t, old, false)

	replacement := startWatchProcess(t, s.uri, "--slot", "consumer", "--takeover")
	resumed := fixtureStart(t, replacement, false)
	if resumed.epoch != initial.epoch || resumed.frontier != initial.frontier {
		t.Fatalf("replacement start %v; initial start %v", resumed.raw, initial.raw)
	}
	err := drainWatchFixture(old.lines, old.done, time.Now().Add(8*time.Second), func(line string) error {
		if !strings.HasPrefix(line, "progress ") {
			return fmt.Errorf("unexpected output from replaced watch: %s", line)
		}
		_, err := initial.ancillary(line, initial.frontier, initial.frontier, 1)
		return err
	}, func() { old.finished = true })
	// KILLED is best-effort. A closed transport also ends the old watch.
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		t.Fatalf("replaced watch: %v", err)
	}
	resumed.stop(t, replacement, resumed.frontier, 1)
}

func TestCLIWatchSlotPartialBatch(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (id u8) CHUNK 2 x 2")
	s.ok(t, "CREATE SLOT 'consumer' ON world")
	uri, proxy := watchProxy(t, s)
	p := startWatchProcess(t, uri, "--slot", "consumer", "--ack-every", "3", "--json")
	trace := fixtureStart(t, p, true)
	firstRevision := fixtureVersion(t, s.ok(t, "SET BLOCK 0 0 IN world id = 7"))
	first, _ := trace.waitMutation(t, p, "change", firstRevision, 1)
	if !strings.Contains(first, `"before":null,"after":{"id":7}`) {
		t.Fatal(first)
	}
	version := strings.TrimSpace(s.ok(t, "SET BLOCK 0 0 IN world id = 8"))
	revision := fixtureVersion(t, version)
	second, _ := trace.waitMutation(t, p, "change", revision, 1)
	if !strings.Contains(second, `"before":{"id":7},"after":{"id":8}`) {
		t.Fatal(second)
	}
	// Progress can complete a batch. Compare actual ACKs with complete eligible
	// events instead of treating every pre-cancel ACK as premature.
	// Stdout alone does not prove that the last event registered before cancel.
	initial := fixtureVersionFromStart(t, trace.raw[0], true)
	trace.stop(t, p, revision, 1)
	if err := fixtureBatchACKs(proxy.text(), trace.eligible, 3); err != nil {
		t.Fatal(err)
	}
	proven := fixtureSavedFrontier(t, proxy.text(), initial)
	if slotAcked(t, s) != proven || !strings.HasSuffix(proxy.text(), "UNWATCH\r\n") {
		t.Fatalf("partial batch saved frontier %d: %q", proven, proxy.text())
	}
}

func TestCLIWatchSlotLost(t *testing.T) {
	s := startServerConfigured(t, false, true, 4, "--slot-max-bytes", "1", "--checkpoint-updates", "1")
	s.ok(t, "CREATE TABLE world (id u8) CHUNK 2 x 2")
	s.ok(t, "CREATE SLOT 'consumer' ON world")
	s.ok(t, "SET BLOCK 0 0 IN world id = 7")
	s.ok(t, "FLUSH WAL")
	p := startWatchProcess(t, s.uri, "--slot", "consumer")
	select {
	case err := <-p.done:
		p.finished = true
		if err == nil || !strings.Contains(p.stderr.String(), "SLOT_LOST") {
			t.Fatalf("lost slot: %v %q", err, p.stderr.String())
		}
	case <-time.After(8 * time.Second):
		t.Fatal("lost slot did not end the command")
	}
	if out := s.ok(t, "SHOW SLOTS ON world"); !strings.Contains(out, "lost = true") {
		t.Fatal(out)
	}
}

// A terminal error arriving after printed output and its ACK must survive the
// actual subprocess exit path. The wire ACK is the ordering signal.
func TestCLIWatchSlotTerminalError(t *testing.T) {
	for _, diagnostic := range []string{
		"SLOT_LOST reason=slot_watch_failed slot_reason=retention_limit terminal slot error",
		"NO_TABLE reason=slot_watch_failed terminal slot error",
	} {
		t.Run(strings.Fields(diagnostic)[0], func(t *testing.T) {
			uri, done := testwire.ServeSlot(t, func(conn net.Conn, reader *bufio.Reader) error {
				start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":0\r\n")
				schema := ">2\r\n" + testwire.Bulk("schema") + testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":1\r\n",
					"schema_version", ":1\r\n", "dims", ":2\r\n", "columns", "*1\r\n"+testwire.SlotColumn(), "chunk_columns", "*0\r\n")
				change := strings.Replace(testwire.SlotChange(1), ">7\r\n", ">10\r\n", 1) + "_\r\n_\r\n*0\r\n"
				if _, err := io.WriteString(conn, start+schema+change); err != nil {
					return err
				}
				if err := testwire.ExpectLine(reader, "ACK 1"); err != nil {
					return err
				}
				_, err := io.WriteString(conn, "-ERR "+diagnostic+"\r\n")
				return err
			})
			p := startWatchProcess(t, uri, "--slot", "consumer")
			for _, want := range []string{
				"start " + testwire.Epoch + ":0",
				"schema " + testwire.Epoch + ":1 version 1",
				"change revision 1 time_ms 123 user (anonymous)",
				"  block 0 0: (absent) -> {v = 7}",
			} {
				if got := p.line(t); got != want {
					t.Fatalf("terminal slot output: got %q; want %q", got, want)
				}
			}
			select {
			case err := <-p.done:
				p.finished = true
				exit, ok := err.(*exec.ExitError)
				if !ok || exit.ExitCode() != 1 || p.stderr.String() != "error: "+diagnostic+"\n" {
					t.Fatalf("terminal slot exit: %v; stderr %q", err, p.stderr.String())
				}
			case <-time.After(8 * time.Second):
				t.Fatal("terminal slot error did not end the CLI subprocess")
			}
			for extra := range p.lines {
				t.Fatalf("output after terminal slot error: %q", extra)
			}
			testwire.Wait(t, done)
		})
	}
}

// slotOwners returns each slot's owner as SHOW SLOTS prints it in JSON.
func slotOwners(t *testing.T, s *testServer, uri string) map[string]*string {
	t.Helper()
	var rows []struct {
		Name  string  `json:"name"`
		Owner *string `json:"owner"`
	}
	code, out, errout := s.cliAt(t, uri, "", "--json", "SHOW SLOTS ON world")
	if err := json.Unmarshal([]byte(out), &rows); code != 0 || err != nil {
		t.Fatalf("SHOW SLOTS: %d %q %q %v", code, out, errout, err)
	}
	owners := map[string]*string{}
	for _, row := range rows {
		owners[row.Name] = row.Owner
	}
	return owners
}

func ownerText(owner *string) string {
	if owner == nil {
		return "null"
	}
	return *owner
}

func TestCLIWatchSlotOwnerIntegration(t *testing.T) {
	s := startServer(t, false)
	s.ok(t, "CREATE TABLE world (id u8) CHUNK 2 x 2")
	s.ok(t, "--new-password-file", writePasswordFile(t, "bot-password"), "CREATE USER bot PASSWORD")
	s.ok(t, "GRANT READ ON world TO bot")
	botURI := s.uriFor("bot", "bot-password")
	for _, statement := range []string{
		"CREATE SLOT 'botslot' ON world OWNER bot",
		"CREATE SLOT 'adminslot' ON world",
		"CREATE SLOT 'later' ON world NO BEFORE OWNER future AREA 0 0 TO 0 0",
		"CREATE SLOT IF NOT EXISTS 'botslot' ON world OWNER bot",
	} {
		if out := s.ok(t, statement); out != "OK\n" {
			t.Fatalf("%s: %q", statement, out)
		}
	}
	owners := slotOwners(t, s, s.uri)
	if len(owners) != 3 || ownerText(owners["botslot"]) != "bot" || ownerText(owners["adminslot"]) != adminUser || ownerText(owners["later"]) != "future" {
		t.Fatalf("owners seen by %s: %v %v %v", adminUser, ownerText(owners["botslot"]), ownerText(owners["adminslot"]), ownerText(owners["later"]))
	}
	owners = slotOwners(t, s, botURI)
	if ownerText(owners["botslot"]) != "bot" || ownerText(owners["adminslot"]) != "null" || ownerText(owners["later"]) != "null" {
		t.Fatalf("owners seen by bot: %v %v %v", ownerText(owners["botslot"]), ownerText(owners["adminslot"]), ownerText(owners["later"]))
	}
	code, out, errout := s.cliAt(t, botURI, "", "SHOW SLOTS ON world")
	if code != 0 || !strings.Contains(out, "owner = bot\n") || strings.Count(out, "owner = NULL\n") != 2 {
		t.Fatalf("SHOW SLOTS as bot: %d %q %q", code, out, errout)
	}
	code, _, errout = s.cli(t, "", "CREATE SLOT IF NOT EXISTS 'botslot' ON world OWNER "+adminUser)
	if code == 0 || !strings.Contains(errout, "INVALID_ARGUMENT") || !strings.Contains(errout, "slot_filters") {
		t.Fatalf("conditional creation with another owner: %d %q", code, errout)
	}
	p := startWatchProcess(t, botURI, "--slot", "botslot")
	trace := fixtureStart(t, p, false)
	trace.stop(t, p, trace.frontier, 1)
	code, _, errout = s.cliAt(t, botURI, "", "watch", "world", "--slot", "adminslot", "--no-reconnect")
	if code == 0 || !strings.Contains(errout, "PERMISSION_DENIED") {
		t.Fatalf("watch of another user's slot: %d %q", code, errout)
	}

	open := startServerWith(t, false, false)
	open.ok(t, "CREATE TABLE world (id u8) CHUNK 2 x 2")
	open.ok(t, "CREATE SLOT 'consumer' ON world")
	if owners := slotOwners(t, open, open.uri); len(owners) != 1 || owners["consumer"] != nil {
		t.Fatalf("slot created without login: %v", owners)
	}
	if out := open.ok(t, "SHOW SLOTS ON world"); !strings.Contains(out, "owner = NULL\n") {
		t.Fatal(out)
	}
}
