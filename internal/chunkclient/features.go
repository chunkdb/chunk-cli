package chunkclient

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
)

// MaxFeedChannels is the maximum number of names in a CHANNEL clause.
const MaxFeedChannels = 64

var feedChannel = regexp.MustCompile(`^[a-z_][a-z0-9_.]{0,62}$`)

// ValidFeedChannel reports whether name is a valid PUBLISH or CHANNEL name.
func ValidFeedChannel(name []byte) bool {
	return feedChannel.Match(name)
}

// ValidateStatus checks known fields without rejecting extension keys/bits.
func ValidateStatus(reply Value) error {
	if reply.Kind != KindMap {
		return errors.New("SHOW STATUS: expected map")
	}
	directory, found := reply.Lookup("directory")
	if !found {
		return errors.New("SHOW STATUS: missing directory")
	}
	if err := validateFeatureFlags(directory); err != nil {
		return err
	}
	tables, found := reply.Lookup("tables")
	if !found || tables.Kind != KindArray {
		return errors.New("SHOW STATUS: invalid tables")
	}
	for _, table := range tables.Items {
		name, found := table.Lookup("name")
		if !found || name.Kind != KindBulk {
			return errors.New("SHOW STATUS: invalid table name")
		}
		if err := validateFeatureFlags(table); err != nil {
			return err
		}
		if state, found := table.Lookup("state"); found && state.Kind != KindBulk {
			return errors.New("SHOW STATUS: invalid table state")
		}
		if reason, found := table.Lookup("reason"); found && reason.Kind != KindBulk && reason.Kind != KindNull {
			return errors.New("SHOW STATUS: invalid table reason")
		}
		if role, found := table.Lookup("role"); found && role.Kind != KindBulk {
			return errors.New("SHOW STATUS: invalid table role")
		}
		if epoch, found := table.Lookup("epoch"); found && !matchesReplyKind(epoch, replyEpoch) {
			return errors.New("SHOW STATUS: invalid table epoch")
		}
	}
	pending, found := reply.Lookup("activation_pending")
	if !found || pending.Kind != KindBool {
		return errors.New("SHOW STATUS: invalid activation_pending")
	}
	// Servers before 2.0 omit the server fields; when present they are typed.
	if version, found := reply.Lookup("version"); found && version.Kind != KindBulk {
		return errors.New("SHOW STATUS: invalid version")
	}
	if uptime, found := reply.Lookup("uptime_ms"); found {
		if _, err := uptime.Uint64(); err != nil {
			return errors.New("SHOW STATUS: invalid uptime_ms")
		}
	}
	if readOnly, found := reply.Lookup("read_only"); found && readOnly.Kind != KindBool {
		return errors.New("SHOW STATUS: invalid read_only")
	}
	if fenced, found := reply.Lookup("fenced"); found {
		if fenced.Kind != KindArray {
			return errors.New("SHOW STATUS: invalid fenced")
		}
		for _, table := range fenced.Items {
			name, nameFound := table.Lookup("name")
			reason, reasonFound := table.Lookup("reason")
			if table.Kind != KindMap || !nameFound || name.Kind != KindBulk || !reasonFound || reason.Kind != KindBulk {
				return errors.New("SHOW STATUS: invalid fenced table")
			}
		}
	}
	if position, found := reply.Lookup("applied_catalog"); found {
		if err := ValidateFeedPosition("SHOW STATUS applied_catalog", position, true); err != nil {
			return err
		}
	}
	if archive, found := reply.Lookup("archive"); found {
		return validateArchiveStatus(archive)
	}
	return nil
}

func validateArchiveStatus(archive Value) error {
	const statement = "SHOW STATUS archive"
	if err := validateReplyFields(statement, archive,
		replyField{"mode", KindBulk, false}, replyField{"last_seal_ms", replyUint, false},
		replyField{"last_txn", replyUint, false},
		replyField{"error", KindBulk, true}, replyField{"staged_bytes", replyUint, false},
		replyField{"tables", KindArray, false},
	); err != nil {
		return err
	}
	mode, _ := archive.Lookup("mode")
	if string(mode.Bulk) != "dir" && string(mode.Bulk) != "command" {
		return fmt.Errorf("%s: invalid mode", statement)
	}
	tables, _ := archive.Lookup("tables")
	for _, table := range tables.Items {
		if err := validateReplyFields(statement, table,
			replyField{"name", KindBulk, false}, replyField{"revision", replyUint, false},
		); err != nil {
			return err
		}
		if bound, found := table.Lookup("time_bound_ms"); found && !matchesReplyKind(bound, replyUint) {
			return fmt.Errorf("%s: invalid time_bound_ms", statement)
		}
	}
	return nil
}

