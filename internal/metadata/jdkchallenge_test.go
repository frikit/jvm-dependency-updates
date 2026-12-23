package metadata

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The JDK's HeaderParser, step for step: keys end at a space, a comma or
// an '=', a quote without its end runs to the end of the field, a quoted
// string without a key is a value without one, and findValue looks no
// further than such a row. Each table is what sun.net.www.HeaderParser
// gives in JDK 21.0.13 and 25 (#74).
func TestParseJDKHeader(t *testing.T) {
	const none = "<null>"
	for _, tc := range []struct {
		in               string
		rows             []string // key=value, none for a missing one
		charset, realm   string
		firstKey         string
		firstKeyNotFound bool
	}{
		{`Basic realm=Corp`, []string{"basic=" + none, "realm=Corp"}, none, "Corp", "basic", false},
		{`Basic realm="r" , charset = UTF-8`, []string{"basic=" + none, "realm=r", "charset=" + none, "=", "utf-8=" + none}, none, "r", "basic", false},
		{"Basic\trealm=\"r\", charset=UTF-8", []string{"basic\trealm=r", "charset=UTF-8"}, "UTF-8", none, "basic\trealm", false},
		{`Basic realm="r", Digest charset=UTF-8`, []string{"basic=" + none, "realm=r", "digest=" + none, "charset=UTF-8"}, "UTF-8", "r", "basic", false},
		{`Digest realm="a\", Basic charset=UTF-8 x", qop="auth"`, []string{"digest=" + none, `realm=a\`, "basic=" + none, "charset=UTF-8", none + `=, qop=`}, "UTF-8", `a\`, "digest", false},
		{`Basic realm="unterminated`, []string{"basic=" + none, "realm=unterminated"}, none, "unterminated", "basic", false},
		{`Basic realm="public", REALM="private"`, []string{"basic=" + none, "realm=public", "realm=private"}, none, "public", "basic", false},
		{`Basic=x=y`, []string{"x=y"}, none, none, "x", false},
		{`"Basic"`, []string{none + "=Basic"}, none, none, "", true},
		{`Basic realm = "Corp"`, []string{"basic=" + none, "realm=" + none, "=", none + "=Corp"}, none, none, "basic", false},
		{`Basic foo="x"y, realm="r"`, []string{"basic=" + none, "foo=x", "y=" + none, "realm=r"}, none, "r", "basic", false},
		{`, Basic realm=x`, []string{"=" + none, "basic=" + none, "realm=x"}, none, "x", "", false},
		{`Basic "x", realm="r"`, []string{"basic=" + none, none + "=x", "realm=r"}, none, none, "basic", false},
		{`Basic realm="r"  ,`, []string{"basic=" + none, "realm=r"}, none, "r", "basic", false},
		{"\tBASIC Realm=\"Up\"", []string{"basic=" + none, "realm=Up"}, none, "Up", "basic", false},
		// A key before an '=' at the end is no row, but findKey(0) sees it.
		{`Basic=`, nil, none, none, "basic", false},
		{``, nil, none, none, "", true},
	} {
		h := parseJDKHeader(tc.in)
		var rows []string
		show := func(s string, ok bool) string {
			if !ok {
				return none
			}
			return s
		}
		for _, r := range h.rows[:h.n] {
			rows = append(rows, show(r.key, r.hasKey)+"="+show(r.value, r.hasValue))
		}
		if !slices.Equal(rows, tc.rows) {
			t.Errorf("%q: rows %q, want %q", tc.in, rows, tc.rows)
		}
		if cs, ok := h.value("charset"); show(cs, ok) != tc.charset {
			t.Errorf("%q: charset %q, want %q", tc.in, show(cs, ok), tc.charset)
		}
		if r, ok := h.value("realm"); show(r, ok) != tc.realm {
			t.Errorf("%q: realm %q, want %q", tc.in, show(r, ok), tc.realm)
		}
		if k, ok := h.key(0); k != tc.firstKey || ok == tc.firstKeyNotFound {
			t.Errorf("%q: first key %q %v, want %q", tc.in, k, ok, tc.firstKey)
		}
	}
}

// HttpURLConnection (Ivy over the JDK, coursier's proxy Authenticator)
// keeps the last challenge of each scheme, across header fields and within
// one, and answers Digest, else NTLM, else Basic, with that challenge's
// realm and charset; a field without a scheme makes it throw. What
// AuthenticationHeader picks in JDK 21.0.13 and 25 for each input, and
// what an Authenticator was asked through a logging repository (#74).
func TestURLConnChallenges(t *testing.T) {
	for _, tc := range []struct {
		fields                 []string
		scheme, realm, charset string
	}{
		{[]string{`Basic realm="R1"`, `Basic realm="R2"`}, "basic", "R2", ""},
		{[]string{`Basic realm="R1", Basic realm="R2"`}, "basic", "R2", ""},
		{[]string{`Basic realm="R1", charset="UTF-8", Basic realm="R2"`}, "basic", "R2", ""},
		{[]string{`Basic realm="a", charset="UTF-8"`, `Basic realm="b"`}, "basic", "b", ""},
		{[]string{`Basic realm="a"`, `basic realm="b", charset="UTF-8"`, `Bearer x`}, "basic", "b", "UTF-8"},
		{[]string{`Basic realm="a", Bearer, Basic`}, "basic", "", ""},
		{[]string{`Basic realm=Corp`}, "basic", "Corp", ""},
		{[]string{`Bearer realm="token", Basic realm="Corp"`}, "basic", "Corp", ""},
		{[]string{"Basic\trealm=\"r\", charset=UTF-8"}, "basic", "r", "UTF-8"},
		{[]string{`Basic realm="unterminated`}, "basic", "unterminated", ""},
		{[]string{`Basic realm="public", REALM="private"`}, "basic", "public", ""},
		{[]string{`Basic realm = "Corp"`}, "basic", "", ""},
		{[]string{`Basic foo="x"y, realm="r"`}, "basic", "", ""},
		{[]string{`Negotiate, Basic realm="p"`}, "basic", "p", ""},
		{[]string{`Basic realm="r", Digest charset=UTF-8`}, "digest", "r", "UTF-8"},
		{[]string{`Digest realm="d", nonce="n"`, `Basic realm="b"`}, "digest", "b", ""},
		{[]string{`NTLM`, `Basic realm="b"`}, "ntlm", "b", ""},
		// Without a Kerberos login the JDK skips Negotiate and Kerberos
		// (#98; observed with JDK 21.0.13 and 25, for a 401 and a 407).
		{[]string{`Negotiate`, `Basic realm="b"`}, "basic", "b", ""},
		{[]string{`Negotiate, Kerberos`, `Basic realm="b"`}, "basic", "b", ""},
		// Header bytes are ISO-8859-1 characters to Java: C3 A9 is "Ã©"
		// (#98; observed with JDK 21.0.13 and 25 and Ivy 2.6.0).
		{[]string{"Basic realm=\"\xc3\xa9\""}, "basic", "\u00c3\u00a9", ""},
		{[]string{"Basic realm=\"\xe9\""}, "basic", "\u00e9", ""},
		// HttpURLConnection throws: nothing is answered.
		{[]string{`realm="x"`}, "", "", ""},
		{[]string{`Basic realm="a"`, `realm="x"`}, "", "", ""},
		{[]string{`Basic="x"`}, "", "", ""},
		{[]string{`Basic realm="a"`, ``}, "", "", ""},
		{[]string{`Basicx realm="r"`}, "", "", ""},
		{nil, "", "", ""},
	} {
		c := urlConnChallenges(tc.fields, nil, "")
		cs, _ := c.params.value("charset")
		if c.scheme != tc.scheme || c.realm() != tc.realm || cs != tc.charset {
			t.Errorf("%q: %q realm %q charset %q, want %q %q %q", tc.fields, c.scheme, c.realm(), cs, tc.scheme, tc.realm, tc.charset)
		}
		if c.utf8() != (tc.scheme == "basic" && tc.charset == "UTF-8") {
			t.Errorf("%q: UTF-8 %v", tc.fields, c.utf8())
		}
	}
}

// -Dhttp.auth.preference makes HttpURLConnection answer the scheme it
// names when it is offered and not disabled, before its own order;
// spnego and kerberos name Negotiate, which then needs no Kerberos login
// to be chosen, so without one nothing is sent (#111; observed with JDK
// 21.0.13 and 25 through a logging repository and proxy).
func TestURLConnAuthPreference(t *testing.T) {
	digestBasic := []string{`Digest realm="d", nonce="n"`, `Basic realm="b"`}
	for _, tc := range []struct {
		pref     string
		fields   []string
		disabled []string
		scheme   string
	}{
		{"", digestBasic, nil, "digest"},
		{"BASIC", digestBasic, nil, "basic"},
		{"basic", digestBasic, []string{"basic"}, "digest"},
		{"digest", []string{`Basic realm="b"`}, nil, "basic"},
		{"foo", digestBasic, nil, "digest"},
		{"ntlm", []string{`NTLM`, `Basic realm="b"`}, nil, "ntlm"},
		{"basic", []string{`NTLM`, `Basic realm="b"`}, nil, "basic"},
		{"negotiate", []string{`Negotiate`, `Basic realm="b"`}, nil, "negotiate"},
		{"SPNEGO", []string{`Negotiate`, `Basic realm="b"`}, nil, "negotiate"},
		{"Kerberos", []string{`Negotiate`, `Basic realm="b"`}, nil, "negotiate"},
		// kerberos names Negotiate, not the Kerberos scheme.
		{"kerberos", []string{`Kerberos`, `Basic realm="b"`}, nil, "basic"},
		{"bearer", []string{`Bearer realm="t"`, `Basic realm="b"`}, nil, "bearer"},
		{"bäsic", digestBasic, nil, "digest"},
		{"\u20ac", []string{"\xe2\x82\xac", `Basic realm="b"`}, nil, "basic"},
	} {
		pref := jdkAuthPreference(map[string]jvmProperty{"http.auth.preference": {tc.pref, "JAVA_TOOL_OPTIONS"}})
		c := urlConnChallenges(tc.fields, tc.disabled, pref)
		if c.scheme != tc.scheme || c.preferred != (tc.scheme != "" && pref == tc.scheme) {
			t.Errorf("%q with %q: %q (preferred %v), want %q", tc.pref, tc.fields, c.scheme, c.preferred, tc.scheme)
		}
		if c.realm() != "b" && !slices.Contains(tc.disabled, "basic") {
			t.Errorf("%q with %q: realm %q, want the Basic challenge's", tc.pref, tc.fields, c.realm())
		}
	}
	// A system property only: net.properties does not set it.
	if p := jdkAuthPreference(map[string]jvmProperty{"http.auth.preference": {"basic", "/jdk/conf/net.properties, the " + netPropertiesSuffix}}); p != "" {
		t.Errorf("from net.properties: %q", p)
	}
	if p := jdkAuthPreference(nil); p != "" {
		t.Errorf("unset: %q", p)
	}
}

// coursier reads the realm from the last WWW-Authenticate field only, when
// it is Basic and spaces, and only from a quoted value: BasicRealm in
// coursier-cache 2.1.24, 2.1.26 and 2.1.27 for each input; scala-cli
// 1.20.0 sent an entry for realm R2 after two fields for R1 and R2, and
// none for realm Corp after Basic realm=Corp (#74).
func TestCoursierRealm(t *testing.T) {
	for _, tc := range []struct {
		fields []string
		realm  string
		named  bool
	}{
		{[]string{`Basic realm="Artifactory Realm"`}, "Artifactory Realm", true},
		{[]string{`Basic realm=Corp`}, "", false},
		{[]string{`Basic realm="R1"`, `Basic realm="R2"`}, "R2", true},
		{[]string{`Basic realm="R1", Basic realm="R2"`}, "R1", true},
		{[]string{`Basic realm="a"`, `Bearer realm="b"`}, "", false},
		{[]string{`Basic realm="a"`, `Basic realm=b`}, "", false},
		{[]string{`Bearer realm="token", Basic realm="Corp"`}, "", false},
		{[]string{`BASIC   realm="x"`}, "x", true},
		{[]string{"Basic\trealm=\"x\""}, "x", true},
		{[]string{`Basic realm=""`}, "", true},
		{[]string{`Basic charset="UTF-8", realm="SomeRealm"`}, "SomeRealm", true},
		{[]string{`Basic Realm="Up"`}, "Up", true},
		{[]string{`Basic foo="x"y, realm="r"`}, "r", true},
		{[]string{`Basic a=b realm="r"`}, "r", true},
		{[]string{`Basic realm="a",realm="b"`}, "a", true},
		{[]string{`Basic realm="corp", "junk"`}, "corp", true},
		{[]string{`Basic realm="r" junk`}, "", false},
		{[]string{`Basic realm="a b"x`}, "", false},
		{[]string{`Basic realm = "Corp"`}, "", false},
		{[]string{`Basic realm="unterminated`}, "", false},
		{[]string{"Basic realm=\"x\x85y\""}, "", false},
		{[]string{`Basic`}, "", false},
		{[]string{`Basic,realm="x"`}, "", false},
		// Java reads each header byte as one ISO-8859-1 character (#98).
		{[]string{"Basic realm=\"\xc3\xa9\""}, "\u00c3\u00a9", true},
		{nil, "", false},
	} {
		if realm, named := coursierRealm(tc.fields); realm != tc.realm || named != tc.named {
			t.Errorf("%q: %q %v, want %q %v", tc.fields, realm, named, tc.realm, tc.named)
		}
	}
}

// A tool that resolves with coursier answers a challenge with an entry for
// a realm only when the realm coursier reads is that one (coursierRealm;
// observed with scala-cli 1.20.0 against a logging repository) (#74).
func TestCoursierReadsTheLastChallenge(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	unsetRepoEnv(t, "corp")
	for _, tc := range []struct {
		name, challenge, realm string // header fields separated by newlines
		sent                   bool
	}{
		{"the last field", "Basic realm=\"R1\"\nBasic realm=\"R2\"", "R2", true},
		{"not an earlier field", "Basic realm=\"R1\"\nBasic realm=\"R2\"", "R1", false},
		{"the first realm of the field", `Basic realm="R1", Basic realm="R2"`, "R1", true},
		{"no realm that is not quoted", `Basic realm=Corp`, "Corp", false},
		{"no realm after another scheme's field", "Basic realm=\"R\"\nBearer realm=\"x\"", "R", false},
	} {
		for _, tool := range []struct{ name, version string }{{"scala-cli", "1.20.0"}, {"mill", "1.4.1"}} {
			t.Run(tool.name+": "+tc.name, func(t *testing.T) {
				fakeRetryClock(t)
				srv, seen := ivyRepo(t, 401, tc.challenge)
				t.Setenv("COURSIER_CREDENTIALS", srv.URL+"("+tc.realm+") u:p")
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tool.name, ToolVersion: tool.version, Concurrency: 1})
				c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a")
				got := seen()
				sent := slices.ContainsFunc(got, func(a []string) bool { return slices.Contains(a, hexOf("u:p")) })
				if sent != tc.sent || len(got) == 0 || got[0] != nil {
					t.Errorf("Authorization %q, want sent %v after a request without", got, tc.sent)
				}
			})
		}
	}
}

