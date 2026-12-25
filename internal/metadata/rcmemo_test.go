package metadata

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// A read of the rc files that is kept is not used once a file, a file a line
// looks at or a variable of the environment is another (#244).
func TestRCMemo(t *testing.T) {
	was := rcMemoAfter
	rcMemoAfter = -1
	t.Cleanup(func() { rcMemoAfter = was })
	home := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	vars := map[string]string{"HOME": home, "WHO": "a"}
	lookup := func(name string) (string, bool) { v, ok := vars[name]; return v, ok }
	reads := func() int {
		rcMemos.Lock()
		defer rcMemos.Unlock()
		if len(rcMemos.list) == 0 {
			return 0
		}
		return int(rcMemos.list[len(rcMemos.list)-1].inputs.env["WHO"].value[0])
	}
	check := func(step, want string) {
		t.Helper()
		for range 2 {
			if got := readMavenrcOf(lookup, "linux", "/opt/none/bin/mvn").vars["MAVEN_OPTS"]; got != want {
				t.Errorf("%s: %q, want %q", step, got, want)
			}
		}
	}
	write(".mavenrc", ". ~/.other\nMAVEN_OPTS=\"$X-$WHO\"\n")
	check("no other file", "-a")
	write(".other", "X=1\n")
	check("the other file is there", "1-a")
	write(".other", "X=22\n")
	check("it has another size", "22-a")
	write(".other", "X=33\n")
	if err := os.Chtimes(filepath.Join(home, ".other"), time.Time{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	check("it has another time", "33-a")
	vars["WHO"] = "b"
	check("another variable", "33-b")
	if reads() != 'b' {
		t.Error("the last read is not kept")
	}
	write(".mavenrc", "MAVEN_OPTS=$WHO\n")
	check("another ~/.mavenrc", "b")
	if err := os.Remove(filepath.Join(home, ".mavenrc")); err != nil {
		t.Fatal(err)
	}
	check("none", "")
}

// The callers that share a kept read leave it as it was read, also when they
// run at the same time (#244).
func TestRCMemoShared(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("~/.mavenrc")
	}
	was := rcMemoAfter
	t.Cleanup(func() { rcMemoAfter = was })
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	rcMemoAfter = -1
	env, home, project := rcEvalEnv(t, "3.9.9", "g() {\n. ~/.p\nF=.s\n}\nP=x\nif true; then\n. ~/.p\nsource ~/.fn\nfi\nQ=$P\nexport R=$Q\nf\nIFS=,\nMAVEN_OPTS=$(echo a)\nMAVEN_ARGS=-Drepo.password=$Q\n. ~/.p\n", map[string]string{
		".p": "P=s3cret-244\nHOME=/none\n", ".fn": "f() {\nQ=$P\n}\n"})
	read := func() mavenrc {
		rc := readMavenrcOf(os.LookupEnv, runtime.GOOS, "")
		rc.inEnv = nil
		return rc
	}
	kept := read()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			env := defaultMavenEnv.forBuild(project, MavenLauncher{})
			env.version = "3.9.9"
			env.unmaskedSecrets(project)
			env.rc.mayExport("Q")
			RegisterSecrets(Options{HomeDir: home, ProjectDir: project, Tool: "maven", ToolVersion: "3.9.9"})
		})
	}
	wg.Wait()
	if got, text := env.unmaskedSecrets(project), redact.Text("the value is s3cret-244"); len(got) == 0 || text != "the value is ***" {
		t.Errorf("warnings %q, %s", got, text)
	}
	after := read()
	if after.reads != kept.reads {
		t.Fatal("the read is not the one kept")
	}
	rcMemos.Lock()
	rcMemos.list = nil
	rcMemos.Unlock()
	fresh := read()
	if !reflect.DeepEqual(after, fresh) {
		t.Errorf("the kept read was changed:\n%+v\nread again:\n%+v", after, fresh)
	}
}

// A sourced file of some hundred lines is read once (#244).
func TestRCMemoAfter(t *testing.T) {
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".mavenrc": "source ~/.env\n", ".env": strings.Repeat("export V=value\nfn() {\necho a\n}\n", 250)})
	vars := map[string]string{"HOME": home}
	lookup := func(name string) (string, bool) { v, ok := vars[name]; return v, ok }
	first := readMavenrcOf(lookup, "linux", "/opt/none/bin/mvn")
	if again := readMavenrcOf(lookup, "linux", "/opt/none/bin/mvn"); first.reads == nil || first.reads != again.reads {
		t.Error("read twice")
	}
}
