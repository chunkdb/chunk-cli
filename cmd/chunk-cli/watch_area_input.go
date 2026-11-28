package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

type watchAreaCommand struct {
	clause string
	err    error
}

type watchAreaInput struct {
	commands <-chan watchAreaCommand
	stderr   io.Writer
	current  string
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
	tokens := replyTokens(line)
	if !tokenIs(tokens, 0, "WATCH") || !tokenIs(tokens, 1, "AREA") {
		return "", errors.New("watch --area-input takes WATCH AREA statements")
	}
	var clause strings.Builder
	var dims int
	for i, count := 1, 1; ; count++ {
		if count > 64 || !tokenIs(tokens, i, "AREA") {
			return "", errors.New("WATCH AREA expects 1 to 64 comma-separated AREA ranges")
		}
		start := i + 1
		i = start
		for i < len(tokens) && tokens[i] != "," {
			i++
		}
		area := parseAreaSelector(tokens[start:i])
		if area == nil || area.around || dims != 0 && dims != area.dims {
			return "", errors.New("WATCH AREA expects ordered rectangles or cuboids with matching axes")
		}
		dims = area.dims
		clause.WriteString(" AREA ")
		clause.WriteString(strings.Join(tokens[start:i], " "))
		if i == len(tokens) {
			return clause.String(), nil
		}
		clause.WriteByte(',')
		i++
	}
}

func printWatchAreaReply(w io.Writer, reply chunkclient.Value, json bool) (watchPosition, error) {
	epoch, revision, err := chunkclient.WatchPositionMap(reply)
	if err != nil {
		return watchPosition{}, err
	}
	position := watchPosition{Epoch: epoch, Revision: revision}
	if json {
		err = writeJSON(w, orderedMap{{"type", "area"}, {"position", position}})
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