// Ivy over the JDK answers the challenge HttpURLConnection keeps: the last
// Basic challenge, with its own realm and charset; Digest or NTLM instead
// when offered; nothing when HttpURLConnection throws (observed with
// Groovy 6.0.1's Ivy for the realms, and with an Authenticator on JDK
// 21.0.13 and 25 through a logging repository) (#74).
func TestIvyLastChallenge(t *testing.T) {
	unsetRepoEnv(t, "corp")
	entry := func(realm, user, pass string) model.Credential {
		return model.Credential{Host: "127.0.0.1", Realm: realm, Username: user, Password: pass, Ivy: true, Source: "ivysettings.xml"}
	}
	creds := []model.Credential{entry("R1", "u1", "1"), entry("R2", wireUser, wirePass)}
	latin1, utf8 := wireHex(latin1Bytes, wireUser, wirePass), wireHex(utf8Bytes, wireUser, wirePass)
	for _, tc := range []struct {
		name, challenge string // header fields separated by newlines
		want            []string
		err             string
	}{
		{"the last field", "Basic realm=\"R1\"\nBasic realm=\"R2\"", []string{latin1}, ""},
		{"the last challenge of a field", `Basic realm="R1", Basic realm="R2"`, []string{latin1}, ""},
		{"the last challenge's charset", "Basic realm=\"R1\", charset=\"UTF-8\"\nBasic realm=\"R2\"", []string{latin1}, ""},
		{"the last challenge asks for UTF-8", "Basic realm=\"R1\"\nBasic realm=\"R2\", charset=\"UTF-8\"", []string{utf8}, ""},
		{"NTLM before Basic", "NTLM\nBasic realm=\"R2\"", nil, "NTLM"},
		{"a field without a scheme", "Basic realm=\"R2\"\nrealm=\"x\"", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := ivyRepo(t, 401, tc.challenge)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}, "g", "a")
			got := seen()
			if len(got) == 0 || got[0] != nil || len(got) > 1 && !reflect.DeepEqual(got[1], tc.want) || len(got) == 1 && tc.want != nil {
				t.Errorf("Authorization %q, want none, then %q", got, tc.want)
			}
			if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("error %v, want it to name %s", err, tc.err)
			}
		})
	}
}

