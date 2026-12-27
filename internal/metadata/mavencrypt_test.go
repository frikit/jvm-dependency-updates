package metadata

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Values generated with Maven 3.10.3 (plexus-cipher 2.0):
// mvn --encrypt-master-password <master>, then mvn --encrypt-password <pw>
// with that master in -Dsettings.security.
const (
	testMaster          = "master-one"
	testMasterEncrypted = "{QRHxfqTAWRIHWan4irPoPPOGlciRvqcFqDS+Ja5Xc/g=}"
	testSecret          = "secret"
	testSecretEncrypted = "{4BZF22GKbpMHzc6olAkP2SHgWjrKGci4FXlZODFlM18=}"
)

func TestDecryptMavenPasswords(t *testing.T) {
	for _, tc := range []struct{ encrypted, password, plain string }{
		{testMasterEncrypted, masterPassphrase, testMaster},
		{"{WrnyANavHhUHbmiE5F88gKLgnOPWHN+bOGG6iymu+UJ2u6UO/SJdhjQpsvLTk/Gy}", masterPassphrase, "Sécret ünïcode!"},
		{testSecretEncrypted, testMaster, testSecret},
		{"{Dyv/CA0T3EwHr/suC4Zu2rKpmHaq8qAOptgiYalIjt2VdVm8x/3V/HJVo3Jh49CW}", testMaster, `p@ss{w}ord\with"quotes`},
		{"{Bt38P38EIHEH5zXsCXknNK83GCi0oMDEzyuSlCVAZsjGls3vO4twG6XyDve4icBY}", testMaster, "Ünïcödé パスワード"},
		{"{KYjYgaPJpmcHpjQlQq0/On9RxLLf5R202i5r73hyVVbXd4oS2zGFZvS5O6n0ykHXz6/X8IXh0ElvbWJmYORJRhSwCET6iomzYQsRBQ/f/qA=}", testMaster, "a-much-longer-password-that-spans-several-aes-blocks-0123456789"},
		{"{iM6f7IQ9I6wHKkgVk7PIlWH78kFoE+mazKdud8IpKws=}", "Sécret ünïcode!", "hunter2"},
	} {
		part, ok := encryptedPart(tc.encrypted)
		if !ok {
			t.Fatalf("%s: not encrypted", tc.encrypted)
		}
		got, err := decryptPBE(part, tc.password)
		if err != nil || got != tc.plain {
			t.Errorf("%s: got %q, %v; want %q", tc.encrypted, got, err, tc.plain)
		}
	}
}

// Broken values fail without panicking.
func TestDecryptPBEFailures(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString
	for _, text := range []string{
		"", "AAAA", "COQLCE6DU6GtcS5P=", "not base64 at all!",
		b64(make([]byte, 9)),                                         // no ciphertext
		b64(append(make([]byte, 8), 0x80)),                           // negative pad length
		b64(append(append(make([]byte, 8), 40), 1, 2, 3)),            // padding longer than the data
		b64(append(append(make([]byte, 8), 0), make([]byte, 15)...)), // not whole blocks
		b64(append(append(make([]byte, 8), 0), make([]byte, 16)...)), // bad PKCS#5 padding
	} {
		if got, err := decryptPBE(text, testMaster); err == nil {
			t.Errorf("%q: decrypted to %q", text, got)
		}
	}
	// The wrong master password does not give the secret.
	if got, err := decryptPBE("4BZF22GKbpMHzc6olAkP2SHgWjrKGci4FXlZODFlM18=", "other"); err == nil && got == testSecret {
		t.Error("decrypted with the wrong master password")
	}
}

