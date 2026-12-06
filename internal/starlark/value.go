// Package starlark reads the subset of Starlark found in Bazel, Pants,
// Please and Buck2 build files: top-level assignments and calls whose
// arguments are literals, names assigned earlier, +, "%" formatting and
// str.format. It never runs code. Statements it cannot evaluate (load, def,
// if, comprehensions, unknown functions) are skipped or produce values of
// kind Unknown, so callers can report them instead of failing.
package starlark

import "strings"

// Kind is the type of an evaluated value.
type Kind int

const (
	Unknown Kind = iota // could not be evaluated; see Value.Unknown
	None
	Bool
	Number
	String
	List
	Tuple
	Dict
	CallKind // a call such as maven.artifact(...) used as a value
)

// Value is an evaluated expression.
type Value struct {
	Kind Kind
	// Str is the text of a String, Number or Bool. A String built partly from
	// values that could not be evaluated holds them as ${source}, and Unknown
	// says why; see Resolved.
	Str     string
	Items   []Value // List and Tuple
	Entries []Entry // Dict
	Call    *Call   // CallKind
	Line    int     // line of the expression's first token
	// Unknown, when not empty, says why the value, or part of it, could not
	// be evaluated. A List or Tuple with Unknown set was extended with
	// something unknown (as in KNOWN + UNRESOLVED) and holds only the known
	// items; items that could not be evaluated have Kind Unknown.
	Unknown string
	// Expr is the source text of an Unknown value.
	Expr string
}

// Entry is one key/value pair of a Dict.
type Entry struct {
	Key, Value Value
}

// Get returns the value of a Dict entry with a string key.
func (v Value) Get(key string) (Value, bool) {
	for _, e := range v.Entries {
		if e.Key.Kind == String && e.Key.Unknown == "" && e.Key.Str == key {
			return e.Value, true
		}
	}
	return Value{}, false
}

// Resolved reports whether part, a substring of the String v.Str, is free of
// unevaluated pieces.
func (v Value) Resolved(part string) bool {
	return v.Unknown == "" || !strings.Contains(part, "${")
}

// Call is a function or method call. Func is the dotted callee name
// (maven.install, jvm_artifact), or empty when the callee is not a name.
type Call struct {
	Func string
	// Target is the name the result is assigned to, as in
	// maven = use_extension(...).
	Target string
	Args   []Value
	Kwargs []Arg
	// Splat is set when the call passes *args or **kwargs, so any argument
	// may be hidden in them.
	Splat bool
	Line  int
}

// Arg is a keyword argument.
type Arg struct {
	Name  string
	Value Value
}

// Arg returns the keyword argument name or, when pos >= 0, the positional
// argument at pos. When the call passes *args or **kwargs, a missing
// argument is reported as found and Unknown.
func (c *Call) Arg(name string, pos int) (Value, bool) {
	for _, a := range c.Kwargs {
		if a.Name == name {
			return a.Value, true
		}
	}
	if pos >= 0 && pos < len(c.Args) {
		return c.Args[pos], true
	}
	if c.Splat {
		return Value{Line: c.Line, Unknown: "argument may be passed through *args or **kwargs", Expr: name}, true
	}
	return Value{}, false
}

// Skipped is a statement that was not evaluated: a block (def, if, for, ...)
// or a statement with unsupported syntax. Calls lists the dotted names called
// inside it, so a caller can warn about declarations it could not read.
type Skipped struct {
	Line   int
	Reason string
	Calls  []string
}

// File is a parsed build file.
type File struct {
	// Calls are the top-level call statements in source order, including
	// calls whose result is assigned to a name.
	Calls   []*Call
	Skipped []Skipped
}
