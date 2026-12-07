package gradle

import (
	"strings"
	"testing"
)

// FuzzCatalogLines checks that indexing a libs.versions.toml never panics or
// runs away on deep nesting, and that every coordinate it indexes is complete
// and points at a line of the file.
func FuzzCatalogLines(f *testing.F) {
	for _, s := range []string{
		"[versions]\nktor = \"3.2.0\"\n[libraries]\nktor-client = { module = \"io.ktor:ktor-client-core\", version.ref = \"ktor\" }\n",
		"[libraries]\nb = { group = 'g', name = \"b\", version = { strictly = \"[1.0, 2.0)\", prefer = \"1.5\" } } # c\nd = \"g:d:1!!2\"\n",
		"[plugins]\nkotlin = { id = \"org.jetbrains.kotlin.jvm\", version = \"2.1.0\" }\nshort = \"x.y:1\"\n",
		"[libraries]\na = {{{{ b = \"\\u00e9\" }}}}\r\nc = [\"x\", ]\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data string) {
		lines := strings.Count(data, "\n") + 1
		for k, line := range catalogLines(data) {
			if k.group == "" || k.artifact == "" || k.version == "" || line < 1 || line > lines {
				t.Fatalf("%+v at line %d of %d", k, line, lines)
			}
		}
	})
}

// A line of nested inline tables is indexed in linear time.
func TestCatalogDeepNesting(t *testing.T) {
	data := "[libraries]\na = " + strings.Repeat("{b = ", 200_000) + "\"x\"\nok = \"g:a:1\"\n"
	if got := catalogLines(data); len(got) != 1 || got[catalogCoordinate{group: "g", artifact: "a", version: "1"}] != 3 {
		t.Fatalf("got %v", got)
	}
}