// Bazel's maven resolver (the JDK's HttpClient) asks for HTTP/2, and over
// HTTP/2 a tab after the scheme stays: "Basic<tab>realm" is no Basic
// challenge, and the resolver does not answer it; over HTTP/1.1 the tab
// is a space (observed with JDK 21.0.13 and 25 through a logging
// repository over HTTP/2 and HTTP/1.1) (#74).
func TestBazelNetrcChallengeHTTP2(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION")
	for _, tc := range []struct {
		name, challenge string
		h2              bool
		want            []string
	}{
		{"a tab over HTTP/2", "Basic\trealm=\"r\", charset=UTF-8", true, []string{"HTTP/2.0 :"}},
		{"a tab over HTTP/1.1", "Basic\trealm=\"r\", charset=UTF-8", false, []string{"HTTP/1.1 :", "HTTP/1.1 nu:n\xc3\xa9"}},
		{"a space over HTTP/2", `Basic realm="r", charset=UTF-8`, true, []string{"HTTP/2.0 :", "HTTP/2.0 nu:n\xc3\xa9"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var sent []string
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, pass, _ := r.BasicAuth()
				mu.Lock()
				sent = append(sent, r.Proto+" "+user+":"+pass)
				mu.Unlock()
				if user == "" {
					w.Header().Set("WWW-Authenticate", tc.challenge)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
			}))
			s.EnableHTTP2 = tc.h2
			s.StartTLS()
			defer s.Close()
			pool := x509.NewCertPool()
			pool.AddCert(s.Certificate())
			u, _ := url.Parse(s.URL)
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			writeFiles(t, home, map[string]string{".netrc": "machine " + u.Hostname() + " login nu password né\n"})
			c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "maven", Build: &model.BuildConfig{RulesJVMExternal: "7.2",
				BazelNetrc: map[string]string{"m": "resolver"}}})
			c.tlsConfig = &tls.Config{RootCAs: pool}
			c.Versions(t.Context(), model.Repository{ID: "m", URL: s.URL + "/m"}, "g", "a")
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(sent, tc.want) {
				t.Errorf("sent %q, want %q", sent, tc.want)
			}
		})
	}
}

