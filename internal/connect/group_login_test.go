package connect_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

const (
	loginRefused = "-ERR AUTH_FAILED reason=auth_failed invalid user or password\r\n"
	loginBanned  = "-ERR RATE_LIMITED reason=auth_ban retry_after_ms=1000 the address is banned\r\n"
	loginDropped = ""
	withoutUsers = "-ERR AUTH_FAILED reason=no_group_users this server has no users of the group yet; use another member\r\n"
)

// logins is a group whose servers can end a login in another way.
type logins struct {
	*testwire.Group
	mu    sync.Mutex
	reply map[string]string
	asked map[string]int
}

func serveLogins(t *testing.T, reply map[string]string, config ...*tls.Config) *logins {
	t.Helper()
	l := &logins{reply: reply, asked: map[string]int{}}
	l.Group = &testwire.Group{TLS: append(config, nil)[0], Answer: func(string, string) (string, bool) { return "+PONG\r\n", false },
		Greet: func(member string) (string, bool) {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.asked[member]++
			reply, replaced := l.reply[member]
			return reply, replaced
		}}
	testwire.ServeGroup(t, l.Group)
	return l
}

// change sets the replies and returns who was asked before.
func (l *logins) change(reply map[string]string) map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	asked := l.asked
	l.reply, l.asked = reply, map[string]int{}
	return asked
}

