package connect

import (
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/chunkuri"
)

func TestGroupLeaderHint(t *testing.T) {
	target, err := NewTarget(Options{URI: "chunks://a.example,b.example/", Managed: true})
	if err != nil {
		t.Fatal(err)
	}
	target.group.term = 5
	hint := func(role, host string, term uint64) *chunkclient.ReplicationGroup {
		return &chunkclient.ReplicationGroup{Role: role, LeaderID: "c", LeaderEndpoint: chunkuri.Endpoint{Host: host, Port: 4242}, Term: term}
	}
	for name, tc := range map[string]struct {
		hint  *chunkclient.ReplicationGroup
		named map[string]bool
		want  bool
	}{
		"current":        {hint("follower", "c.example", 5), nil, true},
		"old term":       {hint("follower", "c.example", 4), nil, false},
		"removed member": {hint("removed", "c.example", 9), nil, true},
		"known name":     {hint("follower", "c.example", 5), map[string]bool{"c": true}, false},
		"seed":           {hint("follower", "b.example", 5), nil, false},
		"none":           {nil, nil, false},
	} {
		endpoint, ok := target.hintedEndpoint(tc.hint, nil, tc.named)
		if ok != tc.want || ok && endpoint.Host != "c.example" {
			t.Error(name, endpoint, ok)
		}
	}
}