// coursier retries once with the same credentials when a 401 names a realm
// it had not seen with them, realm="" too (Some("") in CacheUrl's
// nothingLeftToTry, coursier 2.1.27, from the source), and stops at once
// when the challenge names none (#74).
func TestCoursierEmptyRealmRetry(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
	for _, tc := range []struct {
		challenge string
		sent      int
	}{
		{`Basic realm=""`, 2},
		{`Basic`, 1},
		{`Basic realm=r`, 1},
	} {
		t.Run(tc.challenge, func(t *testing.T) {
			fakeRetryClock(t)
			t.Setenv("JVMUP_REPO_CORP_USERNAME", "u")
			t.Setenv("JVMUP_REPO_CORP_PASSWORD", "p")
			var mu sync.Mutex
			asked := map[string]int{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if u, p, ok := r.BasicAuth(); ok && u == "u" && p == "p" {
					mu.Lock()
					asked[r.URL.Path]++
					mu.Unlock()
				}
				w.Header().Set("WWW-Authenticate", tc.challenge)
				w.WriteHeader(http.StatusUnauthorized)
			}))
			defer srv.Close()
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "scala-cli", ToolVersion: "1.20.0", Concurrency: 1})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a")
			mu.Lock()
			defer mu.Unlock()
			if n := asked["/m2/g/a/maven-metadata.xml"]; n != tc.sent {
				t.Errorf("maven-metadata.xml asked %d times with the credentials, want %d (%v)", n, tc.sent, asked)
			}
		})
	}
}
