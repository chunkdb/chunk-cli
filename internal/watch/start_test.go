package watch

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestProjectedWatchRejectsRenameDuringAttach(t *testing.T) {
	initial := testwire.Describe(testwire.Epoch, 1, testwire.Column("a", "u8", 1)+testwire.Column("b", "u8", 2), 2, 2)
	renamed := testwire.Describe(testwire.Epoch, 3, testwire.Column("c", "u8", 1)+testwire.Column("a", "u8", 2), 2, 2)
	for _, slot := range []bool{false, true} {
		args := []string{"world", "--columns", "a", "--no-reconnect"}
		if slot {
			args = append(args, "--slot", "consumer")
		}
		watch, err := parseWatchArgs(args, true)
		if err != nil {
			t.Fatal(err)
		}
		change := strings.Replace(testwire.SlotChange(3), "_\r\n:1\r\n", "_\r\n:3\r\n", 1)
		uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
			{{Command: "DESCRIBE world", Reply: initial}},
			{{Command: watch.statement, Reply: "+OK " + testwire.Epoch + " 2\r\n" + change}, {}},
			{{Command: "DESCRIBE world", Reply: renamed}},
		})
		var out bytes.Buffer
		err = Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, watch, output.Console{}, &out)
		testwire.Wait(t, done)
		if err == nil || !strings.Contains(err.Error(), "schema changed") || out.Len() != 0 {
			t.Fatalf("slot=%t output=%q error=%v", slot, out.String(), err)
		}
	}
}

func TestSlotStartAheadStopsBeforeACK(t *testing.T) {
	const statement = "WATCH world SLOT 'consumer'"
	for _, reconnect := range []bool{false, true} {
		args := []string{"world", "--slot", "consumer", "--ack-every", "2"}
		sessions := [][]testwire.Exchange{{{Command: "DESCRIBE world", Reply: testwire.LegacyDescribe()}}}
		if reconnect {
			sessions = append(sessions, []testwire.Exchange{{Command: statement, Reply: "+OK " + testwire.Epoch + " 9\r\n" + testwire.Progress(10)}})
		} else {
			args = append(args, "--after", testwire.Epoch+":10")
		}
		sessions = append(sessions, []testwire.Exchange{{Command: statement + " AFTER " + testwire.Epoch + " 10",
			Reply: "+OK " + testwire.Epoch + " 20\r\n" + testwire.Progress(21) + testwire.Progress(22)}, {}})
		uri, done := testwire.ServeExchanges(t, sessions)
		watch, err := parseWatchArgs(args, false)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, watch, output.Console{}, &out)
		testwire.Wait(t, done)
		if err == nil || !strings.Contains(err.Error(), "ahead of 10") || !strings.Contains(err.Error(), "rebuild") || strings.Contains(out.String(), ":21") {
			t.Fatalf("reconnect=%t output=%q error=%v", reconnect, out.String(), err)
		}
	}
}

func TestSlotPartitionAcksCheckOnlyHeldPartitions(t *testing.T) {
	partition := func(id, ack int) chunkclient.Value {
		null := chunkclient.Value{Kind: chunkclient.KindNull}
		return testwire.MapValue(testwire.BulkValue("partition"), testwire.IntValue(fmt.Sprint(id)),
			testwire.BulkValue("acked"), testwire.IntValue(fmt.Sprint(ack)), testwire.BulkValue("attached"), chunkclient.Value{Kind: chunkclient.KindBool, Bool: true},
			testwire.BulkValue("peer"), null, testwire.BulkValue("last_ack_ms"), null)
	}
	reply := testwire.ArrayValue(testwire.MapValue(
		testwire.BulkValue("table"), testwire.BulkValue("world"), testwire.BulkValue("name"), testwire.BulkValue("consumer"),
		testwire.BulkValue("epoch"), testwire.BulkValue(testwire.Epoch), testwire.BulkValue("acked"), testwire.IntValue("9"),
		testwire.BulkValue("retained_bytes"), testwire.IntValue("0"), testwire.BulkValue("lost"), chunkclient.Value{Kind: chunkclient.KindBool},
		testwire.BulkValue("partitions"), testwire.ArrayValue(partition(0, 9), partition(1, 20), partition(2, 10))))
	for _, selection := range []string{"", "0,1", "0,2"} {
		args := []string{"world", "--slot", "consumer", "--after", testwire.Epoch + ":10"}
		if selection != "" {
			args = append(args, "--partition", selection)
		}
		watch, err := parseWatchArgs(args, false)
		if err != nil {
			t.Fatal(err)
		}
		acks, err := watch.partitionAcks(reply, testwire.Epoch)
		if err != nil {
			t.Fatal(err)
		}
		err = watch.checkPartitionAcks(acks, slotClaim{}, watch.after.Revision)
		if selection == "0,2" && err != nil || selection != "0,2" && (err == nil || !strings.Contains(err.Error(), "partition 1 ACK 20")) {
			t.Fatalf("selection %q: %v", selection, err)
		}
	}
}

