package ant

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
	"os"
	"regexp"
	"slices"
	"strings"
)

// Entities a DOCTYPE declares: <!ENTITY common SYSTEM "common.xml"> and
// &common; was the way to share a part of a build file before <import>.
// They are written out before the XML is parsed, as encoding/xml knows
// neither (#274).

const (
	maxEntityText = 8 << 20 // of a file with its entities written out
	maxEntityUses = 10000
	maxEntityNest = 20
)

type entity struct {
	text   []byte // of an internal entity
	system string // the file of an external one
}

var (
	xmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	entityDecl = regexp.MustCompile(`<!ENTITY\s+([^\s%"'<>&;]+)\s+(?:("[^"]*"|'[^']*')|(?:SYSTEM|PUBLIC\s+(?:"[^"]*"|'[^']*'))\s+("[^"]*"|'[^']*'))\s*>`)
	xmlDecl    = regexp.MustCompile(`^(?:\xef\xbb\xbf)?\s*<\?xml\s[^>]*\?>`)
)

// expander writes a file's entities out.
type expander struct {
	file     string
	entities map[string]entity
	out      bytes.Buffer
	uses     int
	// spans map offsets of out to those of the file: from out on, one for
	// one, or all to src while an entity's text goes on.
	spans    []span
	warnings []string
}

type span struct {
	out, src int64
	entity   bool
}

// expandEntities returns the text of file, data, with the entities it
// declares written out, and the offset in data of one in that text.
func expandEntities(file string, data []byte) (text []byte, source func(int64) int64, warnings []string, err error) {
	same := func(off int64) int64 { return off }
	if !bytes.Contains(data, []byte("<!ENTITY")) {
		return data, same, nil, nil
	}
	x := &expander{file: file, entities: map[string]entity{}, spans: []span{{}}}
	if err := x.write(data, 0); err != nil {
		return nil, nil, nil, err
	}
	return x.out.Bytes(), x.source, x.warnings, nil
}

func (x *expander) source(off int64) int64 {
	i, found := slices.BinarySearchFunc(x.spans, off, func(s span, off int64) int {
		return int(min(max(s.out-off, -1), 1))
	})
	if !found {
		i--
	}
	// Of spans that start at the same place the last one holds.
	for i+1 < len(x.spans) && x.spans[i+1].out == x.spans[i].out {
		i++
	}
	if s := x.spans[i]; !s.entity {
		return s.src + off - s.out
	}
	return x.spans[i].src
}

// write appends s, the text of the file itself or, at a depth over 0, of an
// entity, with the entities in it written out.
func (x *expander) write(s []byte, depth int) error {
	for pos := 0; pos < len(s); {
		i := bytes.IndexAny(s[pos:], "<&")
		if i < 0 {
			x.out.Write(s[pos:])
			break
		}
		x.out.Write(s[pos : pos+i])
		pos += i
		rest := s[pos:]
		if rest[0] == '&' {
			n, err := x.reference(rest, pos, depth, false)
			if err != nil {
				return err
			}
			pos += n
			continue
		}
		end := 0
		for open, close := range map[string]string{"<!--": "-->", "<![CDATA[": "]]>", "<?": "?>"} {
			if bytes.HasPrefix(rest, []byte(open)) {
				if end = bytes.Index(rest, []byte(close)) + len(close); end < len(close) {
					end = len(rest)
				}
			}
		}
		switch {
		case end > 0:
			x.out.Write(rest[:end])
		case depth == 0 && bytes.HasPrefix(rest, []byte("<!DOCTYPE")):
			end = x.doctype(rest)
			x.out.Write(rest[:end])
		default:
			end = tagEnd(rest)
			for at := 0; at < end; {
				j := bytes.IndexByte(rest[at:end], '&')
				if j < 0 {
					x.out.Write(rest[at:end])
					break
				}
				x.out.Write(rest[at : at+j])
				at += j
				n, err := x.reference(rest[at:end], pos+at, depth, true)
				if err != nil {
					return err
				}
				at += n
			}
		}
		pos += end
	}
	if x.out.Len() > maxEntityText {
		return fmt.Errorf("%s: its entities make more than %d MiB", x.file, maxEntityText>>20)
	}
	return nil
}

// tagEnd is the length of the tag s starts with.
func tagEnd(s []byte) int {
	var quote byte
	for i, c := range s {
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return i + 1
		}
	}
	return len(s)
}

