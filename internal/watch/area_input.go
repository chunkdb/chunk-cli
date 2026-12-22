package watch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
	"github.com/chunkdb/chunk-cli/v2/internal/cql"
	"github.com/chunkdb/chunk-cli/v2/internal/output"
	"github.com/chunkdb/chunk-cli/v2/internal/read"
)

type watchAreaCommand struct {
	clause string
	err    error
}

type watchAreaInput struct {
	commands <-chan watchAreaCommand
	current  string
	cut      Position
}

// A receipt can precede a resync for dropped changes in the previous areas.
// Only a printed event can establish coverage of that boundary.
func (a *watchAreaInput) coveredBy(p Position) bool {
	return a.cut.Epoch == "" || a.cut.Epoch == p.Epoch && a.cut.Revision <= p.Revision
}

func (a *watchAreaInput) withCurrentArea(statement, initial string) string {
	if a.current == "" {
		return statement
	}
	if initial == "" {
		return statement + a.current
	}
	return strings.Replace(statement, initial, a.current, 1)
}

func readWatchAreaCommands(ctx context.Context, in io.Reader) <-chan watchAreaCommand {
	commands := make(chan watchAreaCommand)
	go func() {
		defer close(commands)
		send := func(command watchAreaCommand) bool {
			select {
			case commands <- command:
				return true
			case <-ctx.Done():
				return false
			}
		}
		scanner := bufio.NewScanner(in)
		for ctx.Err() == nil && scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			clause, err := parseWatchAreaCommand(line)
			if !send(watchAreaCommand{clause: clause, err: err}) {
				return
			}
		}
		if err := scanner.Err(); err != nil {
			send(watchAreaCommand{err: fmt.Errorf("read WATCH AREA input: %w", err)})
		}
	}()
	return commands
}

// Accept only area replacement controls on stdin. The normal watch command
// owns every other control sent on this connection.
func parseWatchAreaCommand(line string) (string, error) {
	tokens := cql.ReplyTokens(line)
	if !cql.TokenIs(tokens, 0, "WATCH") || !cql.TokenIs(tokens, 1, "AREA") {
		return "", errors.New("watch --area-input takes WATCH AREA statements")
	}
	var clause strings.Builder
	var dims int
	for i, count := 1, 1; ; count++ {
		if count > 64 || !cql.TokenIs(tokens, i, "AREA") {
			return "", errors.New("WATCH AREA expects 1 to 64 comma-separated AREA ranges")
		}
		start := i + 1
		i = start
		for i < len(tokens) && tokens[i] != "," {
			i++
		}
		axes := read.AreaRangeDimensions(tokens[start:i])
		if axes == 0 || dims != 0 && dims != axes {
			return "", errors.New("WATCH AREA expects ordered rectangles or cuboids with matching axes")
		}
		dims = axes
		clause.WriteString(" AREA ")
		clause.WriteString(strings.Join(tokens[start:i], " "))
		if i == len(tokens) {
			return clause.String(), nil
		}
		clause.WriteByte(',')
		i++
	}
}

func printWatchAreaReply(w io.Writer, reply chunkclient.Value, json bool) (Position, error) {
	epoch, revision, err := chunkclient.WatchPositionMap(reply)
	if err != nil {
		return Position{}, err
	}
	position := Position{Epoch: epoch, Revision: revision}
	if json {
		err = output.WriteJSON(w, output.OrderedMap{{Key: "type", Value: "area"}, {Key: "position", Value: position}})
	} else {
		line := fmt.Sprintf("area %s:%d\n", epoch, revision)
		var n int
		n, err = io.WriteString(w, line)
		if err == nil && n != len(line) {
			err = io.ErrShortWrite
		}
	}
	return position, err
}
