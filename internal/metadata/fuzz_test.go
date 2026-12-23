package metadata

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzDecode checks that maven-metadata.xml decoding never panics and
// returns only trimmed, non-empty versions.
func FuzzDecode(f *testing.F) {
	for _, s := range []string{
		`<?xml version="1.0" encoding="UTF-8"?><metadata><versioning><versions><version>1.0</version><version> 2.0 </version><version/></versions></versioning></metadata>`,
		`<?xml version="1.0" encoding="ISO-8859-1"?><metadata><versioning><versions><version>1</version></versions></versioning></metadata>`,
		`<?xml version="1.0" encoding="EBCDIC"?><metadata/>`,
		"\ufeff<metadata><versioning><versions><version>1</version></versions></versioning></metadata>",
		`<project/>`, `<metadata><versioning><versions><version>&amp;</version>`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		vs, err := decode(strings.NewReader(s))
		if err != nil {
			return
		}
		for _, v := range vs {
			if v == "" || v != strings.TrimSpace(v) {
				t.Fatalf("version %q", v)
			}
		}
	})
}

// FuzzDecodePOM checks that POM decoding never panics and trims what it
// returns.
func FuzzDecodePOM(f *testing.F) {
	for _, s := range []string{
		`<project><parent><groupId>g</groupId><artifactId>p</artifactId><version>1</version></parent><prerequisites><maven>${m}</maven></prerequisites><properties><m> 3.6.3 </m></properties></project>`,
		`<project><distributionManagement><relocation><groupId>n</groupId></relocation></distributionManagement><description>&nbsp;</description></project>`,
		`<?xml version="1.0" encoding="windows-1252"?><project xmlns="http://maven.apache.org/POM/4.0.0"/>`,
		`<metadata/>`, `<project><properties><a>`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		p, err := decodePOM(strings.NewReader(s))
		if err != nil {
			return
		}
		for _, v := range append([]string{p.prerequisite, p.parent.group, p.parent.artifact, p.parent.version}, values(p.properties)...) {
			if v != strings.TrimSpace(v) {
				t.Fatalf("untrimmed %q", v)
			}
		}
	})
}

func values(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// escapeProperty writes s so that java.util.Properties reads it back.
func escapeProperty(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\\', '=', ':', ' ', '#', '!':
			b.WriteByte('\\')
			b.WriteByte(c)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\f':
			b.WriteString(`\f`)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// FuzzParseProperties checks that a key and value written with Java's
// escapes read back unchanged, after a comment and before another key, and
// that arbitrary text never panics.
func FuzzParseProperties(f *testing.F) {
	for _, s := range [][3]string{
		{"realm.username", "user", "# comment\nother=1\\\n  2\r\n"},
		{"a b", "C:\\path\\u0041", "! x\n"},
		{"k", " leading and trailing ", "k2 : v"},
		{"日本", "é=\t", "\\"},
	} {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, key, value, text string) {
		parseProperties(text)
		if key == "" {
			return
		}
		doc := "# c\n" + escapeProperty(key) + "=" + escapeProperty(value) + "\nzz.other=1\n"
		props := parseProperties(doc)
		if got, ok := props[key]; !ok || got != value {
			t.Fatalf("%q: got %q (%v), want %q", doc, got, ok, value)
		}
	})
}

// FuzzCoursier checks both coursier credential formats: no panic, host
// names lower-cased, and nothing read from a malformed inline value.
func FuzzCoursier(f *testing.F) {
	for _, s := range []string{
		"a.username=u\na.password=p\na.host=Nexus.Example.com\na.realm=R\na.https-only=false\na.auto=TRUE\n",
		"b.username=u\nb.host=https://[::1]:8443/\nb.password=p\nb.pass-on-redirect=maybe\n",
		"Nexus.example.com(Realm) user:pass\n  https://h:8443 u:p:q\r\n",
		"bad line\n",
		"a.username\na.password\na.host [[",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		props, _ := parseCoursierProperties(s, "f")
		inline, notes := parseCoursierInline(s)
		if len(notes) > 0 && len(inline) > 0 {
			t.Fatalf("inline value both ignored and read: %+v %q", inline, notes)
		}
		// Inline notes never quote the value; they number the entry.
		for _, n := range notes {
			if !strings.HasPrefix(n, "COURSIER_CREDENTIALS ignored: entry ") {
				t.Fatalf("note %q", n)
			}
		}
		for _, c := range append(props, inline...) {
			// A malformed host such as "[[" is kept as written (less its
			// brackets); it never matches a request URL.
			if c.host != strings.ToLower(c.host) {
				t.Fatalf("host %q", c.host)
			}
		}
	})
}

