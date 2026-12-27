package metadata

import (
	"slices"
	"strings"
	"testing"
)

// Documents in a one-byte charset are read, whatever their other text holds
// (#281). \xf6 is ö, and no UTF-8.
func TestXMLCharsets(t *testing.T) {
	for _, charset := range []string{"ISO-8859-1", "windows-1252", "iso-8859-15", "US-ASCII"} {
		head := `<?xml version="1.0" encoding="` + charset + `"?>` + "\n"
		name := strings.Repeat("J\xf6rg ", 2000) // more than one read
		p, err := decodePOM(strings.NewReader(head + "<project><developers><developer><name>" + name + "</name></developer></developers><properties><a>\xf6</a></properties><distributionManagement><relocation><artifactId>new</artifactId></relocation></distributionManagement></project>"))
		if err != nil || p.relocation == nil || p.relocation.Artifact != "new" || p.properties["a"] != "ö" {
			t.Errorf("%s: %+v, %v", charset, p, err)
		}
		if charset == "iso-8859-15" {
			continue
		}
		vs, err := decode(strings.NewReader(head + "<metadata><!-- " + name + " --><name>" + name + "</name><versioning><versions><version>1.0</version></versions></versioning></metadata>"))
		if err != nil || !slices.Equal(vs, []string{"1.0"}) {
			t.Errorf("%s: %v, %v", charset, vs, err)
		}
	}
	file := t.TempDir() + "/settings.xml"
	writeFile(t, file, `<?xml version="1.0" encoding="ISO-8859-1"?>`+"<settings><servers><server><id>corp</id><username>j\xf6rg</username><password>p\xe9</password></server></servers></settings>")
	s, err := readMavenSettings(file, t.TempDir(), true)
	if err != nil || len(s.Servers) != 1 || s.Servers[0].Username != "jörg" || s.Servers[0].Password != "pé" {
		t.Errorf("settings: %v", err)
	}
	writeFile(t, file, `<?xml version="1.0" encoding="windows-1252"?>`+"<settings><servers><server><id>corp</id><password>\x80\x92\x9f\xe9</password></server></servers></settings>")
	if s, err := readMavenSettings(file, t.TempDir(), true); err != nil || s.Servers[0].Password != "€’Ÿé" {
		t.Errorf("windows-1252 settings: %v", err)
	}
	writeFile(t, file, `<?xml version="1.0" encoding="windows-1251"?>`+"<settings><servers><server><id>corp</id><password>\xe9</password></server></servers></settings>")
	if _, err := readMavenSettings(file, t.TempDir(), true); err == nil {
		t.Error("settings in a charset jvmup does not know were read")
	}
}
