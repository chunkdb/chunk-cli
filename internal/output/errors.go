package output

import (
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/chunkdb/chunk-cli/v2/internal/chunkclient"
)

func PrintError(w io.Writer, err error, json bool) int {
	code := 1
	var server *chunkclient.ServerError
	var unknown *chunkclient.OutcomeUnknownError
	switch {
	case errors.As(err, &server):
		code = server.ExitCode()
	case errors.As(err, &unknown):
		code = unknown.ExitCode()
	}
	if !json {
		fmt.Fprintf(w, "error: %v\n", err)
		return code
	}
	name, class, message := "CLIENT_ERROR", "fatal", err.Error()
	if unknown != nil {
		class = unknown.RetryClass()
	}
	var reason any
	keys := OrderedMap{}
	if server != nil {
		name, class, message = server.Code, server.RetryClass(), server.Message
		if value, found := server.Keys["reason"]; found {
			reason = value
		}
		names := make([]string, 0, len(server.Keys))
		for key := range server.Keys {
			names = append(names, key)
		}
		sort.Strings(names)
		for _, key := range names {
			var value any = server.Keys[key]
			switch key {
			case "current", "expected", "actual", "revision", "floor", "connection_id", "retry_after_ms",
				"available", "used", "limit", "required", "max_disk_bytes":
				if number, valid := server.UintKey(key); valid {
					value = number
				}
			}
			keys = append(keys, Field{Key: key, Value: value})
		}
	}
	_ = WriteJSON(w, OrderedMap{{Key: "error", Value: OrderedMap{{Key: "code", Value: name}, {Key: "class", Value: class}, {Key: "reason", Value: reason}, {Key: "keys", Value: keys}, {Key: "message", Value: message}}}})
	return code
}