// encryptedPart follows plexus-cipher's isEncryptedString and unDecorate;
// the expectations are what plexus-cipher 2.0 returns.
func TestEncryptedPart(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"{COQLCE6DU6GtcS5P=}", "COQLCE6DU6GtcS5P="},
		{"Oleg reset {COQLCE6DU6GtcS5P=}", "COQLCE6DU6GtcS5P="},
		{"{COQ} trailing", "COQ"},
		{"pa{ss", ""},
		{`\{not-encrypted}`, "not-encrypted"},
		{"{}", ""},
		{`\{abc\}`, ""},
		{`abc\}{XYZ}`, "XYZ"},
		{`{a\}b}`, `a\}b`},
		{"x{ab}y{cd}z", "ab"},
		{"{[name=master,cipher=AES/GCM/NoPadding,version=4.0]vvq66pZ7rkvzSPStGTI9q4QDnsmu==}", "[name=master,cipher=AES/GCM/NoPadding,version=4.0]vvq66pZ7rkvzSPStGTI9q4QDnsmu=="},
		{"line1\n{abc}", "abc"},
		{"{ab\ncd}", ""},
		{`{\}`, ""},
		{"{a}", "a"},
		{"}{", ""},
		{"{{ab}}", "ab"},
		{"plain", ""},
		{`{x\}`, ""},
		{"a{b{c}d}", "b{c"},
		// Maven trims the value.
		{"\n   {COQ}\n  ", "COQ"},
	} {
		got, ok := encryptedPart(tc.in)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%q: got %q %v, want %q", tc.in, got, ok, tc.want)
		}
	}
}

