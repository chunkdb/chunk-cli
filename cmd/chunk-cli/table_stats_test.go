package main

import "testing"

func TestWalArchiveTableStatsWire(t *testing.T) {
	stats := func(state, size string) string {
		return watchWireMap("epoch", watchWireBulk(watchEpoch), "revision", ":89\r\n", "dims", ":3\r\n",
			"chunks", ":1\r\n", "present_blocks", ":4\r\n", "tombstones", ":0\r\n", "retained_deletion_floor", ":0\r\n",
			"loaded_chunks", ":1\r\n", "cache_bytes", ":40\r\n", "history_bytes", ":3\r\n", "open_transactions", ":1\r\n", "files", ":7\r\n",
			"disk_bytes", ":180\r\n", "image_bytes", ":50\r\n", "wal_bytes", ":40\r\n", "archive_bytes", ":30\r\n",
			"index_bytes", ":20\r\n", "slots", ":0\r\n", "watches", ":0\r\n", "feed_bytes", ":2\r\n",
			"wal_archive_bytes", size, "wal_archive_state", state)
	}
	const statement = "SHOW TABLE STATS world"
	checkAdminReply(t, statement, stats(watchWireBulk("available"), "(18446744073709551615\r\n"),
		"wal_archive_bytes = 18446744073709551615\nwal_archive_state = available", `"wal_archive_bytes":"18446744073709551615","wal_archive_state":"available"`)
	checkAdminReply(t, statement, stats(watchWireBulk("available"), ":0\r\n"),
		"wal_archive_bytes = 0\nwal_archive_state = available", `"wal_archive_bytes":0,"wal_archive_state":"available"`)
	for _, state := range []string{"disabled", "unavailable"} {
		checkAdminReply(t, statement, stats(watchWireBulk(state), "_\r\n"),
			"wal_archive_bytes = NULL\nwal_archive_state = "+state, `"wal_archive_bytes":null,"wal_archive_state":"`+state+`"`)
	}
	checkBadAdminReply(t, statement, stats(watchWireBulk("available"), "_\r\n"), "wal_archive_bytes does not match wal_archive_state")
	checkBadAdminReply(t, statement, stats(watchWireBulk("unavailable"), ":0\r\n"), "wal_archive_bytes does not match wal_archive_state")
	checkBadAdminReply(t, statement, stats(watchWireBulk("available"), ":-1\r\n"), "invalid or missing wal_archive_bytes")
	checkBadAdminReply(t, statement, stats("#t\r\n", ":0\r\n"), "invalid or missing wal_archive_state")
}