// ValidateTableStats checks the counts of SHOW TABLE STATS without rejecting
// extension keys.
func ValidateTableStats(reply Value) error {
	if reply.Kind != KindMap {
		return errors.New("SHOW TABLE STATS: expected map")
	}
	epoch, found := reply.Lookup("epoch")
	if !found || epoch.Kind != KindBulk || !ValidEpoch(string(epoch.Bulk)) {
		return errors.New("SHOW TABLE STATS: invalid epoch")
	}
	revision, found := reply.Lookup("revision")
	if !found {
		return errors.New("SHOW TABLE STATS: missing revision")
	}
	if revision.Kind != KindNull {
		if _, err := revision.Uint64(); err != nil {
			return errors.New("SHOW TABLE STATS: invalid revision")
		}
	}
	dims, found := reply.Lookup("dims")
	if n, err := dims.Uint64(); !found || err != nil || n != 2 && n != 3 {
		return errors.New("SHOW TABLE STATS: invalid dims")
	}
	for _, key := range []string{"chunks", "tombstones", "retained_deletion_floor", "loaded_chunks", "files", "disk_bytes", "slots", "watches"} {
		value, found := reply.Lookup(key)
		if !found {
			return fmt.Errorf("SHOW TABLE STATS: missing %s", key)
		}
		if _, err := value.Uint64(); err != nil {
			return fmt.Errorf("SHOW TABLE STATS: invalid %s", key)
		}
	}
	for _, key := range []string{"present_blocks", "cache_bytes", "history_bytes", "open_transactions", "image_bytes", "wal_bytes", "archive_bytes", "index_bytes", "feed_bytes"} {
		if value, found := reply.Lookup(key); found {
			if _, err := value.Uint64(); err != nil {
				return fmt.Errorf("SHOW TABLE STATS: invalid %s", key)
			}
		}
	}
	return validateTableWalArchiveStats(reply)
}

func validateFeatureFlags(flags Value) error {
	if flags.Kind != KindMap {
		return errors.New("SHOW STATUS: invalid feature map")
	}
	for _, key := range []string{"compat", "ro_compat", "incompat"} {
		value, found := flags.Lookup(key)
		if !found {
			return fmt.Errorf("SHOW STATUS: missing %s", key)
		}
		if _, err := value.Uint64(); err != nil {
			return fmt.Errorf("SHOW STATUS: invalid %s", key)
		}
	}
	enabled, found := flags.Lookup("enabled")
	if !found || enabled.Kind != KindArray {
		return errors.New("SHOW STATUS: invalid enabled")
	}
	for _, name := range enabled.Items {
		if name.Kind != KindBulk {
			return errors.New("SHOW STATUS: invalid feature name")
		}
	}
	return nil
}

// ValidateSlots validates the persisted filters, including nullable renamed-away
// column names, and the nullable owner. Older replies without filters or owner
// remain readable.
func ValidateSlots(reply Value) error {
	if reply.Kind != KindArray {
		return errors.New("SHOW SLOTS: expected array")
	}
	for _, slot := range reply.Items {
		if slot.Kind != KindMap {
			return errors.New("SHOW SLOTS: invalid slot")
		}
		for _, key := range []string{"acked", "retained_bytes"} {
			value, found := slot.Lookup(key)
			if !found {
				return fmt.Errorf("SHOW SLOTS: missing %s", key)
			}
			if _, err := value.Uint64(); err != nil {
				return err
			}
		}
		for _, key := range []string{"table", "name", "epoch"} {
			value, found := slot.Lookup(key)
			if !found || value.Kind != KindBulk || key == "epoch" && !ValidEpoch(string(value.Bulk)) {
				return fmt.Errorf("SHOW SLOTS: invalid %s", key)
			}
		}
		// revision, lag_revisions and attached came with 2.0.
		for _, key := range []string{"revision", "lag_revisions"} {
			if value, found := slot.Lookup(key); found {
				if _, err := value.Uint64(); err != nil {
					return fmt.Errorf("SHOW SLOTS: invalid %s", key)
				}
			}
		}
		if attached, found := slot.Lookup("attached"); found && attached.Kind != KindBool {
			return errors.New("SHOW SLOTS: invalid attached")
		}
		if peer, found := slot.Lookup("peer"); found && peer.Kind != KindNull && peer.Kind != KindBulk {
			return errors.New("SHOW SLOTS: invalid peer")
		}
		if lastACK, found := slot.Lookup("last_ack_ms"); found && lastACK.Kind != KindNull {
			if _, err := lastACK.Uint64(); err != nil {
				return errors.New("SHOW SLOTS: invalid last_ack_ms")
			}
		}
		lost, found := slot.Lookup("lost")
		if !found || lost.Kind != KindBool {
			return errors.New("SHOW SLOTS: invalid lost")
		}
		if reason, found := slot.Lookup("lost_reason"); found && reason.Kind != KindNull && reason.Kind != KindBulk {
			return errors.New("SHOW SLOTS: invalid lost_reason")
		}
		if owner, found := slot.Lookup("owner"); found && owner.Kind != KindNull && owner.Kind != KindBulk {
			return errors.New("SHOW SLOTS: invalid owner")
		}
		if partitions, found := slot.Lookup("partitions"); found {
			if err := validateSlotPartitions(partitions); err != nil {
				return err
			}
		}
		filters, found := slot.Lookup("filters")
		if !found {
			continue
		}
		if err := validateSlotFilters("SHOW SLOTS", filters); err != nil {
			return err
		}
	}
	return nil
}

