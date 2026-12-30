package chunkclient

import (
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// ErrSelfKilled records that a successful KILL CONNECTION ended this session.
var ErrSelfKilled = errors.New("KILL CONNECTION closed this session before any following requests ran")

// ServerError preserves known typed metadata and unknown diagnostic keys.
type ServerError struct {
	Code    string
	Message string
	Keys    map[string]string
}

// NewSchemaMismatch reports a locally detected mismatch with the current schema.
func NewSchemaMismatch(table string, current, actual uint64) *ServerError {
	return &ServerError{
		Code:    "SCHEMA_MISMATCH",
		Message: "schema version mismatch. Use DESCRIBE to refresh the schema",
		Keys: map[string]string{
			"current": strconv.FormatUint(current, 10),
			"actual":  strconv.FormatUint(actual, 10),
			"reason":  "schema_mismatch",
			"table":   table,
		},
	}
}

func decodeErrorKey(value string) string {
	if decoded, err := url.PathUnescape(value); err == nil {
		return decoded
	}
	return value
}

func (e *ServerError) Error() string {
	parts := []string{e.Code}
	keys := make([]string, 0, len(e.Keys))
	for key := range e.Keys {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		parts = append(parts, key+"="+strings.ReplaceAll(url.PathEscape(e.Keys[key]), "=", "%3D"))
	}
	if e.Message != "" {
		parts = append(parts, e.Message)
	}
	return strings.Join(parts, " ")
}

// RetryClass depends on CODE alone. It never initiates an automatic retry.
func (e *ServerError) RetryClass() string {
	switch e.Code {
	case "VERSION_MISMATCH", "CONDITION_FAILED", "SCHEMA_MISMATCH":
		return "reread"
	case "CONFLICT":
		return "rerun"
	case "BUSY", "DISK_FULL", "RATE_LIMITED":
		return "backoff"
	case "OUTCOME_UNKNOWN":
		return "unknown_outcome"
	default:
		return "fatal"
	}
}

func (e *ServerError) ExitCode() int {
	switch e.RetryClass() {
	case "reread":
		return 2
	case "rerun":
		return 3
	case "backoff":
		return 4
	case "unknown_outcome":
		return 5
	default:
		return 1
	}
}

// AdmissionRefused reports a user limit that prevented statement execution.
func (e *ServerError) AdmissionRefused() bool {
	return e.Code == "RATE_LIMITED" && e.Keys["reason"] == "statements_per_sec" ||
		e.Code == "BUSY" && e.Keys["reason"] == "user_admission_memory"
}

// commitEnded reports refusals that only a COMMIT that already took the
// transaction can answer. They end it without writing.
func (e *ServerError) commitEnded() bool {
	switch e.Keys["reason"] {
	case "id_reused", "id_transcript", "id_result_too_large":
		return e.Code == "INVALID_ARGUMENT"
	case "feature_disabled":
		return e.Code == "INVALID_ARGUMENT" && e.Keys["feature"] == "commit_groups"
	case "transaction_recovery":
		return e.Code == "INTERNAL"
	}
	return false
}

// ClosesConnection reports terminal server errors from the wire contract.
// The same error code can also occur on a usable connection.
func (e *ServerError) ClosesConnection() bool {
	switch e.Keys["reason"] {
	case "auth_failure_limit":
		return true // The code is that of the underlying login refusal.
	case "hello_required", "auth_without_hello", "hello_parameter_limit", "hello_timeout", "request_line_limit",
		"aggregate_input_limit", "parameter_frame_limit", "parameter_framing", "parameter_timeout", "watch_protocol":
		return e.Code == "PROTOCOL"
	case "handshake_limit", "request_line_budget", "input_budget", "closing_reply_budget":
		return e.Code == "BUSY"
	case "auth_ban":
		return e.Code == "RATE_LIMITED"
	case "user_dropped":
		return e.Code == "AUTH_REQUIRED"
	case "statement_parameter_limit", "backup_stream_pipeline":
		return e.Code == "INVALID_ARGUMENT"
	case "connection_killed":
		return e.Code == "CANCELLED"
	case "watch_access_lost":
		return e.Code == "NO_TABLE" || e.Code == "PERMISSION_DENIED"
	case "watch_table_dropped":
		return e.Code == "NO_TABLE"
	case "watch_feed_failed":
		return e.Code == "INTERNAL"
	case "slot_watch_failed":
		switch e.Code {
		case "INTERNAL", "NO_TABLE", "OUT_OF_RANGE", "OUTCOME_UNKNOWN", "SLOT_LOST":
			return true
		}
	case "ack_timeout":
		return e.Code == "TIMEOUT"
	case "slot_takeover":
		return e.Code == "KILLED"
	}
	return false
}

// ReasonNoGroupUsers is the reason of AUTH_FAILED from a server that still looks
// for its group or joins it. It has not checked the password.
const ReasonNoGroupUsers = "no_group_users"

// LoginReason returns the underlying login error when the connection reached
// its authentication failure limit.
func (e *ServerError) LoginReason() string {
	reason := e.Keys["reason"]
	if reason == "auth_failure_limit" && e.Keys["login_reason"] != "" {
		return e.Keys["login_reason"]
	}
	return reason
}

// UintKey reports a known numeric key only when it is a valid unsigned u64.
func (e *ServerError) UintKey(key string) (uint64, bool) {
	number, err := strconv.ParseUint(e.Keys[key], 10, 64)
	return number, err == nil
}

// OutcomeUnknownError is a connection lost after a request was written and
// before its reply: the request may have applied. Its retry class and exit
// status are those of OUTCOME_UNKNOWN. A transaction's statements before
// COMMIT never get it, since the server rolls them back when the
// connection closes.
type OutcomeUnknownError struct {
	Err error
}

func (e *OutcomeUnknownError) Error() string {
	return e.Err.Error() + "; the outcome is unknown: the statement was sent and may have applied"
}

func (e *OutcomeUnknownError) Unwrap() error { return e.Err }

func (e *OutcomeUnknownError) RetryClass() string { return "unknown_outcome" }

func (e *OutcomeUnknownError) ExitCode() int { return 5 }
