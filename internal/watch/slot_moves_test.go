package watch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	cliout "github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

const movedToB = "-ERR INVALID_ARGUMENT reason=not_leader leader_id=b leader_endpoint=chunks://b.example:4242/ this member does not lead any more\r\n"

// slotServer is a group whose members all hold one slot. Only the leader
// delivers it, from the saved position on.
type slotServer struct {
	*testwire.Group
	saved, latest atomic.Uint64
	// open can answer a WATCH instead of the leader.
	open func(member, line string) (reply string, end, answered bool)
	// acked runs for each ACK. Without lost it saves the ACK.
	acked func(member string, revision uint64) (reply string, lost bool)
	greet func(saved uint64) string
}

func (s *slotServer) start(t *testing.T) {
	t.Helper()
	s.Group = testwire.ServeGroup(t, &testwire.Group{Features: []string{"slot_members"}, Answer: s.answer})
}

func (s *slotServer) answer(member, line string) (string, bool) {
	verb, rest, _ := strings.Cut(line, " ")
	switch verb {
	case "DESCRIBE":
		return testwire.Describe(testwire.Epoch, 1, testwire.SlotColumn(), 1, 2), false
	case "WATCH":
		if s.open != nil {
			if reply, end, answered := s.open(member, line); answered {
				return reply, end
			}
		}
		if !s.Leads(member) {
			return movedToB, true
		}
		saved := s.saved.Load()
		reply := fmt.Sprintf("+OK %s %d\r\n", testwire.Epoch, saved)
		if s.greet != nil {
			reply = s.greet(saved)
		}
		for revision := saved + 1; revision <= s.latest.Load(); revision++ {
			reply += testwire.SlotChange(revision)
		}
		return reply + testwire.Progress(s.latest.Load()), false
	case "ACK":
		number, _, _ := strings.Cut(rest, " ")
		revision, _ := strconv.ParseUint(number, 10, 64)
		if s.acked != nil {
			if reply, lost := s.acked(member, revision); lost {
				return reply, true
			}
		}
		s.saved.Store(revision)
		return "", false
	case "UNWATCH":
		return "+OK\r\n", true
	}
	return "-ERR INTERNAL reason=internal unexpected statement\r\n", true
}

// lineOutput cancels the watch once a line with the text is complete.
type lineOutput struct {
	mu     sync.Mutex
	text   bytes.Buffer
	until  string
	cancel context.CancelFunc
}

func (o *lineOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n, err := o.text.Write(p)
	if o.until != "" && strings.Contains(string(p), o.until) {
		o.cancel()
	}
	return n, err
}

func (o *lineOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

// runSlot watches until a line with the text is printed or the watch ends.
func runSlot(t *testing.T, server *slotServer, until string, args ...string) (string, error) {
	t.Helper()
	watch, err := parseWatchArgs(append([]string{"world", "--slot", "consumer"}, args...), false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	out := &lineOutput{until: until, cancel: cancel}
	err = Run(ctx, connect.Options{URI: server.URI(), Managed: true, Timeout: 2 * time.Second}, watch, cliout.Console{}, out)
	if err == nil && !strings.Contains(out.String(), until) {
		t.Fatal("the watch ended early", out.String())
	}
	return out.String(), err
}

func changes(out string) []string {
	var found []string
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "change revision "); ok {
			revision, _, _ := strings.Cut(rest, " ")
			found = append(found, revision)
		} else if strings.HasPrefix(line, "resumed ") {
			found = append(found, "resumed")
		}
	}
	return found
}

func watches(server *slotServer) []string {
	var found []string
	for _, line := range server.Lines() {
		if strings.Contains(line, ": WATCH") {
			found = append(found, line)
		}
	}
	return found
}

