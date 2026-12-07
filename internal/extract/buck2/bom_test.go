package buck2

import (
	"strings"
	"testing"
)

// A byte order mark at the start of .buckconfig or a BUCK file hides
// neither the first section nor the first rule.
func TestByteOrderMark(t *testing.T) {
	const bom = "\xef\xbb\xbf"
	p := extractDir(t, map[string]string{
		".buckconfig": bom + "[http]\r\n  maven_repo = https://legacy.example.com/m2\r\n",
		"BUCK":        bom + "remote_file(name = \"a\", url = \"mvn:a:b:jar:1\")\r\n",
	})
	if got := render(p); got != "BUCK [https://legacy.example.com/m2]\n  a:b:1 @1" {
		t.Errorf("got\n%s", got)
	}
	if len(p.Warnings) != 0 || strings.Contains(strings.Join(p.Warnings, ""), "skipped") {
		t.Errorf("warnings %q", p.Warnings)
	}
}
