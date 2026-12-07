package maven

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
)

const extensionsXML = `<?xml version="1.0" encoding="UTF-8"?>
<extensions xmlns="http://maven.apache.org/EXTENSIONS/1.0.0">
  <extension>
    <groupId>kr.motd.maven</groupId>
    <artifactId>os-maven-plugin</artifactId>
    <version>1.7.1</version>
  </extension>
  <extension><groupId>g</groupId><artifactId>from-property</artifactId><version>${ext.version}</version></extension>
  <extension><groupId>g</groupId><artifactId>no-version</artifactId></extension>
</extensions>
`

func TestCoreExtensions(t *testing.T) {
	all := []string{
		"kr.motd.maven:os-maven-plugin:1.7.1:build::3",
		"g:from-property:${ext.version}:build:Maven property in .mvn/extensions.xml:8",
		"g:no-version::build:extension has no version:9",
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		dir   string // project root below the temporary directory
		file  string // extensions.xml the rows point to
		want  []string
	}{
		{"none", map[string]string{"pom.xml": "<project/>"}, ".", "", nil},
		{"in the project", map[string]string{".mvn/extensions.xml": extensionsXML}, ".", ".mvn/extensions.xml", all},
		{"in a directory above", map[string]string{".mvn/extensions.xml": extensionsXML, "app/pom.xml": "<project/>"}, "app", ".mvn/extensions.xml", all},
		// Maven stops at the nearest .mvn directory, even without extensions.xml.
		{"nearest .mvn wins", map[string]string{".mvn/extensions.xml": extensionsXML, "app/.mvn/maven.config": "-B"}, "app", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			writeTree(t, tmp, tc.files)
			deps, err := coreExtensions(filepath.Join(tmp, filepath.FromSlash(tc.dir)))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range deps {
				if d.Source == nil || d.Source.File != filepath.Join(tmp, filepath.FromSlash(tc.file)) {
					t.Errorf("%s source %+v", d.Artifact, d.Source)
				}
				got = append(got, fmt.Sprintf("%s:%s:%s:%s:%s:%d", d.Group, d.Artifact, d.Version, d.Kind, d.UncheckedReason, d.Source.Line))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("extensions\n got %q\nwant %q", got, tc.want)
			}
		})
	}
	tmp := t.TempDir()
	writeTree(t, tmp, map[string]string{".mvn/extensions.xml": "<extensions><extension>"})
	if _, err := coreExtensions(tmp); err == nil {
		t.Error("invalid extensions.xml: no error")
	}
}
