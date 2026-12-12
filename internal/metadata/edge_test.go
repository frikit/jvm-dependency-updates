package metadata

import (
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParsePropertiesEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     map[string]string
	}{
		{"continuation at end of file", "a=x\\", map[string]string{"a": "x"}},
		// Java rejects a malformed \u escape; it is kept as it is.
		{"escapes", `a=\t\n\r\fA\u00\q\\`, map[string]string{"a": "\t\n\r\fA\\u00q\\"}},
		{"bad unicode escape", `a=\uZZZZ`, map[string]string{"a": `\uZZZZ`}},
		{"trailing space kept", "a=p@ss \n", map[string]string{"a": "p@ss "}},
		{"escaped separator in key", `a\=b\ c=d`, map[string]string{"a=b c": "d"}},
		{"key alone", "a\n", map[string]string{"a": ""}},
		{"old mac line endings", "a=1\rb=2\r", map[string]string{"a": "1", "b": "2"}},
		{"crlf continuation", "a=1\\\r\n   2\r\n", map[string]string{"a": "12"}},
		{"form feed separator", "a\fb", map[string]string{"a": "b"}},
		{"colon then equals", "a := b", map[string]string{"a": "= b"}},
		{"unicode", "名=値", map[string]string{"名": "値"}},
		{"comments and blank lines", "# x=1\n! y=2\n\n   \n", map[string]string{}},
		// Java does not skip a byte order mark: it is part of the first key.
		{"byte order mark", "\ufeffa=1", map[string]string{"\ufeffa": "1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseProperties(tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLowerBoundEdgeCases(t *testing.T) {
	for in, want := range map[string]string{
		"":             "",
		" 3.6.3 ":      "3.6.3",
		"(3.6,4)":      "3.6",
		"[ 3.9.0 ,)":   "3.9.0",
		"[,3)":         "",
		"[3.9.0":       "3.9.0",
		"${maven}":     "",
		"3.6.3, 3.9.0": "",
		"v3":           "",
	} {
		if got := lowerBound(in); got != want {
			t.Errorf("lowerBound(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDecodeEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     []string
		err      string
	}{
		{"latin-1", `<?xml version="1.0" encoding="ISO-8859-1"?><metadata><versioning><versions><version>1</version></versions></versioning></metadata>`, []string{"1"}, ""},
		{"blank versions dropped", `<metadata><versioning><versions><version> </version><version>2 </version></versions></versioning></metadata>`, []string{"2"}, ""},
		{"no versions", `<metadata/>`, []string{}, ""},
		{"unsupported charset", `<?xml version="1.0" encoding="EBCDIC"?><metadata/>`, nil, "invalid Maven metadata XML"},
		{"wrong root", `<project/>`, nil, "invalid Maven metadata XML"},
		{"truncated", `<metadata><versioning>`, nil, "invalid Maven metadata XML"},
		{"html error page", "<html><body>Not found</body></html>", nil, "invalid Maven metadata XML"},
		{"empty", "", nil, "invalid Maven metadata XML"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decode(strings.NewReader(tc.in))
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("got %v, %v", got, err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestDecodePOMEdgeCases(t *testing.T) {
	p, err := decodePOM(strings.NewReader(`<?xml version="1.0" encoding="windows-1252"?>
<project><description>a&nbsp;b</description><properties><a> 1 </a><b/></properties>
<distributionManagement><relocation><artifactId>new</artifactId></relocation></distributionManagement></project>`))
	if err != nil {
		t.Fatal(err)
	}
	if p.properties["a"] != "1" || p.properties["b"] != "" || p.relocation == nil || p.relocation.Artifact != "new" || p.relocation.Group != "" {
		t.Errorf("got %+v %+v", p, p.relocation)
	}
	for _, bad := range []string{"", "<metadata/>", "<project><properties>"} {
		if _, err := decodePOM(strings.NewReader(bad)); err == nil || err.Error() != "invalid POM XML" {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// Notes about ignored coursier entries name the entry, never its values.
func TestCoursierNotesHidePasswords(t *testing.T) {
	const secret = "S3cretValue"
	for _, text := range []string{
		"a.username=u\na.host=h\n# a.password missing\nb.username=" + secret + "\nb.password=" + secret + "\n",
		"a.username=u\na.password=" + secret + "\na.host=h\na.auto=" + secret + "\n",
		"a.username=u\na.password=" + secret + "\na.host=h\na.https-only=" + secret + "\n",
	} {
		creds, notes := parseCoursierProperties(text, "f")
		if len(creds) != 0 || len(notes) == 0 {
			t.Errorf("%q: creds %+v notes %q", text, creds, notes)
		}
		for _, n := range notes {
			if strings.Contains(n, secret) {
				t.Errorf("note quotes a value: %q", n)
			}
		}
	}
	for _, value := range []string{"host user:" + secret + "\nbroken " + secret, secret + "\n"} {
		creds, notes := parseCoursierInline(value)
		if len(creds) != 0 || len(notes) != 1 || strings.Contains(notes[0], secret) {
			t.Errorf("%q: creds %+v notes %q", value, creds, notes)
		}
	}
}

// A malformed host is kept as written, less its brackets, and never matches
// a request URL; an entry with an empty user name never matches either.
func TestCoursierMalformedHost(t *testing.T) {
	creds, notes := parseCoursierProperties("a.username\na.password\na.host [[", "f")
	if len(creds) != 1 || len(notes) != 0 || creds[0].host != "[" || creds[0].username != "" {
		t.Fatalf("creds %+v notes %q", creds, notes)
	}
	c := newCoursierCredential("[[", "u", "p", "f")
	for _, raw := range []string{"https://[/", "https://%5B/", "https://x/", "http://[::1]/"} {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if c.matches(u) || creds[0].matches(u) {
			t.Errorf("%s matched host %q", raw, c.host)
		}
	}
}

func TestReadMavenSettingsEdgeCases(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	home := filepath.Join(dir, "home")
	t.Setenv("JVMUP_TEST_USER", "env-user")
	s, err := readMavenSettings(write("ok.xml", `<?xml version="1.0" encoding="UTF-8"?>
<settings><servers><server><id>${env.JVMUP_TEST_ID}</id><username>${env.JVMUP_TEST_USER}</username><password>${user.home}/p</password></server></servers>
<mirrors><mirror><id>m</id><url>file://${user.home}/repo</url><mirrorOf>*</mirrorOf></mirror></mirrors></settings>`), home, true)
	if err != nil {
		t.Fatal(err)
	}
	if v := s.Servers[0]; v.Username != "env-user" || v.Password != home+"/p" || v.ID != "${env.JVMUP_TEST_ID}" || v.unresolved == "" {
		t.Errorf("server %+v", v)
	}
	if m := s.Mirrors[0]; m.URL != "file://"+home+"/repo" || m.unresolved != "" {
		t.Errorf("mirror %+v", m)
	}
	if _, err := readMavenSettings(filepath.Join(dir, "missing.xml"), home, false); err != nil {
		t.Errorf("optional missing file: %v", err)
	}
	if _, err := readMavenSettings(filepath.Join(dir, "missing.xml"), home, true); err == nil {
		t.Error("required missing file accepted")
	}
	// The error names the file but never quotes its content.
	bad := write("bad.xml", "<settings><servers><server><password>S3cret</password>")
	if _, err := readMavenSettings(bad, home, true); err == nil || err.Error() != "invalid Maven settings "+bad {
		t.Errorf("got %v", err)
	}
}

// .mvn/maven.config is split as the Maven version reads it (checked with
// Maven 3.8.8 and 3.10.3): at white space before 3.9, one argument per line
// from 3.9, comment lines skipped from 3.9.3; then double quotes are
// handled as Maven's CleanArgument does. An unknown version reads as 3.9.3+.
func TestMavenConfigArgs(t *testing.T) {
	for _, tc := range []struct {
		name, version, content string
		want                   []string
	}{
		{"before 3.9: white space", "3.8.8", "-s  ci/settings.xml\r\n\n\t-Pfast -X\x0b-B\f-e\r-o\n", []string{"-s", "ci/settings.xml", "-Pfast", "-X", "-B", "-e", "-o"}},
		{"before 3.9: no comments", "3.8.8", "# -s nope.xml\n-B\n", []string{"#", "-s", "nope.xml", "-B"}},
		{"before 3.9: double quotes joined, trailing quote kept", "3.8.8", "-s \"my ci.xml\" -B\n", []string{"-s", "my ci.xml\" -B"}},
		{"before 3.9: one quoted word", "3.8.8", "-D\"a=b\" -B\n", []string{"-D\"a=b\"", "-B"}},
		{"3.9: one argument per line, as written", "3.9.0", "-s ci.xml\n -B\n-Da=1 -Db=2 \n", []string{"-s ci.xml", " -B", "-Da=1 -Db=2 "}},
		{"3.9.2: comments are arguments", "3.9.2", "# c\n-B\n", []string{"# c", "-B"}},
		{"3.9.3: comments skipped", "3.9.3", "# c\n #x\n-B\n", []string{" #x", "-B"}},
		{"3.10: line ends", "3.10.3", "-s\r\nci.xml\r-B\n\n-e", []string{"-s", "ci.xml", "-B", "-e"}},
		{"3.10: a quoted line is unquoted", "3.10.3", "-s\n\"my ci.xml\"\n'single'\n", []string{"-s", "my ci.xml", "'single'"}},
		{"3.10: quotes inside a line stay", "3.10.3", "-s \"my ci.xml\"\n", []string{"-s \"my ci.xml\""}},
		{"unknown version reads as current", "", "# c\n-s ci.xml\n", []string{"-s ci.xml"}},
		{"Maven 4", "4.0.0-rc-4", "-s ci.xml\n", []string{"-s ci.xml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "maven.config")
			if err := os.WriteFile(file, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := mavenConfigArgs(file, tc.version); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
	if got := mavenConfigArgs(filepath.Join(t.TempDir(), "none"), ""); got != nil {
		t.Errorf("missing file: %q", got)
	}
}

// cleanArgs is Maven's CleanArgument.cleanArgs (unchanged from 3.3 to 3.10).
func TestCleanArgs(t *testing.T) {
	for _, tc := range []struct{ in, want []string }{
		{nil, nil},
		{[]string{"-B", "x"}, []string{"-B", "x"}},
		{[]string{`"-Dfoo=bar"`}, []string{"-Dfoo=bar"}},
		{[]string{`"-Dfoo=bar`, "two", `three"`, "-B"}, []string{`-Dfoo=bar two three" -B`}},
		{[]string{`"-Da=1`, `"-Db=2"`}, []string{"-Da=1", "-Db=2"}},
		{[]string{`"`}, []string{""}},
		{[]string{`-s"x"`}, []string{`-s"x"`}},
	} {
		if got := cleanArgs(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("cleanArgs(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Maven's GnuParser takes an option's value from the next argument, after
// = ("-s=x", "--settings=x"), or, for a one-letter option, from the rest
// of the argument ("-sx", and " x" from the per-line argument "-s x").
func TestMavenOption(t *testing.T) {
	for _, tc := range []struct {
		arg           string
		names         []string
		value         string
		inline, found bool
	}{
		{"-s", []string{"s", "settings"}, "", false, true},
		{"--settings", []string{"s", "settings"}, "", false, true},
		{"-settings", []string{"s", "settings"}, "", false, true},
		{"--s", []string{"s", "settings"}, "", false, true},
		{"-s=ci.xml", []string{"s", "settings"}, "ci.xml", true, true},
		{"--settings=a=b.xml", []string{"s", "settings"}, "a=b.xml", true, true},
		{"-sci.xml", []string{"s", "settings"}, "ci.xml", true, true},
		{"-s ci.xml", []string{"s", "settings"}, " ci.xml", true, true},
		{"--settings ci.xml", []string{"s", "settings"}, "", false, false},
		{"-gs", []string{"gs", "global-settings"}, "", false, true},
		{"-gs=g.xml", []string{"gs", "global-settings"}, "g.xml", true, true},
		{"-gs g.xml", []string{"gs", "global-settings"}, "", false, false},
		{"-gsg.xml", []string{"gs", "global-settings"}, "", false, false},
		{"-Dsettings.security=a.xml -Dx=1", []string{"D", "define"}, "settings.security=a.xml -Dx=1", true, true},
		{"-", []string{"s"}, "", false, false},
		{"--", []string{"s"}, "", false, false},
		{"s", []string{"s"}, "", false, false},
		{"-B", []string{"s"}, "", false, false},
		// Whole option names come first: these are not -s or -D.
		{"-show-version", []string{"s", "settings"}, "", false, false},
		{"-strict-checksums", []string{"s", "settings"}, "", false, false},
		{"-debug", []string{"D", "define"}, "", false, false},
		{"-debug=x", []string{"D", "define"}, "", false, false},
		{"-Dx=1", []string{"s", "settings"}, "", false, false},
	} {
		value, inline, found := mavenOption(tc.arg, tc.names...)
		if value != tc.value || inline != tc.inline || found != tc.found {
			t.Errorf("mavenOption(%q) = %q %v %v, want %q %v %v", tc.arg, value, inline, found, tc.value, tc.inline, tc.found)
		}
	}
}

// sbt reads its credentials files with java.util.Properties, trims the
// values and takes the first of several key names (Credentials.loadCredentials).
func TestSbtCredentialsFile(t *testing.T) {
	for _, tc := range []struct {
		name, text, host, user, pass string
	}{
		{"plain", "realm=r\nhost=repo.example.com\nuser=alice\npassword=s3cret\n", "repo.example.com", "alice", "s3cret"},
		{"escapes decoded, values trimmed", "host = repo.example.com \nuser=\\u0061lice\npassword=p\\u0040ss \t\n", "repo.example.com", "alice", "p@ss"},
		{"other key names", "hostname=h\nuser.name=u\npwd=p\n", "h", "u", "p"},
		{"first key name wins", "passwd=4\npass=3\npwd=2\npassword=1\nusername=b\nuser=a\nhostname=y\nhost=x\n", "x", "a", "1"},
		{"continuation", "host=repo.\\\n  example.com\n", "repo.example.com", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".credentials")
			writeFile(t, path, tc.text)
			host, c, err := readProperties(path)
			if err != nil || host != tc.host || c.Username != tc.user || c.Password != tc.pass {
				t.Errorf("got %q %q %q %v", host, c.Username, c.Password, err)
			}
		})
	}
	if _, _, err := readProperties(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("no error for a missing file")
	}
}
