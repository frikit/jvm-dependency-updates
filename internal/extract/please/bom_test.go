package please

import (
	"strings"
	"testing"
)

// A byte order mark at the start of .plzconfig or a BUILD file hides
// neither the first section nor the first rule.
func TestByteOrderMark(t *testing.T) {
	const bom = "\xef\xbb\xbf"
	p := extractDir(t, map[string]string{
		".plzconfig": bom + "[java]\r\ndefaultmavenrepo = https://legacy.example.com/m2\r\n",
		"BUILD":      bom + "maven_jar(name = \"a\", id = \"a:b:1\")\r\n",
	})
	if got := render(p); got != "BUILD [https://legacy.example.com/m2]\n  a:b:1 @1" {
		t.Errorf("got\n%s", got)
	}
	if len(p.Warnings) != 0 || strings.Contains(strings.Join(p.Warnings, ""), "skipped") {
		t.Errorf("warnings %q", p.Warnings)
	}
}
