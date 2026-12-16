package extract

import "strings"

// TailLimit is how many bytes of a build tool's output a Tail keeps.
const TailLimit = 8192

// Tail keeps the end of a build tool's output, at most TailLimit bytes, for
// an error message. String gives whole lines only: when the limit cut a
// line, that line is left out, since its start may have held the scheme of
// a URL whose userinfo the rest still holds, which redaction would then not
// recognise (…user:token@host).
type Tail struct {
	buf []byte
	// cut is set when the output dropped before buf ends inside a line.
	cut bool
}

func (t *Tail) Write(p []byte) (int, error) {
	n := len(p)
	if excess := len(t.buf) + n - TailLimit; excess > 0 {
		// The last byte dropped says whether what is kept starts a line.
		last := byte('\n')
		if excess <= len(t.buf) {
			last = t.buf[excess-1]
		} else {
			last = p[excess-len(t.buf)-1]
		}
		t.cut = last != '\n'
		if excess >= len(t.buf) {
			t.buf = append(t.buf[:0], p[excess-len(t.buf):]...)
			return n, nil
		}
		t.buf = t.buf[:copy(t.buf, t.buf[excess:])]
	}
	t.buf = append(t.buf, p...)
	return n, nil
}

// String returns the output kept, without a line the limit cut.
func (t *Tail) String() string {
	s := string(t.buf)
	if t.cut {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			return ""
		}
		s = s[i+1:]
	}
	return s
}
