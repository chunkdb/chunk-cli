package chunkclient

import (
	"bufio"
	"bytes"
	"fmt"
)

// ValidateCommit checks a COMMIT reply: null when nothing was written, the
// revision of the one written table, or a map of the directory transaction and
// the revision of each written table.
func ValidateCommit(reply Value) error {
	if reply.Kind != KindMap {
		return ValidateRevision("COMMIT", reply, true)
	}
	return validateCommitResult("COMMIT", reply)
}

// ValidateShowCommit checks the result SHOW COMMIT keeps for a request ID.
func ValidateShowCommit(reply Value) error {
	const statement = "SHOW COMMIT"
	if reply.Kind == KindNull {
		return nil
	}
	if err := validateCommitResult(statement, reply); err != nil {
		return err
	}
	return validateReplyFields(statement, reply, replyField{"durability", KindBulk, false})
}

func validateCommitResult(statement string, reply Value) error {
	if err := validateReplyFields(statement, reply,
		replyField{"txn", replyUint, false}, replyField{"versions", KindMap, false}); err != nil {
		return err
	}
	txn, _ := reply.Lookup("txn")
	if n, _ := txn.Uint64(); n == 0 {
		return fmt.Errorf("%s: invalid txn", statement)
	}
	versions, _ := reply.Lookup("versions")
	for _, entry := range versions.Map {
		if entry.Key.Kind != KindBulk || len(entry.Key.Bulk) == 0 ||
			entry.Value.Kind != KindNull && !matchesReplyKind(entry.Value, replyUint) {
			return fmt.Errorf("%s: invalid versions entry", statement)
		}
	}
	return nil
}

// ValidateAreaWrite checks the counts and versions of an area write or SET
// CHUNKS. The versions are null for a change staged in a transaction.
func ValidateAreaWrite(statement string, reply Value, staged, returning bool) error {
	if err := validateReplyFields(statement, reply, replyField{"chunks", replyUint, false},
		replyField{"blocks", replyUint, false}, replyField{"versions", KindArray, staged}); err != nil {
		return err
	}
	if returning {
		if err := validateReplyFields(statement, reply, replyField{"rows", KindArray, false}); err != nil {
			return err
		}
	}
	versions, _ := reply.Lookup("versions")
	if staged {
		if versions.Kind != KindNull {
			return fmt.Errorf("%s: expected null versions in a transaction", statement)
		}
		return nil
	}
	chunks, _ := reply.Lookup("chunks")
	if count, _ := chunks.Uint64(); count != uint64(len(versions.Items)) {
		return fmt.Errorf("%s: chunk count and versions disagree", statement)
	}
	var revision uint64
	for i, entry := range versions.Items {
		dims := len(entry.Items) - 1
		if entry.Kind != KindArray || dims != 2 && dims != 3 || dims != len(versions.Items[0].Items)-1 {
			return fmt.Errorf("%s: invalid versions entry", statement)
		}
		for _, coordinate := range entry.Items[:dims] {
			if _, err := coordinate.Int64(); err != nil {
				return fmt.Errorf("%s: invalid chunk coordinate: %w", statement, err)
			}
		}
		version, err := entry.Items[dims].Uint64()
		if err != nil || i > 0 && version != revision {
			return fmt.Errorf("%s: invalid chunk version", statement)
		}
		revision = version
	}
	return nil
}

// PushHeader returns the kind of a captured RESP3 push and, for kinds that
// carry it as their second element, the table epoch. It returns empty strings
// for bytes that are not a push; the server reports those.
func PushHeader(data []byte) (kind, epoch string) {
	reader := bufio.NewReader(bytes.NewReader(data))
	if line, err := readLine(reader); err != nil || line == "" || line[0] != '>' {
		return "", ""
	}
	first, err := readValue(reader, 1)
	if err != nil || first.Kind != KindBulk {
		return "", ""
	}
	if string(first.Bulk) != "schema" {
		if second, err := readValue(reader, 1); err == nil && second.Kind == KindBulk {
			epoch = string(second.Bulk)
		}
	}
	return string(first.Bulk), epoch
}
