package starlark

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unsafe"
)

// Parse reads a build file. name is used in error messages only. It fails
// only on lexical errors (unterminated strings, unbalanced brackets, stray
// characters); statements it does not understand are recorded in
// File.Skipped.
func Parse(name string, src []byte) (*File, error) {
	// A UTF-8 byte order mark would otherwise join the first identifier, so
	// a call on the first line went unrecognised.
	src = bytes.TrimPrefix(src, []byte("\ufeff"))
	toks, err := lex(string(src))
	if err != nil {
		var le *lexError
		if errors.As(err, &le) {
			return nil, fmt.Errorf("%s:%d: %s", name, le.line, le.msg)
		}
		return nil, fmt.Errorf("%s: %v", name, err)
	}
	p := &parser{toks: toks, src: string(src), env: map[string]Value{}, file: &File{}, budget: maxGrowth, declared: map[*Call]bool{}}
	p.statements()
	return p.file, nil
}

type parser struct {
	toks []token
	pos  int
	src  string
	env  map[string]Value
	file *File
	// depth limits nesting, so a hostile file cannot exhaust the stack.
	depth    int
	declared map[*Call]bool // calls of lists and names in file.Calls
	// budget is what operators and methods may still make of the file's
	// values: a = a + a doubles one with each line (#284).
	budget int
}

const (
	maxGrowth = 256 << 20
	valueSize = int(unsafe.Sizeof(Value{}))
)

// grow takes n bytes of the budget, and reports whether they were left.
func (p *parser) grow(n int) bool {
	p.budget -= n
	return p.budget >= 0
}

// size counts the values v holds, each as often as v names it: b = [a, a]
// takes little memory, but whoever walks it meets a twice.
func (v Value) size() int {
	n := 1
	for _, it := range v.Items {
		n += it.size()
	}
	for _, e := range v.Entries {
		n += e.Key.size() + e.Value.size()
	}
	if v.Call != nil {
		for _, a := range v.Call.Args {
			n += a.size()
		}
		for _, a := range v.Call.Kwargs {
			n += a.Value.size()
		}
	}
	return n
}

const tooLarge = "the file's values grow too large"

// syntaxError aborts the current statement; statement() recovers it.
type syntaxError struct{ msg string }

var blockKeywords = map[string]bool{
	"def": true, "if": true, "elif": true, "else": true, "for": true, "while": true,
	"class": true, "try": true, "except": true, "finally": true, "with": true, "async": true, "match": true,
}

var lineKeywords = map[string]bool{
	"pass": true, "return": true, "break": true, "continue": true, "import": true, "from": true,
	"del": true, "global": true, "nonlocal": true, "assert": true, "raise": true,
}

var augOps = map[string]bool{"+=": true, "-=": true, "*=": true, "/=": true, "//=": true, "%=": true, "|=": true, "&=": true, "^=": true, "<<=": true, ">>=": true, "**=": true}

func (p *parser) peek() token { return p.peekAt(0) }

func (p *parser) peekAt(n int) token {
	if p.pos+n < len(p.toks) {
		return p.toks[p.pos+n]
	}
	return p.toks[len(p.toks)-1]
}

func (p *parser) next() token {
	t := p.peek()
	if p.pos < len(p.toks)-1 {
		p.pos++
	}
	return t
}

func (p *parser) isOp(s string) bool {
	t := p.peek()
	return t.kind == tOp && t.text == s
}

func (p *parser) isKeyword(s string) bool {
	t := p.peek()
	return t.kind == tIdent && t.text == s
}

func (p *parser) accept(s string) bool {
	if p.isOp(s) {
		p.next()
		return true
	}
	return false
}

func (p *parser) expect(s string) {
	if !p.accept(s) {
		p.fail(fmt.Sprintf("expected %q", s))
	}
}

func (p *parser) fail(msg string) { panic(syntaxError{msg}) }

func (p *parser) atEnd() bool {
	t := p.peek()
	return t.kind == tEOF || t.kind == tNewline || t.kind == tOp && t.text == ";"
}

