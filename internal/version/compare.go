// Package version implements Maven version ordering and jvmup's update policy.
package version

import (
	"cmp"
	"slices"
	"strings"
)

// Maven compares a qualifier below a nested list, and a list below a number.
// Numeric tokens are canonical decimal strings so their size is unbounded.
type kind uint8

const (
	qualifier kind = iota
	list
	number
)

type item struct {
	kind     kind
	value    string
	children []item
}

var qualifiers = []string{"alpha", "beta", "milestone", "rc", "snapshot", "", "sp"}

func qualifierRank(s string) int {
	if i := slices.Index(qualifiers, s); i >= 0 {
		return i
	}
	return len(qualifiers)
}

func token(s string, numeric, followedByDigit bool) item {
	if numeric || s == "" {
		return item{kind: number, value: strings.TrimLeft(s, "0")}
	}
	if followedByDigit {
		switch s {
		case "a":
			s = "alpha"
		case "b":
			s = "beta"
		case "m":
			s = "milestone"
		}
	}
	switch s {
	case "ga", "final", "release":
		s = ""
	case "cr":
		s = "rc"
	}
	return item{kind: qualifier, value: s}
}

func digit(c byte) bool { return c >= '0' && c <= '9' }

func parse(v string) item {
	v = strings.ToLower(v)
	root := item{kind: list}
	current := &root
	levels := []*item{current}
	descend := func() {
		current.children = append(current.children, item{kind: list})
		current = &current.children[len(current.children)-1]
		levels = append(levels, current)
	}
	start := 0
	numeric := false
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == '.' || c == '-' {
			current.children = append(current.children, token(v[start:i], numeric, false))
			start = i + 1
			if c == '-' {
				descend()
			}
			continue
		}
		nextNumeric := digit(c)
		if i > start && nextNumeric != numeric {
			if nextNumeric && len(current.children) > 0 {
				descend()
			}
			current.children = append(current.children, token(v[start:i], numeric, nextNumeric))
			descend()
			start = i
		}
		numeric = nextNumeric
	}
	if start < len(v) {
		if !numeric && len(current.children) > 0 {
			descend()
		}
		current.children = append(current.children, token(v[start:], numeric, false))
	}
	// Normalize from the deepest level up. Zeroes before a nested qualifier
	// disappear too, so 1.0.0-rc1 and 1-rc1 share the same representation.
	for _, level := range slices.Backward(levels) {
		for i := len(level.children) - 1; i >= 0; i-- {
			child := level.children[i]
			if child.value == "" && len(child.children) == 0 {
				level.children = slices.Delete(level.children, i, i+1)
			} else if child.kind != list {
				break
			}
		}
	}
	return root
}

func againstMissing(i item) int {
	switch i.kind {
	case number:
		return cmp.Compare(len(i.value), 0)
	case qualifier:
		return cmp.Compare(qualifierRank(i.value), qualifierRank(""))
	default:
		for _, child := range i.children {
			if n := againstMissing(child); n != 0 {
				return n
			}
		}
		return 0
	}
}

func compare(a, b item) int {
	if a.kind != b.kind {
		return cmp.Compare(a.kind, b.kind)
	}
	switch a.kind {
	case number:
		if n := cmp.Compare(len(a.value), len(b.value)); n != 0 {
			return n
		}
	case qualifier:
		if n := cmp.Compare(qualifierRank(a.value), qualifierRank(b.value)); n != 0 {
			return n
		}
	case list:
		for i := 0; i < max(len(a.children), len(b.children)); i++ {
			var n int
			switch {
			case i >= len(a.children):
				n = -againstMissing(b.children[i])
			case i >= len(b.children):
				n = againstMissing(a.children[i])
			default:
				n = compare(a.children[i], b.children[i])
			}
			if n != 0 {
				return n
			}
		}
		return 0
	}
	return strings.Compare(a.value, b.value)
}

// Compare returns -1, 0 or 1 using Maven 3 ComparableVersion ordering.
func Compare(a, b string) int { return compare(parse(a), parse(b)) }
