package extract

import (
	"slices"
	"strings"
	"testing"
)

func TestTail(t *testing.T) {
	long := strings.Repeat("x", TailLimit)
	token := strings.Repeat("T0K", TailLimit/3)
	for _, tc := range []struct {
		name, output, want string
	}{
		{"short", "a\nb\n", "a\nb\n"},
		{"exactly the limit", long, long},
		// The limit cuts the first line kept: it is left out.
		{"cut line", "first\n" + long + "\nlast\n", "last\n"},
		{"cut line without an end", "first\n" + long + "x", ""},
		// The limit falls at the start of a line: it is kept.
		{"whole line", "first\n" + long[:TailLimit-5] + "\nend\n", long[:TailLimit-5] + "\nend\n"},
		{"after a newline", "first\n" + long[:TailLimit-1] + "\n", long[:TailLimit-1] + "\n"},
		// A URL whose scheme the limit cut keeps no part of its userinfo.
		{"userinfo", "Could not GET https://user:" + token + "@repo.example/m2/a.pom\nBUILD FAILED\n", "BUILD FAILED\n"},
	} {
		for _, size := range []int{1, 7, 4096, len(tc.output)} {
			var tail Tail
			for chunk := range slices.Chunk([]byte(tc.output), max(size, 1)) {
				if n, err := tail.Write(chunk); n != len(chunk) || err != nil {
					t.Fatalf("%s: Write = %d, %v", tc.name, n, err)
				}
			}
			if got := tail.String(); got != tc.want {
				t.Errorf("%s, written in pieces of %d: got %d bytes %.40q, want %d bytes %.40q", tc.name, size, len(got), got, len(tc.want), tc.want)
			}
		}
	}
	// After a cut line, output that starts at a line again is whole.
	var tail Tail
	tail.Write([]byte("x" + long))
	tail.Write([]byte("\n" + long[:TailLimit-4] + "\nok\n"))
	if got := tail.String(); got != long[:TailLimit-4]+"\nok\n" {
		t.Errorf("got %.40q", got)
	}
}
