package watch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestManagedWatchResumesOnLeaderChange(t *testing.T) {
	hello := testwire.GroupHello
	start := "+OK " + testwire.Epoch + " 1\r\n"
	for _, tc := range []struct {
		name, statement, failure string
		args                     []string
	}{
		{"table", "WATCH world", "-ERR INVALID_ARGUMENT reason=not_leader refused\r\n", []string{"world"}},
		{"catalog", "WATCH CATALOG", "-ERR INVALID_ARGUMENT reason=stale_term refused\r\n", []string{"--catalog"}},
		{"replication", "WATCH world REPLICATION", "", []string{"world", "--replication"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := []testwire.Exchange{hello("a", "leader", "a", 1)}
			initial := start
			if tc.name == "table" {
				first = append(first, testwire.Exchange{Command: "DESCRIBE world", Reply: testwire.Describe(testwire.Epoch, 1, testwire.SlotColumn(), 1, 2)})
			} else if tc.name == "catalog" {
				// Only a completed inventory establishes a catalog frontier.
				initial += ">8\r\n" + testwire.Bulk("catalog") + testwire.Bulk(testwire.Epoch) + ":1\r\n:123\r\n_\r\n*0\r\n_\r\n#t\r\n"
			}
			resumed, next := tc.statement+" AFTER "+testwire.Epoch+" 2", "+OK "+testwire.Epoch+" 2\r\n"
			if tc.name == "catalog" {
				resumed, next = tc.statement, initial
			}
			first = append(first, testwire.Exchange{Command: tc.statement, Reply: initial + testwire.Progress(2) + tc.failure})
			a, ad := testwire.ServeExchanges(t, [][]testwire.Exchange{
				first, {hello("a", "candidate", "", 2), {}}, {hello("a", "follower", "b", 3), {}},
			})
			b, bd := testwire.ServeExchanges(t, [][]testwire.Exchange{
				{hello("b", "follower", "a", 1), {}}, {hello("b", "follower", "", 2), {}},
				{hello("b", "leader", "b", 3), {Command: resumed, Reply: next + testwire.Progress(3)}, {Command: "UNWATCH", Reply: "+OK\r\n"}},
			})
			watch, err := parseWatchArgs(tc.args, false)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			out := &retryProgressOutput{cancel: cancel, revision: 3}
			if err := Run(ctx, connect.Options{URI: testwire.MultiURI(a, b), Managed: true}, watch, cliout.Console{}, out); err != nil {
				t.Fatal(err, out.String())
			}
			if strings.Count(out.String(), "start ") != 2 || !strings.Contains(out.String(), "progress "+testwire.Epoch+":3") {
				t.Fatal(out.String())
			}
			testwire.Wait(t, ad)
			testwire.Wait(t, bd)
		})
	}
}

func TestManagedWatchNoReconnect(t *testing.T) {
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{{
		testwire.GroupHello("a", "leader", "a", 1),
		{Command: "WATCH CATALOG", Reply: "-ERR INVALID_ARGUMENT reason=no_quorum unavailable\r\n"}, {},
	}})
	watch, err := parseWatchArgs([]string{"--catalog", "--no-reconnect"}, false)
	if err != nil {
		t.Fatal(err)
	}
	err = Run(t.Context(), connect.Options{URI: uri, Managed: true}, watch, cliout.Console{}, io.Discard)
	if !connect.HasServerReason(err, "INVALID_ARGUMENT", "no_quorum") {
		t.Fatal(err)
	}
	testwire.Wait(t, done)
}

