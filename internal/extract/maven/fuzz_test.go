package maven

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzReadProject checks that reading help:effective-pom output never
// panics, gives the same project twice, and that every module it returns
// has a name.
func FuzzReadProject(f *testing.F) {
	for _, s := range []string{
		pluginHead + `<dependencies><dependency><groupId>g</groupId><artifactId>a</artifactId><version>1</version><!-- demo:app:1, line 2 --></dependency></dependencies>
<build><plugins><plugin><artifactId>maven-compiler-plugin</artifactId><version>3</version><configuration><annotationProcessorPaths><path><groupId>p</groupId><artifactId>q</artifactId><version>1</version></path></annotationProcessorPaths></configuration>
<executions><execution><configuration/></execution></executions></plugin></plugins></build></project>`,
		`<projects><project><groupId>demo</groupId><artifactId>a</artifactId><version>1</version></project><project/></projects>`,
		`<project><dependencyManagement><dependencies><dependency><type>pom</type><scope>import</scope></dependency>`,
		`<project><build><plugins><plugin><dependencies><dependency><version>${x}</version></dependency></dependencies></plugin></plugins></build></project>`,
	} {
		f.Add(s)
	}
	root := f.TempDir()
	if err := os.WriteFile(filepath.Join(root, "pom.xml"), []byte(pluginHead+"</project>"), 0o644); err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, effective string) {
		p, err := readProject(root, "", "", strings.NewReader(effective))
		if err != nil {
			return
		}
		again, err := readProject(root, "", "", strings.NewReader(effective))
		if err != nil {
			t.Fatalf("second read failed: %v", err)
		}
		a, _ := json.Marshal(p)
		b, _ := json.Marshal(again)
		if string(a) != string(b) {
			t.Fatalf("not deterministic:\n%s\n%s", a, b)
		}
		for _, m := range p.Modules {
			if m.Name == "" {
				t.Fatalf("module without a name: %s", a)
			}
		}
	})
}

// Truncated or malformed effective POMs are errors, not empty projects.
func TestReadProjectMalformed(t *testing.T) {
	root := t.TempDir()
	for _, in := range []string{
		"",
		"<project><dependencies><dependency><groupId>g",
		"<project><build><plugins><plugin><configuration><annotationProcessorPaths><path>",
		"<project><build><plugins><plugin><executions><execution>",
		"<project><build><plugins><plugin><dependencies><dependency></x>",
		"<projects><project></projects>",
	} {
		if p, err := readProject(root, "", "", strings.NewReader(in)); err == nil {
			t.Errorf("%q: no error, got %+v", in, p)
		}
	}
}
