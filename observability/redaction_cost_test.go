package observability

import (
	"strings"
	"testing"
	"time"

	"github.com/go-quicktest/qt"
)

// A line's text is chosen by whoever sends the request, so masking it must cost
// time in proportion to its length. Each of these lines is masked in
// milliseconds; a cost that grows with the square of the length takes seconds.
func TestRedaction_QueryMaskingCostGrowsWithTheLine(t *testing.T) {
	const size = 64 << 10

	p := DefaultRedactionPolicy()
	fill := func(prefix, part string) string { return prefix + strings.Repeat(part, size/len(part)) }

	var total time.Duration

	for _, c := range []struct{ name, line string }{
		{"nested question marks", fill("/x?", "a=?")},
		{"nested encoded question marks", fill("/x?a=", "%3Fa%3D")},
		{"encoded percent signs", fill("/x?a=%", "25")},
		{"runs of percent 25", fill("/x?a=", "%25")},
		{"runs of ampersands", fill("/x?a=b", "&")},
		{"runs of equals signs", fill("/x?a", "=")},
		{"many parameters", fill("/x?", "a=b&")},
		{"names without values", fill("/x", "?a")},
	} {
		start := time.Now()
		p.maskQuery(c.line)
		spent := time.Since(start)
		total += spent

		t.Logf("%s: %s", c.name, spent)
		qt.Assert(t, qt.IsTrue(spent < 2*time.Second), qt.Commentf("%s took %s", c.name, spent))
	}

	t.Logf("together: %s", total)
}