func TestMultiAddressWatchReconnectsFromLastProcessedPosition(t *testing.T) {
	describe := testwire.Describe(testwire.Epoch, 1, testwire.SlotColumn(), 1, 2)
	first, firstDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch),
			{Command: "DESCRIBE world", Reply: describe}, {Command: "WATCH world", Reply: "+OK " + testwire.Epoch + " 0\r\n" +
				testwire.Progress(3) + "-ERR INTERNAL reason=watch_feed_failed table left service\r\n"}},
		{testwire.PrimaryHello("unknown", "#f\r\n"), testwire.WorldStatus("frozen", "primary", testwire.Epoch), {}},
	})
	second, secondDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch),
			{Command: "WATCH world AFTER " + testwire.Epoch + " 3", Reply: "+OK " + testwire.SuccessorEpoch + " 3\r\n" +
				strings.Replace(testwire.Progress(4), testwire.Epoch, testwire.SuccessorEpoch, 1)}, {Command: "UNWATCH", Reply: "+OK\r\n"}},
	})
	watch, err := parseWatchArgs([]string{"world"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	out := &retryProgressOutput{cancel: cancel, revision: 4}
	if err := Run(ctx, connect.Options{URI: testwire.MultiURI(first, second), Timeout: time.Second}, watch, cliout.Console{}, out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "progress "+testwire.SuccessorEpoch+":4\n") {
		t.Fatal(out.String())
	}
	testwire.Wait(t, firstDone)
	testwire.Wait(t, secondDone)
}

func TestMultiAddressReplicationWatchReportsGap(t *testing.T) {
	start := "+OK " + testwire.Epoch + " 9\r\n"
	resync := ">5\r\n" + testwire.Bulk("resync") + testwire.Bulk(testwire.SuccessorEpoch) + ":4\r\n" +
		testwire.Bulk(testwire.Epoch) + ":3\r\n"
	// The first server drops the watch after its start reply and before any
	// event. The caller's AFTER is still the last processed position.
	first, firstDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch),
			{Command: "WATCH world REPLICATION AFTER " + testwire.Epoch + " 7", Reply: start}},
		{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
	})
	second, secondDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch),
			{Command: "WATCH world REPLICATION AFTER " + testwire.Epoch + " 7", Reply: "+OK " + testwire.SuccessorEpoch + " 4\r\n" + resync}},
	})
	watch, err := parseWatchArgs([]string{"world", "--replication", "--after", testwire.Epoch + ":7"}, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	var out bytes.Buffer
	err = Run(ctx, connect.Options{URI: testwire.MultiURI(first, second), Timeout: time.Second}, watch, cliout.Console{}, &out)
	if err == nil || !strings.Contains(err.Error(), "retained history is unavailable") ||
		!strings.Contains(out.String(), `"type":"resync"`) || !strings.Contains(out.String(), `"fork_revision":3`) {
		t.Fatalf("output=%q error=%v", out.String(), err)
	}
	testwire.Wait(t, firstDone)
	testwire.Wait(t, secondDone)
}