func TestMavenSecurityFile(t *testing.T) {
	home := filepath.FromSlash("/home/me")
	dir := t.TempDir()
	def := filepath.Join(home, ".m2", "settings-security.xml")
	for _, tc := range []struct {
		name                        string
		maven                       bool
		version                     string
		jvmConfig, mavenConfig      string
		mavenOpts, mavenArgs, want  string
		toolOpts, jdkOpts, javaOpts string // JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS, _JAVA_OPTIONS
	}{
		{name: "default", maven: true, want: def},
		{name: "not Maven", mavenOpts: "-Dsettings.security=/x.xml", mavenArgs: "-Dsettings.security=/y.xml", want: def},
		{name: "jvm.config", maven: true, jvmConfig: "-Xmx1g\n-Dsettings.security=${MAVEN_PROJECTBASEDIR}/sec.xml\n", want: dir + "/sec.xml"},
		{name: "MAVEN_OPTS over jvm.config", maven: true, jvmConfig: "-Dsettings.security=/jvm.xml", mavenOpts: "-Dsettings.security=/opts.xml", want: "/opts.xml"},
		{name: "JAVA_TOOL_OPTIONS", maven: true, toolOpts: "-Dsettings.security=/tool.xml", want: "/tool.xml"},
		{name: "jvm.config over JAVA_TOOL_OPTIONS", maven: true, toolOpts: "-Dsettings.security=/tool.xml", jvmConfig: "-Dsettings.security=/jvm.xml", want: "/jvm.xml"},
		{name: "maven.config over MAVEN_OPTS", maven: true, mavenConfig: "-Dsettings.security=/config.xml\n", mavenOpts: "-Dsettings.security=/opts.xml", want: "/config.xml"},
		// The JVM's own variables (#142).
		{name: "JDK_JAVA_OPTIONS", maven: true, jdkOpts: "-Dsettings.security=/jdk.xml", want: "/jdk.xml"},
		{name: "jvm.config over JDK_JAVA_OPTIONS", maven: true, jvmConfig: "-Dsettings.security=/jvm.xml", jdkOpts: "-Dsettings.security=/jdk.xml", want: "/jvm.xml"},
		{name: "_JAVA_OPTIONS over MAVEN_OPTS", maven: true, mavenOpts: "-Dsettings.security=/opts.xml", javaOpts: "-Dsettings.security=/java.xml", want: "/java.xml"},
		{name: "maven.config over _JAVA_OPTIONS", maven: true, mavenConfig: "-Dsettings.security=/config.xml\n", javaOpts: "-Dsettings.security=/java.xml", want: "/config.xml"},
		{name: "MAVEN_ARGS over maven.config", maven: true, mavenConfig: "-Dsettings.security=/config.xml", mavenArgs: "-Dsettings.security=/args.xml", want: "/args.xml"},
		{name: "last in MAVEN_ARGS", maven: true, mavenArgs: "-Dsettings.security=/a.xml -D settings.security=/b.xml", want: "/b.xml"},
		{name: "--define", maven: true, mavenArgs: "--define=settings.security=/c.xml -Dother=1", want: "/c.xml"},
		{name: "--define value", maven: true, mavenConfig: "--define\nsettings.security=/d.xml", want: "/d.xml"},
		{name: "before 3.9: --define value on one line", maven: true, version: "3.8.8", mavenConfig: "--define settings.security=/d.xml", want: "/d.xml"},
		// Maven 3.10.3 reads the line "--define settings.security=/d.xml"
		// as one unknown option.
		{name: "3.9+: --define value on one line", maven: true, mavenConfig: "--define settings.security=/d.xml", want: def},
		{name: "3.9+: the rest of the line is the value", maven: true, mavenConfig: "-Dsettings.security=/a.xml -Dx=1\n", want: "/a.xml -Dx=1"},
		{name: "before 3.9: split at white space", maven: true, version: "3.8.8", mavenConfig: "-Dsettings.security=/a.xml -Dx=1\n", want: "/a.xml"},
		{name: "before 3.9: MAVEN_ARGS is ignored", maven: true, version: "3.8.8", mavenConfig: "-Dsettings.security=/config.xml", mavenArgs: "-Dsettings.security=/args.xml", want: "/config.xml"},
		{name: "--define=", maven: true, mavenConfig: "-define=settings.security=/e.xml", want: "/e.xml"},
		{name: "tilde", maven: true, mavenArgs: "-Dsettings.security=~/sec.xml", want: home + "/sec.xml"},
		{name: "relative is kept", maven: true, mavenArgs: "-Dsettings.security=sec.xml", want: "sec.xml"},
		{name: "empty", maven: true, mavenArgs: "-Dsettings.security=", want: ""},
		{name: "a missing -D value", maven: true, mavenArgs: "-D", want: def},
		// Maven 3.9.2 and later expand the value of a -D option, not that
		// of a JVM option (observed with Maven 3.9.1, 3.9.9 and 3.10.3)
		// (#115).
		{name: "MAVEN_ARGS expanded", maven: true, mavenArgs: "-Dx=/q -Dsettings.security=${x}/a.xml", want: "/q/a.xml"},
		{name: "maven.config expanded", maven: true, mavenConfig: "-Dsettings.security=${user.home}/c.xml", want: home + "/c.xml"},
		{name: "a JVM option's -D in the value", maven: true, mavenOpts: "-Dx=/j", mavenArgs: "-Dsettings.security=${x}/a.xml", want: "/j/a.xml"},
		{name: "MAVEN_OPTS as written", maven: true, mavenOpts: "-Dsettings.security=${user.home}/b.xml", want: "${user.home}/b.xml"},
		{name: "-f moves topDirectory", maven: true, mavenArgs: "-f sub -Dsettings.security=${session.topDirectory}/a.xml", want: filepath.Join(dir, "sub") + "/a.xml"},
		{name: "3.9.1 as written", maven: true, version: "3.9.1", mavenArgs: "-Dx=/q -Dsettings.security=${x}/a.xml", want: "${x}/a.xml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFiles(t, dir, map[string]string{".mvn/jvm.config": tc.jvmConfig, ".mvn/maven.config": tc.mavenConfig, "sub/pom.xml": ""})
			env := mavenEnv{getenv: func(k string) string {
				return map[string]string{"MAVEN_OPTS": tc.mavenOpts, "MAVEN_ARGS": tc.mavenArgs, "JAVA_TOOL_OPTIONS": tc.toolOpts, "JDK_JAVA_OPTIONS": tc.jdkOpts, "_JAVA_OPTIONS": tc.javaOpts}[k]
			}, goos: "linux", version: tc.version}
			if got := mavenSecurityFile(tc.maven, dir, home, env); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMasterPassword(t *testing.T) {
	dir := t.TempDir()
	good := "<settingsSecurity><master>" + testMasterEncrypted + "</master></settingsSecurity>"
	writeFiles(t, dir, map[string]string{
		"good.xml":    good,
		"bare.xml":    "<settingsSecurity><master>" + strings.Trim(testMasterEncrypted, "{}") + "</master></settingsSecurity>",
		"reloc.xml":   "<settingsSecurity><master>{WrnyANavHhUHbmiE5F88gKLgnOPWHN+bOGG6iymu+UJ2u6UO/SJdhjQpsvLTk/Gy}</master><relocation> good.xml </relocation></settingsSecurity>",
		"url.xml":     "<settingsSecurity><relocation>" + (&url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(dir, "good.xml"))}).String() + "</relocation></settingsSecurity>",
		"http.xml":    "<settingsSecurity><relocation>https://example.com/sec.xml</relocation></settingsSecurity>",
		"loop.xml":    "<settingsSecurity><relocation>loop.xml</relocation></settingsSecurity>",
		"none.xml":    "<settingsSecurity/>",
		"empty.xml":   "<settingsSecurity><master></master></settingsSecurity>",
		"bad.xml":     "<settingsSecurity><master>{AAAA}</master></settingsSecurity>",
		"invalid.xml": "<settingsSecurity><master>",
		"missing.xml": "<settingsSecurity><relocation>nowhere.xml</relocation></settingsSecurity>",
	})
	for _, tc := range []struct{ file, master, problem string }{
		{"good.xml", testMaster, ""},
		{"bare.xml", testMaster, ""},
		{"reloc.xml", testMaster, ""},
		{"url.xml", testMaster, ""},
		{"http.xml", "", "settings-security.xml relocates to a https URL, which jvmup does not read"},
		{"loop.xml", "", "loop.xml relocates more than 8 times"},
		{"none.xml", "", "none.xml has no master password"},
		{"empty.xml", "", ""},
		{"bad.xml", "", "the master password in " + filepath.Join(dir, "bad.xml") + " cannot be decrypted"},
		{"invalid.xml", "", "invalid.xml is not valid XML"},
		{"missing.xml", "", filepath.Join(dir, "nowhere.xml") + " does not exist"},
		{"", "", "-Dsettings.security is empty"},
	} {
		m := &mavenMaster{file: tc.file, dir: dir}
		got, problem := m.get()
		if got != tc.master || !strings.HasSuffix(problem, tc.problem) || (problem == "") != (tc.problem == "") {
			t.Errorf("%s: got %q, problem %q; want %q, %q", tc.file, got, problem, tc.master, tc.problem)
		}
		if again, p2 := m.get(); again != got || p2 != problem {
			t.Errorf("%s: second read differs", tc.file)
		}
	}
}

func TestSecurityPathOnWindows(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"file:///C:/Users/me/sec.xml", `C:\Users\me\sec.xml`},
		{`file://C:\Users\me\sec.xml`, `C:\Users\me\sec.xml`},
	} {
		if got, err := securityPath(tc.in, `D:\project`, "windows"); err != nil || got != tc.want {
			t.Errorf("%s: got %q, %v", tc.in, got, err)
		}
	}
	if _, err := securityPath("file://host/share/sec.xml", "", "windows"); err == nil {
		t.Error("a remote file URL is read")
	}
}

