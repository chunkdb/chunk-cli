package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

// A group of one member elects itself and takes every group command. Nobody
// else is there, so each change of the members is refused with its reason.
func TestCLIReplicationGroup(t *testing.T) {
	binary := os.Getenv("CHUNKDB_SERVER_BIN")
	if binary == "" {
		startServer(t, true) // Skips or fails, as in every integration test.
	}
	help, err := exec.CommandContext(t.Context(), binary, "--help").CombinedOutput()
	if err != nil {
		t.Fatal(err, string(help))
	}
	if !strings.Contains(string(help), "--replication-create") {
		t.Skip("the server creates no replication group")
	}
	secret := filepath.Join(t.TempDir(), "peer-secret")
	if err := os.WriteFile(secret, []byte("a secret for the members of one group\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := startServerConfigured(t, true, true, 4, "--replication-create", "--replication-member", "a",
		"--replication-endpoint", "chunks://127.0.0.1:4242/", "--replication-peer-secret-file", secret)
	// The first command can find the member before it has won its election.
	s.ok(t, "--managed", "CREATE TABLE world (id u8) CHUNK 2 x 2")
	group := testwire.ReadJSON[struct {
		State, Role   string
		Configuration uint64 `json:"configuration_index"`
		Tolerated     *int   `json:"failures_tolerated"`
		Voters        []struct {
			MemberID string `json:"member_id"`
			Role     string
		}
	}](t, s.ok(t, "--json", "group"))
	if group.State != "bootstrapped" || group.Role != "leader" || group.Tolerated == nil || *group.Tolerated != 0 ||
		len(group.Voters) != 1 || group.Voters[0].MemberID != "a" || group.Voters[0].Role != "leader" {
		t.Fatalf("%+v", group)
	}
	at := fmt.Sprint(group.Configuration)
	if code, _, failure := s.cli(t, "", "group", "remove", "a", "--at-configuration", at); strings.Contains(failure, "SYNTAX") {
		t.Skip("the server takes no configuration index")
	} else if code != 1 || !strings.Contains(failure, "reason=invalid_membership") {
		t.Fatal(code, failure)
	}
	s.fails(t, "reason=configuration_changed", "group", "remove", "a", "--at-configuration", fmt.Sprint(group.Configuration+1))
	s.fails(t, "reason=unknown_member", "group", "add", "b")
	s.fails(t, "reason=member_alive", "group", "replace", "a")
	if code, out, failure := s.cli(t, "", "--retry-id", "5s", "group", "transfer", "--to", "a"); strings.Contains(failure, "SYNTAX") {
		t.Skip("the server transfers no leadership")
	} else if code != 0 || !strings.HasPrefix(out, "member a leads in term ") {
		t.Fatal(code, out, failure)
	}
	if code, out, failure := s.cli(t, "", "--managed", "CREATE SLOT 'consumer' ON world"); strings.Contains(failure, "reason=feature_unavailable") || strings.Contains(failure, "reason=replication_fenced") {
		t.Skip("the server has no slots in a group")
	} else if code != 0 || out != "OK\n" {
		t.Fatal(code, out, failure)
	}
	s.ok(t, "--managed", "DROP SLOT 'consumer' ON world")
}
