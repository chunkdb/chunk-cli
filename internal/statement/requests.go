package statement

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/write"
)

// withRequestID puts the --id value into a statement as its last parameter.
func withRequestID(statement, id string) (string, error) {
	if err := write.CheckID([]byte(id)); err != nil {
		return "", fmt.Errorf("--id: %w", err)
	}
	if index, _ := write.IDParameter(statement); index != 0 {
		return "", errors.New("--id adds the ID clause; leave ID $n out of the statement or pass it with --in")
	}
	statement = strings.TrimRight(statement, " \t")
	verb, rest := cql.Word(statement)
	object, rest := cql.Word(rest)
	next := " $" + strconv.Itoa(chunkclient.ParameterCount(statement)+1)
	switch strings.ToUpper(verb + " " + object) {
	case "SHOW COMMIT":
		if strings.TrimSpace(rest) == "$1" {
			return statement, nil
		}
		return statement + next, nil
	case "SET BLOCK", "SET CHUNK", "DELETE BLOCK", "BEGIN ", "BEGIN TAG":
		return statement + " ID" + next, nil
	}
	if cql.AreaWrite(statement) {
		return "", errors.New("area writes and SET CHUNKS take no ID of their own; run them in a transaction with an ID: --id <id> transaction <file>, or --id <id> BEGIN in the shell")
	}
	return "", errors.New("--id applies to SET BLOCK, DELETE BLOCK, SET CHUNK, BEGIN, SHOW COMMIT and transaction files")
}

// requireAfter refuses an AFTER clause that the server does not know.
func requireAfter(info *chunkclient.ServerInfo, after string) error {
	if after == "" || info == nil || info.Supports(chunkclient.ReadPositions) {
		return nil
	}
	return fmt.Errorf("AFTER needs a server with the feature %s, which this server does not report; nothing was sent", chunkclient.ReadPositions)
}

// requireFeatures refuses a statement the server cannot run by the features
// of its HELLO reply, before anything is sent.
func requireFeatures(info *chunkclient.ServerInfo, statement string, parameters [][]byte) error {
	if info == nil {
		return nil
	}
	require := func(what, feature string) error {
		if info.Supports(feature) {
			return nil
		}
		return fmt.Errorf("%s needs a server with the feature %s, which this server does not report; nothing was sent", what, feature)
	}
	if cql.ClipsBall(statement) {
		if err := require("WITHIN", "area_within"); err != nil {
			return err
		}
	}
	verb, rest := cql.Word(statement)
	if strings.EqualFold(verb, "EXPLAIN") {
		return require("EXPLAIN", "explain")
	}
	if cql.AreaWrite(statement) {
		if cql.AreaCopy(statement) {
			return require("this write", "area_copy")
		}
		return require("this write", "area_writes")
	}
	if index, _ := write.IDParameter(statement); index != 0 {
		return require("ID", "request_ids")
	}
	object, rest := cql.Word(rest)
	switch strings.ToUpper(verb + " " + object) {
	case "SHOW COMMIT":
		return require("SHOW COMMIT", "request_ids")
	case "ALTER REPLICATION":
		return require("ALTER REPLICATION GROUP", "quorum_failover")
	case "APPLY GROUP":
		if err := require("APPLY GROUP", "replication_apply_group"); err != nil {
			return err
		}
		var first string
		for _, push := range parameters {
			_, epoch := chunkclient.PushHeader(push)
			if first == "" {
				first = epoch
			} else if epoch != "" && epoch != first {
				return require("APPLY GROUP over several tables", "replication_apply_tables")
			}
		}
	case "APPLY ":
		if len(parameters) == 0 {
			return nil
		}
		switch kind, _ := chunkclient.PushHeader(parameters[0]); kind {
		case "schema", "collect", "compact":
			return require("APPLY of a "+kind+" push", "replication_apply_maintenance")
		}
	}
	return nil
}
