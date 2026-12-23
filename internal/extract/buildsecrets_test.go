package extract

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// The environment variables and system properties that build code reads
// by a literal name, in Scala, Groovy, Kotlin and Java (#61).
func TestReadNames(t *testing.T) {
	src := `ThisBuild / version := sys.env("A_PW") + sys.env.get("B") + sys.env.getOrElse("C", "x")
val d = scala.util.Properties.envOrElse("D", "") + Properties.envOrNone("E")
def f = System.getenv("F") + System.getenv().get("G") + System.getenv()['H'] + System.getenv( 'I' )
password = providers.environmentVariable("J").get()
def k = Task { Task.env("K") + Task.env.get("L") + T.env("M") }
val p = sys.props("corp.pw") + sys.props.get("p2") + System.getProperty("p3") + providers.systemProperty("p4").get() + Properties.propOrElse("p5", "")
val n = sys.env(name) // not literal
val m = mysys.env("NOT")`
	env, props := ReadNames([]byte(src + "\n" + src))
	if want := []string{"A_PW", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K", "L", "M"}; !reflect.DeepEqual(env, want) {
		t.Errorf("env %q, want %q", env, want)
	}
	if want := []string{"corp.pw", "p2", "p3", "p4", "p5"}; !reflect.DeepEqual(props, want) {
		t.Errorf("props %q, want %q", props, want)
	}
}

