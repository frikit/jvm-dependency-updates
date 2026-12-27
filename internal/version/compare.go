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
	rank     int // of a qualifier
	children []item
}

var qualifiers = []string{"alpha", "beta", "milestone", "rc", "snapshot", "", "sp"}

// qualifierRank is the place of s in Maven's order; the ranks are even, so
// that Order has room between them.
func qualifierRank(s string) int {
	if i := slices.Index(qualifiers, s); i >= 0 {
		return 2 * i
	}
	return 2 * len(qualifiers)
}

// The ranks Order gives the names of pre-releases that Maven does not know:
// dev below every other pre-release, the others (preview, eap, ea, snap, ...)
// between a milestone and a release candidate, where Gradle has them too.
var (
	devRank        = qualifierRank("alpha") - 1
	preReleaseRank = qualifierRank("milestone") + 1
)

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
	return item{kind: qualifier, value: s, rank: qualifierRank(s)}
}

// preRelease returns the rank Order gives qualifier s, which may hold more
// than a word (_rc, ea+), when a word in it names a pre-release.
func preRelease(s string, followedByDigit bool) (rank int, ok bool) {
	for _, loc := range words.FindAllStringIndex(s, -1) {
		word := s[loc[0]:loc[1]]
		numbered := word
		if followedByDigit && loc[1] == len(s) {
			numbered += "1"
		}
		if !preReleaseWord(numbered, true) {
			continue
		}
		switch known := token(word, false, true).value; {
		case known == "dev":
			return devRank, true
		case slices.Contains(qualifiers, known):
			return qualifierRank(known), true
		}
		return preReleaseRank, true
	}
	return 0, false
}

func digit(c byte) bool { return c >= '0' && c <= '9' }

// parse reads v as Maven does. ranked gives the names of pre-releases that
// Maven does not know the rank Order has for them, up to the build metadata,
// which names none (IsPreRelease).
func parse(v string, ranked bool) item {
	v = strings.ToLower(v)
	names := 0
	if ranked {
		if names = strings.IndexByte(v, '+'); names < 0 {
			names = len(v)
		}
	}
	add := func(level *item, start int, i item, followedByDigit bool) {
		if start < names && i.kind == qualifier {
			if rank, ok := preRelease(i.value, followedByDigit); ok {
				i.rank = rank
			}
		}
		level.children = append(level.children, i)
	}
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
			add(current, start, token(v[start:i], numeric, false), false)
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
			add(current, start, token(v[start:i], numeric, nextNumeric), nextNumeric)
			descend()
			start = i
		}
		numeric = nextNumeric
	}
	if start < len(v) {
		if !numeric && len(current.children) > 0 {
			descend()
		}
		add(current, start, token(v[start:], numeric, false), false)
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
		return cmp.Compare(i.rank, qualifierRank(""))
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
		if n := cmp.Compare(a.rank, b.rank); n != 0 {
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
func Compare(a, b string) int { return compare(parse(a, false), parse(b, false)) }

// Order is Compare for choosing an update. It puts every pre-release below
// its release, also one named preview, dev, eap, snap or the like, which
// Maven takes for an unknown qualifier and sorts above it. Gradle and
// coursier sort them below too (checked with Gradle 9.9.4 and coursier
// 2.1.24), dev lowest and the others before a release candidate. A leading v
// makes no difference (1.2.3 -> v1.2.4), but between two versions that are
// otherwise equal.
func Order(a, b string) int {
	if n := compare(parse(trimV(a), true), parse(trimV(b), true)); n != 0 {
		return n
	}
	return Compare(a, b)
}