func (p *parser) statements() {
	for p.peek().kind != tEOF {
		t := p.peek()
		switch {
		case t.kind == tNewline || t.kind == tOp && t.text == ";":
			p.next()
		case t.indented:
			// An indented line outside a block we skipped: skip it too.
			p.skip(t.line, "unexpected indentation", false)
		case t.kind == tIdent && blockKeywords[t.text]:
			p.skipBlock()
		case t.kind == tOp && t.text == "@", t.kind == tIdent && lineKeywords[t.text]:
			p.skip(t.line, t.text+" statement", false)
		default:
			p.statement()
		}
	}
}

// skip consumes the rest of the logical line and records it.
func (p *parser) skip(line int, reason string, block bool) {
	start := p.pos
	for !p.atEnd() {
		p.next()
	}
	p.record(start, line, reason, block)
}

// record adds a Skipped entry for the tokens from start to the current
// position. In a block (not a def), names assigned there become unknown,
// since the block may or may not run.
func (p *parser) record(start, line int, reason string, block bool) {
	s := Skipped{Line: line, Reason: reason}
	toks := p.toks[start:p.pos]
	lineStart := true
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.kind == tNewline {
			lineStart = true
			continue
		}
		if t.kind == tIdent && block && i+1 < len(toks) {
			n := toks[i+1]
			if (lineStart || i > 0 && toks[i-1].kind == tIdent && toks[i-1].text == "for") && n.kind == tOp && (n.text == "=" || augOps[n.text] || n.text == "in") {
				p.env[t.text] = Value{Line: t.line, Unknown: "assigned in a block that was not evaluated", Expr: t.text}
			}
		}
		lineStart = false
		afterDef := i > 0 && toks[i-1].kind == tIdent && (toks[i-1].text == "def" || toks[i-1].text == "class")
		if t.kind == tIdent && !afterDef && (i == 0 || toks[i-1].kind != tOp || toks[i-1].text != ".") {
			name, j := t.text, i+1
			for j+1 < len(toks) && toks[j].kind == tOp && toks[j].text == "." && toks[j+1].kind == tIdent {
				name += "." + toks[j+1].text
				j += 2
			}
			if j < len(toks) && toks[j].kind == tOp && toks[j].text == "(" {
				s.Calls = append(s.Calls, name)
			}
		}
	}
	p.file.Skipped = append(p.file.Skipped, s)
}

// skipBlock skips a compound statement: its header line and every
// following indented line.
func (p *parser) skipBlock() {
	head := p.peek()
	start := p.pos
	for !(p.peek().kind == tEOF || p.peek().kind == tNewline) {
		p.next()
	}
	for {
		for p.peek().kind == tNewline {
			p.next()
		}
		if !p.peek().indented || p.peek().kind == tEOF {
			break
		}
		for !(p.peek().kind == tEOF || p.peek().kind == tNewline) {
			p.next()
		}
	}
	p.record(start, head.line, head.text+" block", head.text != "def" && head.text != "class")
}

// declare adds a call in a list to those of the file, once: another list may
// hold it too (b = a + [rule(...)]).
func (p *parser) declare(c *Call) {
	if !p.declared[c] {
		p.declared[c] = true
		p.file.Calls = append(p.file.Calls, c)
	}
}

