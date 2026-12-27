package ant

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

// node is one XML element. Names are local names: Ant matches nested
// elements by name whatever their namespace prefix.
type node struct {
	space, name string
	attrs       map[string]string
	children    []*node
	parent      *node
	line        int
	// offset is where the element starts in its file: the order of
	// elements within one file.
	offset int64
	// warnings are what of the file could not be read, on its root element.
	warnings []string
}

func (n *node) attr(name string) string { return n.attrs[name] }

func (n *node) within(names ...string) bool {
	for p := n.parent; p != nil; p = p.parent {
		for _, name := range names {
			if p.name == name {
				return true
			}
		}
	}
	return false
}

var encodingDecl = regexp.MustCompile(`^\s*<\?xml[^>]*encoding\s*=\s*["']([A-Za-z0-9._-]+)["']`)

func singleByte(label string) bool {
	switch strings.ToLower(label) {
	case "iso-8859-1", "iso8859-1", "latin1", "l1", "iso_8859-1", "windows-1252", "cp1252", "us-ascii", "ascii":
		return true
	}
	return false
}

// toUTF8 converts a document in a single-byte encoding, common in Ant
// builds, up front, so that offsets and lines stay exact.
func toUTF8(data []byte) []byte {
	if m := encodingDecl.FindSubmatch(data); m != nil && singleByte(string(m[1])) && !utf8.Valid(data) {
		var b strings.Builder
		for _, c := range data {
			b.WriteRune(rune(c))
		}
		return []byte(b.String())
	}
	return data
}

// readXML parses file into a tree.
func readXML(file string) (*node, error) {
	data, err := readfile.Read(file)
	if err != nil {
		return nil, err
	}
	written := toUTF8(data)
	data, source, warnings, err := expandEntities(file, written)
	if err != nil {
		return nil, err
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	d.CharsetReader = func(label string, r io.Reader) (io.Reader, error) {
		if singleByte(label) {
			return r, nil
		}
		return nil, fmt.Errorf("unsupported encoding %q", label)
	}
	root := &node{}
	cur := root
	count := lineCounter(written)
	lineAt := func(off int64) int { return count(source(off)) }
	for {
		off := d.InputOffset()
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var syntax *xml.SyntaxError
			if errors.As(err, &syntax) {
				err = errors.New(syntax.Msg)
			}
			return nil, fmt.Errorf("%s:%d: %v", file, lineAt(d.InputOffset()), err)
		}
		switch t := token.(type) {
		case xml.StartElement:
			start := off
			if i := bytes.IndexByte(data[off:], '<'); i >= 0 {
				start += int64(i)
			}
			n := &node{space: t.Name.Space, name: t.Name.Local, parent: cur, attrs: map[string]string{}, line: lineAt(start), offset: start}
			for _, a := range t.Attr {
				if a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns" {
					continue
				}
				if _, dup := n.attrs[a.Name.Local]; !dup {
					n.attrs[a.Name.Local] = a.Value
				}
			}
			cur.children = append(cur.children, n)
			cur = n
		case xml.EndElement:
			cur = cur.parent
		}
	}
	if len(root.children) == 0 {
		return nil, fmt.Errorf("%s: no XML element", file)
	}
	root.children[0].warnings = warnings
	return root.children[0], nil
}

// lineCounter returns the 1-based line of increasing offsets in data.
func lineCounter(data []byte) func(int64) int {
	var pos int64
	line := 1
	return func(off int64) int {
		if off > int64(len(data)) {
			off = int64(len(data))
		}
		if off > pos {
			line += bytes.Count(data[pos:off], []byte{'\n'})
			pos = off
		}
		return line
	}
}
