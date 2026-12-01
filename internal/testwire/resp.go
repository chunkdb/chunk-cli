package testwire

import (
	"fmt"
	"strings"
)

func Bulk(text string) string { return fmt.Sprintf("$%d\r\n%s\r\n", len(text), text) }

func Map(pairs ...string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "%%%d\r\n", len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		out.WriteString(Bulk(pairs[i]))
		out.WriteString(pairs[i+1])
	}
	return out.String()
}