// The old leader hands over with not_leader, or dies. The ACK of 12 is lost on
// its way in both cases.
func TestSlotWatchGoesOnAtTheNextLeader(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		args        []string
		want        []string
	}{
		{"handover", movedToB, nil, []string{"11", "12", "resumed", "13", "14"}},
		{"failover", "", nil, []string{"11", "12", "resumed", "13", "14"}},
		{"nothing acknowledged", "", []string{"--ack-every", "2"}, []string{"11", "12", "resumed", "13", "14"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &slotServer{}
			server.saved.Store(10)
			server.latest.Store(12)
			server.acked = func(member string, revision uint64) (string, bool) {
				if member != "a" || revision != 12 {
					return "", false
				}
				server.latest.Store(14)
				server.Lead("b")
				return tc.reply, true
			}
			server.start(t)
			out, err := runSlot(t, server, "progress "+testwire.Epoch+":14", append([]string{"--takeover", "--after", testwire.Epoch + ":10"}, tc.args...)...)
			if err != nil {
				t.Fatal(err, out)
			}
			saved := 11
			if len(tc.args) != 0 {
				saved = 10
			}
			if got := changes(out); !slices.Equal(got, tc.want) || !strings.Contains(out, fmt.Sprintf("resumed %s:%d at member b", testwire.Epoch, saved)) {
				t.Fatal(got, out)
			}
			if got := watches(server); !slices.Equal(got, []string{
				"a: WATCH world SLOT 'consumer' AFTER " + testwire.Epoch + " 10 TAKEOVER", "b: WATCH world SLOT 'consumer'"}) {
				t.Fatal(got)
			}
			if server.saved.Load() != 14 {
				t.Fatal(server.Lines())
			}
		})
	}
}

// Changes that were printed but not acknowledged come again, and the output
// says so.
func TestSlotWatchRepeatsWhatWasNotAcknowledged(t *testing.T) {
	server := &slotServer{}
	server.latest.Store(1)
	server.open = func(member, _ string) (string, bool, bool) {
		if member != "a" {
			return "", false, false
		}
		server.Lead("b")
		return fmt.Sprintf("+OK %s 0\r\n", testwire.Epoch) + testwire.SlotChange(1) + movedToB, true, true
	}
	server.start(t)
	server.latest.Store(2)
	watch, err := parseWatchArgs([]string{"world", "--slot", "consumer", "--ack-every", "5"}, true)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	out := &lineOutput{until: `"revision":2`, cancel: cancel}
	if err := Run(ctx, connect.Options{URI: server.URI(), Managed: true}, watch, cliout.Console{}, out); err != nil {
		t.Fatal(err, out)
	}
	resumed := `{"type":"resumed","position":{"epoch":"` + testwire.Epoch + `","revision":0},"member_id":"b"}`
	if text := out.String(); strings.Count(text, `"type":"change"`) != 3 || !strings.Contains(text, resumed) {
		t.Fatal(text)
	}
}

// An election takes longer than the attempts of an ordinary reconnect, and a
// new leader can refuse the slot for a moment.
func TestSlotWatchWaitsForAServingLeader(t *testing.T) {
	server := &slotServer{}
	server.latest.Store(1)
	refusals := []string{
		"-ERR INVALID_ARGUMENT reason=no_quorum still applies inherited entries\r\n",
		"-ERR SLOT_BUSY reason=slot_attached another connection holds the slot\r\n",
		"-ERR OUTCOME_UNKNOWN stage=replication_quorum reason=quorum_timeout not confirmed\r\n",
		"-ERR INTERNAL reason=slot_watch_failed the table needs recovery\r\n",
	}
	var greetings, refused atomic.Int32
	server.open = func(member, _ string) (string, bool, bool) {
		if member == "a" {
			server.Lead("")
			return fmt.Sprintf("+OK %s 0\r\n", testwire.Epoch), true, true
		}
		if n := int(refused.Add(1)); n <= len(refusals) {
			return refusals[n-1], true, true
		}
		return "", false, false
	}
	server.start(t)
	server.Greet = func(member string) (string, bool) {
		if server.Leads("") && member == "b" && greetings.Add(1) == 8 {
			server.Lead("b")
		}
		return "", false
	}
	out, err := runSlot(t, server, "progress "+testwire.Epoch+":1")
	if err != nil || strings.Count(out, "resumed ") != 1 {
		t.Fatal(err, out)
	}
	if got := watches(server); len(got) != len(refusals)+2 {
		t.Fatal(got)
	}
}