func slotPartitionsHello() string {
	return strings.Replace(testwire.MemberHello(), testwire.Bulk("future_feature"), testwire.Bulk("slot_partitions"), 1)
}

func slotListing(epoch string, acks ...int) string {
	partitions := fmt.Sprintf("*%d\r\n", len(acks))
	for id, ack := range acks {
		partitions += testwire.Map("partition", fmt.Sprintf(":%d\r\n", id), "acked", fmt.Sprintf(":%d\r\n", ack),
			"attached", "#t\r\n", "peer", "_\r\n", "last_ack_ms", "_\r\n")
	}
	return "*1\r\n" + testwire.Map("table", testwire.Bulk("world"), "name", testwire.Bulk("consumer"),
		"epoch", testwire.Bulk(epoch), "acked", fmt.Sprintf(":%d\r\n", slices.Min(acks)), "retained_bytes", ":0\r\n", "lost", "#f\r\n",
		"partitions", partitions)
}

// Without --after, claims before and after the first push are compared with
// the ACKs of the first claim.
func TestSlotReconnectKeepsFirstClaim(t *testing.T) {
	type claim struct {
		epoch, after string
		acks         []int
		push         string
	}
	resync := ">3\r\n" + testwire.Bulk("resync") + testwire.Bulk(testwire.SuccessorEpoch) + ":10\r\n"
	progress := strings.Replace(testwire.Progress(21), testwire.Epoch, testwire.SuccessorEpoch, 1)
	for _, test := range []struct {
		name, want string
		args       []string
		claims     []claim
	}{
		{name: "partition advanced", want: "partition 1 ACK 20 is ahead of 10",
			claims: []claim{{acks: []int{10, 10}}, {acks: []int{10, 20}, push: testwire.Progress(21)}}},
		{name: "unheld partition advanced", args: []string{"--partition", "0"},
			claims: []claim{{acks: []int{10, 10}}, {acks: []int{10, 20}, push: testwire.Progress(21)}}},
		{name: "partition ahead from the start",
			claims: []claim{{acks: []int{10, 20}, push: testwire.Progress(11)}, {after: " AFTER " + testwire.Epoch + " 11", acks: []int{11, 20}, push: testwire.Progress(21)}}},
		{name: "partition advanced after a push", want: "partition 1 ACK 25 is ahead of 20",
			claims: []claim{{acks: []int{10, 20}, push: testwire.Progress(11)}, {after: " AFTER " + testwire.Epoch + " 11", acks: []int{11, 25}, push: testwire.Progress(26)}}},
		{name: "partition ahead at a resync", args: []string{"--after", testwire.Epoch + ":10"},
			claims: []claim{{epoch: testwire.SuccessorEpoch, after: " AFTER " + testwire.Epoch + " 10", acks: []int{10, 20}, push: resync},
				{epoch: testwire.SuccessorEpoch, after: " AFTER " + testwire.SuccessorEpoch + " 10", acks: []int{10, 20}, push: progress}}},
		{name: "epoch changed", want: "moved from epoch",
			claims: []claim{{acks: []int{10, 10}}, {epoch: testwire.SuccessorEpoch, acks: []int{10, 10}, push: testwire.Progress(21)}}},
		{name: "layout changed", want: "changed from 2 to 4 partitions", args: []string{"--partition", "1"},
			claims: []claim{{acks: []int{10, 10}}, {acks: []int{10, 10, 10, 10}, push: testwire.Progress(21)}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			watch, err := parseWatchArgs(append([]string{"world", "--slot", "consumer", "--ack-every", "9"}, test.args...), false)
			if err != nil {
				t.Fatal(err)
			}
			statement, _, _ := strings.Cut(watch.statement, " AFTER ")
			sessions := [][]testwire.Exchange{{{Command: "DESCRIBE world", Reply: testwire.LegacyDescribe()}}}
			for i, claim := range test.claims {
				epoch := claim.epoch
				if epoch == "" {
					epoch = testwire.Epoch
				}
				stream := []testwire.Exchange{{Command: "HELLO 3", Reply: slotPartitionsHello()},
					{Command: statement + claim.after, Reply: fmt.Sprintf("+OK %s %d\r\n", epoch, slices.Min(claim.acks)) + claim.push}}
				if i == len(test.claims)-1 {
					if test.want == "" {
						stream = append(stream, testwire.Exchange{Command: "UNWATCH", Reply: "+OK\r\n"})
					} else {
						stream = append(stream, testwire.Exchange{})
					}
				}
				sessions = append(sessions, stream)
				if claim.epoch == test.claims[0].epoch {
					sessions = append(sessions, []testwire.Exchange{{Command: "SHOW SLOTS ON world PREFIX 'consumer'", Reply: slotListing(epoch, claim.acks...)}})
				}
			}
			uri, done := testwire.ServeExchanges(t, sessions)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			out := &retryProgressOutput{cancel: cancel, revision: 21}
			err = Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, watch, output.Console{}, out)
			testwire.Wait(t, done)
			if test.want == "" {
				if err != nil || !strings.Contains(out.String(), ":21\n") {
					t.Fatalf("output=%q error=%v", out.String(), err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), "rebuild") {
				t.Fatalf("output=%q error=%v", out.String(), err)
			}
		})
	}
}

