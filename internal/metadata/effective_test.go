package metadata

import (
	"errors"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestSplitMavenArgs(t *testing.T) {
	for _, tc := range []struct {
		in, goos string
		quotes   bool
		values   []string
		raws     []string
	}{
		{"", "linux", false, nil, nil},
		{"  -B\t-s  a.xml \n", "linux", false, []string{"-B", "-s", "a.xml"}, []string{"-B", "-s", "a.xml"}},
		// The Unix mvn script before 3.10.1 does not remove quotes, and
		// splits at $IFS only.
		{`-s "a b.xml"`, "darwin", false, []string{"-s", `"a`, `b.xml"`}, []string{"-s", `"a`, `b.xml"`}},
		{"-Dx=a\u00a0b\r", "linux", false, []string{"-Dx=a\u00a0b\r"}, []string{"-Dx=a\u00a0b\r"}},
		// That of 3.10.1 and later groups with single or double quotes and
		// removes them; a quoted part may be empty or sit inside a word, an
		// unclosed quote runs to the end (Maven 3.10.3: the file "/a b/s.xml")
		// (#70).
		{`-s "/a b/s.xml" -B`, "linux", true, []string{"-s", "/a b/s.xml", "-B"}, []string{"-s", `"/a b/s.xml"`, "-B"}},
		{"-gs '/c d'\"/e\"f.xml\t-Dx=''\n-Dy=\"it's\" '-Dz=1 \"2\"'", "darwin", true,
			[]string{"-gs", "/c d/ef.xml", "-Dx=", "-Dy=it's", `-Dz=1 "2"`},
			[]string{"-gs", `'/c d'"/e"f.xml`, "-Dx=''", `-Dy="it's"`, `'-Dz=1 "2"'`}},
		{`-Dx="a b`, "linux", true, []string{"-Dx=a b"}, []string{`-Dx="a b`}},
		{`""`, "linux", true, []string{""}, []string{`""`}},
		{`-s "C:\My Settings\s.xml" -B`, "windows", false, []string{"-s", `C:\My Settings\s.xml`, "-B"}, []string{"-s", `"C:\My Settings\s.xml"`, "-B"}},
		{`--settings="C:\a b\s.xml"`, "windows", false, []string{`--settings=C:\a b\s.xml`}, []string{`--settings="C:\a b\s.xml"`}},
		{`-Dx=""  -B`, "windows", false, []string{"-Dx=", "-B"}, []string{`-Dx=""`, "-B"}},
		// mvn.cmd puts MAVEN_ARGS on the java command line whatever the
		// version.
		{`-s 'a b.xml'`, "windows", true, []string{"-s", "'a", "b.xml'"}, []string{"-s", "'a", "b.xml'"}},
	} {
		var values, raws []string
		for _, a := range splitMavenArgs(tc.in, tc.goos, tc.quotes) {
			values = append(values, a.value)
			raws = append(raws, a.raw)
		}
		if !reflect.DeepEqual(values, tc.values) || !reflect.DeepEqual(raws, tc.raws) {
			t.Errorf("splitMavenArgs(%q, %s, %v) = %q %q, want %q %q", tc.in, tc.goos, tc.quotes, values, raws, tc.values, tc.raws)
		}
	}
}

// Where -s and -gs come from decides what jvmup passes to Maven: options in
// MAVEN_ARGS are passed on the command line (Maven before 3.9 ignores
// MAVEN_ARGS) and taken out of MAVEN_ARGS; options in .mvn/maven.config are
// left to Maven; the default files are never named.
func TestMavenSettingsProvenance(t *testing.T) {
	noMvn := func(string) (string, error) { return "", errors.New("not found") }
	for _, tc := range []struct {
		name       string
		config     string
		mavenArgs  string
		goos       string
		version    string
		user       string // relative to the build, "" for the default
		userFrom   string
		globalFrom string
		args       []string // relative paths are made absolute
		rest       string
	}{
		{name: "nothing named"},
		{name: "maven.config only", config: "-s\nci.xml\n", user: "ci.xml", userFrom: ".mvn/maven.config"},
		{name: "maven.config before 3.9", config: "-s ci.xml\n", version: "3.8.8", user: "ci.xml", userFrom: ".mvn/maven.config"},
		{name: "attached values in MAVEN_ARGS", mavenArgs: "-sfast.xml -B -gs=g.xml", user: "fast.xml", userFrom: "MAVEN_ARGS",
			globalFrom: "MAVEN_ARGS", args: []string{"-s", "fast.xml", "-gs", "g.xml"}, rest: "-B"},
		{name: "MAVEN_ARGS only", mavenArgs: "-B -s fast.xml -ntp", user: "fast.xml", userFrom: "MAVEN_ARGS",
			args: []string{"-s", "fast.xml"}, rest: "-B -ntp"},
		{name: "MAVEN_ARGS wins over maven.config", config: "-s ci.xml\n", mavenArgs: "--settings=fast.xml",
			user: "fast.xml", userFrom: "MAVEN_ARGS", args: []string{"-s", "fast.xml"}},
		{name: "first -s in MAVEN_ARGS wins, all are taken out", mavenArgs: "-s a.xml -X --settings b.xml", user: "a.xml", userFrom: "MAVEN_ARGS",
			args: []string{"-s", "a.xml"}, rest: "-X"},
		{name: "global settings", mavenArgs: "-gs g.xml -Pci", globalFrom: "MAVEN_ARGS", args: []string{"-gs", "g.xml"}, rest: "-Pci"},
		{name: "-s without a value is left alone", mavenArgs: "-B -s", rest: "-B -s"},
		{name: "quoted path with spaces on Windows", mavenArgs: `-s "my dir/fast.xml" -B`, goos: "windows",
			user: "my dir/fast.xml", userFrom: "MAVEN_ARGS", args: []string{"-s", "my dir/fast.xml"}, rest: "-B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, home := t.TempDir(), t.TempDir()
			if tc.config != "" {
				writeFiles(t, dir, map[string]string{".mvn/maven.config": tc.config})
			}
			env := mavenEnv{getenv: func(k string) string {
				if k == "MAVEN_ARGS" {
					return tc.mavenArgs
				}
				return ""
			}, lookPath: noMvn, goos: tc.goos, version: tc.version}
			got := mavenSettingsFiles(true, dir, home, env)
			abs := func(p string) string { return filepath.Join(dir, filepath.FromSlash(p)) }
			wantUser := filepath.Join(home, ".m2", "settings.xml")
			if tc.user != "" {
				wantUser = abs(tc.user)
			}
			var wantArgs []string
			for i, a := range tc.args {
				if i%2 == 1 {
					a = abs(a)
				}
				wantArgs = append(wantArgs, a)
			}
			if got.user != wantUser || got.userFrom != tc.userFrom || got.globalFrom != tc.globalFrom ||
				!slices.Equal(got.args, wantArgs) || got.rest != tc.rest || got.userDefault != (tc.user == "") {
				t.Errorf("got user %q from %q, global from %q, args %q, rest %q; want %q from %q, global from %q, args %q, rest %q",
					got.user, got.userFrom, got.globalFrom, got.args, got.rest, wantUser, tc.userFrom, tc.globalFrom, wantArgs, tc.rest)
			}
		})
	}
}