// settingsWithSecurity writes ~/.m2/settings.xml and
// ~/.m2/settings-security.xml (unless security is "") in a new home.
func settingsWithSecurity(t *testing.T, settingsXML, security string) string {
	t.Helper()
	isolateMaven(t)
	home := t.TempDir()
	files := map[string]string{".m2/settings.xml": settingsXML}
	if security != "" {
		files[".m2/settings-security.xml"] = security
	}
	writeFiles(t, home, files)
	return home
}

// Encrypted passwords are decrypted on every path: the settings files of
// any build (as with check --model or when Maven's effective settings are
// not available) and Maven's effective settings, for servers and proxies.
func TestEncryptedSettingsPasswords(t *testing.T) {
	security := "<settingsSecurity><master>" + testMasterEncrypted + "</master></settingsSecurity>"
	settingsXML := `<settings><servers>
<server><id>corp</id><username>reader</username><password>` + testSecretEncrypted + `</password></server>
<server><id>commented</id><username>reader</username><password>reset on 2026-01-02 ` + testSecretEncrypted + ` by ops</password></server>
<server><id>plain</id><username>reader</username><password>plain</password></server>
</servers><proxies><proxy><id>p</id><host>proxy.example</host><port>3128</port><username>pu</username><password>` + testSecretEncrypted + `</password></proxy></proxies></settings>`
	u, _ := url.Parse("https://repo.example/m2")
	check := func(t *testing.T, s settings) {
		t.Helper()
		for _, id := range []string{"corp", "commented"} {
			if c, _ := s.credentials(id, u, true); c.Password != testSecret || c.Username != "reader" {
				t.Errorf("%s: got %q:%q", id, c.Username, c.Password)
			}
		}
		if c, _ := s.credentials("plain", u, true); c.Password != "plain" {
			t.Errorf("plain: got %q", c.Password)
		}
		if p := proxyFor(s.proxies, u, true); p == nil || p.proxy.User.String() != "pu:"+testSecret {
			t.Errorf("proxy %+v", p)
		}
	}
	for _, tool := range []string{"maven", "gradle", "sbt"} {
		t.Run("files, "+tool, func(t *testing.T) {
			home := settingsWithSecurity(t, settingsXML, security)
			s, err := readSettings(Options{HomeDir: home, Tool: tool, ProjectDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			if tool == "maven" {
				check(t, s)
			} else if c, _ := s.credentials("corp", u, true); c.Password != testSecret {
				t.Errorf("corp: got %q", c.Password)
			}
		})
	}
	t.Run("effective settings", func(t *testing.T) {
		home := settingsWithSecurity(t, "<settings/>", security)
		s, err := readSettings(Options{HomeDir: home, Tool: "maven", Build: &model.BuildConfig{MavenSettings: []byte(settingsXML)}})
		if err != nil {
			t.Fatal(err)
		}
		check(t, s)
	})
	t.Run("relocated with -Dsettings.security", func(t *testing.T) {
		home := settingsWithSecurity(t, settingsXML, "")
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"conf/master.xml": security, ".mvn/maven.config": "-Dsettings.security=conf/master.xml"})
		s, err := readSettings(Options{HomeDir: home, Tool: "maven", ProjectDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		check(t, s)
	})
}

// A password that cannot be decrypted is never sent: the server or proxy
// is skipped, and the 401 or proxy error says why, without the value. The
// developer's proxy variables and JVM options stay out of the proxy hint
// (#94).
func TestUndecryptablePasswords(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS")
	settingsXML := `<settings><servers>
<server><id>corp</id><username>reader</username><password>` + testSecretEncrypted + `</password></server>
<server><id>m4</id><username>reader</username><password>{[name=master,cipher=AES/GCM/NoPadding,version=4.0]vvq66pZ7rkvzSPStGTI9q4QDnsmu==}</password></server>
</servers><proxies><proxy><id>p</id><host>proxy.example</host><username>pu</username><password>` + testSecretEncrypted + `</password></proxy></proxies></settings>`
	u, _ := url.Parse("https://repo.example/m2")
	for _, tc := range []struct{ name, security, problem string }{
		{"no settings-security.xml", "", "settings-security.xml does not exist"},
		{"wrong master", "<settingsSecurity><master>{WrnyANavHhUHbmiE5F88gKLgnOPWHN+bOGG6iymu+UJ2u6UO/SJdhjQpsvLTk/Gy}</master></settingsSecurity>", "it does not decrypt with the master password of "},
		{"bad master", "<settingsSecurity><master>{AAAA}</master></settingsSecurity>", "cannot be decrypted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := settingsWithSecurity(t, settingsXML, tc.security)
			s, err := readSettings(Options{HomeDir: home, Tool: "maven"})
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Servers) != 0 {
				t.Errorf("servers kept: %d", len(s.Servers))
			}
			if c, _ := s.credentials("corp", u, true); c.Username != "" || c.Password != "" {
				t.Error("credentials sent")
			}
			hint := s.authHint(http.StatusUnauthorized, "corp", u, server{}, "")
			if !strings.Contains(hint, "settings.xml server corp skipped: its password is encrypted and cannot be decrypted: ") || !strings.Contains(hint, tc.problem) ||
				!strings.Contains(hint, "settings.xml server m4 skipped: its password is encrypted and cannot be decrypted: it is in Maven 4's format") {
				t.Errorf("hint %q", hint)
			}
			if p := proxyFor(s.proxies, u, true); p != nil {
				t.Errorf("proxy used: %s", p.source)
			}
			proxyHint := s.proxyHint(u, "")
			if !strings.Contains(proxyHint, "settings.xml proxy p ignored: its password is encrypted and cannot be decrypted") {
				t.Errorf("proxy hint %q", proxyHint)
			}
			for _, text := range append([]string{hint, proxyHint}, s.notes...) {
				if strings.Contains(text, "4BZF22") || strings.Contains(text, testSecret) || strings.Contains(text, "vvq66") {
					t.Errorf("a password leaks: %q", text)
				}
			}
		})
	}
}

