package ant

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

// Ant expands coords before it splits it, and reads lines of any length; a
// text it cannot split makes an unchecked row, not a failed build (#274).
func TestCoordinatesInProperties(t *testing.T) {
	p := extractDir(t, map[string]string{
		"build.xml": `<project xmlns:resolver="antlib:org.apache.maven.resolver.ant">
  <property name="g" value="com.example:lib:1.0"/>
  <property name="ga" value="com.example:other"/>
  <resolver:dependencies>
    <resolver:dependency coords="${g}"/>
    <resolver:dependency coords="${ga}:2.0:test"/>
    <resolver:dependency coords="${unknown}"/>
    <resolver:dependency coords="a:b"/>
    <resolver:dependency version="1"/>
  </resolver:dependencies>
  <resolver:dependencies file="deps.txt"/>
</project>`,
		"deps.txt": "x:first:1 # " + strings.Repeat("long ", 20000) + "\nnot coordinates\n${g}\n",
	})
	const form = " unchecked=not of the form <groupId>:<artifactId>:<version>[[:<type>[:<classifier>]]:<scope>]"
	equal(t, "dependencies", summaries(module(t, p, "build.xml")), []string{
		"com.example:lib:1.0", "com.example:other:2.0 scope=test",
		":${unknown}: unchecked=unresolved property ${unknown}", ":a:b:" + form, "::1 unchecked=no groupId or artifactId",
		"x:first:1", ":not coordinates:" + form, "com.example:lib:1.0",
	})
}

// The answers of Ant 1.10.15: files relative to the build file, also from
// another entity's file, the first declaration of a name, and nothing read
// in a comment (#274).
func TestEntities(t *testing.T) {
	p := extractDir(t, map[string]string{
		"build.xml": `<?xml version="1.0"?>
<!DOCTYPE project [
  <!-- <!ENTITY common SYSTEM "none.xml"> ]> -->
  <!ENTITY common SYSTEM "sub/common.xml">
  <!ENTITY more PUBLIC "x" "file:./sub/more.xml">
  <!ENTITY v "1.2">
  <!ENTITY v "9">
  <!ENTITY inline "<dependency coords='a:inline:&v;'/>">
]>
<project>
<!-- &common; -->
<dependencies>
&common;
&inline;
<dependency coords="a:own:&v;&amp;"/>
</dependencies>
</project>`,
		"sub/common.xml": "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?>\n<!-- \xe9 -->\n<dependency coords=\"a:common:&v;\"/>\n&more;",
		"sub/more.xml":   `<dependency coords="a:more:3"/>`,
	})
	m := module(t, p, "build.xml")
	equal(t, "dependencies", summaries(m), []string{"a:common:1.2", "a:more:3", "a:inline:1.2", "a:own:1.2&"})
	var lines []int
	for _, d := range m.Dependencies {
		lines = append(lines, d.Source.Line)
	}
	if want := []int{13, 13, 14, 15}; len(lines) != 4 || lines[0] != want[0] || lines[1] != want[1] || lines[2] != want[2] || lines[3] != want[3] {
		t.Errorf("lines %v, want %v", lines, want)
	}
}

func TestEntityErrors(t *testing.T) {
	bomb := `<!ENTITY a0 "xxxxxxxxxx">`
	for i := 1; i < 12; i++ {
		prev := "&a" + string(rune('0'+(i-1)%10)) + strings.Repeat("x", (i-1)/10) + ";"
		bomb += `<!ENTITY a` + string(rune('0'+i%10)) + strings.Repeat("x", i/10) + ` "` + strings.Repeat(prev, 10) + `">`
	}
	for _, tc := range []struct{ name, declared, body, want string }{
		{"missing file", `<!ENTITY e SYSTEM "none.xml">`, "&e;", "build.xml: the file of the entity &e; does not exist"},
		{"external in an attribute", `<!ENTITY e SYSTEM "secret.txt">`, `<property name="p" value="&e;"/>`, "build.xml: the external entity &e; is not permitted in an attribute"},
		{"external in an entity of an attribute", `<!ENTITY e SYSTEM "secret.txt"><!ENTITY f "&e;">`, `<property name="p" value="&f;"/>`, "build.xml: the external entity &e; is not permitted in an attribute"},
		{"itself", `<!ENTITY e "&e;">`, "&e;", "build.xml: its entities are nested too deeply"},
		{"itself in an attribute", `<!ENTITY e "&e;">`, `<property name="&e;"/>`, "build.xml: its entities are nested too deeply"},
		{"many", bomb, "&a1x;", "build.xml: its entities "},
		{"many in an attribute", bomb, `<property name="p" value="&a1x;"/>`, "build.xml: its entities "},
		{"a folder", `<!ENTITY e SYSTEM ".">`, "&e;", "build.xml: the entity &e;: "},
		{"not declared", `<!ENTITY e "x">`, "\n&other;", "build.xml:2: invalid character entity &other;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, map[string]string{"build.xml": "<!DOCTYPE project [" + tc.declared + "]><project>" + tc.body + "<dependencies/></project>", "secret.txt": "S3cret"})
			_, err := Extractor{}.Extract(context.Background(), dir, extract.Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "S3cret") {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
	p := extractDir(t, map[string]string{"build.xml": `<!DOCTYPE project [<!ENTITY e SYSTEM "https://repo.example/common.xml">]><project>&e;<dependencies><dependency coords="a:b:1"/></dependencies></project>`})
	if len(p.Warnings) != 1 || !strings.HasSuffix(p.Warnings[0], "build.xml: the entity &e; names a URL and was not read") {
		t.Errorf("warnings %q", p.Warnings)
	}
	// Ends of a file that is cut anywhere.
	doc := `<!DOCTYPE p [<!-- c --><!ENTITY e "<a b='1'/>">]><p x="&e;"><![CDATA[&e;]]>&e;<?i?></p>`
	for i := range doc {
		file := filepath.Join(t.TempDir(), "x.xml")
		if err := os.WriteFile(file, []byte(doc[:i]), 0o600); err != nil {
			t.Fatal(err)
		}
		readXML(file)
	}
}
