package maven

import (
	"bytes"
	"encoding/xml"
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

// In verbose effective POMs Maven puts the version's origin in the XML
// comment immediately after </version>. Other fields can have different owners.
func (e *entry) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	e.pos = atStart(d)
	var afterVersion bool
	for {
		token, err := d.Token()
		if err != nil {
			return err
		}
		switch t := token.(type) {
		case xml.StartElement:
			afterVersion = t.Name.Local == "version"
			var field *string
			switch t.Name.Local {
			case "groupId":
				field = &e.Group
			case "artifactId":
				field = &e.Artifact
			case "version":
				field = &e.Version
			case "scope":
				field = &e.Scope
			case "type":
				field = &e.Type
			case "classifier":
				field = &e.Classifier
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
			if afterVersion {
				e.origin, _, _ = strings.Cut(strings.TrimSpace(string(t)), ", line ")
				afterVersion = false
			}
		case xml.EndElement:
			return nil
		}
	}
}