// doctype reads the entities of the DOCTYPE s starts with, and returns its
// length. The first declaration of a name holds.
func (x *expander) doctype(s []byte) int {
	end := tagEnd(s)
	open := bytes.IndexByte(s, '[')
	if open < 0 || open > end {
		return end
	}
	depth := 0
	var quote byte
	for end = open + 1; end < len(s); end++ {
		c := s[end]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case bytes.HasPrefix(s[end:], []byte("<!--")):
			n := bytes.Index(s[end:], []byte("-->"))
			if n < 0 {
				return len(s)
			}
			end += n + 2
		case c == '<':
			depth++
		case c == '>':
			depth--
		case depth > 0 && (c == '"' || c == '\''):
			quote = c
		}
		if quote == 0 && depth < 0 {
			end++ // the > that closes the DOCTYPE
			break
		}
	}
	unquote := func(b []byte) string { return string(b[1 : len(b)-1]) }
	for _, m := range entityDecl.FindAllSubmatch(xmlComment.ReplaceAll(s[open:min(end, len(s))], nil), -1) {
		name := string(m[1])
		if _, ok := x.entities[name]; ok {
			continue
		}
		if len(m[2]) > 0 {
			x.entities[name] = entity{text: []byte(unquote(m[2]))}
		} else {
			x.entities[name] = entity{system: unquote(m[3])}
		}
	}
	return min(end, len(s))
}

// reference writes the entity s starts with, at pos of the file or of an
// entity's text, and returns the length of the reference. One that is not
// declared, or predefined, is left to the XML parser.
func (x *expander) reference(s []byte, pos, depth int, attribute bool) (int, error) {
	end := bytes.IndexByte(s, ';')
	if end < 0 {
		x.out.Write(s[:1])
		return 1, nil
	}
	name := string(s[1:end])
	e, ok := x.entities[name]
	if !ok {
		x.out.Write(s[:end+1])
		return end + 1, nil
	}
	if x.uses++; depth >= maxEntityNest || x.uses > maxEntityUses {
		return 0, fmt.Errorf("%s: its entities are nested too deeply", x.file)
	}
	if depth == 0 {
		x.spans = append(x.spans, span{int64(x.out.Len()), int64(pos), true})
		defer func() { x.spans = append(x.spans, span{int64(x.out.Len()), int64(pos + end + 1), false}) }()
	}
	text := e.text
	switch {
	case e.system != "" && attribute:
		// As Ant refuses it; nothing of a file goes into a value.
		return 0, fmt.Errorf("%s: the external entity &%s; is not permitted in an attribute", x.file, name)
	case e.system != "":
		var err error
		if text, err = x.external(name, e.system); err != nil {
			return 0, err
		}
	case attribute:
		text = bytes.ReplaceAll(bytes.ReplaceAll(text, []byte(`"`), []byte("&quot;")), []byte("'"), []byte("&apos;"))
		return end + 1, x.attribute(text, depth+1)
	}
	return end + 1, x.write(text, depth+1)
}

// attribute appends an internal entity's text in an attribute value.
func (x *expander) attribute(s []byte, depth int) error {
	for {
		i := bytes.IndexByte(s, '&')
		if i < 0 {
			x.out.Write(s)
			return nil
		}
		x.out.Write(s[:i])
		n, err := x.reference(s[i:], 0, depth, true)
		if err != nil {
			return err
		}
		if x.out.Len() > maxEntityText {
			return fmt.Errorf("%s: its entities make more than %d MiB", x.file, maxEntityText>>20)
		}
		s = s[i+n:]
	}
}

// external reads the file of an external entity, which Ant takes relative
// to the build file, also for an entity named in another's file (observed
// with Ant 1.10.15). One at a URL is not read, with a warning.
func (x *expander) external(name, system string) ([]byte, error) {
	path := strings.TrimPrefix(system, "file:")
	if rest, ok := strings.CutPrefix(path, "//"); ok && path != system {
		path = strings.TrimPrefix(rest, "localhost")
	}
	if strings.Contains(path, "://") {
		x.warnings = append(x.warnings, fmt.Sprintf("%s: the entity &%s; names a URL and was not read", x.file, name))
		return nil, nil
	}
	data, err := readfile.Read(resolvePath(x.file, path))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s: the file of the entity &%s; does not exist", x.file, name)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: the entity &%s;: %w", x.file, name, err)
	}
	return xmlDecl.ReplaceAll(toUTF8(data), nil), nil
}
