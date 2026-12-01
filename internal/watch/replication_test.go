package watch

import (
	"context"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestReplicationWatchReconnectsAfterPrintedEvent(t *testing.T) {
	position := func(revision string) string {
		return testwire.Map("epoch", testwire.Bulk(testwire.Epoch), "revision", ":"+revision+"\r\n")
	}
	compact := ">4\r\n" + testwire.Bulk("compact") + testwire.Bulk(testwire.Epoch) + ":2\r\n:1\r\n"
	uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
		{{Command: "WATCH world REPLICATION", Reply: position("1") + compact}},
		{{Command: "WATCH world REPLICATION AFTER " + testwire.Epoch + " 2", Reply: position("2") + testwire.Progress(3)}, {Command: "UNWATCH", Reply: "+OK\r\n"}},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	watch, err := parseWatchArgs([]string{"world", "--replication"}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := &retryProgressOutput{cancel: cancel, revision: 3}
	if err := Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, watch, cliout.Console{}, out); err != nil {
		t.Fatal(err)
	}
	testwire.Wait(t, done)
}

func TestReplicationWatchRejectsOrdinaryWatchOptions(t *testing.T) {
	for _, other := range [][]string{
		{"--slot", "consumer"}, {"--partition", "0"}, {"--columns", "v"}, {"--area", "0,0,1,1"},
		{"--area-input"}, {"--chunks"}, {"--no-before"}, {"--takeover"}, {"--ack-every", "1"},
		{"--ack-timeout-ms", "1"}, {"--catalog"},
	} {
		if _, err := parseWatchArgs(append([]string{"world", "--replication"}, other...), false); err == nil {
			t.Errorf("accepted %v", other)
		}
	}
}
