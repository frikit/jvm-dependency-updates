package redact

import (
	"strings"
	"testing"
)

// write passes chunks through a Writer and closes it.
func write(t *testing.T, cut bool, chunks ...string) (before, after string) {
	t.Helper()
	var out strings.Builder
	w := NewWriter(&out)
	for _, c := range chunks {
		if n, err := w.Write([]byte(c)); n != len(c) || err != nil {
			t.Fatal(n, err)
		}
	}
	before = out.String()
	w.Close(cut)
	w.Close(cut)
	return before, out.String()
}

// A build tool's output loses the userinfo of the URLs it quotes, line by
// line, however the writes split it.
func TestWriter(t *testing.T) {
	before, after := write(t, false, "> searched maven(http://u:s3", "cret@127.0.0.1/m2)\nok https://a@", "h/x", "")
	if before != "> searched maven(http://127.0.0.1/m2)\n" || after != before+"ok https://h/x" {
		t.Errorf("%q, then %q", before, after)
	}
}

// A JVM startup line whose quoted value goes on across lines is held until
// the value ends, so that a tail cut after the writer never keeps the rest
// of the value without the line that starts it (#46).
func TestWriterHoldsValueAcrossLines(t *testing.T) {
	const start = "Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=\"first\n"
	before, after := write(t, false, "x\n"+start, "SECOND\n", "THIRD\" -Da=b\nnext\n")
	if before != "x\nPicked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=*** -Da=b\nnext\n" || after != before {
		t.Errorf("%q, then %q", before, after)
	}
	// The JVM splits the variable at line breaks too: a line that starts
	// with an option goes on with the record, and the record is held
	// until a line that does not.
	before, after = write(t, false, "Picked up JAVA_TOOL_OPTIONS: -Da=b\n", "-Dp.password=\"first\n", "SECOND\"\n", "[INFO] next\n")
	if before != "Picked up JAVA_TOOL_OPTIONS: -Da=b\n-Dp.password=***\n[INFO] next\n" || after != before {
		t.Errorf("%q, then %q", before, after)
	}
	// A value that never ends is masked to the end.
	before, after = write(t, false, start, "SECOND\nmore")
	if before != "" || after != "Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=***" {
		t.Errorf("%q, then %q", before, after)
	}
	// Past heldLimit, the value is masked up to its closing quote.
	long := strings.Repeat("SECOND SECOND SECOND\n", heldLimit/20)
	_, after = write(t, false, start, long, "END\" -Da=b\nnext\n")
	if strings.Contains(after, "SECOND") || strings.Contains(after, "END") || !strings.HasSuffix(after, "\" -Da=b\nnext\n") ||
		!strings.HasPrefix(after, "Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=***") {
		t.Errorf("%.300q", after)
	}
	_, after = write(t, false, start, long, "END\" -Da=b")
	if strings.Contains(after, "SECOND") || strings.Contains(after, "END") || !strings.HasSuffix(after, "\" -Da=b") {
		t.Errorf("%.300q", after)
	}
	_, after = write(t, false, start, long, "END")
	if strings.Contains(after, "SECOND") || strings.Contains(after, "END") {
		t.Errorf("%.300q", after)
	}
}

// Output cut short (a build stopped or failed) may end inside userinfo
// whose @ never came: the URL at its very end is masked after its "://"
// (#46). Output that ended loses nothing.
func TestWriterCut(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"line\nfetch https://user:S3CR3T", "line\nfetch https://***"},
		{"fetch https://T0KEN", "fetch https://***"},
		{"fetch 'https://user:pa'ss", "fetch 'https://***"},
		{"done https://", "done https://"},
		{"see https://h/x done", "see https://h/x done"},
		{"Picked up JAVA_TOOL_OPTIONS: -Dp.password=\"S3CR3T", "Picked up JAVA_TOOL_OPTIONS: -Dp.password=***"},
	} {
		if _, got := write(t, true, tc.in); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.in, got, tc.want)
		}
	}
	if _, got := write(t, false, "ok https://h/x"); got != "ok https://h/x" {
		t.Errorf("%q", got)
	}
}

// FuzzWriter checks that how the writes split the output never changes
// what a Writer passes on.
func FuzzWriter(f *testing.F) {
	f.Add("Picked up JAVA_TOOL_OPTIONS: -Dp.password=\"a\nb\" x\nhttps://u:p@h/\n", 40, true)
	f.Add("x 'https://u:pa'ss@h' -Dq.token='a b'\nhttps://tok", 7, false)
	f.Fuzz(func(t *testing.T, s string, k int, cut bool) {
		if k < 0 || k > len(s) {
			t.Skip()
		}
		_, whole := write(t, cut, s)
		_, split := write(t, cut, s[:k], s[k:])
		if whole != split {
			t.Fatalf("%q: %q whole, %q split at %d", s, whole, split, k)
		}
	})
}
