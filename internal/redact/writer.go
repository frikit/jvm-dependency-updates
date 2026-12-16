package redact

import (
	"bytes"
	"io"
	"strings"
	"sync"
)

// heldLimit bounds the lines a Writer holds while a startup record goes on
// across them.
const heldLimit = 64 << 10

// lineLimit bounds a line not ended yet.
const lineLimit = 1 << 20

// longLine stands for a line past lineLimit, which a Writer leaves out.
const longLine = "[jvmup: a line of more than 1 MiB left out]"

// Writer passes a build tool's output on to w a line at a time, through
// Text, for a log or the tail of an error message. Redacting there, before
// a tail cuts the output, keeps the line that starts a secret with the
// lines that hold the rest of it: the lines of a JVM startup record
// (startupRecords) are held until a line that is not part of it, so a
// quoted value that goes on across lines is read whole.
//
// What it holds is bounded, and what it knows of a record outlives it: a
// record that goes on past heldLimit bytes is written, and the lines that
// follow are still read as part of it; a password-like value still open
// then is masked up to its closing quote. A line that goes on past
// lineLimit bytes is left out up to its end, and the quotes in it still
// count.
type Writer struct {
	mu   sync.Mutex
	w    io.Writer
	line []byte // the line not ended yet
	held []byte // ended lines of a startup record that goes on
	// cont says that held goes on with a startup record written already,
	// inside contQuote (0 for none).
	cont      bool
	contQuote byte
	// quote is the quote of a password-like value masked past a limit,
	// up to its closing quote; last is the byte before, for a backslash.
	quote, last byte
	// drop says that the rest of a line past lineLimit is left out;
	// dropRecord that it is in a startup record, dropQuote the quote open
	// in it, and dropValue that this quote opened a password-like value.
	drop, dropRecord, dropValue bool
	dropQuote                   byte
}

// NewWriter returns a Writer to w.
func NewWriter(w io.Writer) *Writer { return &Writer{w: w} }

// Write takes the output p; it never fails.
func (r *Writer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		switch {
		case r.quote != 0:
			// The rest of a value masked already: up to its closing quote.
			i := r.closing(p)
			if i < 0 {
				r.last = p[len(p)-1]
				p = nil
				continue
			}
			io.WriteString(r.w, string(r.quote))
			r.quote = 0
			r.cont, r.contQuote = true, 0
			p = p[i+1:]
		case r.drop:
			i := bytes.IndexByte(p, '\n')
			seg := p
			if i >= 0 {
				seg = p[:i]
			}
			if r.dropRecord {
				for _, c := range seg {
					switch {
					case r.dropQuote != 0 && c == r.dropQuote:
						r.dropQuote, r.dropValue = 0, false
					case r.dropQuote == 0 && (c == '"' || c == '\''):
						r.dropQuote = c
					}
				}
			}
			if i < 0 {
				p = nil
				continue
			}
			p = p[i+1:]
			r.endDrop()
		default:
			i := bytes.IndexByte(p, '\n')
			end := len(p)
			if i >= 0 {
				end = i + 1
			}
			if len(r.line)+end > lineLimit {
				take := lineLimit - len(r.line)
				r.line = append(r.line, p[:take]...)
				p = p[take:]
				r.startDrop()
				continue
			}
			r.line = append(r.line, p[:end]...)
			p = p[end:]
			if i >= 0 {
				line := r.line
				r.line = nil
				r.ended(line)
			}
		}
	}
	return n, nil
}

// closing is the index of the first quote r.quote in p not after a
// backslash, or -1.
func (r *Writer) closing(p []byte) int {
	prev := r.last
	for i, c := range p {
		if c == r.quote && prev != '\\' {
			return i
		}
		prev = c
	}
	return -1
}

// prefix stands for the start of the record that held goes on with, which
// was written already: a startup line of its own, and the quote open.
func (r *Writer) prefix() string {
	if !r.cont {
		return ""
	}
	q := ""
	if r.contQuote != 0 {
		q = string(r.contQuote)
	}
	return startupMarkers[0] + " " + q + "\n"
}

// ended takes a line with its end.
func (r *Writer) ended(line []byte) {
	pre := r.prefix()
	if len(r.held) > 0 || r.cont {
		// Unless the line goes on with the startup record held, that
		// record ended with the line before.
		recs := startupRecords(pre + string(r.held) + string(line))
		if len(recs) == 0 || recs[len(recs)-1][1] < len(pre)+len(r.held) {
			r.emit()
			pre = ""
		}
	}
	r.held = append(r.held, line...)
	s := pre + string(r.held)
	if !strings.Contains(s, "Picked up ") || !openRecord(s) {
		r.emit()
		return
	}
	if len(r.held) >= heldLimit {
		// Too long to hold: written, and still read as a record.
		_, q := scanRecords(s)
		value := pendingQuote(s)
		r.emit()
		r.cont, r.contQuote = true, q
		if value != 0 {
			r.cont, r.contQuote, r.quote, r.last = false, 0, value, 0
		}
	}
}

// startDrop leaves out the line past lineLimit, after writing what is
// held; what it leaves open of a startup record is kept.
func (r *Writer) startDrop() {
	pre := r.prefix()
	s := pre + string(r.held) + string(r.line)
	recs, q := scanRecords(s)
	r.dropRecord = len(recs) > 0 && recs[len(recs)-1][1] == len(s)
	r.dropQuote = q
	r.dropValue = q != 0 && pendingQuote(s) == q
	r.emit()
	r.line = nil
	io.WriteString(r.w, longLine)
	r.drop = true
}

// endDrop ends the line left out.
func (r *Writer) endDrop() {
	io.WriteString(r.w, "\n")
	r.drop = false
	if r.dropRecord {
		r.cont, r.contQuote = true, r.dropQuote
		if r.dropValue {
			r.cont, r.contQuote, r.quote, r.last = false, 0, r.dropQuote, 0
		}
	}
	r.dropRecord, r.dropValue, r.dropQuote = false, false, 0
}

// emit writes the lines held.
func (r *Writer) emit() {
	io.WriteString(r.w, r.redact(string(r.held), false))
	r.held = r.held[:0]
	r.cont, r.contQuote = false, 0
}

// redact reads s, held lines, after the start of the record they go on
// with, if any.
func (r *Writer) redact(s string, cut bool) string {
	read := Text
	if cut {
		read = Partial
	}
	if s == "" {
		return ""
	}
	pre := r.prefix()
	if pre == "" {
		return read(s)
	}
	// The prefix is a line of its own, which goes, whatever was masked in
	// it.
	out := read(pre + s)
	return out[strings.IndexByte(out, '\n')+1:]
}

// Close writes what is left: the held lines and a line not ended. cut
// tells that the output was cut short, as when the build was stopped or
// failed: the end is then read with Partial.
func (r *Writer) Close(cut bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rest := string(r.held) + string(r.line)
	if r.quote == 0 && !r.drop {
		io.WriteString(r.w, r.redact(rest, cut))
	}
	r.line, r.held, r.cont, r.contQuote, r.quote, r.last = nil, nil, false, 0, 0, 0
	r.drop, r.dropRecord, r.dropValue, r.dropQuote = false, false, false, 0
}
