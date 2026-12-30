package testwire

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Group serves the members a and b of one replication group. Unlike
// ServeExchanges it does not fix the number of sessions, so a client can look
// for a leader as often as it wants.
type Group struct {
	// Features are reported besides those of every member.
	Features []string
	// Greet can replace the greeting of a member. An empty one closes the
	// connection.
	Greet func(member string) (reply string, replaced bool)
	// TLS lets the members serve chunks:// instead of chunk://.
	TLS *tls.Config
	// Answer replies to a statement. The connection closes after end.
	Answer func(member, line string) (reply string, end bool)

	mu     sync.Mutex
	leader string
	term   uint64
	lines  []string
	uris   map[string]string
}

// ServeGroup starts the members. The first leader is a. A third server c runs
// too, which only MemberURI names.
func ServeGroup(t *testing.T, group *Group) *Group {
	t.Helper()
	group.leader, group.term, group.uris = "a", 1, make(map[string]string)
	for _, member := range []string{"a", "b", "c"} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if group.TLS != nil {
			listener = tls.NewListener(listener, group.TLS)
		}
		t.Cleanup(func() { listener.Close() })
		group.uris[member] = "chunk://" + listener.Addr().String() + "/"
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				go group.serve(member, conn)
			}
		}()
	}
	return group
}

func (g *Group) serve(member string, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Minute))
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		var reply string
		var end bool
		if strings.HasPrefix(line, "HELLO 3") {
			reply = g.hello(member)
			end = reply == ""
		} else {
			g.mu.Lock()
			g.lines = append(g.lines, member+": "+line)
			g.mu.Unlock()
			reply, end = g.Answer(member, line)
		}
		if _, err := io.WriteString(conn, reply); err != nil || end {
			return
		}
	}
}

func (g *Group) hello(member string) string {
	if g.Greet != nil {
		if reply, replaced := g.Greet(member); replaced {
			return reply
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	role := "follower"
	if member == g.leader {
		role = "leader"
	}
	reply := GroupHello(member, role, g.leader, g.term).Reply
	if uri, found := g.uris[g.leader]; found {
		reply = strings.Replace(reply, Bulk("chunks://"+g.leader+".example:4242/"), Bulk("chunks://"+Endpoint(uri)+"/"), 1)
	}
	list := fmt.Sprintf("*%d\r\n", 2+len(g.Features))
	for _, feature := range g.Features {
		list += Bulk(feature)
	}
	return strings.Replace(reply, "*2\r\n"+Bulk("failover"), list+Bulk("failover"), 1)
}

// Lead makes member the leader of a new term. An empty name leaves the group
// without a leader.
func (g *Group) Lead(member string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.leader, g.term = member, g.term+1
}

// Leads reports whether member is the leader.
func (g *Group) Leads(member string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.leader == member
}

// URI names both members.
func (g *Group) URI() string { return g.MemberURI("a", "b") }

// MemberURI names the members in this order.
func (g *Group) MemberURI(members ...string) string {
	uris := make([]string, len(members))
	for i, member := range members {
		uris[i] = g.uris[member]
	}
	return MultiURI(uris...)
}

// Lines returns the statements so far, each behind its member.
func (g *Group) Lines() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.lines)
}