// The decrypted password is what reaches the repository, and it appears in
// no error.
func TestDecryptedPasswordIsSent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "reader" || pass != testSecret {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
	}))
	defer srv.Close()
	home := settingsWithSecurity(t, `<settings><servers><server><id>corp</id><username>reader</username><password>`+testSecretEncrypted+`</password></server></servers></settings>`,
		"<settingsSecurity><master>"+testMasterEncrypted+"</master></settingsSecurity>")
	c := NewClient(Options{HomeDir: home, Tool: "gradle"})
	got, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL}, "g", "a")
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v, %v", got, err)
	}
	// Without the master password nothing is sent, and the error says why.
	home = settingsWithSecurity(t, `<settings><servers><server><id>corp</id><username>reader</username><password>`+testSecretEncrypted+`</password></server></servers></settings>`, "")
	c = NewClient(Options{HomeDir: home, Tool: "gradle"})
	_, err = c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL}, "g", "b")
	if err == nil || !strings.Contains(err.Error(), "settings.xml server corp skipped") || strings.Contains(err.Error(), "4BZF22") {
		t.Errorf("err %v", err)
	}
}

// Maven trims settings.xml text, so a plain password with surrounding
// white space is sent without it.
func TestDecryptPlainTrimmed(t *testing.T) {
	plain, encrypted, problem := (&mavenMaster{}).decrypt("  secret \n")
	if plain != "secret" || encrypted || problem != "" {
		t.Errorf("got %q %v %q", plain, encrypted, problem)
	}
}