func (p *parser) statement() {
	start, calls := p.pos, len(p.file.Calls)
	line := p.peek().line
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(syntaxError)
			if !ok {
				panic(r)
			}
			// The statement is reported as skipped, so a call parsed before
			// the error (f(1) junk) is not also returned as read.
			p.file.Calls = p.file.Calls[:calls]
			p.pos, p.depth = start, 0
			p.skip(line, "unsupported syntax: "+e.msg, false)
		}
	}()
	t, n := p.peek(), p.peekAt(1)
	switch {
	case t.kind == tIdent && n.kind == tOp && n.text == "=":
		p.next()
		p.next()
		v := p.exprList()
		if v.Kind == CallKind {
			v.Call.Target = t.text
			p.file.Calls = append(p.file.Calls, v.Call)
			p.declared[v.Call] = true
		}
		// Rules in a list are declared too, whatever is done with the list.
		for _, it := range v.Items {
			if it.Kind == CallKind {
				p.declare(it.Call)
			}
		}
		p.recordUnknown(start, v)
		p.env[t.text] = v
	case t.kind == tIdent && n.kind == tOp && augOps[n.text]:
		p.next()
		op := p.next().text
		rhs := p.exprList()
		lhs := p.lookup(t)
		if op == "+=" {
			p.env[t.text] = p.add(lhs, rhs, start)
		} else {
			p.env[t.text] = p.unknown(start, "unsupported operator "+op)
		}
	default:
		v := p.exprList()
		if p.isOp("=") {
			// Tuple or attribute assignment: the targets become unknown.
			for i := start; i < p.pos; i++ {
				if tk := p.toks[i]; tk.kind == tIdent && (i == start || p.toks[i-1].text == ",") {
					p.env[tk.text] = Value{Line: tk.line, Unknown: "assigned by unpacking", Expr: tk.text}
				}
			}
			p.fail("assignment to a tuple, attribute or index")
		}
		switch v.Kind {
		case CallKind:
			p.file.Calls = append(p.file.Calls, v.Call)
		case List, Tuple:
			// [rule(...), rule(...)] declares what each call does.
			for _, it := range v.Items {
				if it.Kind == CallKind {
					p.declare(it.Call)
				}
				p.recordUnknown(start, it)
			}
		default:
			p.recordUnknown(start, v)
		}
	}
	if !p.atEnd() {
		p.fail(fmt.Sprintf("unexpected %q", p.peek().text))
	}
}

// recordUnknown records the statement from start as skipped when v, its
// value, could not be evaluated: a rule called in a comprehension or a
// conditional expression is not among the file's calls.
func (p *parser) recordUnknown(start int, v Value) {
	if v.Kind == Unknown {
		p.record(start, p.toks[start].line, v.Unknown, false)
	}
}

// unknown returns an Unknown value for the tokens from start to the current
// position.
func (p *parser) unknown(start int, reason string) Value {
	v := Value{Unknown: reason}
	if start < len(p.toks) {
		v.Line = p.toks[start].line
		end := p.toks[start].end
		if p.pos > start {
			end = p.toks[p.pos-1].end
		}
		v.Expr = strings.TrimSpace(p.src[p.toks[start].start:end])
	}
	return v
}

// exprList parses an expression or an unparenthesised tuple.
func (p *parser) exprList() Value {
	start := p.pos
	v := p.expr()
	if !p.isOp(",") {
		return v
	}
	items := []Value{v}
	for p.accept(",") {
		if p.atEnd() || p.isOp("=") || p.isOp(")") {
			break
		}
		items = append(items, p.expr())
	}
	return p.sequence(Tuple, items, start)
}

func (p *parser) sequence(kind Kind, items []Value, start int) Value {
	return Value{Kind: kind, Items: items, Line: p.toks[start].line}
}

func (p *parser) enter() {
	p.depth++
	if p.depth > 200 {
		p.fail("expression nested too deeply")
	}
}

func (p *parser) leave() { p.depth-- }

func (p *parser) expr() Value {
	p.enter()
	defer p.leave()
	start := p.pos
	if p.isKeyword("lambda") {
		for !p.isOp(":") && !p.atEnd() {
			p.next()
		}
		p.expect(":")
		p.expr()
		return p.unknown(start, "lambda")
	}
	v := p.binary(0)
	if p.isKeyword("if") {
		p.next()
		p.binary(0)
		if !p.isKeyword("else") {
			p.fail("expected else")
		}
		p.next()
		p.expr()
		return p.unknown(start, "conditional expression")
	}
	return v
}

// Binary operators by precedence, loosest first.
var levels = [][]string{
	{"or"}, {"and"}, {"not"},
	{"==", "!=", "<", ">", "<=", ">=", "in", "not in", "is", "is not"},
	{"|"}, {"^"}, {"&"}, {"<<", ">>"}, {"+", "-"}, {"*", "/", "//", "%"},
}

