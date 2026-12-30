package watch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/connect"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
)

var errWatchRebalance = errors.New("WATCH: slot member rebalanced")

type memberWatchStream struct {
	*chunkclient.Client
	generation string
}

func (s memberWatchStream) AckWatch(revision uint64) error {
	return s.AckMemberWatch(revision, s.generation)
}

func (setup *watchSetup) startWatch(ctx context.Context, watch Options, stream *chunkclient.Client, stdout io.Writer, rejoining bool) (Position, watchStream, error) {
	if watch.member != "" {
		return setup.startMemberWatch(ctx, watch, stream, stdout, rejoining)
	}
	var start string
	err := connect.Call(ctx, stream, func() error {
		var err error
		start, err = stream.BeginWatch(watch.statement)
		return err
	})
	if err != nil {
		return Position{}, nil, &watchConnectionError{err}
	}
	words := strings.Fields(start)
	if len(words) != 3 || words[0] != "OK" {
		return Position{}, nil, fmt.Errorf("WATCH: invalid start position %q", start)
	}
	position, err := ParsePosition(words[1] + ":" + words[2])
	if err != nil {
		return Position{}, nil, err
	}
	if err := setup.verifyStart(ctx, watch, stream.Info(), position); err != nil {
		return Position{}, nil, err
	}
	if watch.json {
		err = output.WriteJSON(stdout, output.OrderedMap{{Key: "type", Value: "start"}, {Key: "position", Value: position}})
	} else {
		err = writeWatchLine(stdout, fmt.Sprintf("start %s:%d\n", position.Epoch, position.Revision))
	}
	return position, stream, err
}

func (setup *watchSetup) startMemberWatch(ctx context.Context, watch Options, stream *chunkclient.Client, stdout io.Writer, rejoining bool) (Position, watchStream, error) {
	if info := stream.Info(); info == nil || !info.Supports("slot_members") {
		return Position{}, nil, errors.New("WATCH: server does not support slot_members")
	}
	var assignment chunkclient.MemberAssignment
	err := connect.Call(ctx, stream, func() error {
		var err error
		assignment, err = stream.BeginMemberWatch(watch.statement, rejoining)
		return err
	})
	if err != nil {
		return Position{}, nil, &watchConnectionError{err}
	}
	position := Position{Epoch: assignment.Epoch, Revision: assignment.Revision}
	if err := setup.verifyStart(ctx, watch, stream.Info(), position); err != nil {
		return Position{}, nil, err
	}
	if watch.json {
		err = output.WriteJSON(stdout, output.OrderedMap{{Key: "type", Value: "start"}, {Key: "position", Value: position},
			{Key: "generation", Value: assignment.Generation}, {Key: "partitions", Value: assignment.Partitions}})
	} else {
		err = writeWatchLine(stdout, fmt.Sprintf("start %s:%d generation %s partitions %v\n",
			position.Epoch, position.Revision, output.TextLiteral([]byte(assignment.Generation)), assignment.Partitions))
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
	position := Position{Epoch: epoch, Revision: revision}
	if json {
		return output.WriteJSON(w, output.OrderedMap{{Key: "type", Value: "rebalance"}, {Key: "position", Value: position}})
	}
	return writeWatchLine(w, fmt.Sprintf("rebalance %s:%d\n", epoch, revision))
}

// printResumed says that a slot watch goes on at another leader, or again at
// the same one. Changes after position can come again.
func printResumed(w io.Writer, position Position, info *chunkclient.ServerInfo, json bool) error {
	member := ""
	if info != nil && info.Replication != nil && info.Replication.Group != nil {
		member = info.Replication.Group.MemberID
	}
	if json {
		return output.WriteJSON(w, output.OrderedMap{{Key: "type", Value: "resumed"}, {Key: "position", Value: position}, {Key: "member_id", Value: member}})
	}
	return writeWatchLine(w, fmt.Sprintf("resumed %s:%d at member %s, later changes can come again\n", position.Epoch, position.Revision, member))
}

func writeWatchLine(w io.Writer, line string) error {
	n, err := io.WriteString(w, line)
	if err == nil && n != len(line) {
		return io.ErrShortWrite
	}
	return err
}