// A braced value counts as encrypted only when its braced part has the
// shape of plexus-cipher's output: base64 of an 8-byte salt, a pad length
// byte and whole AES blocks. Anything else Maven fails to decrypt and sends
// as written (checked with Maven 3.10.3), with or without
// settings-security.xml, and so does jvmup. A value with that shape is
// never sent undecrypted.
func TestBracedPlainPasswords(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString
	shaped := "{" + b64(append(append(make([]byte, 8), 7), make([]byte, 16+7)...)) + "}"
	for _, tc := range []struct {
		password, sent string
		encrypted      bool
	}{
		{"pa{ss}word", "pa{ss}word", false},
		{"  pa{ss}word \n", "pa{ss}word", false},
		{"{abc}", "{abc}", false},
		{"x{not base64 at all!}y", "x{not base64 at all!}y", false},
		{"{AAAA}", "{AAAA}", false},
		{"{" + b64(make([]byte, 9)) + "}", "{" + b64(make([]byte, 9)) + "}", false}, // no ciphertext
		{"{" + b64(append(make([]byte, 8), 0x80)) + "}", "{" + b64(append(make([]byte, 8), 0x80)) + "}", false},                               // negative pad length
		{"{" + b64(append(make([]byte, 9), make([]byte, 15)...)) + "}", "{" + b64(append(make([]byte, 9), make([]byte, 15)...)) + "}", false}, // not whole blocks
		{testSecretEncrypted, "", true},
		{"reset 2026-01-02 " + testSecretEncrypted, "", true},
		{shaped, "", true},
		{"{[type=x]abc}", "", true},
	} {
		for _, security := range []string{"", "<settingsSecurity><master>" + testMasterEncrypted + "</master></settingsSecurity>"} {
			home := settingsWithSecurity(t, "<settings/>", security)
			m := &mavenMaster{file: filepath.Join(home, ".m2", "settings-security.xml")}
			plain, encrypted, problem := m.decrypt(tc.password)
			if strings.Contains(tc.password, testSecretEncrypted) && security != "" {
				// The right master password decrypts it.
				if plain != testSecret || !encrypted || problem != "" {
					t.Errorf("%q: got %q %v %q", tc.password, plain, encrypted, problem)
				}
				continue
			}
			if tc.encrypted {
				if plain != "" || !encrypted || problem == "" {
					t.Errorf("%q (security %v): got %q %v %q, want skipped", tc.password, security != "", plain, encrypted, problem)
				}
				continue
			}
			if plain != tc.sent || encrypted || problem != "" {
				t.Errorf("%q (security %v): got %q %v %q, want %q sent", tc.password, security != "", plain, encrypted, problem, tc.sent)
			}
		}
	}
}