func TestSlotWatchEndsForItsOwnReasons(t *testing.T) {
	first := fmt.Sprintf("+OK %s 0\r\n", testwire.Epoch) + testwire.SlotChange(1)
	for _, tc := range []struct{ name, stream, next, want string }{
		{"taken over", "-ERR KILLED reason=slot_takeover another connection took over the slot\r\n", "", "slot_takeover"},
		{"too slow", "-ERR TIMEOUT reason=ack_timeout oldest mutation was not acknowledged\r\n", "", "ack_timeout"},
		{"dropped", "-ERR SLOT_LOST reason=slot_watch_failed slot_reason=slot_dropped the slot was dropped\r\n", "", "slot_dropped"},
		{"another table", movedToB, "+OK " + testwire.SuccessorEpoch + " 0\r\n", "belongs to another table"},
		{"another consumer went ahead", "", "+OK " + testwire.Epoch + " 9\r\n", "ahead of 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &slotServer{}
			server.open = func(member, _ string) (string, bool, bool) {
				if member == "b" {
					return tc.next, false, true
				}
				if tc.next != "" {
					server.Lead("b")
				}
				return first + tc.stream, true, true
			}
			server.start(t)
			if out, err := runSlot(t, server, "never"); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(out, "resumed") {
				t.Fatal(err, out)
			}
		})
	}
	// Another consumer holds the slot at the first attach.
	server := &slotServer{open: func(string, string) (string, bool, bool) {
		return "-ERR SLOT_BUSY reason=slot_attached another connection holds the slot\r\n", true, true
	}}
	server.start(t)
	began := time.Now()
	if out, err := runSlot(t, server, "never"); !connect.HasServerReason(err, "SLOT_BUSY", "slot_attached") || len(watches(server)) != 1 || time.Since(began) > 10*time.Second {
		t.Fatal(err, out, server.Lines())
	}
}

func TestSlotMemberJoinsAgainAtTheNextLeader(t *testing.T) {
	server := &slotServer{}
	server.latest.Store(1)
	var joins, busy atomic.Int32
	server.greet = func(saved uint64) string {
		n := joins.Add(1)
		return testwire.MemberStart(fmt.Sprintf(":%d\r\n", saved), fmt.Sprintf("token-%d", n), fmt.Sprintf("*1\r\n:%d\r\n", n))
	}
	server.open = func(string, string) (string, bool, bool) {
		if joins.Load() == 1 && busy.Add(1) <= 2 {
			return "-ERR SLOT_BUSY reason=member_busy the place of this member is reserved\r\n", true, true
		}
		return "", false, false
	}
	server.acked = func(member string, _ uint64) (string, bool) {
		if member == "a" {
			server.Lead("b")
			server.latest.Store(2)
			return movedToB, true
		}
		return "", false
	}
	server.start(t)
	out, err := runSlot(t, server, "progress "+testwire.Epoch+":2", "--member", "alpha", "--ack-timeout-ms", "1000")
	// The partitions can be others now, so nothing is left out.
	if err != nil || !slices.Equal(changes(out), []string{"1", "resumed", "1", "2"}) || !strings.Contains(out, "generation 'token-2' partitions [2]") {
		t.Fatal(err, out)
	}
	if lines := server.Lines(); lines[len(lines)-1] != "b: UNWATCH" || !slices.Contains(lines, "b: ACK 2 GENERATION 'token-2'") {
		t.Fatal(lines)
	}
}

