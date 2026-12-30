package watch

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
)

// slotClaim is the saved position a manual slot watch started from. A push,
// not a claim, establishes the delivered position.
type slotClaim struct {
	start Position
	acks  []uint64 // one per slot partition, nil when not listed
}

// Check the selected endpoint while the watch holds its claim and before
// publishing the start or acknowledging any buffered pushes.
func (setup *watchSetup) verifyStart(ctx context.Context, watch Options, info *chunkclient.ServerInfo, start Position) error {
	manual := watch.slot != "" && watch.member == ""
	claim, prior := slotClaim{start: start}, slotClaim{}
	var delivered uint64
	checkPartitions := false
	if manual {
		sameEpoch := watch.delivered.Epoch == start.Epoch
		// AFTER from another epoch makes the server send a resync, so only
		// this claim matters then.
		if sameEpoch || watch.delivered.Epoch == "" {
			prior = setup.claim
		}
		if sameEpoch {
			delivered = watch.delivered.Revision
			if prior.start.Epoch != start.Epoch {
				prior = slotClaim{}
			}
		}
		if watch.moves && watch.delivered.Epoch != "" && !sameEpoch && setup.attached {
			// Without AFTER the server sends no resync for the other table.
			return fmt.Errorf("WATCH: slot %s belongs to another table now, epoch %s instead of %s, rebuild consumer state", watch.slot, start.Epoch, watch.delivered.Epoch)
		}
		if prior.start.Epoch != "" && prior.start.Epoch != start.Epoch {
			return fmt.Errorf("WATCH: slot %s moved from epoch %s to %s before the first event, rebuild consumer state", watch.slot, prior.start.Epoch, start.Epoch)
		}
		resuming := sameEpoch || prior.start.Epoch != ""
		if floor := max(prior.start.Revision, delivered); resuming && start.Revision > floor {
			return fmt.Errorf("WATCH: slot %s starts at %s:%d ahead of %d, rebuild consumer state", watch.slot, start.Epoch, start.Revision, floor)
		}
		// The start is only the lowest held ACK. A first claim that cannot
		// reconnect has nothing to compare the others with.
		checkPartitions = (resuming || !watch.noReconnect) &&
			(len(watch.partitions) != 0 || info.Supports("slot_partitions"))
	}
	if len(watch.columns) != 0 || checkPartitions {
		client, err := setup.dial()
		if err != nil {
			return &watchConnectionError{err}
		}
		defer client.Close()
		err = connect.Call(ctx, client, func() error {
			if len(watch.columns) != 0 {
				schema, err := client.Describe(watch.table)
				if err != nil {
					return err
				}
				if err := setup.checkProjection(watch, start, schema); err != nil {
					return err
				}
			}
			if checkPartitions {
				reply, err := client.Do("SHOW SLOTS ON " + watch.table + " PREFIX '" + watch.slot + "'")
				if err != nil {
					return err
				}
				claim.acks, err = watch.partitionAcks(reply, start.Epoch)
				return err
			}
			return nil
		})
		if err != nil {
			if connect.TransportFailure(err) {
				return &watchConnectionError{err}
			}
			return err
		}
	}
	if !manual {
		return nil
	}
	if checkPartitions && (prior.start.Epoch != "" || watch.delivered.Epoch == start.Epoch) {
		if err := watch.checkPartitionAcks(claim.acks, prior, delivered); err != nil {
			return err
		}
	}
	// Later claims are compared with the first one in the epoch.
	if prior.start.Epoch == "" {
		setup.claim = claim
	}
	return nil
}

func (setup *watchSetup) checkProjection(watch Options, start Position, current *chunkclient.Schema) error {
	// An ordinary start can echo an old AFTER before a resync.
	echoedAfter := watch.slot == "" && start == *watch.delivered
	if current.Epoch == "" || current.Epoch != setup.projection.epoch || current.Version != setup.projection.version ||
		start.Epoch != current.Epoch && !echoedAfter {
		return errors.New("WATCH: table epoch or schema changed while resolving COLUMNS, restart the watch")
	}
	return nil
}

// partitionAcks returns the saved ACK of every partition of the watched slot.
func (watch Options) partitionAcks(reply chunkclient.Value, epoch string) ([]uint64, error) {
	if err := chunkclient.ValidateSlots(reply); err != nil {
		return nil, err
	}
	for _, slot := range reply.Items {
		name, _ := slot.Lookup("name")
		table, _ := slot.Lookup("table")
		if string(name.Bulk) != watch.slot || string(table.Bulk) != watch.table {
			continue
		}
		slotEpoch, _ := slot.Lookup("epoch")
		partitions, ok := slot.Lookup("partitions")
		if !ok || string(slotEpoch.Bulk) != epoch {
			break
		}
		for _, id := range watch.partitions {
			if int(id) >= len(partitions.Items) {
				return nil, fmt.Errorf("WATCH: missing slot partition %d, rebuild consumer state", id)
			}
		}
		acks := make([]uint64, len(partitions.Items))
		for i, partition := range partitions.Items {
			acked, _ := partition.Lookup("acked")
			acks[i], _ = acked.Uint64()
		}
		return acks, nil
	}
	return nil, fmt.Errorf("WATCH: cannot verify partition positions for slot %s, rebuild consumer state", watch.slot)
}

// checkPartitionAcks compares each held partition with the greater of its ACK
// at the first claim and the delivered revision.
func (watch Options) checkPartitionAcks(acks []uint64, prior slotClaim, delivered uint64) error {
	if prior.acks != nil && len(acks) != len(prior.acks) {
		return fmt.Errorf("WATCH: slot %s changed from %d to %d partitions, rebuild consumer state", watch.slot, len(prior.acks), len(acks))
	}
	for i, revision := range acks {
		if len(watch.partitions) != 0 && !slices.Contains(watch.partitions, uint8(i)) {
			continue
		}
		floor := max(prior.start.Revision, delivered)
		if prior.acks != nil {
			floor = max(prior.acks[i], delivered)
		}
		if revision > floor {
			return fmt.Errorf("WATCH: slot %s partition %d ACK %d is ahead of %d, rebuild consumer state", watch.slot, i, revision, floor)
		}
	}
	return nil
}