// What build code read is masked, but not an existing path, a URL without
// credentials, or a value too short to be one; a URL with a token in its
// query is (#61).
func TestMaskReadValues(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	dir := t.TempDir()
	t.Setenv("JVMUP_T_PW", "Read-Valu3-61")
	t.Setenv("JVMUP_T_DIR", dir)
	t.Setenv("JVMUP_T_URL", "https://repo.example/m2")
	t.Setenv("JVMUP_T_TOKEN_URL", "https://repo.example/m2?k=Qu3ry-Valu3")
	t.Setenv("JVMUP_T_SHORT", "abc")
	MaskReadValues([]string{"JVMUP_T_PW", "JVMUP_T_DIR", "JVMUP_T_URL", "JVMUP_T_TOKEN_URL", "JVMUP_T_SHORT", "JVMUP_T_UNSET"},
		[]string{"corp.pw", "corp.none"}, map[string]string{"corp.pw": "Prop-Valu3-61", "other": "Other-Valu3-61"})
	in := "Read-Valu3-61 Prop-Valu3-61 Other-Valu3-61 " + dir + " https://repo.example/m2 https://repo.example/m2?k=Qu3ry-Valu3 abc"
	want := "*** *** Other-Valu3-61 " + dir + " https://repo.example/m2 *** abc"
	if got := redact.Values(in); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A secret that equals the name of a file where jvmup runs is masked; an
// absolute path that exists and a URL whose path holds no token are not
// (#76). Of a URL with a token in its path, only the
// token is masked, also where it is printed alone or percent-encoded, and
// the base64 of the whole URL (#101).
func TestMaskValuesFileNameAndURLPath(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	cwd := t.TempDir()
	t.Chdir(cwd)
	const name = "Fil3-Nam3-Secret-76"
	if err := os.WriteFile(filepath.Join(cwd, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pathURL := "https://dl.example/AbCd1234EfGh5678/org/repo/maven/"
	encodedURL := "https://dl.example/Xy9w8V7u%366t5s/maven/"
	plain := []string{cwd, "https://repo.example/artifactory/libs-release-local", "https://repo.example/content/groups/public/",
		"https://repo.example:8443", "https://repo.example/maven-releases-2024/"}
	MaskValues(append([]string{name, pathURL, encodedURL, filepath.Join("relative", "Rel-Path-Valu3-76")}, plain...)...)
	encoded := base64.StdEncoding.EncodeToString([]byte(pathURL)) + " " + base64.StdEncoding.EncodeToString([]byte("https://dl.example/Xy9w8V7u66t5s/maven/"))
	in := name + " " + pathURL + "com/example/ " + encodedURL + " Xy9w8V7u66t5s AbCd1234EfGh5678 " + encoded + " " + filepath.Join("relative", "Rel-Path-Valu3-76") + " " + strings.Join(plain, " ")
	want := "*** https://dl.example/***/org/repo/maven/com/example/ https://dl.example/***/maven/ *** *** *** *** *** " + strings.Join(plain, " ")
	if got := redact.Values(in); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

// A path segment that mixes letters and digits as a random string does
// may be a token; the words and numbers of repository paths are not
// (#76, #101).
func TestTokenSegment(t *testing.T) {
	for s, want := range map[string]bool{
		"AbCd1234EfGh5678": true, "0123456789abcdef0123456789abcdef": true, "jp_0a1b2c3d4e5f6g7h8i9j": true, "jp_0123456789abcdefgh": false,
		"AbCd1234EfGh567": true, "a8F3k2Lq9Z": true, "550e8400-e29b-41d4-a716-446655440000": true, "abcdefghijklmnopqrstuvw1": true,
		"maven2": false, "libs-release-local": false, "maven-releases-2024": false, "release-20240101-final": false,
		"releases20240101": false, "log4j2": false, "x86_64": false, "v1alpha2": false, "a8F3k2Lq9": false,
		"abcdefghijklmnopqrstuvwxyz": false, "Ab%2F1234EfGh5678": false, "": false,
		// Ordinary segments a looser rule would take (#117): dated names,
		// JDK builds, GitHub Packages owners.
		"snapshot20240101": false, "jdk8u202": false, "GoogleCloudPlatform": false, "IntelliJ-Plugins": false,
		// Tokens the rule misses, as documented (#117): one change in 16 to
		// 23 characters looks like releases20240101 above, letters only like
		// a name, and fewer than 10 characters like v1alpha2.
		"0123456789abcdefgh": false, "lNoKuBhIqvqOtLbX": false, "a8F3k2Lq": false,
	} {
		if got := tokenSegment(s); got != want {
			t.Errorf("tokenSegment(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestUnreportedNote(t *testing.T) {
	if n := UnreportedNote("sbt", false); !strings.HasPrefix(n, "jvmup: sbt failed before it reported") || !strings.HasSuffix(n, "secret\n") {
		t.Errorf("note %q", n)
	}
	if n := UnreportedNote("Gradle", true); !strings.HasPrefix(n, "jvmup: Gradle was stopped before it reported") {
		t.Errorf("note %q", n)
	}
}

// The line for a run whose report could not all be read (#130).
func TestUnreadNote(t *testing.T) {
	if n := UnreadNote("Gradle"); !strings.HasPrefix(n, "jvmup: Gradle reported the repository credentials it resolved, but jvmup could not read all of them;") || !strings.HasSuffix(n, "secret\n") {
		t.Errorf("note %q", n)
	}
}

// An absolute path that exists with a version in place of the unknown one,
// such as the folder of the Mill that runs, is not masked, whole or by its
// parts; one that does not exist, or exists only with a name that is no
// version in that place, is (#149). Before, only 1.0.0 was tried, so the
// path with the real version was masked, and its tail on its own.
func TestMaskAroundVersionPath(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	root := t.TempDir()
	for _, d := range []string{"mill/1.4.1/bin-launcher", "other/latest/other-launcher", "twice/m-1.4.1/1.4.1-jars"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sep := string(filepath.Separator)
	mill := []string{filepath.Join(root, "mill") + sep, sep + "bin-launcher"}
	other := []string{filepath.Join(root, "other") + sep, sep + "other-launcher"}
	twice := []string{filepath.Join(root, "twice", "m-"), sep, "-jars"}
	gone := []string{filepath.Join(root, "gone") + sep, sep + "gone-launcher"}
	for _, parts := range [][]string{mill, other, twice, gone} {
		MaskAroundVersion(parts...)
	}
	shown := strings.Join(mill, "1.4.1") + " " + strings.Join(twice, "1.4.1")
	if got := redact.Values(shown); got != shown {
		t.Errorf("got  %q\nwant %q", got, shown)
	}
	// latest is no version: the path is taken as one that does not exist.
	for s, want := range map[string]string{strings.Join(other, "1.4.1"): "***", strings.Join(gone, "1.4.1"): "***", strings.Join(other, "latest"): other[0] + "latest***"} {
		if got := redact.Values(s); got != want {
			t.Errorf("%q: got %q, want %q", s, got, want)
		}
	}
	if !versionPath([]string{filepath.Join(root, "twice", "m-"), sep, "-jars"}) || versionPath([]string{filepath.Join(root, "twice", "m-"), sep + "x-", "-jars"}) {
		t.Error("versionPath")
	}
}

// A path whose folder name differs in case from the value only (Mill-1.4.1
// for mill-$MILL_VERSION) is one that exists on a file system that ignores
// case, as macOS and Windows do by default, and is not masked there; on
// one that does not ignore case it does not exist, and is masked (#159).
// Before, names were compared in case, so it was masked everywhere.
func TestMaskAroundVersionPathCase(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "Mill-1.4.1", "Bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(root, "mill-1.4.1", "bin"))
	folds := err == nil
	sep := string(filepath.Separator)
	parts := []string{filepath.Join(root, "mill-"), sep + "bin"}
	if got := versionPath(parts); got != folds {
		t.Errorf("versionPath = %v, file system ignores case: %v", got, folds)
	}
	// A case equivalent of another length (ſ for s, two bytes for one).
	if err := os.MkdirAll(filepath.Join(root, "ſ-2.0.1"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = os.Stat(filepath.Join(root, "s-2.0.1"))
	if got, want := versionPath([]string{filepath.Join(root, "s-"), ""}), err == nil; got != want {
		t.Errorf("long s: versionPath = %v, file system folds it: %v", got, want)
	}
	MaskAroundVersion(parts...)
	path := strings.Join(parts, "1.4.1")
	want := "***"
	if folds {
		want = path
	}
	if got := redact.Values(path); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A value known but for a version is masked with any version in place,
// and each part of 6 characters or more on its own; not a URL that
// secretParts leaves out, nor parts too short together (#130).
func TestMaskAroundVersion(t *testing.T) {
	redact.ForgetSecrets()
	t.Cleanup(redact.ForgetSecrets)
	MaskAroundVersion("Abc12", "Xyz34")
	MaskAroundVersion("Long-Head-130/", "/x")
	MaskAroundVersion("https://repo.example/mill/", "/")
	MaskAroundVersion("ab", "cd")
	MaskAroundVersion("Only-Valu3-130")
	in := "Abc121.0.6Xyz34 Long-Head-130/0.12.17/x Long-Head-130/ https://repo.example/mill/1.0.6/ ab1.0.6cd Only-Valu3-130 Abc12"
	want := "*** *** *** https://repo.example/mill/1.0.6/ ab1.0.6cd *** Abc12"
	if got := redact.Values(in); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