func TestSlotWatchWithoutReconnectReportsTheMove(t *testing.T) {
	server := &slotServer{}
	server.latest.Store(1)
	server.acked = func(string, uint64) (string, bool) { return movedToB, true }
	server.start(t)
	_, err := runSlot(t, server, "never", "--no-reconnect")
	if !connect.HasServerReason(err, "INVALID_ARGUMENT", "not_leader") || errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// Every connection breaks right after WATCH. The watch reports it in the end
// instead of connecting for ever.
func TestSlotWatchStopsMovingWithoutProgress(t *testing.T) {
	var ahead atomic.Int64
	clock = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	defer func() { clock = time.Now }()
	var attached atomic.Int32
	server := &slotServer{open: func(string, string) (string, bool, bool) {
		// The time of the search is over during the fourth connection, which
		// itself is too short to count as a working one.
		if attached.Add(1) == 4 {
			ahead.Store(int64(slotMoveLimit + time.Second))
		}
		return fmt.Sprintf("+OK %s 0\r\n", testwire.Epoch), true, true
	}}
	server.start(t)
	out, err := runSlot(t, server, "never")
	if err == nil || !strings.Contains(err.Error(), "found no leader that delivers slot consumer") || strings.Count(out, "resumed ") != 3 || attached.Load() != 4 {
		t.Fatal(err, out, attached.Load())
	}
}

// A host that takes the connection and never answers holds an attempt for as
// long as --timeout says. The time of the search ends it.
func TestSlotWatchEndsAnAttemptThatHangs(t *testing.T) {
	limit := slotMoveLimit
	slotMoveLimit = 200 * time.Millisecond
	defer func() { slotMoveLimit = limit }()
	for _, silent := range []string{"HELLO", "WATCH"} {
		t.Run(silent, func(t *testing.T) {
			hold := make(chan struct{})
			defer close(hold)
			var attached atomic.Bool
			server := &slotServer{open: func(string, string) (string, bool, bool) {
				if attached.Swap(true) {
					<-hold
				}
				return fmt.Sprintf("+OK %s 0\r\n", testwire.Epoch) + movedToB, true, true
			}}
			server.start(t)
			server.Greet = func(string) (string, bool) {
				if silent == "HELLO" && attached.Load() {
					<-hold
				}
				return "", false
			}
			watch, err := parseWatchArgs([]string{"world", "--slot", "consumer"}, false)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			out := &lineOutput{cancel: cancel}
			err = Run(ctx, connect.Options{URI: server.URI(), Managed: true, Timeout: time.Hour}, watch, cliout.Console{}, out)
			if !connect.HasServerReason(err, "INVALID_ARGUMENT", "not_leader") || !strings.Contains(err.Error(), "found no leader") {
				t.Fatal(err, out)
			}
		})
	}
}

// Until the slot is attached the requested position counts, and the watch
// gives up as soon as any other watch.
func TestSlotWatchBeforeItsFirstAttach(t *testing.T) {
	server := &slotServer{}
	server.saved.Store(10)
	server.latest.Store(11)
	var lost atomic.Bool
	server.open = func(string, string) (string, bool, bool) { return "", true, !lost.Swap(true) }
	server.start(t)
	statement := "a: WATCH world SLOT 'consumer' AFTER " + testwire.Epoch + " 10"
	out, err := runSlot(t, server, "progress "+testwire.Epoch+":11", "--after", testwire.Epoch+":10")
	if err != nil || strings.Contains(out, "resumed") || !slices.Equal(watches(server), []string{statement, statement}) {
		t.Fatal(err, out, server.Lines())
	}
	server = &slotServer{open: func(string, string) (string, bool, bool) { return "", true, true }}
	server.start(t)
	if out, err := runSlot(t, server, "never"); err == nil || !strings.Contains(err.Error(), "gave up after 5 reconnect attempts") {
		t.Fatal(err, out)
	}
}
