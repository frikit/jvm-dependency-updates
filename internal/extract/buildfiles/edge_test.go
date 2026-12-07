package buildfiles

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
	"github.com/frikit/jvm-dependency-updates/internal/starlark"
)

func writeTree(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(root, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFind(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, "BUILD", "b/BUILD", "a/BUILD.bazel", "a/x.txt", ".hidden/BUILD", "a/.git/BUILD",
		"skip/me/BUILD", "skip/BUILD", "c d/BUILD", "ünï/BUILD")
	isBuild := func(name string) bool { return name == "BUILD" || name == "BUILD.bazel" }
	files, err := Find(root, isBuild, "skip/me")
	if err != nil {
		t.Fatal(err)
	}
	var rel []string
	for _, f := range files {
		rel = append(rel, Rel(root, f))
	}
	want := []string{"BUILD", "a/BUILD.bazel", "b/BUILD", "c d/BUILD", "skip/BUILD", "ünï/BUILD"}
	if !slices.Equal(rel, want) {
		t.Errorf("got %q\nwant %q", rel, want)
	}
	// A dot directory as the root itself is still read.
	files, err = Find(filepath.Join(root, ".hidden"), isBuild)
	if err != nil || len(files) != 1 {
		t.Errorf("dot root: %q, %v", files, err)
	}
	if _, err := Find(filepath.Join(root, "missing"), isBuild); err == nil {
		t.Error("missing root: no error")
	}
}

// Symbolic links (bazel-out and friends) are neither followed nor read.
func TestFindSkipsSymlinks(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, "real/BUILD", "outside/BUILD")
	if err := os.Symlink(filepath.Join(root, "outside"), filepath.Join(root, "real", "bazel-out")); err != nil {
		t.Skipf("symlinks not available: %v", err)
	}
	if err := os.Symlink(filepath.Join(root, "outside", "BUILD"), filepath.Join(root, "real", "BUILD.link")); err != nil {
		t.Fatal(err)
	}
	files, err := Find(filepath.Join(root, "real"), func(n string) bool { return strings.HasPrefix(n, "BUILD") })
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || Rel(filepath.Join(root, "real"), files[0]) != "BUILD" {
		t.Errorf("got %q", files)
	}
}

func TestFindUnreadableDir(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions are not enforced")
	}
	root := t.TempDir()
	writeTree(t, root, "a/BUILD", "locked/BUILD")
	locked := filepath.Join(root, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	files, err := Find(root, func(n string) bool { return n == "BUILD" })
	if err == nil || !os.IsPermission(err) {
		t.Errorf("got %v", err)
	}
	// Files found before the error are still returned.
	if len(files) != 1 {
		t.Errorf("files %q", files)
	}
}

func TestRel(t *testing.T) {
	root := filepath.Join("r", "o")
	if got := Rel(root, filepath.Join(root, "a", "b")); got != "a/b" {
		t.Errorf("got %q", got)
	}
	if got := Rel(root, root); got != "." {
		t.Errorf("got %q", got)
	}
	// filepath.Rel fails between a relative and an absolute path: the path
	// is returned as given.
	abs, _ := filepath.Abs("x")
	if got := Rel("rel", abs); got != abs {
		t.Errorf("got %q", got)
	}
}

