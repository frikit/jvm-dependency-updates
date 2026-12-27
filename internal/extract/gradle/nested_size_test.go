package gradle

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The export of a build with many projects is larger than a build file may
// be (#284).
func TestLargeExport(t *testing.T) {
	module := `{"name":":m","dependencies":[` + strings.Repeat(`{"group":"org.ex","artifact":"a","version":"1.0"},`, 200) + `{"group":"org.ex","artifact":"a","version":"1.0"}]}`
	file := filepath.Join(t.TempDir(), "model.json")
	if err := os.WriteFile(file, []byte(`{"schemaVersion":1,"tool":"gradle","root":"/b","modules":[`+strings.Repeat(module+",", 600)+module+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if e, err := readExport(file); err != nil || len(e.project.Modules) != 601 {
		t.Fatalf("export: %v", err)
	}
}
