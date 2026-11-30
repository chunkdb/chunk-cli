package chunkclient

import "fmt"

func validateTableWalArchiveStats(reply Value) error {
	state, hasState := reply.Lookup("wal_archive_state")
	size, hasSize := reply.Lookup("wal_archive_bytes")
	if !hasState && !hasSize {
		return nil
	}
	if err := validateReplyFields("SHOW TABLE STATS", reply,
		replyField{"wal_archive_state", KindBulk, false}, replyField{"wal_archive_bytes", replyUint, true},
	); err != nil {
		return err
	}
	switch string(state.Bulk) {
	case "available":
		if size.Kind != KindNull {
			return nil
		}
	case "disabled", "unavailable":
		if size.Kind == KindNull {
			return nil
		}
	default:
		return fmt.Errorf("SHOW TABLE STATS: invalid wal_archive_state")
	}
	return fmt.Errorf("SHOW TABLE STATS: wal_archive_bytes does not match wal_archive_state")
}