// binaryOp returns the operator at the current position if it belongs to
// level, and how many tokens it spans.
func (p *parser) binaryOp(level int) (string, int) {
	t, n := p.peek(), p.peekAt(1)
	if t.kind != tOp && t.kind != tIdent {
		return "", 0
	}
	op, width := t.text, 1
	if t.kind == tIdent && t.text == "not" && n.kind == tIdent && n.text == "in" {
		op, width = "not in", 2
	} else if t.kind == tIdent && t.text == "is" && n.kind == tIdent && n.text == "not" {
		op, width = "is not", 2
	}
	for _, o := range levels[level] {
		if o == op && o != "not" {
			return op, width
		}
	}
	return "", 0
}

func (p *parser) binary(level int) Value {
	if level == len(levels) {
		return p.unary()
	}
	start := p.pos
	if levels[level][0] == "not" {
		if p.isKeyword("not") {
			p.next()
			p.binary(level)
			return p.unknown(start, "boolean expression")
		}
		return p.binary(level + 1)
	}
	v := p.binary(level + 1)
	for {
		op, width := p.binaryOp(level)
		if op == "" {
			return v
		}
		p.pos += width
		rhs := p.binary(level + 1)
		switch op {
		case "+":
			v = p.add(v, rhs, start)
		case "%":
			v = p.percent(v, rhs, start)
		case "|":
			if v.Kind == Dict && rhs.Kind == Dict {
				if !p.grow((len(v.Entries) + len(rhs.Entries)) * 2 * valueSize) {
					v = p.unknown(start, tooLarge)
					continue
				}
				v = Value{Kind: Dict, Line: v.Line, Entries: append(append([]Entry{}, v.Entries...), rhs.Entries...)}
			} else {
				v = p.unknown(start, "unsupported operator |")
			}
		default:
			v = p.unknown(start, "unsupported operator "+op)
		}
	}
}

func (p *parser) unary() Value {
	p.enter()
	defer p.leave()
	start := p.pos
	if p.isOp("-") || p.isOp("+") || p.isOp("~") {
		p.next()
		v := p.unary()
		if v.Kind == Number && p.toks[start].text == "-" {
			return Value{Kind: Number, Str: "-" + v.Str, Line: p.toks[start].line}
		}
		return p.unknown(start, "unary operator")
	}
	v := p.postfix()
	if p.accept("**") {
		p.unary()
		return p.unknown(start, "unsupported operator **")
	}
	return v
}

func (p *parser) postfix() Value {
	start := p.pos
	dotted := ""
	if t := p.peek(); t.kind == tIdent && !reserved[t.text] {
		dotted = t.text
	}
	v := p.primary()
	for {
		switch {
		case p.isOp("."):
			p.next()
			name := p.next()
			if name.kind != tIdent {
				p.fail("expected a name after '.'")
			}
			if p.isOp("(") && v.Kind == String && (name.text == "format" || name.text == "join") {
				c := p.args(start)
				v = p.method(v, name.text, c, start)
				dotted = ""
				continue
			}
			if dotted != "" {
				dotted += "." + name.text
			}
			v = p.unknown(start, "attribute access")
		case p.isOp("("):
			c := p.args(start)
			c.Func = dotted
			v = Value{Kind: CallKind, Call: c, Line: c.Line}
			dotted = ""
		case p.isOp("["):
			// lookup counted nothing yet: count the element, as a list of
			// many elements that are lists grows too.
			if v = p.index(v, start); p.budget < 0 || !p.grow(v.size()*16) {
				v = p.unknown(start, tooLarge)
			}
			dotted = ""
		default:
			return v
		}
	}
}

var reserved = map[string]bool{
	"and": true, "or": true, "not": true, "in": true, "is": true, "if": true, "else": true, "for": true,
	"lambda": true, "def": true, "return": true, "None": true, "True": true, "False": true,
}