func (l *logins) target(t *testing.T, members ...string) connect.Target {
	t.Helper()
	target, err := connect.NewTarget(connect.Options{URI: l.MemberURI(members...), Managed: true})
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func open(t *testing.T, target connect.Target, search time.Duration) error {
	t.Helper()
	client, _, err := target.OpenUnsent(t.Context(), chunkclient.Login{}, search)
	if err == nil {
		client.Close()
	}
	return err
}

// A member with an empty directory knows no users while it joins, and refuses
// the right password. The others are asked, and it is asked once.
func TestManagedLoginOfAJoiningMember(t *testing.T) {
	for position := range 3 {
		for _, reply := range []string{loginRefused, withoutUsers, loginBanned} {
			group := serveLogins(t, map[string]string{"c": reply})
			target := group.target(t, slices.Insert([]string{"b", "a"}, position, "c")...)
			for range 6 {
				if err := open(t, target, 0); err != nil {
					t.Fatal(position, reply, err)
				}
			}
			if asked := group.change(nil); reply != loginBanned && (asked["c"] == 0 || asked["c"] > 2) || asked["a"] != 6 {
				t.Fatal(position, asked)
			}
		}
	}
}

// No server takes the login, so the user or the password is wrong. Each server
// is asked once, because it bans an address that fails too often.
func TestManagedLoginRefusedByAll(t *testing.T) {
	for name, reply := range map[string]map[string]string{
		"all three":                   {"a": loginRefused, "b": loginRefused, "c": loginRefused},
		"one, and two are away":       {"a": loginDropped, "b": loginDropped, "c": loginRefused},
		"one, and two have banned it": {"a": loginBanned, "b": loginBanned, "c": loginRefused},
	} {
		group := serveLogins(t, reply)
		err := open(t, group.target(t, "a", "c", "b"), time.Minute)
		if !errors.Is(err, chunkclient.ErrAuthFailed) || connect.HasServerReason(err, "RATE_LIMITED", "auth_ban") {
			t.Fatal(name, err)
		}
		if asked := group.change(nil); !maps.Equal(asked, map[string]int{"a": 1, "b": 1, "c": 1}) {
			t.Fatal(name, asked)
		}
	}
}

// A server without users of the group has not checked the password. Alone it
// says nothing about it, and the error tells what it answered.
func TestManagedLoginWithoutUsers(t *testing.T) {
	group := serveLogins(t, map[string]string{"a": loginDropped, "b": loginDropped, "c": withoutUsers})
	err := open(t, group.target(t, "c", "a", "b"), 0)
	var unavailable *connect.DiscoveryError
	if !errors.As(err, &unavailable) || errors.Is(err, chunkclient.ErrAuthFailed) || !strings.Contains(err.Error(), "this server has no users of the group yet") ||
		strings.Contains(err.Error(), "check the password") {
		t.Fatal(err)
	}
	if asked := group.change(map[string]string{"a": loginRefused, "b": loginRefused, "c": withoutUsers}); asked["c"] != 1 || asked["a"] < 2 {
		t.Fatal(asked)
	}
	if err := open(t, group.target(t, "c", "a", "b"), time.Minute); !errors.Is(err, chunkclient.ErrAuthFailed) || strings.Contains(err.Error(), "no users of the group") {
		t.Fatal(err)
	}
	if asked := group.change(nil); !maps.Equal(asked, map[string]int{"a": 1, "b": 1, "c": 1}) {
		t.Fatal(asked)
	}
}

// The same holds for a session that has worked with the members before.
func TestManagedLoginRefusedAfterReconnect(t *testing.T) {
	group := serveLogins(t, map[string]string{"c": loginRefused})
	target := group.target(t, "a", "b", "c")
	if err := open(t, target, 0); err != nil {
		t.Fatal(err)
	}
	// The old leader comes back with an empty directory.
	group.Lead("b")
	group.change(map[string]string{"a": withoutUsers, "c": loginRefused})
	if err := open(t, target, 0); err != nil {
		t.Fatal(err)
	}
	// The member that took this login is away. That says nothing about the
	// password, so the search goes on and asks nobody again who has refused.
	group.change(map[string]string{"a": withoutUsers, "b": loginDropped, "c": loginRefused})
	err := open(t, target, 0)
	var unavailable *connect.DiscoveryError
	if !errors.As(err, &unavailable) || errors.Is(err, chunkclient.ErrAuthFailed) || !strings.Contains(err.Error(), "invalid user or password") {
		t.Fatal(err)
	}
	if asked := group.change(nil); asked["b"] < 2 || asked["a"] != 0 || asked["c"] != 0 {
		t.Fatal(asked)
	}
	// The password has changed.
	group.change(map[string]string{"a": loginRefused, "b": loginRefused, "c": loginRefused})
	if err := open(t, target, time.Minute); !errors.Is(err, chunkclient.ErrAuthFailed) || errors.As(err, &unavailable) {
		t.Fatal(err)
	}
	if asked := group.change(nil); asked["b"] != 1 {
		t.Fatal(asked)
	}
}

// A member that took the login refuses it now, so the password has changed. It
// is told at once, also while another member is down.
func TestManagedPasswordChangedWhileAMemberIsDown(t *testing.T) {
	group := serveLogins(t, nil)
	target := group.target(t, "a", "b")
	if err := open(t, target, 0); err != nil {
		t.Fatal(err)
	}
	group.change(map[string]string{"a": loginRefused, "b": loginDropped})
	for range 20 {
		var unavailable *connect.DiscoveryError
		if err := open(t, target, time.Minute); !errors.Is(err, chunkclient.ErrAuthFailed) || errors.As(err, &unavailable) {
			t.Fatal(err)
		}
	}
	if asked := group.change(nil); asked["a"] != 1 || asked["b"] != 20 {
		t.Fatal(asked)
	}
}

// A server that waits or joins can take a user of its own, for example the
// first administrator. That says nothing about the members.
func TestManagedLoginAtAServerWithoutTheGroup(t *testing.T) {
	waiting := testwire.GroupHello("c", "follower", "a", 1).Reply
	waiting = strings.Replace(waiting, testwire.Bulk("bootstrapped"), testwire.Bulk("waiting"), 1)
	for name, hello := range map[string]string{"waiting": waiting, "joining": testwire.GroupHello("c", "joining", "a", 1).Reply} {
		group := serveLogins(t, map[string]string{"a": loginRefused, "b": loginDropped, "c": hello})
		var unavailable *connect.DiscoveryError
		if err := open(t, group.target(t, "c", "a", "b"), time.Minute); !errors.Is(err, chunkclient.ErrAuthFailed) || errors.As(err, &unavailable) {
			t.Fatal(name, err)
		}
		if asked := group.change(nil); asked["a"] != 1 {
			t.Fatal(name, asked)
		}
	}
}

// A member that has joined and leads meanwhile is asked again at once.
func TestManagedLoginAtAPromotedMember(t *testing.T) {
	group := serveLogins(t, map[string]string{"b": withoutUsers})
	for _, order := range [][]string{{"a", "b"}, {"b", "a"}} {
		target := group.target(t, order...)
		if err := open(t, target, 0); err != nil {
			t.Fatal(err)
		}
		group.change(nil)
		group.Lead("b")
		client, location, err := target.Open(t.Context(), chunkclient.Login{})
		if err != nil || location.Identity != testwire.MemberIdentity("b") {
			t.Fatal(location, err)
		}
		client.Close()
		group.Lead("a")
		if asked := group.change(map[string]string{"b": withoutUsers}); asked["b"] != 1 {
			t.Fatal(asked)
		}
	}
}

// The leader is no seed. Another member names it, and it refuses the login. Its
// refusal is remembered like that of a seed, until it leads a later term.
func TestManagedLoginAtAHintedLeader(t *testing.T) {
	certified := httptest.NewTLSServer(nil) // It only lends its certificate.
	defer certified.Close()
	roots := x509.NewCertPool()
	roots.AddCert(certified.Certificate())
	group := serveLogins(t, map[string]string{"b": withoutUsers}, &tls.Config{Certificates: certified.TLS.Certificates})
	group.Lead("b")
	uri := strings.Replace(group.MemberURI("a"), "chunk://", "chunks://", 1)
	target, err := connect.NewTarget(connect.Options{URI: uri, Managed: true, TLSRootCAs: roots})
	if err != nil {
		t.Fatal(err)
	}
	var unavailable *connect.DiscoveryError
	if err := open(t, target, 0); !errors.As(err, &unavailable) || !strings.Contains(err.Error(), "this server has no users of the group yet") {
		t.Fatal(err)
	}
	if asked := group.change(nil); asked["b"] != 1 || asked["a"] < 2 {
		t.Fatal(asked)
	}
	group.Lead("b")
	client, location, err := target.Open(t.Context(), chunkclient.Login{})
	if err != nil || location.Identity != testwire.MemberIdentity("b") {
		t.Fatal(location, err)
	}
	client.Close()
}

func TestManagedLoginBannedByAll(t *testing.T) {
	for name, reply := range map[string]map[string]string{
		"all": {"a": loginBanned, "b": loginBanned}, "all that answer": {"a": loginBanned, "b": loginDropped},
	} {
		group := serveLogins(t, reply)
		if err := open(t, group.target(t, "a", "b"), 0); !connect.HasServerReason(err, "RATE_LIMITED", "auth_ban") {
			t.Fatal(name, err)
		}
	}
}

// One address that is not managed still reports the refusal of that server.
func TestLoginRefusedWithoutAGroup(t *testing.T) {
	group := serveLogins(t, map[string]string{"c": loginRefused})
	target, err := connect.NewTarget(connect.Options{URI: group.MemberURI("c")})
	if err != nil {
		t.Fatal(err)
	}
	if err := open(t, target, 0); !errors.Is(err, chunkclient.ErrAuthFailed) {
		t.Fatal(err)
	}
}
