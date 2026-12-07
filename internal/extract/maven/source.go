package maven

import (
	"bytes"
	"encoding/xml"
	"strconv"
	"strings"
)

// InputPos is just after the opening tag when UnmarshalXML starts. Keep the
// offset too, so even a multi-line opening tag points to its first line.
type position struct {
	line int
	end  int64
}

func atStart(d *xml.Decoder) position {
	line, _ := d.InputPos()
	return position{line, d.InputOffset()}
}

func (p position) startLine(data []byte) int {
	if p.end > int64(len(data)) {
		return p.line
	}
	tag := data[:p.end]
	return p.line - bytes.Count(tag[bytes.LastIndexByte(tag, '<')+1:], []byte{'\n'})
}

func (p *property) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	p.pos = atStart(d)
	p.XMLName = start.Name
	return d.DecodeElement(&p.Value, &start)
}

// origin is where the verbose effective POM says a value was declared:
// the POM's id (group:artifact:version) and the line in that POM.
type origin struct {
	id   string
	line int
}

func parseOrigin(comment string) origin {
	id, line, _ := strings.Cut(strings.TrimSpace(comment), ", line ")
	n, _ := strconv.Atoi(strings.TrimSpace(line))
	return origin{id, n}
}

// In verbose effective POMs Maven puts the version's origin in the XML
// comment immediately after </version>. Other fields can have different owners.
// The comment after </artifactId> tells where the entry itself was declared.
func (e *entry) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	e.pos = atStart(d)
	var after string
	for {
		token, err := d.Token()
		if err != nil {
			return err
		}
		switch t := token.(type) {
		case xml.StartElement:
			after = t.Name.Local
			var field *string
			switch t.Name.Local {
			case "groupId":
				field = &e.Group
			case "artifactId":
				e.artifactLine, _ = d.InputPos()
				field = &e.Artifact
			case "version":
				field = &e.Version
			case "scope":
				field = &e.Scope
			case "type":
				field = &e.Type
			case "classifier":
				field = &e.Classifier
			case "dependencies":
				// A plugin's own dependencies.
				if err := eachChild(d, "dependency", func(child xml.StartElement) error {
					var dep entry
					err := d.DecodeElement(&dep, &child)
					e.Deps = append(e.Deps, dep)
					return err
				}); err != nil {
					return err
				}
				continue
			case "configuration":
				if err := e.decodeConfiguration(d); err != nil {
					return err
				}
				continue
			case "executions":
				if err := eachChild(d, "execution", e.decodeExecution(d)); err != nil {
					return err
				}
				continue
			default:
				if err := d.Skip(); err != nil {
					return err
				}
				continue
			}
			if err := d.DecodeElement(field, &t); err != nil {
				return err
			}
		case xml.Comment:
			switch after {
			case "version":
				e.origin = parseOrigin(string(t)).id
			case "artifactId":
				e.declared = parseOrigin(string(t))
			}
			after = ""
		case xml.EndElement:
			return nil
		}
	}
}

// eachChild calls f for every child element named name (any name if empty)
// of the element just opened, and skips other children. f must consume the
// element it is given.
func eachChild(d *xml.Decoder, name string, f func(xml.StartElement) error) error {
	for {
		token, err := d.Token()
		if err != nil {
			return err
		}
		switch t := token.(type) {
		case xml.StartElement:
			if name != "" && t.Name.Local != name {
				if err := d.Skip(); err != nil {
					return err
				}
				continue
			}
			if err := f(t); err != nil {
				return err
			}
		case xml.EndElement:
			return nil
		}
	}
}

// decodeConfiguration reads annotationProcessorPaths from a plugin's or an
// execution's <configuration>. Their elements can have any name (<path>).
func (e *entry) decodeConfiguration(d *xml.Decoder) error {
	return eachChild(d, "", func(child xml.StartElement) error {
		if child.Name.Local != "annotationProcessorPaths" {
			return d.Skip()
		}
		return eachChild(d, "", func(path xml.StartElement) error {
			var p entry
			err := d.DecodeElement(&p, &path)
			e.Paths = append(e.Paths, p)
			return err
		})
	})
}

func (e *entry) decodeExecution(d *xml.Decoder) func(xml.StartElement) error {
	return func(xml.StartElement) error {
		var id string
		var configs []entry
		err := eachChild(d, "", func(child xml.StartElement) error {
			switch child.Name.Local {
			case "id":
				return d.DecodeElement(&id, &child)
			case "configuration":
				var c entry
				err := c.decodeConfiguration(d)
				configs = append(configs, c)
				return err
			}
			return d.Skip()
		})
		// Maven names an execution without an id "default".
		id = first(id, "default")
		for _, c := range configs {
			for _, p := range c.Paths {
				p.execution = id
				e.Paths = append(e.Paths, p)
			}
		}
		return err
	}
}