func (p *parser) primary() Value {
	t := p.peek()
	start := p.pos
	switch t.kind {
	case tString:
		var b strings.Builder
		format := false
		for p.peek().kind == tString {
			s := p.next()
			b.WriteString(s.text)
			format = format || s.format
		}
		if format {
			return p.unknown(start, "f-string")
		}
		return Value{Kind: String, Str: b.String(), Line: t.line}
	case tNumber:
		p.next()
		return Value{Kind: Number, Str: t.text, Line: t.line}
	case tIdent:
		switch t.text {
		case "None":
			p.next()
			return Value{Kind: None, Str: "None", Line: t.line}
		case "True", "False":
			p.next()
			return Value{Kind: Bool, Str: t.text, Line: t.line}
		}
		if reserved[t.text] {
			p.fail(fmt.Sprintf("unexpected %q", t.text))
		}
		p.next()
		return p.lookup(t)
	case tOp:
		switch t.text {
		case "(":
			return p.paren()
		case "[":
			return p.list()
		case "{":
			return p.dict()
		}
	}
	p.fail(fmt.Sprintf("unexpected %q", t.text))
	return Value{}
}

func (p *parser) lookup(t token) Value {
	if v, ok := p.env[t.text]; ok {
		// An element takes nothing of the rest along (postfix counts it), a
		// method gives a string or Unknown.
		part := p.isOp("[") || p.isOp(".")
		if !part && (p.budget < 0 || !p.grow(v.size()*16)) {
			return Value{Line: t.line, Unknown: tooLarge, Expr: t.text}
		}
		v.Line = t.line
		return v
	}
	return Value{Line: t.line, Unknown: "unresolved name " + t.text, Expr: t.text}
}

// skipTo consumes tokens up to and including the bracket that closes the
// one already consumed; the lexer guarantees brackets balance.
func (p *parser) skipTo(closer string) {
	depth := 0
	for p.peek().kind != tEOF {
		t := p.next()
		if t.kind != tOp {
			continue
		}
		switch t.text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			if depth == 0 {
				if t.text != closer {
					p.fail(fmt.Sprintf("unexpected %q", t.text))
				}
				return
			}
			depth--
		}
	}
}

func (p *parser) paren() Value {
	start := p.pos
	p.expect("(")
	if p.accept(")") {
		return Value{Kind: Tuple, Line: p.toks[start].line}
	}
	first := p.starredExpr()
	if p.isKeyword("for") {
		p.skipTo(")")
		return p.unknown(start, "comprehension")
	}
	if p.accept(")") {
		return first
	}
	items := []Value{first}
	for p.accept(",") {
		if p.isOp(")") {
			break
		}
		items = append(items, p.starredExpr())
	}
	p.expect(")")
	return p.sequence(Tuple, items, start)
}

func (p *parser) starredExpr() Value {
	start := p.pos
	if p.accept("*") {
		p.expr()
		return p.unknown(start, "unpacking")
	}
	return p.expr()
}

func (p *parser) list() Value {
	start := p.pos
	p.expect("[")
	var items []Value
	for !p.isOp("]") {
		items = append(items, p.starredExpr())
		if len(items) == 1 && p.isKeyword("for") {
			p.skipTo("]")
			return p.unknown(start, "comprehension")
		}
		if !p.accept(",") {
			break
		}
	}
	p.expect("]")
	return p.sequence(List, items, start)
}

func (p *parser) dict() Value {
	start := p.pos
	p.expect("{")
	v := Value{Kind: Dict, Line: p.toks[start].line}
	for !p.isOp("}") {
		if p.accept("**") {
			e := p.expr()
			if e.Kind == Dict && !p.grow(len(e.Entries)*2*valueSize) {
				v.Unknown = tooLarge
			} else if e.Kind == Dict {
				v.Entries = append(v.Entries, e.Entries...)
			} else if v.Unknown == "" {
				v.Unknown = "unpacking: " + e.Expr
			}
		} else {
			k := p.expr()
			if !p.isOp(":") {
				// A set or a set comprehension.
				p.skipTo("}")
				return p.unknown(start, "set")
			}
			p.next()
			val := p.expr()
			if p.isKeyword("for") {
				p.skipTo("}")
				return p.unknown(start, "comprehension")
			}
			if k.Kind == Unknown && v.Unknown == "" {
				v.Unknown = k.Unknown + ": " + k.Expr
			}
			v.Entries = append(v.Entries, Entry{Key: k, Value: val})
		}
		if !p.accept(",") {
			break
		}
	}
	p.expect("}")
	return v
}