func TestMultiAddressWatchReportsMissingSlot(t *testing.T) {
	const statement = "WATCH world SLOT 'consumer'"
	first, firstDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch),
			{Command: "DESCRIBE world", Reply: testwire.Describe(testwire.Epoch, 1, testwire.SlotColumn(), 1, 2)},
			{Command: statement + " TAKEOVER", Reply: "+OK " + testwire.Epoch + " 1\r\n" + testwire.Progress(3) +
				"-ERR INTERNAL reason=slot_watch_failed table left service\r\n"}},
		{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
	})
	second, secondDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch),
			{Command: statement + " AFTER " + testwire.Epoch + " 3", Reply: "-ERR INVALID_ARGUMENT reason=invalid_argument unknown feed slot: consumer\r\n"}, {}},
	})
	watch, err := parseWatchArgs([]string{"world", "--slot", "consumer", "--takeover", "--ack-every", "2"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	err = Run(ctx, connect.Options{URI: testwire.MultiURI(first, second), Timeout: time.Second}, watch, cliout.Console{}, io.Discard)
	if err == nil || err.Error() != "INVALID_ARGUMENT reason=invalid_argument unknown feed slot: consumer" {
		t.Fatal(err)
	}
	testwire.Wait(t, firstDone)
	testwire.Wait(t, secondDone)
}

func TestMultiAddressSlotFailureRequiresChangedPrimary(t *testing.T) {
	const statement = "WATCH world SLOT 'consumer'"
	const slotFailure = "-ERR INTERNAL reason=slot_watch_failed slot I/O failed\r\n"
	first, firstDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch),
			{Command: "DESCRIBE world", Reply: testwire.Describe(testwire.Epoch, 1, testwire.SlotColumn(), 1, 2)},
			{Command: statement, Reply: "+OK " + testwire.Epoch + " 3\r\n" + slotFailure}},
		{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch), {}},
	})
	second, secondDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
		{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
	})
	watch, err := parseWatchArgs([]string{"world", "--slot", "consumer"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	err = Run(ctx, connect.Options{URI: testwire.MultiURI(first, second), Timeout: time.Second}, watch, cliout.Console{}, io.Discard)
	if err == nil || err.Error() != "INTERNAL reason=slot_watch_failed slot I/O failed" {
		t.Fatal(err)
	}
	testwire.Wait(t, firstDone)
	testwire.Wait(t, secondDone)
}

func TestMultiAddressPreservesTakeoverThroughDiscovery(t *testing.T) {
	const statement = "WATCH world SLOT 'consumer' TAKEOVER"
	for _, tc := range []struct {
		name    string
		initial []testwire.Exchange
	}{
		{"no primary", []testwire.Exchange{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}}},
		{"schema connection lost", []testwire.Exchange{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.Epoch), {Command: "DESCRIBE world", Reply: ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, firstDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
				tc.initial,
				{testwire.PrimaryHello("primary", "#f\r\n"), testwire.WorldStatus("ok", "primary", testwire.SuccessorEpoch),
					{Command: "DESCRIBE world", Reply: testwire.Describe(testwire.SuccessorEpoch, 1, testwire.SlotColumn(), 1, 2)},
					{Command: statement, Reply: "-ERR SLOT_BUSY reason=takeover_pending a takeover is pending\r\n"}, {}},
			})
			second, secondDone := testwire.ServeExchanges(t, [][]testwire.Exchange{
				{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
				{testwire.PrimaryHello("follower", "#f\r\n"), testwire.WorldStatus("ok", "follower", testwire.Epoch), {}},
			})
			watch, err := parseWatchArgs([]string{"world", "--slot", "consumer", "--takeover"}, false)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			err = Run(ctx, connect.Options{URI: testwire.MultiURI(first, second), Timeout: time.Second}, watch, cliout.Console{}, io.Discard)
			if !connect.HasServerReason(err, "SLOT_BUSY", "takeover_pending") {
				t.Fatal(err)
			}
			testwire.Wait(t, firstDone)
			testwire.Wait(t, secondDone)
		})
	}
}

func TestWatchReconnectPreservesAfterIdentifiers(t *testing.T) {
	for _, table := range []string{"after", "world"} {
		t.Run(table, func(t *testing.T) {
			args := []string{table, "--area", "0,0,1,1", "--columns", "after", "--no-before"}
			if table == "after" {
				args = append(args, "--after", testwire.Epoch+":0")
			}
			watch, err := parseWatchArgs(args, false)
			if err != nil {
				t.Fatal(err)
			}
			resumed := "WATCH " + table + " AREA 0 0 TO 1 1 COLUMNS after NO BEFORE AFTER " + testwire.Epoch + " 1"
			describe := testwire.Describe(testwire.Epoch, 1, testwire.Column("after", "u8", 1), 1, 2)
			uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
				{{Command: "DESCRIBE " + table, Reply: describe}},
				{{Command: watch.statement, Reply: "+OK " + testwire.Epoch + " 0\r\n" + testwire.Progress(1)}},
				{{Command: "DESCRIBE " + table, Reply: describe}},
				{{Command: "DESCRIBE " + table, Reply: describe}},
				{{Command: resumed, Reply: "+OK " + testwire.Epoch + " 1\r\n" + testwire.Progress(2)}, {Command: "UNWATCH", Reply: "+OK\r\n"}},
				{{Command: "DESCRIBE " + table, Reply: describe}},
			})
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			out := &retryProgressOutput{cancel: cancel, revision: 2}
			if err := Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, out); err != nil {
				t.Fatal(err)
			}
			testwire.Wait(t, done)
		})
	}
}

