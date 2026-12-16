package redact

import (
	"bytes"
	"io"
	"strings"
	"sync"
)

// heldLimit bounds the lines a Writer holds while a value goes on across
// them.
const heldLimit = 64 << 10

// Writer passes a build tool's output on to w a line at a time, through
// Text, for a log or the tail of an error message. Redacting there, before
// a tail cuts the output, keeps the line that starts a secret with the
// lines that hold the rest of it: a JVM startup line whose quoted value
// goes on across lines is held until the value ends (Pending). A value that
// goes on past heldLimit bytes is masked to its closing quote.
type Writer struct {
	mu   sync.Mutex
	w    io.Writer
	line []byte // the line not ended yet
	held []byte // ended lines of a value that goes on
	// quote is the quote of a value masked past heldLimit, which a line
	// that follows ends.
	quote byte
}

// NewWriter returns a Writer to w.
func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

// Write takes the output p; it never fails.
func (r *Writer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.line = append(r.line, p...)
	for {
		i := bytes.IndexByte(r.line, '\n')
		if i < 0 {
			break
		}
		r.ended(r.line[:i+1])
		r.line = r.line[i+1:]
	}
	if len(r.line) == 0 {
		r.line = nil
	}
	return len(p), nil
}

// ended takes a line with its end.
func (r *Writer) ended(line []byte) {
	if r.quote != 0 {
		// The rest of a value masked already: up to its closing quote.
		i := closing(line, r.quote)
		if i < 0 {
			return
		}
		io.WriteString(r.w, string(r.quote))
		r.quote = 0
		line = line[i+1:]
	}
	r.held = append(r.held, line...)
	s := string(r.held)
	if strings.Contains(s, "Picked up ") {
		if q := pendingQuote(s); q != 0 {
			if len(r.held) < heldLimit {
				return
			}
			r.quote = q
		}
	}
	io.WriteString(r.w, Text(s))
	r.held = r.held[:0]
}

// closing is the index of the first quote q in line not after a backslash,
// or -1.
func closing(line []byte, q byte) int {
	for i, c := range line {
		if c == q && (i == 0 || line[i-1] != '\\') {
			return i
		}
	}
	return -1
}

// Close writes what is left: the held lines and a line not ended. cut
// tells that the output was cut short, as when the build was stopped or
// failed: the end is then read with Partial.
func (r *Writer) Close(cut bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rest := append(r.held, r.line...)
	r.held, r.line = nil, nil
	if q := r.quote; q != 0 {
		r.quote = 0
		i := closing(rest, q)
		if i < 0 {
			return
		}
		io.WriteString(r.w, string(q))
		rest = rest[i+1:]
	}
	if len(rest) == 0 {
		return
	}
	if cut {
		io.WriteString(r.w, Partial(string(rest)))
	} else {
		io.WriteString(r.w, Text(string(rest)))
	}
}