// args parses a call's argument list.
func (p *parser) args(start int) *Call {
	c := &Call{Line: p.toks[start].line}
	p.expect("(")
	for !p.isOp(")") {
		switch {
		case p.accept("*"), p.accept("**"):
			p.expr()
			c.Splat = true
		case p.peek().kind == tIdent && p.peekAt(1).kind == tOp && p.peekAt(1).text == "=":
			name := p.next().text
			p.next()
			c.Kwargs = append(c.Kwargs, Arg{Name: name, Value: p.expr()})
		default:
			argStart := p.pos
			v := p.expr()
			if p.isKeyword("for") {
				p.skipTo(")")
				c.Args = append(c.Args, p.unknown(argStart, "comprehension"))
				return c
			}
			c.Args = append(c.Args, v)
		}
		if !p.accept(",") {
			break
		}
	}
	p.expect(")")
	return c
}

func (p *parser) index(v Value, start int) Value {
	p.expect("[")
	keyStart := p.pos
	if p.isOp(":") {
		p.skipTo("]")
		return p.unknown(start, "slice")
	}
	k := p.expr()
	if !p.accept("]") {
		p.pos = keyStart
		p.skipTo("]")
		return p.unknown(start, "slice")
	}
	switch {
	case v.Kind == Dict && k.Kind == String && k.Unknown == "":
		if e, ok := v.Get(k.Str); ok {
			e.Line = p.toks[start].line
			return e
		}
	case (v.Kind == List || v.Kind == Tuple) && v.Unknown == "" && k.Kind == Number:
		if i, err := strconv.Atoi(k.Str); err == nil {
			if i < 0 {
				i += len(v.Items)
			}
			if i >= 0 && i < len(v.Items) {
				return v.Items[i]
			}
		}
	}
	return p.unknown(start, "index")
}

// piece returns the text a value contributes to a string, and why it is
// incomplete.
func piece(v Value) (string, string) {
	switch v.Kind {
	case String:
		return v.Str, v.Unknown
	case Number, Bool, None:
		return v.Str, ""
	case Unknown:
		return "${" + v.Expr + "}", v.Unknown
	}
	return "${...}", "not a string"
}

func joinReasons(a, b string) string {
	if a == "" {
		return b
	}
	return a
}

func (p *parser) add(a, b Value, start int) Value {
	// The value of a call such as select({...}) is not known: like a name
	// that is not, it leaves the other side.
	for _, v := range []*Value{&a, &b} {
		if v.Kind == CallKind {
			name := v.Call.Func
			*v = Value{Line: v.Line, Unknown: "call of " + name, Expr: name + "(...)"}
		}
	}
	if !p.grow(len(a.Str) + len(b.Str) + len(a.Expr) + len(b.Expr) + (len(a.Items)+len(b.Items))*valueSize) {
		return p.unknown(start, tooLarge)
	}
	switch {
	case a.Kind == String && (b.Kind == String || b.Kind == Unknown), a.Kind == Unknown && b.Kind == String:
		sa, ra := piece(a)
		sb, rb := piece(b)
		return Value{Kind: String, Str: sa + sb, Line: p.toks[start].line, Unknown: joinReasons(ra, rb)}
	case (a.Kind == List || a.Kind == Tuple) && b.Kind == a.Kind:
		return Value{Kind: a.Kind, Items: append(append([]Value{}, a.Items...), b.Items...), Line: a.Line, Unknown: joinReasons(a.Unknown, b.Unknown)}
	case (a.Kind == List || a.Kind == Tuple) && b.Kind == Unknown:
		return Value{Kind: a.Kind, Items: a.Items, Line: a.Line, Unknown: joinReasons(a.Unknown, b.Unknown+": "+b.Expr)}
	case a.Kind == Unknown && (b.Kind == List || b.Kind == Tuple):
		return Value{Kind: b.Kind, Items: b.Items, Line: p.toks[start].line, Unknown: joinReasons(a.Unknown+": "+a.Expr, b.Unknown)}
	}
	return p.unknown(start, "cannot add these values")
}