func TestRepositoryCases(t *testing.T) {
	for _, tc := range []struct{ in, id, url string }{
		{"https://repo1.maven.org/maven2/", model.MavenCentral.ID, model.MavenCentral.URL},
		{"https://u:p@repo1.maven.org/maven2", model.MavenCentral.ID, model.MavenCentral.URL},
		{"https://u:p@ss@nexus.example.com/m2", "https://nexus.example.com/m2", "https://nexus.example.com/m2"},
		{"https://tok@nexus.example.com/m2?x=1", "https://nexus.example.com/m2?x=1", "https://nexus.example.com/m2?x=1"},
		{"http://nexus.example.com:8081/repo//", "http://nexus.example.com:8081/repo/", "http://nexus.example.com:8081/repo//"},
		{"file:///home/me/.m2/repository", "file:///home/me/.m2/repository", "file:///home/me/.m2/repository"},
		{"file:///C:/Users/me/.m2/repository/", "file:///C:/Users/me/.m2/repository", "file:///C:/Users/me/.m2/repository/"},
		{"${REPO_URL}", "${REPO_URL}", "${REPO_URL}"},
		{"\t https://x.invalid/m2 \r\n", "https://x.invalid/m2", "https://x.invalid/m2"},
		// An @ in the path or query of a URL with a dotted host and no port
		// stays there: the host is the one the build declared.
		{"https://nexus.example.com/m2@v2/", "https://nexus.example.com/m2@v2", "https://nexus.example.com/m2@v2/"},
		{"https://nexus.example.com/m2?x=a@b", "https://nexus.example.com/m2?x=a@b", "https://nexus.example.com/m2?x=a@b"},
		{"https://host/path@v2", "https://host/path@v2", "https://host/path@v2"},
		{"https://u:12%2Fpw@nexus.example.com/m2", "https://nexus.example.com/m2", "https://nexus.example.com/m2"},
	} {
		r, err := Repository(tc.in)
		if err != nil || r.ID != tc.id || r.URL != tc.url {
			t.Errorf("%q: got %+v, %v, want %s %s", tc.in, r, err, tc.id, tc.url)
		}
	}
	// A password with an unencoded /, ? or # moves the host net/url reads
	// (host "u", port "12"), or makes the URL unparsable: the repository is
	// refused, and the error quotes the URL without the password.
	for _, in := range []string{
		"https://u:p@host:port/m2",
		"https://u:12/34@nexus.example.com/m2",
		"https://u:pa/ss@nexus.example.com/m2",
		"https://u:p@ss/w@nexus.example.com/m2",
		"https://u:pa?ss@nexus.example.com/m2",
		"https://u:12#34@nexus.example.com/m2",
		// Refused too, though no password moved the host: an @ after a
		// host with a port cannot be told apart.
		"https://nexus.example.com:8443/m2@v2",
	} {
		r, err := Repository(in)
		if !redact.Refused(err) || r != (model.Repository{}) {
			t.Errorf("%q: got %+v, %v", in, r, err)
			continue
		}
		for _, secret := range []string{"34", "pa", "ss", "u:"} {
			if strings.Contains(err.Error(), "//"+secret) || strings.Contains(err.Error(), secret+"@") {
				t.Errorf("%q: %v", in, err)
			}
		}
	}
}