func validateSlotPartitions(partitions Value) error {
	const statement = "SHOW SLOTS partitions"
	if partitions.Kind != KindArray || len(partitions.Items) == 0 || len(partitions.Items) > 256 {
		return fmt.Errorf("%s: invalid partition list", statement)
	}
	for i, partition := range partitions.Items {
		if err := validateReplyFields(statement, partition,
			replyField{"partition", replyUint, false}, replyField{"acked", replyUint, false},
			replyField{"attached", KindBool, false}, replyField{"peer", KindBulk, true},
			replyField{"last_ack_ms", replyUint, true},
		); err != nil {
			return err
		}
		id, _ := partition.Lookup("partition")
		if n, _ := id.Uint64(); n != uint64(i) {
			return fmt.Errorf("%s: invalid partition number", statement)
		}
	}
	return nil
}

func validateSlotFilters(statement string, filters Value) error {
	if filters.Kind != KindMap {
		return fmt.Errorf("%s: invalid filters", statement)
	}
	for _, key := range []string{"no_before", "chunks"} {
		value, found := filters.Lookup(key)
		if !found || value.Kind != KindBool {
			return fmt.Errorf("%s: invalid %s", statement, key)
		}
	}
	area, found := filters.Lookup("area")
	if !found {
		return fmt.Errorf("%s: missing area", statement)
	}
	var single []int64
	if area.Kind != KindNull {
		single = slotAreaBounds(area)
		if single == nil {
			return fmt.Errorf("%s: invalid area bounds", statement)
		}
	}
	if areas, found := filters.Lookup("areas"); found {
		if err := validateSlotAreas(statement, single, areas); err != nil {
			return err
		}
	}
	if channels, found := filters.Lookup("channels"); found && channels.Kind != KindNull {
		if channels.Kind != KindArray || len(channels.Items) == 0 || len(channels.Items) > MaxFeedChannels {
			return fmt.Errorf("%s: invalid channels", statement)
		}
		var previous []byte
		for _, channel := range channels.Items {
			if channel.Kind != KindBulk || !ValidFeedChannel(channel.Bulk) || bytes.Compare(previous, channel.Bulk) >= 0 {
				return fmt.Errorf("%s: invalid or unordered channel names", statement)
			}
			previous = channel.Bulk
		}
	}
	columns, cFound := filters.Lookup("columns")
	ids, iFound := filters.Lookup("column_ids")
	if !cFound || !iFound {
		return fmt.Errorf("%s: missing columns/column_ids", statement)
	}
	if columns.Kind == KindNull && ids.Kind == KindNull {
		return nil
	}
	if columns.Kind != KindArray || ids.Kind != KindArray || len(columns.Items) != len(ids.Items) {
		return fmt.Errorf("%s: unaligned columns", statement)
	}
	for i, name := range columns.Items {
		if name.Kind != KindBulk && name.Kind != KindNull {
			return fmt.Errorf("%s: invalid column name", statement)
		}
		id, err := ids.Items[i].Uint64()
		if err != nil || id > math.MaxUint32 {
			return fmt.Errorf("%s: invalid column id", statement)
		}
	}
	return nil
}

func slotAreaBounds(value Value) []int64 {
	if value.Kind != KindArray || len(value.Items) != 4 && len(value.Items) != 6 {
		return nil
	}
	bounds := make([]int64, len(value.Items))
	for i, item := range value.Items {
		number, err := item.Int64()
		if err != nil {
			return nil
		}
		bounds[i] = number
	}
	dims := len(bounds) / 2
	for axis := range dims {
		if bounds[axis] > bounds[axis+dims] {
			return nil
		}
	}
	return bounds
}

func validateSlotAreas(statement string, single []int64, areas Value) error {
	if areas.Kind == KindNull && single == nil {
		return nil
	}
	if areas.Kind != KindArray || len(areas.Items) == 0 || len(areas.Items) > 64 ||
		(len(areas.Items) == 1) != (single != nil) {
		return fmt.Errorf("%s: invalid areas or inconsistent single area", statement)
	}
	var previous []int64
	for _, area := range areas.Items {
		bounds := slotAreaBounds(area)
		if bounds == nil || previous != nil && (len(previous) != len(bounds) || slices.Compare(previous, bounds) >= 0) ||
			single != nil && !slices.Equal(single, bounds) {
			return fmt.Errorf("%s: invalid or unordered area bounds", statement)
		}
		previous = bounds
	}
	return nil
}
