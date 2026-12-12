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

func TestMavenConfigArgs(t *testing.T) {
	file := filepath.Join(t.TempDir(), "maven.config")
	if err := os.WriteFile(file, []byte("# comment\r\n-s  ci/settings.xml\r\n\n\t-Pfast -X\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := mavenConfigArgs(file); !reflect.DeepEqual(got, []string{"-s", "ci/settings.xml", "-Pfast", "-X"}) {
		t.Errorf("got %q", got)
	}
	if got := mavenConfigArgs(filepath.Join(t.TempDir(), "none")); got != nil {
		t.Errorf("missing file: %q", got)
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