// Maven's effective settings replace the settings files; servers still
// carry the file they came from when jvmup can tell.
func TestEffectiveSettings(t *testing.T) {
	t.Setenv("JVMUP_TEST_EFF_USER", "env-user")
	dir, home := t.TempDir(), t.TempDir()
	fast := filepath.Join(home, ".m2", "corp-settings.xml")
	writeFiles(t, home, map[string]string{
		".m2/corp-settings.xml": `<settings><servers><server><id>corp</id><username>u</username><password>p</password></server></servers></settings>`,
		// Only read without effective settings.
		".m2/settings.xml": `<settings><servers><server><id>home</id><username>h</username><password>x</password></server></servers>` +
			`<mirrors><mirror><id>hm</id><mirrorOf>*</mirrorOf><url>https://home.example/</url></mirror></mirrors></settings>`,
	})
	effective := `<?xml version="1.0" encoding="UTF-8"?>
<!-- Effective Settings for 'user' on 'host' -->
<settings xmlns="http://maven.apache.org/SETTINGS/1.3.0">
  <servers>
    <server><username>u</username><password>p</password><id>corp</id></server>
    <server><username>other</username><password>q</password><id>rc</id></server>
    <server><username>${env.JVMUP_TEST_EFF_USER}</username><password>${env.JVMUP_TEST_EFF_UNSET}</password><id>envy</id></server>
    <server><username>enc</username><password>{YViUFXGPj3sHxL6SBcTzTulzCMuips5qF5Qqz9JYxu0=}</password><id>enc</id></server>
  </servers>
  <mirrors>
    <mirror><mirrorOf>central</mirrorOf><url>https://mirror.example/</url><id>m1</id></mirror>
  </mirrors>
</settings>`
	u, err := url.Parse("https://repo.example/")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("replace the files", func(t *testing.T) {
		t.Setenv("MAVEN_ARGS", "-s "+fast)
		s, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir, Build: &model.BuildConfig{MavenSettings: []byte(effective)}})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, v := range s.Servers {
			ids = append(ids, v.ID)
		}
		if !slices.Equal(ids, []string{"corp", "rc", "envy"}) || len(s.Mirrors) != 1 || s.Mirrors[0].URL != "https://mirror.example/" {
			t.Fatalf("servers %q mirrors %+v", ids, s.Mirrors)
		}
		for _, tc := range []struct{ id, user, source, note string }{
			{"corp", "u", "settings.xml server corp (Maven's effective settings, from " + fast + ")", ""},
			{"rc", "other", "settings.xml server rc (Maven's effective settings)", ""},
			{"envy", "", "", "settings.xml server envy (Maven's effective settings) ignored: ${env.JVMUP_TEST_EFF_UNSET} is not defined"},
			{"enc", "", "", ""},
		} {
			c, note := s.credentials(tc.id, u, true)
			if c.Username != tc.user || c.source != tc.source || note != tc.note {
				t.Errorf("%s: got %q from %q note %q, want %q from %q note %q", tc.id, c.Username, c.source, note, tc.user, tc.source, tc.note)
			}
		}
		want := "settings.xml server enc (Maven's effective settings) skipped: its password is encrypted and cannot be decrypted: " + filepath.Join(home, ".m2", "settings-security.xml") + " does not exist"
		if !slices.Contains(s.notes, want) {
			t.Errorf("notes %q", s.notes)
		}
		if strings.Contains(s.authHint(401, "enc", nil, server{}, ""), "{YViU") {
			t.Error("hint shows the encrypted password")
		}
	})
	for _, bad := range []string{"", "<project/>", "<settings><servers>", "not xml"} {
		t.Run("fall back to the files: "+bad, func(t *testing.T) {
			isolateMaven(t)
			s, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir, Build: &model.BuildConfig{MavenSettings: []byte(bad)}})
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Servers) != 1 || s.Servers[0].ID != "home" || len(s.Mirrors) != 1 || s.Mirrors[0].ID != "hm" {
				t.Errorf("servers %+v mirrors %+v", s.Servers, s.Mirrors)
			}
		})
	}
}