func TestCatalogWatchReconnectRebuildsAfterVisibilityChanges(t *testing.T) {
	snapshot := ">8\r\n" + testwire.Bulk("catalog") + testwire.Bulk(testwire.Epoch) + ":4\r\n:123\r\n_\r\n*0\r\n_\r\n#t\r\n"
	user := testwire.Map("kind", testwire.Bulk("user"), "action", testwire.Bulk("create"), "name", testwire.Bulk("bot"), "table", "_\r\n",
		"data", testwire.Map("name", testwire.Bulk("bot"), "manages_users", "#f\r\n", "requires_channel_binding", "#f\r\n", "verifiers", ":1\r\n", "grants", "%0\r\n", "server_rights", "*0\r\n"))
	full := strings.Replace(snapshot, "*0\r\n", "*1\r\n"+user, 1)
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{{Command: "WATCH CATALOG AFTER " + testwire.Epoch + " 1", Reply: "+OK " + testwire.Epoch + " 1\r\n" + testwire.Progress(2)}},
		{{Command: "WATCH CATALOG", Reply: "+OK " + testwire.Epoch + " 4\r\n" + full}},
		{{Command: "WATCH CATALOG", Reply: "+OK " + testwire.Epoch + " 4\r\n" + snapshot + testwire.Progress(5)}, {Command: "UNWATCH", Reply: "+OK\r\n"}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	watch, err := parseWatchArgs([]string{"--catalog", "--after", testwire.Epoch + ":1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := &retryProgressOutput{cancel: cancel, revision: 5}
	if err := Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "catalog revision 4 ") != 2 || strings.Count(out.String(), "resync "+testwire.Epoch+":4") != 2 ||
		!strings.Contains(out.String(), "  create user bot\nstart ") || strings.Index(out.String(), "resync ") > strings.Index(out.String(), "catalog revision") {
		t.Fatal(out.String())
	}
	testwire.Wait(t, done)
}

func TestCatalogWatchReconnectWaitsForCompleteSnapshot(t *testing.T) {
	start := func(revision int) string {
		return testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", fmt.Sprintf(":%d\r\n", revision))
	}
	event := func(revision int, marker string) string {
		whole := "#f\r\n"
		if marker == "snapshot" {
			whole = "#t\r\n"
		}
		return ">9\r\n" + testwire.Bulk("catalog") + testwire.Bulk(testwire.Epoch) +
			fmt.Sprintf(":%d\r\n:123\r\n_\r\n*0\r\n_\r\n", revision) + whole + testwire.Bulk(marker)
	}
	resync := ">5\r\n" + testwire.Bulk("resync") + testwire.Bulk(testwire.Epoch) + ":4\r\n_\r\n_\r\n"
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{{Command: "WATCH CATALOG AFTER " + testwire.Epoch + " 1", Reply: start(4) + resync + event(4, "incomplete") + event(5, "delta") + testwire.Progress(6)}},
		{{Command: "WATCH CATALOG", Reply: start(6) + event(6, "incomplete") + event(7, "delta") + testwire.Progress(8)}},
		{{Command: "WATCH CATALOG", Reply: start(8) + event(8, "snapshot") + event(9, "delta") + testwire.Progress(10)}},
		{{Command: "WATCH CATALOG", Reply: start(10) + event(10, "snapshot") + testwire.Progress(11)}, {Command: "UNWATCH", Reply: "+OK\r\n"}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	watch, err := parseWatchArgs([]string{"--catalog", "--after", testwire.Epoch + ":1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := &retryProgressOutput{cancel: cancel, revision: 11}
	err = Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, out)
	testwire.Wait(t, done)
	if err != nil || strings.Count(out.String(), "marker = incomplete") != 2 || strings.Count(out.String(), "marker = snapshot") != 2 ||
		!strings.Contains(out.String(), "progress "+testwire.Epoch+":11\n") {
		t.Fatal(err, out.String())
	}
}

func TestAreaWatchReconnectUsesConfirmedAreas(t *testing.T) {
	const replacement = "WATCH AREA 1 0 TO 1 0"
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{{Command: "DESCRIBE world", Reply: testwire.LegacyDescribe()}},
		{{Command: "WATCH world AREA 0 0 TO 0 0", Reply: "+OK " + testwire.Epoch + " 1\r\n"},
			{Command: replacement, Reply: testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":2\r\n") + testwire.Progress(2)}},
		{{Command: "WATCH world AREA 1 0 TO 1 0 AFTER " + testwire.Epoch + " 2", Reply: "+OK " + testwire.Epoch + " 2\r\n" + testwire.Progress(3)}, {Command: "UNWATCH", Reply: "+OK\r\n"}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	watch, err := parseWatchArgs([]string{"world", "--area", "0,0,0,0", "--area-input"}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := &retryProgressOutput{cancel: cancel, revision: 3}
	term := cliout.Console{In: strings.NewReader(replacement + "\n"), Out: io.Discard}
	if err := Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, watch, term, out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "area "+testwire.Epoch+":2\n") != 1 {
		t.Fatal(out.String())
	}
	testwire.Wait(t, done)
}

// A resumed WATCH names the projected column IDs as they are now. A lost
// description connection is retried like a lost stream.
func TestWatchReconnectRenamesProjectedColumns(t *testing.T) {
	watch, err := parseWatchArgs([]string{"world", "--columns", "label,n", "--no-before"}, false)
	if err != nil {
		t.Fatal(err)
	}
	initial := testwire.Describe(testwire.Epoch, 1, testwire.Column("n", "u8", 1)+testwire.Column("label", "u8", 2), 2, 2)
	renamed := testwire.Describe(testwire.Epoch, 2, testwire.Column("n", "u8", 1)+testwire.Column("caption", "u8", 2)+testwire.Column("label", "u8", 3), 3, 2)
	change := ">7\r\n" + testwire.Bulk("change") + testwire.Bulk(testwire.Epoch) + ":2\r\n:123\r\n_\r\n:2\r\n*1\r\n*4\r\n:0\r\n:0\r\n_\r\n*2\r\n:7\r\n:9\r\n"
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{{Command: "DESCRIBE world", Reply: initial}},
		{{Command: "WATCH world COLUMNS label, n NO BEFORE", Reply: "+OK " + testwire.Epoch + " 0\r\n" + testwire.Progress(1)}},
		{{Command: "DESCRIBE world", Reply: initial}},
		{{Command: "HELLO 3", Reply: ""}},
		{{Command: "DESCRIBE world", Reply: renamed}},
		{{Command: "WATCH world COLUMNS caption, n NO BEFORE AFTER " + testwire.Epoch + " 1", Reply: "+OK " + testwire.Epoch + " 1\r\n" + change + testwire.Progress(2)}, {Command: "UNWATCH", Reply: "+OK\r\n"}},
		{{Command: "DESCRIBE world", Reply: renamed}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	out := &retryProgressOutput{cancel: cancel, revision: 2}
	if err := Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "caption = 7") || strings.Contains(out.String(), "label = 7") {
		t.Fatal(out.String())
	}
	testwire.Wait(t, done)
}

// Only the first attach takes the slot over; a reconnect that finds the slot
// held by another consumer ends the watch with SLOT_BUSY.
func TestWatchReconnectNeverTakesOver(t *testing.T) {
	watch, err := parseWatchArgs([]string{"world", "--slot", "consumer", "--partition", "0,2", "--ack-every", "10", "--takeover", "--ack-timeout-ms", "500", "--channel", "world.updated"}, false)
	if err != nil {
		t.Fatal(err)
	}
	resumed := "WATCH world SLOT 'consumer' PARTITION 0, 2 ACK TIMEOUT 500 CHANNEL 'world.updated' AFTER " + testwire.Epoch + " 1"
	start := testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":0\r\n")
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{{Command: "DESCRIBE world", Reply: testwire.Describe(testwire.Epoch, 1, testwire.Column("v", "u8", 1), 1, 2)}},
		{{Command: "WATCH world SLOT 'consumer' PARTITION 0, 2 TAKEOVER ACK TIMEOUT 500 CHANNEL 'world.updated'", Reply: start + testwire.Progress(1)}},
		{{Command: "SHOW SLOTS ON world PREFIX 'consumer'", Reply: slotListing(testwire.Epoch, 0, 0, 0)}},
		{{Command: resumed, Reply: "-ERR SLOT_BUSY reason=slot_attached feed slot already has a watch\r\n"}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	out := &retryProgressOutput{cancel: cancel, revision: 99}
	err = Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, out)
	var server *chunkclient.ServerError
	if !errors.As(err, &server) || server.Code != "SLOT_BUSY" || server.Keys["reason"] != "slot_attached" {
		t.Fatalf("got %v", err)
	}
	testwire.Wait(t, done)
}

func TestWithoutTakeover(t *testing.T) {
	for statement, want := range map[string]string{
		"WATCH world SLOT 'consumer' TAKEOVER":                            "WATCH world SLOT 'consumer'",
		"WATCH world SLOT 'consumer' COLUMNS a, b TAKEOVER ACK TIMEOUT 5": "WATCH world SLOT 'consumer' COLUMNS a, b ACK TIMEOUT 5",
		"WATCH world SLOT 'consumer'":                                     "WATCH world SLOT 'consumer'",
	} {
		if got := withoutTakeover(statement); got != want {
			t.Errorf("%q: got %q, want %q", statement, got, want)
		}
	}
}

func TestWatchReconnectsAfterLastCompleteOutput(t *testing.T) {
	for _, slot := range []bool{false, true} {
		t.Run(fmt.Sprint(slot), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			statement := "WATCH world"
			if slot {
				statement += " SLOT 'consumer'"
			}
			partial := testwire.SlotChange(4)
			uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
				{{Command: "DESCRIBE world", Reply: testwire.Describe(testwire.Epoch, 1, testwire.Column("v", "u8", 1), 1, 2)}},
				{{Command: statement, Reply: "+OK " + testwire.Epoch + " 0\r\n" + testwire.SlotSchema(1) + testwire.SlotChange(3) + partial[:len(partial)/2]}},
				{{Command: statement + " AFTER " + testwire.Epoch + " 3", Reply: "+OK " + testwire.Epoch + " 3\r\n" + testwire.Progress(4)}, {Command: "UNWATCH", Reply: "+OK\r\n"}},
			})
			out := &retryProgressOutput{cancel: cancel}
			watch := Options{table: "world", statement: statement, ackEvery: 10}
			if slot {
				watch.slot = "consumer"
			}
			if err := Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, out); err != nil {
				t.Fatal(err)
			}
			if strings.Count(out.String(), "change revision 3 ") != 1 || strings.Contains(out.String(), "change revision 4 ") {
				t.Fatal(out.String())
			}
			testwire.Wait(t, done)
		})
	}
}

func TestWatchReconnectDisabled(t *testing.T) {
	watch, err := parseWatchArgs([]string{"world", "--no-reconnect"}, false)
	if err != nil || !watch.noReconnect {
		t.Fatal(watch, err)
	}
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{{Command: "DESCRIBE world", Reply: testwire.Describe(testwire.Epoch, 1, testwire.Column("v", "u8", 1), 1, 2)}},
		{{Command: "WATCH world", Reply: "+OK " + testwire.Epoch + " 0\r\n"}},
	})
	err = Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, io.Discard)
	if !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	testwire.Wait(t, done)
}

// Cancellation inside the completed output write fixes the ACK boundary.
type retryProgressOutput struct {
	bytes.Buffer
	cancel   context.CancelFunc
	revision uint64
}

func (w *retryProgressOutput) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if strings.HasPrefix(string(p), "progress ") && (w.revision == 0 || strings.Contains(string(p), fmt.Sprintf(":%d\n", w.revision))) {
		w.cancel()
	}
	return n, err
}

func (w *retryProgressOutput) WriteString(s string) (int, error) { return w.Write([]byte(s)) }