// FuzzMavenSettings checks that reading a settings.xml never panics, that a
// rejected file is reported by name only, and that an expression left
// unexpanded is reported and kept in place.
func FuzzMavenSettings(f *testing.F) {
	for _, s := range []string{
		`<settings><servers><server><id>a</id><username>${env.JVMUP_FUZZ_UNSET}</username><password>${user.home}</password></server></servers></settings>`,
		`<settings><mirrors><mirror><id>m</id><url>${${x}}</url><mirrorOf>*,!a</mirrorOf></mirror></mirrors></settings>`,
		"\ufeff<settings/>", `<settings><servers><server><password>p`,
	} {
		f.Add(s)
	}
	file := filepath.Join(f.TempDir(), "settings.xml")
	f.Fuzz(func(t *testing.T, data string) {
		if err := os.WriteFile(file, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		s, err := readMavenSettings(file, "/home", true)
		if err != nil {
			if err.Error() != "invalid Maven settings "+file {
				t.Fatalf("error %q", err)
			}
			return
		}
		for _, v := range s.Servers {
			if v.unresolved != "" && (!expression.MatchString(v.unresolved) || !strings.Contains(v.ID+v.Username+v.Password, v.unresolved)) {
				t.Fatalf("server %+v", v)
			}
		}
		for _, m := range s.Mirrors {
			if m.unresolved != "" && !strings.Contains(m.ID+m.URL+m.MirrorOf, m.unresolved) {
				t.Fatalf("mirror %+v", m)
			}
		}
	})
}

// FuzzDecryptPBE checks that decrypting a settings.xml password never
// panics, whatever the text.
func FuzzDecryptPBE(f *testing.F) {
	for _, s := range []string{testSecretEncrypted, "{AAAA}", "{gICAgICAgICA}", "x{a\\}b}", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if part, ok := encryptedPart(s); ok {
			decryptPBE(part, testMaster)
		}
		decryptPBE(s, testMaster)
	})
}

// FuzzChallengeReaders checks that the JDK's and coursier's readings of
// WWW-Authenticate fields never panic, and that a realm read is in the
// field it came from.
func FuzzChallengeReaders(f *testing.F) {
	for _, s := range []string{
		`Basic realm="R1"` + "\n" + `Basic realm="R2"`, `Basic realm="r" , charset = UTF-8`, "Basic\trealm=\"r\"", `Basic=`, `"`, `=`,
		`Digest realm="a\", Basic charset=UTF-8 x", qop="auth"`, `realm="x"`, `Basic foo="x"y, realm="r"`, "\n", `Basic realm=""`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		fields := strings.Split(s, "\n")
		for _, h2 := range []bool{false, true} {
			jdkBasic(fields, h2)
		}
		c := urlConnChallenges(fields, []string{"digest"}, "")
		c.utf8()
		// Realms are read one character a byte (headerChars).
		if r := c.realm(); r != "" && !strings.Contains(headerChars(strings.ReplaceAll(s, "\t", " ")), r) {
			t.Fatalf("realm %q not in %q", r, s)
		}
		if r, _ := coursierRealm(fields); !strings.Contains(headerChars(strings.ReplaceAll(fields[len(fields)-1], "\t", " ")), r) {
			t.Fatalf("coursier realm %q not in %q", r, s)
		}
		for _, hc := range httpClientChallenges(fields) {
			if hc.empty && len(hc.params) > 0 {
				t.Fatalf("%q: empty with parameters %q", s, hc.params)
			}
		}
	})
}
