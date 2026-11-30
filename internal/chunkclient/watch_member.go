package chunkclient

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// MemberAssignment belongs to one WATCH and its writer incarnation.
type MemberAssignment struct {
	Epoch      string
	Revision   uint64
	Generation string
	Partitions []uint64
}

func validMemberGeneration(generation string) bool {
	return generation != "" && utf8.ValidString(generation) && !strings.ContainsAny(generation, "\x00\r\n")
}

func parseMemberAssignment(reply Value) (MemberAssignment, error) {
	epoch, revision, err := WatchPositionMap(reply)
	if err != nil {
		return MemberAssignment{}, err
	}
	const statement = "WATCH SLOT MEMBER"
	if err := validateReplyFields(statement, reply,
		replyField{"generation", KindBulk, false}, replyField{"partitions", KindArray, false},
	); err != nil {
		return MemberAssignment{}, err
	}
	generation, _ := reply.Lookup("generation")
	token := string(generation.Bulk)
	if !validMemberGeneration(token) {
		return MemberAssignment{}, fmt.Errorf("%s: invalid generation", statement)
	}
	partitions, _ := reply.Lookup("partitions")
	if len(partitions.Items) == 0 || len(partitions.Items) > 256 {
		return MemberAssignment{}, fmt.Errorf("%s: invalid partition count", statement)
	}
	ids := make([]uint64, 0, len(partitions.Items))
	for _, partition := range partitions.Items {
		id, err := partition.Uint64()
		if err != nil || id > 255 || len(ids) != 0 && id <= ids[len(ids)-1] {
			return MemberAssignment{}, fmt.Errorf("%s: invalid partition assignment", statement)
		}
		ids = append(ids, id)
	}
	return MemberAssignment{Epoch: epoch, Revision: revision, Generation: token, Partitions: ids}, nil
}
