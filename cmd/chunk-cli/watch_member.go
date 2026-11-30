package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

var errWatchRebalance = errors.New("WATCH: slot member rebalanced")

type memberWatchStream struct {
	*chunkclient.Client
	generation string
}

func (s memberWatchStream) AckWatch(revision uint64) error {
	return s.AckMemberWatch(revision, s.generation)
}

func startWatch(ctx context.Context, watch watchOptions, stream *chunkclient.Client, stdout io.Writer, rejoining bool) (watchPosition, watchStream, error) {
	if watch.member != "" {
		return startMemberWatch(ctx, watch, stream, stdout, rejoining)
	}
	var start string
	err := connectionCall(ctx, stream, func() error {
		var err error
		start, err = stream.BeginWatch(watch.statement)
		return err
	})
	if err != nil {
		return watchPosition{}, nil, &watchConnectionError{err}
	}
	words := strings.Fields(start)
	if len(words) != 3 || words[0] != "OK" {
		return watchPosition{}, nil, fmt.Errorf("WATCH: invalid start position %q", start)
	}
	position, err := parseWatchPosition(words[1] + ":" + words[2])
	if err != nil {
		return watchPosition{}, nil, err
	}
	if watch.json {
		err = writeJSON(stdout, orderedMap{{"type", "start"}, {"position", position}})
	} else {
		err = writeWatchLine(stdout, fmt.Sprintf("start %s:%d\n", position.Epoch, position.Revision))
	}
	return position, stream, err
}

func startMemberWatch(ctx context.Context, watch watchOptions, stream *chunkclient.Client, stdout io.Writer, rejoining bool) (watchPosition, watchStream, error) {
	if info := stream.Info(); info == nil || !info.Supports("slot_members") {
		return watchPosition{}, nil, errors.New("WATCH: server does not support slot_members")
	}
	var assignment chunkclient.MemberAssignment
	err := connectionCall(ctx, stream, func() error {
		var err error
		assignment, err = stream.BeginMemberWatch(watch.statement, rejoining)
		return err
	})
	if err != nil {
		return watchPosition{}, nil, &watchConnectionError{err}
	}
	position := watchPosition{Epoch: assignment.Epoch, Revision: assignment.Revision}
	if watch.json {
		err = writeJSON(stdout, orderedMap{{"type", "start"}, {"position", position},
			{"generation", assignment.Generation}, {"partitions", assignment.Partitions}})
	} else {
		err = writeWatchLine(stdout, fmt.Sprintf("start %s:%d generation %s partitions %v\n",
			position.Epoch, position.Revision, textLiteral([]byte(assignment.Generation)), assignment.Partitions))
	}
	return position, memberWatchStream{Client: stream, generation: assignment.Generation}, err
}

func printWatchRebalance(w io.Writer, push chunkclient.Value, json bool) error {
	if len(push.Items) < 3 || push.Items[0].Kind != chunkclient.KindBulk {
		return errors.New("WATCH: invalid rebalance push")
	}
	epoch, err := watchString(push.Items[1])
	if err != nil || !chunkclient.ValidEpoch(epoch) {
		return errors.New("WATCH: invalid rebalance epoch")
	}
	revision, err := push.Items[2].Uint64()
	if err != nil {
		return errors.New("WATCH: invalid rebalance revision")
	}
	position := watchPosition{Epoch: epoch, Revision: revision}
	if json {
		return writeJSON(w, orderedMap{{"type", "rebalance"}, {"position", position}})
	}
	return writeWatchLine(w, fmt.Sprintf("rebalance %s:%d\n", epoch, revision))
}

func writeWatchLine(w io.Writer, line string) error {
	n, err := io.WriteString(w, line)
	if err == nil && n != len(line) {
		return io.ErrShortWrite
	}
	return err
}