// The braced plain password reaches the repository and appears in no
// message; a server whose password looks encrypted is still skipped.
func TestBracedPlainPasswordIsSent(t *testing.T) {
	const password = "pa{ss}word"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, pass, ok := r.BasicAuth(); !ok || user != "u" || pass != password {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
	}))
	defer srv.Close()
	home := settingsWithSecurity(t, `<settings><servers>
<server><id>corp</id><username>u</username><password>`+password+`</password></server>
<server><id>other</id><username>u</username><password>`+testSecretEncrypted+`</password></server>
</servers><proxies><proxy><id>p</id><host>proxy.example</host><username>pu</username><password>`+password+`</password><nonProxyHosts>127.0.0.1</nonProxyHosts></proxy></proxies></settings>`, "")
	s, err := readSettings(Options{HomeDir: home, Tool: "maven"})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Proxies) != 1 || s.Proxies[0].Password != password || s.Proxies[0].undecryptable != "" {
		t.Errorf("proxy %+v", s.Proxies)
	}
	c := NewClient(Options{HomeDir: home, Tool: "maven"})
	if got, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL}, "g", "a"); err != nil || len(got) != 1 {
		t.Fatalf("got %v, %v", got, err)
	}
	_, err = c.Versions(t.Context(), model.Repository{ID: "other", URL: srv.URL}, "g", "b")
	if err == nil || !strings.Contains(err.Error(), "settings.xml server other skipped") || strings.Contains(err.Error(), "4BZF22") ||
		strings.Contains(err.Error(), password) {
		t.Errorf("err %v", err)
	}
	for _, n := range s.notes {
		if strings.Contains(n, password) || strings.Contains(n, "corp") {
			t.Errorf("note %q", n)
		}
	}
}