func TestSlotAttachChecksPartitionAboveMinimum(t *testing.T) {
	hello, slots := slotPartitionsHello(), slotListing(testwire.Epoch, 9, 20)
	for _, all := range []bool{true, false} {
		args := []string{"world", "--slot", "consumer", "--after", testwire.Epoch + ":10"}
		if !all {
			args = append(args, "--partition", "0,1")
		}
		watch, err := parseWatchArgs(args, false)
		if err != nil {
			t.Fatal(err)
		}
		uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
			{{Command: "DESCRIBE world", Reply: testwire.LegacyDescribe()}},
			{{Command: "HELLO 3", Reply: hello}, {Command: watch.statement, Reply: "+OK " + testwire.Epoch + " 10\r\n" + testwire.Progress(21)}, {}},
			{{Command: "SHOW SLOTS ON world PREFIX 'consumer'", Reply: slots}},
		})
		var out bytes.Buffer
		err = Run(t.Context(), connect.Options{URI: uri, Timeout: time.Second}, watch, output.Console{}, &out)
		testwire.Wait(t, done)
		if err == nil || !strings.Contains(err.Error(), "partition 1 ACK 20") || out.Len() != 0 {
			t.Fatalf("all=%t output=%q error=%v", all, out.String(), err)
		}
	}
}

func TestSlotReconnectBeforeResync(t *testing.T) {
	const statement = "WATCH world SLOT 'consumer'"
	for _, after := range []bool{false, true} {
		args := []string{"world", "--slot", "consumer"}
		if after {
			args = append(args, "--after", testwire.Epoch+":10")
		}
		watch, err := parseWatchArgs(args, false)
		if err != nil {
			t.Fatal(err)
		}
		start := testwire.Map("epoch", testwire.Bulk(testwire.SuccessorEpoch), "revision", ":20\r\n")
		resync := ">3\r\n" + testwire.Bulk("resync") + testwire.Bulk(testwire.SuccessorEpoch) + ":20\r\n"
		progress := strings.Replace(testwire.Progress(21), testwire.Epoch, testwire.SuccessorEpoch, 1)
		uri, done := testwire.ServeExchanges(t, [][]testwire.Exchange{
			{{Command: "DESCRIBE world", Reply: testwire.LegacyDescribe()}},
			{{Command: watch.statement, Reply: start}},
			{{Command: watch.statement, Reply: start + resync}},
			{{Command: statement + " AFTER " + testwire.SuccessorEpoch + " 20", Reply: start + progress}, {Command: "UNWATCH", Reply: "+OK\r\n"}},
		})
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		out := &retryProgressOutput{cancel: cancel, revision: 21}
		err = Run(ctx, connect.Options{URI: uri, Timeout: time.Second}, watch, output.Console{}, out)
		cancel()
		testwire.Wait(t, done)
		if err != nil || !strings.Contains(out.String(), "resync "+testwire.SuccessorEpoch+":20") || !strings.Contains(out.String(), "progress "+testwire.SuccessorEpoch+":21") {
			t.Fatal(err, out.String())
		}
	}
}
