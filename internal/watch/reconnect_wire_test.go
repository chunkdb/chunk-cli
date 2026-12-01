package watch_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/chunkdb/chunk-cli/v2/internal/cli"
	"github.com/chunkdb/chunk-cli/v2/internal/testwire"
)

func TestMultiAddressReplicationWatchExplainsMissingDiscoveryGrant(t *testing.T) {
	a, aDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{testwire.PrimaryHello("primary", "#t\r\n"), {}}})
	b, bDone := testwire.ServeExchanges(t, [][]testwire.Exchange{{
		testwire.PrimaryHello("mixed", "#f\r\n"),
		{Command: "SHOW STATUS", Reply: testwire.StatusPermissionDenied},
		{Command: "DESCRIBE world", Reply: "-ERR PERMISSION_DENIED reason=permission_denied right=READ table=world READ on world; ask an administrator to grant this right\r\n"}, {},
	}})
	var failure bytes.Buffer
	exit := cli.Run([]string{"--uri", testwire.MultiURI(a, b), "watch", "world", "--replication", "--json"}, strings.NewReader(""), io.Discard, &failure)
	if exit != 1 || !strings.Contains(failure.String(), `"code":"PERMISSION_DENIED"`) ||
		!strings.Contains(failure.String(), `"right":"READ"`) ||
		!strings.Contains(failure.String(), "grant MONITOR or ADMIN on * for SHOW STATUS, or READ on world for DESCRIBE") {
		t.Fatalf("exit=%d stderr=%q", exit, failure.String())
	}
	testwire.Wait(t, aDone)
	testwire.Wait(t, bDone)
}