// percent evaluates "format" % args for %s, %d, %i and %r.
func (p *parser) percent(f, arg Value, start int) Value {
	if f.Kind != String {
		return p.unknown(start, "unsupported operator %")
	}
	args := []Value{arg}
	if arg.Kind == Tuple {
		if arg.Unknown != "" {
			return p.unknown(start, arg.Unknown)
		}
		args = arg.Items
	}
	var b strings.Builder
	reason := f.Unknown
	s := f.Str
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b.WriteByte(s[i])
			continue
		}
		if i+1 >= len(s) {
			return p.unknown(start, "incomplete format")
		}
		i++
		switch s[i] {
		case '%':
			b.WriteByte('%')
		case 's', 'd', 'i', 'r':
			if len(args) == 0 {
				return p.unknown(start, "not enough arguments for format string")
			}
			text, r := piece(args[0])
			if s[i] == 'r' && args[0].Kind == String && r == "" {
				text = strconv.Quote(text)
			}
			if !p.grow(len(text)) {
				return p.unknown(start, tooLarge)
			}
			b.WriteString(text)
			reason = joinReasons(reason, r)
			args = args[1:]
		default:
			return p.unknown(start, "unsupported format directive")
		}
	}
	if len(args) > 0 {
		return p.unknown(start, "too many arguments for format string")
	}
	return Value{Kind: String, Str: b.String(), Line: f.Line, Unknown: reason}
}

// method evaluates "...".format(...) and "sep".join(list).
func (p *parser) method(recv Value, name string, c *Call, start int) Value {
	if c.Splat {
		return p.unknown(start, "argument unpacking")
	}
	reason := recv.Unknown
	var b strings.Builder
	if name == "join" {
		if len(c.Args) != 1 || len(c.Kwargs) > 0 || (c.Args[0].Kind != List && c.Args[0].Kind != Tuple) || c.Args[0].Unknown != "" {
			return p.unknown(start, "unsupported join")
		}
		for i, it := range c.Args[0].Items {
			if i > 0 {
				b.WriteString(recv.Str)
			}
			text, r := piece(it)
			if !p.grow(len(recv.Str) + len(text)) {
				return p.unknown(start, tooLarge)
			}
			b.WriteString(text)
			reason = joinReasons(reason, r)
		}
		return Value{Kind: String, Str: b.String(), Line: recv.Line, Unknown: reason}
	}
	s, auto := recv.Str, 0
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '{' && i+1 < len(s) && s[i+1] == '{', s[i] == '}' && i+1 < len(s) && s[i+1] == '}':
			b.WriteByte(s[i])
			i++
		case s[i] == '{':
			end := strings.IndexByte(s[i:], '}')
			if end < 0 {
				return p.unknown(start, "unterminated format field")
			}
			field := s[i+1 : i+end]
			i += end
			var arg Value
			var ok bool
			switch {
			case strings.ContainsAny(field, ":!.["):
				return p.unknown(start, "unsupported format field")
			case field == "":
				arg, ok = c.Arg("", auto)
				auto++
			case isDigit(field[0]):
				n, err := strconv.Atoi(field)
				if err != nil {
					return p.unknown(start, "unsupported format field")
				}
				arg, ok = c.Arg("", n)
			default:
				arg, ok = c.Arg(field, -1)
			}
			if !ok {
				return p.unknown(start, "missing format argument")
			}
			text, r := piece(arg)
			if !p.grow(len(text)) {
				return p.unknown(start, tooLarge)
			}
			b.WriteString(text)
			reason = joinReasons(reason, r)
		default:
			b.WriteByte(s[i])
		}
	}
	return Value{Kind: String, Str: b.String(), Line: recv.Line, Unknown: reason}
}
