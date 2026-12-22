package testwire

import (
	"fmt"
	"strings"
)

const ProjectedBlockLookup = "GET BLOCKS FROM world WHERE (n >= 1 AND n < 3) LIMIT 1 COLUMNS text, n"

const RectangularBlockPage = "GET BLOCKS -1 0 0 TO 1 0 0 FROM world COLUMNS n WHERE n = 1 ALLOW SCAN LIMIT 1"

func DescribeOptions(varMaxChunkBytes uint64, extra ...string) string {
	return Map(append([]string{
		"durability_mode", Bulk("relaxed"),
		"checkpoint_updates", ":256\r\n",
		"checkpoint_wal_bytes", ":1048576\r\n",
		"wal_group_commit_updates", ":8\r\n",
		"checkpoint_compression", Bulk("none"),
		"var_max_chunk_bytes", fmt.Sprintf(":%d\r\n", varMaxChunkBytes),
		"feed_buffer_bytes", ":67108864\r\n",
		"slot_max_bytes", ":1073741824\r\n",
	}, extra...)...)
}

func ModelDescribe() string {
	column := func(name, typ string, id int, nullable bool) string {
		return Map("id", fmt.Sprintf(":%d\r\n", id), "name", Bulk(name), "type", Bulk(typ), "null", fmt.Sprintf("#%c\r\n", map[bool]byte{true: 't', false: 'f'}[nullable]), "required", "#f\r\n", "default", "_\r\n")
	}
	return Map("table", Bulk("world"), "version", ":7\r\n",
		"columns", "*2\r\n"+column("n", "u8", 1, false)+column("text", "text(8)", 2, true),
		"chunk", "*3\r\n:2\r\n:1\r\n:1\r\n", "large", "*3\r\n:4\r\n:4\r\n:4\r\n", "options", DescribeOptions(32),
		"epoch", Bulk(Epoch), "revision", ":9\r\n", "dims", ":3\r\n",
		"chunk_columns", "*2\r\n"+column("flag", "bool", 1, false)+column("label", "text(8)", 2, true))
}

func LegacyDescribe() string {
	return Map("table", Bulk("world"), "version", ":1\r\n", "chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n", "options", "%0\r\n", "columns", "*1\r\n"+SlotColumn(), "epoch", Bulk(Epoch), "revision", "_\r\n", "dims", ":2\r\n", "chunk_columns", "*0\r\n", "future", "*1\r\n_\r\n")
}

func Hello() string {
	return Map("protocol", ":3\r\n", "server_version", Bulk("2.0"), "max_line_bytes", ":1048576\r\n", "max_parameters", ":1024\r\n", "max_area_chunks", ":4096\r\n", "max_response_bytes", ":67108864\r\n", "max_scan_limit", ":4096\r\n", "server_signature", "_\r\n")
}

func Column(name, typ string, id int) string {
	return Map("id", fmt.Sprintf(":%d\r\n", id), "name", Bulk(name), "type", Bulk(typ), "null", "#f\r\n", "required", "#f\r\n", "default", "_\r\n")
}

func Describe(epoch string, version int, cols string, count int, dims int) string {
	pairs := []string{"table", Bulk("world"), "version", fmt.Sprintf(":%d\r\n", version), "chunk", "*2\r\n:2\r\n:2\r\n", "large", "*2\r\n:4\r\n:4\r\n", "options", Map("var_max_chunk_bytes", ":32\r\n"), "columns", fmt.Sprintf("*%d\r\n", count) + cols}
	if epoch != "" {
		pairs = append(pairs, "epoch", Bulk(epoch), "revision", ":0\r\n", "dims", fmt.Sprintf(":%d\r\n", dims), "chunk_columns", "*0\r\n")
	}
	return Map(pairs...)
}

func Progress(revision uint64) string {
	return ">3\r\n" + Bulk("progress") + Bulk(Epoch) + fmt.Sprintf(":%d\r\n", revision)
}

const MemberStatement = "WATCH world SLOT 'workers' MEMBER 'worker_a' ACK TIMEOUT 30000"

func MemberStart(revision, token, partitions string) string {
	return Map("epoch", Bulk(Epoch), "revision", revision,
		"generation", Bulk(token), "partitions", partitions)
}

func MemberArgs() []string {
	return []string{"world", "--slot", "workers", "--member", "worker_a", "--ack-timeout-ms", "30000"}
}

func MemberHello() string {
	return strings.Replace(Hello(), "%8\r\n", "%9\r\n", 1) +
		Bulk("features") + "*2\r\n" + Bulk("slot_members") + Bulk("future_feature")
}

func SlotColumn() string {
	return Map("id", ":1\r\n", "name", Bulk("v"), "type", Bulk("u8"), "null", "#f\r\n", "required", "#f\r\n", "default", "_\r\n")
}

func SlotSchema(revision uint64) string {
	return ">5\r\n" + Bulk("schema") + Bulk(Epoch) + fmt.Sprintf(":%d\r\n:1\r\n*1\r\n", revision) + SlotColumn()
}

func SlotChange(revision uint64) string {
	return ">7\r\n" + Bulk("change") + Bulk(Epoch) + fmt.Sprintf(":%d\r\n:123\r\n_\r\n:1\r\n*1\r\n*4\r\n:0\r\n:0\r\n_\r\n*1\r\n:7\r\n", revision)
}

const TaggedDeleteReturning = "DELETE BLOCK 0 0 0 FROM world RETURNING OLD text PUBLISH 'changed' 'done' TAG $1"

// FeatureHello is a greeting that reports features and request ID limits.
func FeatureHello(features ...string) Exchange {
	list := fmt.Sprintf("*%d\r\n", len(features))
	for _, feature := range features {
		list += Bulk(feature)
	}
	return Exchange{Command: "HELLO 3", Reply: strings.Replace(Hello(), "%8\r\n", "%10\r\n", 1) + Bulk("features") + list +
		Bulk("limits") + Map("request_id_window_ms", ":600000\r\n", "request_id_max_bytes", ":67108864\r\n")}
}

// Sent is a statement with its parameter frames. The reply follows the last.
func Sent(statement, reply string, parameters ...string) []Exchange {
	exchanges := []Exchange{{Command: statement}}
	for _, parameter := range parameters {
		exchanges = append(exchanges, Exchange{Command: fmt.Sprintf("$%d", len(parameter))}, Exchange{Command: parameter})
	}
	exchanges[len(exchanges)-1].Reply = reply
	return exchanges
}

// Conversation joins the parts of one session.
func Conversation(hello Exchange, parts ...[]Exchange) []Exchange {
	session := []Exchange{hello}
	for _, part := range parts {
		session = append(session, part...)
	}
	return session
}