func TestRedactCases(t *testing.T) {
	for in, want := range map[string]string{
		"https://u:p@ss@host/x":                     "https://host/x",
		"see https://u:p@host and mail a@b.example": "see https://host and mail a@b.example",
		// Everything up to the last @ is userinfo, so a password with an
		// unencoded /, ? or @ goes whole; an @ in a path or query is read
		// the same way (percent-encode it there).
		"https://u:pa/ss@host/x":         "https://host/x",
		"https://u:p@ss/w@host/x":        "https://host/x",
		"https://AbC/dEf+==@host/m2":     "https://host/m2",
		"https://u:p?w#x@host/m2":        "https://host/m2",
		"https://u:12/34@host:8443/m2":   "https://host:8443/m2",
		"https://host/path@v2":           "https://v2",
		"https://host?q=a@b":             "https://b",
		"https://host/path%40v2":         "https://host/path%40v2",
		"git+ssh://git@github.com:x/y":   "git+ssh://github.com:x/y",
		"'https://a@h1' \"http://b@h2\"": "'https://h1' \"http://h2\"",
		"no url here":                    "no url here",
	} {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestKind(t *testing.T) {
	for _, tc := range [][3]string{
		{"org.scala-lang", "scala-library", model.KindScala},
		{"org.scala-lang", "scala3-library_3", model.KindScala},
		{"org.jetbrains.kotlin", "kotlin-stdlib", model.KindScala},
		{"org.clojure", "clojure", model.KindScala},
		{"org.scala-lang", "scala-reflect", model.KindLibrary},
		{"org.jetbrains.kotlin", "kotlin-stdlib-jdk8", model.KindLibrary},
		{"", "", model.KindLibrary},
	} {
		if got := Kind(tc[0], tc[1]); got != tc[2] {
			t.Errorf("Kind(%s, %s) = %s", tc[0], tc[1], got)
		}
	}
}

func TestSkippedWarnings(t *testing.T) {
	f, err := starlark.Parse("BUILD", []byte("def m():\n    maven_install(artifacts = [])\n    other()\nif x:\n    jvm_artifact(group = 'g')\n    maven_install()\nfor y in z:\n    other()\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := SkippedWarnings("BUILD", f, "maven_install", "jvm_artifact")
	if len(got) != 2 || !strings.HasPrefix(got[0], "BUILD:1: maven_install in a ") || !strings.HasPrefix(got[1], "BUILD:4: jvm_artifact in a ") {
		t.Errorf("got %q", got)
	}
	if got := SkippedWarnings("BUILD", f); got != nil {
		t.Errorf("no funcs: %q", got)
	}
}

func TestFieldsAndText(t *testing.T) {
	parse := func(src string) *starlark.Call {
		t.Helper()
		f, err := starlark.Parse("BUILD", []byte(src))
		if err != nil || len(f.Calls) != 1 {
			t.Fatalf("%q: %v", src, err)
		}
		return f.Calls[0]
	}
	src := &model.Source{File: "BUILD", Line: 1}
	for _, tc := range []struct {
		src, group, artifact, version, kind, unchecked string
	}{
		{"a('g', 'x', '1')", "g", "x", "1", model.KindLibrary, ""},
		{"a(group = 'org.clojure', artifact = 'clojure', version = '1.12.0')", "org.clojure", "clojure", "1.12.0", model.KindScala, ""},
		{"a(group = 'g', artifact = 'x')", "g", "x", "", model.KindLibrary, ""},
		{"a(artifact = 'x')", "", "x", "", model.KindLibrary, "no group"},
		{"a()", "", "", "", model.KindLibrary, "no group"},
		{"a('g', 'x', V)", "g", "x", "${V}", model.KindLibrary, "unresolved name V"},
		{"a('g', 'x', 'v' + V)", "g", "x", "v${V}", model.KindLibrary, "unresolved name V"},
		{"a('g', 1, '1')", "g", "", "1", model.KindLibrary, "not a string"},
		{"a('g', 'x', None)", "g", "x", "", model.KindLibrary, "not a string"},
		{"a(*args)", "${group}", "${artifact}", "${version}", model.KindLibrary, "argument may be passed through *args or **kwargs"},
	} {
		c := parse(tc.src)
		d := Fields(c.Arg, src)
		if d.Group != tc.group || d.Artifact != tc.artifact || d.Version != tc.version || d.Kind != tc.kind || !strings.Contains(d.UncheckedReason, tc.unchecked) || (tc.unchecked == "") != (d.UncheckedReason == "") || d.Source != src {
			t.Errorf("%s: got %+v", tc.src, d)
		}
	}
}

func TestReadINICases(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"byte order mark", "\ufeff[maven]\nrepo = x\n", `maven.repo=x@2`},
		{"crlf and continuation", "[a]\r\nk = one \\\r\n  two\r\n", `a.k=one two@2`},
		{"continuation at end of file", "[a]\nk = x\\", `a.k=x\@2`},
		{"comment chars in value", "[a]\nk = x;y#z ; c\nl = v\t# c\n", `a.k=x;y#z@2 a.l=v@3`},
		{"quoted value keeps comment chars", "[a]\nk = \"x ; y\"\n", `a.k="x@2`},
		{"empty value", "[a]\nk =\n", `a.k=@2`},
		{"keys before any section", "k = v\n", `.k=v@1`},
		{"subsection case and spaces", "[ Plugin \"Java.X\" ]\nK = v\n", `plugin "java.x".k=v@2`},
		{"text after header", "[a] trailing\nk = v\n", `a.k=v@2`},
		{"equals in value", "[a]\nurl = https://h/?a=b\n", `a.url=https://h/?a=b@2`},
		{"tabs and blank lines", "\n\t[a]\n\n\tk\t=\tv\t\n", `a.k=v@4`},
		{"comment lines", "# x = 1\n; y = 2\n[a]\n", ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := ReadINI("f", []byte(tc.in))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, x := range s {
				got = append(got, x.Section+"."+x.Key+"="+x.Value+"@"+strconv.Itoa(x.Line))
			}
			if g := strings.Join(got, " "); g != tc.want {
				t.Errorf("got  %s\nwant %s", g, tc.want)
			}
		})
	}
	if _, err := ReadINI("f", []byte("[a]\nk = v\n[b\n")); err == nil || err.Error() != "f:3: unterminated section header" {
		t.Errorf("got %v", err)
	}
	if got := Values(nil, "a", "k"); got != nil {
		t.Errorf("Values(nil) = %q", got)
	}
}