// An encrypted password that cannot be decrypted is never sent, from
// Maven's effective settings or the files; anything else with braces,
// including a braced part that is not plexus-cipher's output, is a
// password, as Maven sends it.
func TestEncryptedPasswordInEffectiveSettings(t *testing.T) {
	isolateMaven(t)
	home := t.TempDir()
	effective := `<settings><servers>
<server><id>a</id><username>u</username><password>` + testSecretEncrypted + `</password></server>
<server><id>b</id><username>u</username><password>Oleg reset this password on 2009-03-11 ` + testSecretEncrypted + `</password></server>
<server><id>c</id><username>u</username><password>{[name=master,cipher=AES/GCM/NoPadding,version=4.0]vvq66pZ7rkvzSPStGTI9q4QDnsmu==}</password></server>
<server><id>plain</id><username>u</username><password>pa{ss</password></server>
<server><id>escaped</id><username>u</username><password>\{not-encrypted}</password></server>
<server><id>empty</id><username>u</username><password>{}</password></server>
<server><id>example</id><username>u</username><password>{COQLCE6DU6GtcS5P=}</password></server>
</servers></settings>`
	s, err := readSettings(Options{HomeDir: home, Tool: "maven", Build: &model.BuildConfig{MavenSettings: []byte(effective)}})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, v := range s.Servers {
		ids = append(ids, v.ID)
	}
	notes := slices.DeleteFunc(slices.Clone(s.notes), func(n string) bool { return !strings.Contains(n, "encrypted") })
	// plexus-cipher reads \{not-encrypted} and the guide's example
	// {COQLCE6DU6GtcS5P=} as encrypted too, but neither is its output:
	// Maven cannot decrypt them and sends them as written.
	missing := filepath.Join(home, ".m2", "settings-security.xml") + " does not exist"
	if !slices.Equal(ids, []string{"plain", "escaped", "empty", "example"}) || len(notes) != 3 ||
		notes[0] != "settings.xml server a (Maven's effective settings) skipped: its password is encrypted and cannot be decrypted: "+missing ||
		notes[2] != "settings.xml server c (Maven's effective settings) skipped: its password is encrypted and cannot be decrypted: it is in Maven 4's format (or names a decryptor), which jvmup does not decrypt" {
		t.Errorf("servers %q notes %q", ids, notes)
	}

	// The files are read the same way.
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><servers><server><id>a</id><username>u</username><password>` + testSecretEncrypted + `</password></server></servers></settings>`})
	s, err = readSettings(Options{HomeDir: home, Tool: "maven"})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Servers) != 0 || len(s.notes) != 1 || s.notes[0] != "settings.xml server a skipped: its password is encrypted and cannot be decrypted: "+missing {
		t.Errorf("servers %+v notes %q", s.Servers, s.notes)
	}
}

// isolateMaven hides the Maven installation and MAVEN_ARGS, so that only the
// test's files are read: also Maven 4's %PROGRAMDATA%\mavenrc.cmd, which the
// mvn.cmd of a Maven 4 on PATH would name (#188).
func isolateMaven(t *testing.T) {
	t.Helper()
	for _, k := range []string{"MAVEN_ARGS", "MAVEN_OPTS", "MAVEN_HOME", "M2_HOME", "MAVEN_USER_HOME", "MAVEN_BASEDIR"} {
		unsetenv(t, k)
	}
	// Maven before 3.10 fills ${version} and its like from these.
	for _, k := range pomFields {
		unsetenv(t, k)
	}
	t.Setenv("PATH", "")
	t.Setenv("PROGRAMDATA", t.TempDir())
	old := mavenrcBatchFiles
	t.Cleanup(func() { mavenrcBatchFiles = old })
	mavenrcBatchFiles = func(string) [][2]string { return slices.Clone(mavenrcBatchDefault) }
}
