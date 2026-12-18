package metadata

import (
	"cmp"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// ivyRepo answers every request without credentials with status and
// challenge, and records the Authorization of each request (nil for none).
func ivyRepo(t *testing.T, status int, challenge string) (*httptest.Server, func() [][]string) {
	var mu sync.Mutex
	var seen [][]string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got []string
		for _, v := range r.Header.Values("Authorization") {
			got = append(got, basicHex(v))
		}
		mu.Lock()
		seen = append(seen, got)
		mu.Unlock()
		if len(got) == 0 {
			// A newline separates header fields.
			for c := range strings.SplitSeq(challenge, "\n") {
				if c != "" {
					w.Header().Add("WWW-Authenticate", c)
				}
			}
			w.WriteHeader(status)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	return s, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return append([][]string(nil), seen...)
	}
}

// Ivy's <credentials> go out only after a 401, and only the entry whose
// realm is exactly the challenge's; an entry without a realm answers a
// challenge that names none. A host has one entry per realm (#43;
// observed with Ant 1.10.18 and Ivy 2.5.3 and 2.6.0, with the JDK and
// with HttpClient 4.5.14, and with Groovy 6.0.1).
func TestIvyCredentialsFollowTheRealm(t *testing.T) {
	for _, k := range []string{"JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	entry := func(realm, user, pass string) model.Credential {
		return model.Credential{Host: "127.0.0.1", Realm: realm, Username: user, Password: pass, Ivy: true, Source: "ivysettings.xml credentials for host 127.0.0.1"}
	}
	creds := []model.Credential{entry("R", wireUser, wirePass), entry("S", "v", "q"), entry("", "w", "x"), entry("S", "v2", "q2")}
	hexOf := func(s string) string { return hex.EncodeToString([]byte(s)) }
	r := wireHex(latin1Bytes, wireUser, wirePass)
	for _, tc := range []struct {
		name, client, challenge string
		status                  int
		want                    [][]string
		note                    string
	}{
		{"the realm of an entry", model.ClientIvy, `Basic realm="R"`, 401, [][]string{nil, {r}}, ""},
		{"the last entry of a realm", model.ClientIvy, `Basic realm="S"`, 401, [][]string{nil, {hexOf("v2:q2")}}, ""},
		{"no realm", model.ClientIvy, `Basic`, 401, [][]string{nil, {hexOf("w:x")}}, ""},
		{"an empty realm", model.ClientIvy, `Basic realm=""`, 401, [][]string{nil, {hexOf("w:x")}}, ""},
		{"another realm", model.ClientIvy, `Basic realm="Other"`, 401, [][]string{nil},
			`Ivy sends an entry only for exactly the realm of the challenge; the entries for this host are for "R", "S", no realm and the repository asked for realm "Other"`},
		{"realms are case-sensitive", model.ClientIvy, `Basic realm="r"`, 401, [][]string{nil}, `asked for realm "r"`},
		{"UTF-8 at once when the challenge asks", model.ClientIvy, `Basic realm="R", charset="UTF-8"`, 401, [][]string{nil, {wireHex(utf8Bytes, wireUser, wirePass)}}, ""},
		{"HttpClient: US-ASCII", model.ClientIvyHTTPClient, `Basic realm="R", charset="UTF-8"`, 401, [][]string{nil, {wireHex(asciiBytes, wireUser, wirePass)}}, ""},
		{"not after a 403", model.ClientIvy, `Basic realm="R"`, 403, [][]string{nil}, ""},
		{"not after a 404", model.ClientIvy, "", 404, [][]string{nil}, ""},
		{"not to another scheme", model.ClientIvy, `Bearer realm="R"`, 401, [][]string{nil}, "asked for no Basic authentication"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := ivyRepo(t, tc.status, tc.challenge)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: tc.client}, "g", "a")
			// The metadata, then the same for the directory listing when it was found.
			if got := seen(); len(got) < len(tc.want) || !reflect.DeepEqual(got[:len(tc.want)], tc.want) || len(got) > len(tc.want) && !reflect.DeepEqual(got[len(tc.want):], tc.want) {
				t.Errorf("Authorization %q, want %q", got, tc.want)
			}
			if tc.note != "" && (err == nil || !strings.Contains(err.Error(), tc.note)) {
				t.Errorf("error %v, want it to say %q", err, tc.note)
			}
		})
	}
}

// The realm as Ivy keys it: an empty or blank realm, of an entry or of a
// challenge, is no realm (Credentials.buildKey trims it), and a realm is
// read from the header one ISO-8859-1 character a byte, so the UTF-8
// bytes of "é" ask for the realm "Ã©". Over HttpClient a Basic challenge
// RFC 9110 calls malformed is answered too, with the realm HttpClient
// reads: a quoted string without its end runs to the end of the field,
// and of a parameter given twice the last counts (#98; observed with Ivy
// 2.6.0 over JDK 21.0.13 and 25 and over HttpClient 4.5.14, through a
// logging repository).
func TestIvyRealmAsIvyKeysIt(t *testing.T) {
	unsetRepoEnv(t, "corp")
	entry := func(realm, user string) model.Credential {
		return model.Credential{Host: "127.0.0.1", Realm: realm, Username: user, Password: "p", Ivy: true, Source: "ivysettings.xml"}
	}
	sent := func(user string) [][]string { return [][]string{nil, {hexOf(user + ":p")}} }
	none := [][]string{nil}
	for _, tc := range []struct {
		name, challenge string
		entries         []model.Credential
		jdk, hc         [][]string
	}{
		{"a blank realm asks for the entry without one", `Basic realm=" "`, []model.Credential{entry("", "u")}, sent("u"), sent("u")},
		{"a blank entry is one without a realm", `Basic`, []model.Credential{entry(" \t", "u")}, sent("u"), sent("u")},
		{"a blank entry answers no realm", `Basic realm="R"`, []model.Credential{entry(" ", "u")}, none, none},
		{"a realm is not trimmed", `Basic realm="R"`, []model.Credential{entry(" R ", "u")}, none, none},
		{"UTF-8 bytes are two characters", "Basic realm=\"\xc3\xa9\"", []model.Credential{entry("é", "u"), entry("Ã©", "v")}, sent("v"), sent("v")},
		{"an ISO-8859-1 byte is one", "Basic realm=\"\xe9\"", []model.Credential{entry("é", "u")}, sent("u"), sent("u")},
		{"a quote without its end", `Basic realm="p`, []model.Credential{entry("p", "u")}, sent("u"), sent("u")},
		{"a realm twice", `Basic realm="p", realm="q"`, []model.Credential{entry("p", "u"), entry("q", "v")}, sent("u"), sent("v")},
		{"two quoted strings in one value", `Basic realm="p" realm="q"`, []model.Credential{entry("p", "u"), entry("p realm=q", "v")}, sent("u"), sent("v")},
		{"a backslash kept", `Basic realm="a\b"`, []model.Credential{entry(`a\b`, "u"), entry("ab", "v")}, sent("u"), sent("u")},
	} {
		for _, client := range []string{model.ClientIvy, model.ClientIvyHTTPClient} {
			t.Run(tc.name+" "+client, func(t *testing.T) {
				want := tc.jdk
				if client == model.ClientIvyHTTPClient {
					want = tc.hc
				}
				srv, seen := ivyRepo(t, 401, tc.challenge)
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: tc.entries}})
				c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: client}, "g", "a")
				got := seen()
				if len(got) < len(want) || !reflect.DeepEqual(got[:len(want)], want) {
					t.Errorf("Authorization %q, want %q first", got, want)
				}
				// When nothing is sent, no request carries credentials.
				for _, a := range got {
					if len(want) == 1 && a != nil {
						t.Errorf("Authorization %q, want none", got)
						break
					}
				}
			})
		}
	}
}

// HttpClient answers a Digest challenge it can read leniently (a realm
// given twice) for any algorithm Java has, aliases included, so Ivy sends
// no Basic; an algorithm Java lacks falls back to Basic (#98; observed
// with Ivy 2.6.0 and HttpClient 4.5.14 on JDK 21.0.13).
func TestIvyHTTPClientDigestAlgorithms(t *testing.T) {
	unsetRepoEnv(t, "corp")
	creds := []model.Credential{{Host: "127.0.0.1", Realm: "d", Username: "u", Password: "1", Ivy: true, Source: "ivysettings.xml"}}
	for _, tc := range []struct {
		digest string
		want   [][]string
	}{
		{`Digest realm="d", realm="d", nonce="n", algorithm=SHA256`, [][]string{nil}},
		{`Digest realm="d", nonce="n", algorithm=sha3-256`, [][]string{nil}},
		{`Digest realm="d", nonce="n", algorithm=SHA-999`, [][]string{nil, {hexOf("u:1")}}},
	} {
		t.Run(tc.digest, func(t *testing.T) {
			srv, seen := ivyRepo(t, 401, tc.digest+"\n"+`Basic realm="d"`)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvyHTTPClient}, "g", "a")
			got := seen()
			if len(got) < len(tc.want) || !reflect.DeepEqual(got[:len(tc.want)], tc.want) {
				t.Errorf("Authorization %q, want %q first", got, tc.want)
			}
			if len(tc.want) == 1 && (err == nil || !strings.Contains(err.Error(), "Digest")) {
				t.Errorf("error %v, want it to name Digest", err)
			}
		})
	}
}

// Over the JDK, Ivy answers the scheme -Dhttp.auth.preference names when the
// repository offers it: Basic before Digest, nothing for Negotiate without
// a Kerberos login. HttpClient does not read the property (#111; observed
// with Ivy 2.6.0 over JDK 21.0.13 and over HttpClient 4.5.14).
func TestIvyAuthPreference(t *testing.T) {
	unsetRepoEnv(t, "corp")
	creds := []model.Credential{
		{Host: "127.0.0.1", Realm: "b", Username: "u", Password: "1", Ivy: true, Source: "ivysettings.xml"},
		{Host: "127.0.0.1", Realm: "d", Username: "v", Password: "2", Ivy: true, Source: "ivysettings.xml"},
	}
	const digest = `Digest realm="d", nonce="n", algorithm=SHA-256`
	for _, tc := range []struct {
		name, opts, client, challenge string
		want                          [][]string
		note                          string
	}{
		{"Digest first", "", model.ClientIvy, digest + "\n" + `Basic realm="b"`, [][]string{nil}, "offers Digest authentication, which Ivy uses rather than Basic"},
		{"basic preferred", "-Dhttp.auth.preference=Basic", model.ClientIvy, digest + "\n" + `Basic realm="b"`, [][]string{nil, {hexOf("u:1")}}, ""},
		{"negotiate preferred", "-Dhttp.auth.preference=negotiate", model.ClientIvy, "Negotiate\n" + `Basic realm="b"`, [][]string{nil},
			"offers Negotiate authentication, which -Dhttp.auth.preference makes the JDK answer rather than Basic"},
		{"spnego is negotiate", "-Dhttp.auth.preference=SPNEGO", model.ClientIvy, "Negotiate\n" + `Basic realm="b"`, [][]string{nil}, "Negotiate"},
		{"not offered", "-Dhttp.auth.preference=ntlm", model.ClientIvy, "Negotiate\n" + `Basic realm="b"`, [][]string{nil, {hexOf("u:1")}}, ""},
		{"HttpClient ignores it", "-Dhttp.auth.preference=basic", model.ClientIvyHTTPClient, digest + "\n" + `Basic realm="b"`, [][]string{nil}, "Digest"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", tc.opts)
			srv, seen := ivyRepo(t, 401, tc.challenge)
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: creds}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: tc.client}, "g", "a")
			if got := seen(); len(got) < len(tc.want) || !reflect.DeepEqual(got[:len(tc.want)], tc.want) {
				t.Errorf("Authorization %q, want %q first", got, tc.want)
			}
			if tc.note != "" && (err == nil || !strings.Contains(err.Error(), tc.note)) {
				t.Errorf("error %v, want it to say %q", err, tc.note)
			}
		})
	}
}

// Ivy keeps its entries by host as written and looks hosts up
// case-sensitively: over the JDK the URL's host as written, over
// HttpClient that host in lower case, once an entry names the URL's host
// as written (#111; observed with Ivy 2.6.0 over JDK 21.0.13 and over
// HttpClient 4.5.14).
func TestIvyHostCase(t *testing.T) {
	unsetRepoEnv(t, "corp")
	entry := func(host, user string) model.Credential {
		return model.Credential{Host: host, Realm: "b", Username: user, Password: "p", Ivy: true, Source: "ivysettings.xml"}
	}
	sent := func(user string) [][]string { return [][]string{nil, {hexOf(user + ":p")}} }
	none := [][]string{nil}
	for _, tc := range []struct {
		name, client, host string
		entries            []model.Credential
		want               [][]string
		note               string
	}{
		{"JDK: the host as written", model.ClientIvy, "LocalHost", []model.Credential{entry("LocalHost", "u")}, sent("u"), ""},
		{"JDK: another case", model.ClientIvy, "LocalHost", []model.Credential{entry("localhost", "u")}, none,
			"Ivy's credentials for host localhost not sent: Ivy looks the host up case-sensitively, as the repository's URL writes it, and asked for LocalHost"},
		{"JDK: an entry in upper case", model.ClientIvy, "localhost", []model.Credential{entry("LOCALHOST", "u")}, none, "for host LOCALHOST not sent"},
		{"HttpClient: lower case", model.ClientIvyHTTPClient, "localhost", []model.Credential{entry("localhost", "u")}, sent("u"), ""},
		{"HttpClient: the lower-case entry answers", model.ClientIvyHTTPClient, "LocalHost", []model.Credential{entry("LocalHost", "u"), {Host: "localhost", Realm: "b", Username: "v", Password: "p", Ivy: true, Source: "src"}}, sent("v"), ""},
		{"HttpClient: an entry as written never answers", model.ClientIvyHTTPClient, "LocalHost", []model.Credential{entry("LocalHost", "u")}, none,
			"Ivy's credentials for host LocalHost not sent: Ivy looks the host up case-sensitively, in lower case, as Apache HttpClient asks for it, and asked for localhost"},
		// Ivy then sets up no credentials at all (hasCredentialsConfigured),
		// and the 401 says why (#127).
		{"HttpClient: no entry for the host as written", model.ClientIvyHTTPClient, "LocalHost", []model.Credential{entry("localhost", "u")}, none,
			"Ivy's credentials for host localhost not sent: Ivy over Apache HttpClient sends credentials only to a host it has an entry for as the repository's URL writes it, case and all, and the URL writes LocalHost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := ivyRepo(t, 401, `Basic realm="b"`)
			_, port, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: tc.entries}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: "http://" + tc.host + ":" + port + "/m2/", Client: tc.client}, "g", "a")
			got := seen()
			if len(got) < len(tc.want) || !reflect.DeepEqual(got[:len(tc.want)], tc.want) {
				t.Errorf("Authorization %q, want %q first", got, tc.want)
			}
			for _, a := range got {
				if len(tc.want) == 1 && a != nil {
					t.Errorf("Authorization %q, want none", got)
					break
				}
			}
			if tc.note != "" && (err == nil || !strings.Contains(err.Error(), tc.note)) {
				t.Errorf("error %v, want it to say %q", err, tc.note)
			}
		})
	}
}

// A redirect to the same host in another case asks Ivy again, for the
// entry of that host as written (#111).
func TestIvyHostCaseRedirect(t *testing.T) {
	unsetRepoEnv(t, "corp")
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := strings.Cut(r.Host, ":")
		auth := basicHex(r.Header.Get("Authorization"))
		mu.Lock()
		seen = append(seen, host+" "+auth)
		mu.Unlock()
		switch {
		case host == "LocalHost" && auth == hexOf("u:p"):
			http.Redirect(w, r, "http://localhost:"+strings.Split(r.Host, ":")[1]+r.URL.Path, http.StatusFound)
		case host == "localhost" && auth == hexOf("v:p"):
			w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
		default:
			w.Header().Set("WWW-Authenticate", `Basic realm="b"`)
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	_, port, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	entries := []model.Credential{
		{Host: "LocalHost", Realm: "b", Username: "u", Password: "p", Ivy: true, Source: "ivysettings.xml"},
		{Host: "localhost", Realm: "b", Username: "v", Password: "p", Ivy: true, Source: "ivysettings.xml"},
	}
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: &model.BuildConfig{Credentials: entries}})
	vs, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: "http://LocalHost:" + port + "/m2/", Client: model.ClientIvy}, "g", "a")
	mu.Lock()
	defer mu.Unlock()
	if err != nil || len(vs) != 1 || !slices.Contains(seen, "localhost "+hexOf("v:p")) {
		t.Errorf("versions %v, %v; requests %q", vs, err, seen)
	}
}

// Ivy answers a proxy's 407 its own way. Over the JDK, IvyAuthenticator
// gives -Dhttp.proxyUser and -Dhttp.proxyPassword, for http and https
// repositories, which the JDK sends only in answer to a Basic challenge it
// does not disable (Basic through a tunnel by default), in the charset it
// asks for, then with every request through that proxy. Over HttpClient,
// Ivy answers with its entry for the proxy's host (lower case) and realm,
// only for a repository whose host it has an entry for, in US-ASCII, and
// again for each request (#111; observed with Ivy 2.6.0 over JDK 21.0.13
// and 25 and over HttpClient 4.5.14 through a logging proxy).
func TestIvyProxyCredentials(t *testing.T) {
	clearProxyEnv(t)
	unsetRepoEnv(t, "corp")
	latin1, utf8, ascii := wireHex(latin1Bytes, wireUser, wirePass), wireHex(utf8Bytes, wireUser, wirePass), wireHex(asciiBytes, wireUser, wirePass)
	const plain, utf8Challenge = `Basic realm="proxy"`, `Basic realm="proxy", charset="UTF-8"`
	repoEntry := model.Credential{Host: "repo.example.invalid", Realm: "r", Username: "ru", Password: "rp", Ivy: true, Source: "ivysettings.xml"}
	proxyEntry := func(host, realm string) model.Credential {
		return model.Credential{Host: host, Realm: realm, Username: wireUser, Password: wirePass, Ivy: true, Source: "ivysettings.xml"}
	}
	for _, tc := range []struct {
		name, tool, client, scheme, opts, challenge, accept string
		entries                                             func(proxyHost string) []model.Credential
		want                                                []string // the first requests the proxy saw
		later                                               string   // what every later request carries
		note                                                string
	}{
		{name: "JDK", client: model.ClientIvy, opts: "-Dhttp.proxyUser=" + wireUser + " -Dhttp.proxyPassword=" + wirePass, challenge: plain, accept: latin1, want: []string{"", latin1}, later: latin1},
		{name: "JDK: UTF-8 when the proxy asks", client: model.ClientIvy, opts: "-Dhttp.proxyUser=" + wireUser + " -Dhttp.proxyPassword=" + wirePass, challenge: utf8Challenge, accept: utf8, want: []string{"", utf8}, later: utf8},
		{name: "JDK: the password defaults to empty", client: model.ClientIvy, opts: "-Dhttp.proxyUser=" + wireUser, challenge: plain, accept: wireHex(latin1Bytes, wireUser, ""), want: []string{"", wireHex(latin1Bytes, wireUser, "")}},
		{name: "JDK: none to a proxy that does not ask", client: model.ClientIvy, opts: "-Dhttp.proxyUser=" + wireUser, want: []string{""}, later: ""},
		{name: "JDK CONNECT: Basic disabled by default", client: model.ClientIvy, scheme: "https", opts: "-Dhttp.proxyUser=" + wireUser, challenge: plain, want: []string{"CONNECT "},
			note: "the JDK does not send Ivy's -Dhttp.proxyUser (JAVA_TOOL_OPTIONS) through a tunnel: jdk.http.auth.tunneling.disabledSchemes disables Basic authentication by default"},
		{name: "JDK CONNECT: Basic enabled", client: model.ClientIvy, scheme: "https", opts: "-Dhttp.proxyUser=" + wireUser + " -Dhttp.proxyPassword=" + wirePass + " -Djdk.http.auth.tunneling.disabledSchemes=", challenge: plain, accept: latin1, want: []string{"CONNECT ", "CONNECT " + latin1}},
		{name: "JDK: Basic disabled for plain requests", client: model.ClientIvy, opts: "-Dhttp.proxyUser=" + wireUser + " -Djdk.http.auth.proxying.disabledSchemes=Basic", challenge: plain, want: []string{""},
			note: "-Djdk.http.auth.proxying.disabledSchemes (JAVA_TOOL_OPTIONS) disables Basic authentication"},
		{name: "JDK: not https.proxyUser", client: model.ClientIvy, opts: "-Dhttps.proxyUser=" + wireUser, challenge: plain, want: []string{""}, note: "not -Dhttps.proxyUser (JAVA_TOOL_OPTIONS)"},
		{name: "JDK: a blank user", client: model.ClientIvy, opts: `"-Dhttp.proxyUser= "`, challenge: plain, want: []string{""}},
		{name: "JDK: Basic preferred to Digest", client: model.ClientIvy, opts: "-Dhttp.proxyUser=" + wireUser + " -Dhttp.proxyPassword=" + wirePass + " -Dhttp.auth.preference=basic",
			challenge: `Digest realm="d", nonce="n", algorithm=SHA-256` + "\n" + plain, accept: latin1, want: []string{"", latin1}},
		{name: "sbt's Ivy", tool: "sbt", client: model.ClientIvy, opts: "-Dhttp.proxyUser=" + wireUser + " -Dhttp.proxyPassword=" + wirePass, challenge: plain, accept: latin1, want: []string{"", latin1}, later: latin1},
		{name: "not sbt's coursier", tool: "sbt", opts: "-Dhttp.proxyUser=" + wireUser, challenge: plain, want: []string{""}},
		{name: "not the Maven tasks' repositories", opts: "-Dhttp.proxyUser=" + wireUser, challenge: plain, want: []string{""}},
		{name: "HttpClient", client: model.ClientIvyHTTPClient, challenge: utf8Challenge, accept: ascii,
			entries: func(h string) []model.Credential { return []model.Credential{repoEntry, proxyEntry(h, "proxy")} }, want: []string{"", ascii, "", ascii}},
		{name: "HttpClient CONNECT", client: model.ClientIvyHTTPClient, scheme: "https", challenge: plain, accept: ascii,
			entries: func(h string) []model.Credential { return []model.Credential{repoEntry, proxyEntry(h, "proxy")} }, want: []string{"CONNECT ", "CONNECT " + ascii}},
		{name: "HttpClient: not -Dhttp.proxyUser", client: model.ClientIvyHTTPClient, opts: "-Dhttp.proxyUser=" + wireUser, challenge: plain,
			entries: func(string) []model.Credential { return []model.Credential{repoEntry} }, want: []string{""}, note: "only with its <credentials> for the proxy's host"},
		{name: "HttpClient: no entry for the repository's host", client: model.ClientIvyHTTPClient, challenge: plain,
			entries: func(h string) []model.Credential { return []model.Credential{proxyEntry(h, "proxy")} }, want: []string{""}, note: "only requests to a host it has <credentials> for"},
		{name: "HttpClient: another realm", client: model.ClientIvyHTTPClient, challenge: plain,
			entries: func(h string) []model.Credential { return []model.Credential{repoEntry, proxyEntry(h, "other")} }, want: []string{""}, note: "and the realm of its Basic challenge"},
		{name: "HttpClient CONNECT: another realm", client: model.ClientIvyHTTPClient, scheme: "https", challenge: plain,
			entries: func(h string) []model.Credential { return []model.Credential{repoEntry, proxyEntry(h, "other")} }, want: []string{"CONNECT "}, note: "and the realm of its Basic challenge"},
		{name: "HttpClient: Digest answered", client: model.ClientIvyHTTPClient, challenge: `Digest realm="proxy", nonce="n"` + "\n" + plain,
			entries: func(h string) []model.Credential { return []model.Credential{repoEntry, proxyEntry(h, "proxy")} }, want: []string{""}, note: "when it can answer its Digest challenge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A proxy that asks takes nothing but tc.accept.
			p, seen := wireProxy(t, tc.challenge, cmp.Or(tc.accept, "none"))
			pu, _ := url.Parse(p.URL)
			t.Setenv("JAVA_TOOL_OPTIONS", "-Dhttp.proxyHost="+pu.Hostname()+" -Dhttp.proxyPort="+pu.Port()+" -Dhttps.proxyHost="+pu.Hostname()+" -Dhttps.proxyPort="+pu.Port()+" -Dhttp.nonProxyHosts= "+tc.opts)
			var build *model.BuildConfig
			if tc.entries != nil {
				build = &model.BuildConfig{Credentials: tc.entries(pu.Hostname())}
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: cmp.Or(tc.tool, "ant"), Build: build})
			repo := model.Repository{ID: "corp", URL: cmp.Or(tc.scheme, "http") + "://repo.example.invalid/m2/", Client: tc.client}
			_, err := c.Versions(t.Context(), repo, "g", "a")
			// A second lookup, for what goes with later requests.
			c.Versions(t.Context(), repo, "g", "b")
			got := seen()
			if len(got) < len(tc.want) || !slices.Equal(got[:len(tc.want)], tc.want) {
				t.Errorf("proxy saw %q, want %q first", got, tc.want)
			} else if later := cmp.Or(tc.later, tc.want[0]); tc.later != "" || len(tc.want) == 1 {
				for _, g := range got[len(tc.want):] {
					if g != later {
						t.Errorf("proxy saw %q, want %q after %q", got, later, tc.want)
						break
					}
				}
			}
			if tc.note != "" && (err == nil || !strings.Contains(err.Error(), tc.note)) {
				t.Errorf("error %v, want it to say %q", err, tc.note)
			}
			if err != nil && strings.Contains(err.Error(), "pé") {
				t.Errorf("the error shows the password: %v", err)
			}
		})
	}
}

// Ivy's entries never go to a repository the build reads otherwise, such as
// one of the Resolver Ant tasks on the same host, and JVMUP_REPO_<ID>_*
// still wins, sent at once.
func TestIvyCredentialsOnlyForIvy(t *testing.T) {
	for _, k := range []string{"JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	srv, seen := ivyRepo(t, 401, `Basic realm="R"`)
	build := &model.BuildConfig{Credentials: []model.Credential{{Host: "127.0.0.1", Realm: "R", Username: "u", Password: "p", Ivy: true, Source: "src"}}}
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: build})
	c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a")
	if got := seen(); !reflect.DeepEqual(got, [][]string{nil}) {
		t.Errorf("Authorization %q, want none", got)
	}
	// An entry without a realm waits for the challenge too, and does not
	// answer one that names a realm.
	noRealm := &model.BuildConfig{Credentials: []model.Credential{{Host: "127.0.0.1", Username: "w", Password: "x", Ivy: true, Source: "src"}}}
	c = NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: noRealm})
	c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}, "g", "a")
	if got := seen()[1:]; !reflect.DeepEqual(got, [][]string{nil}) {
		t.Errorf("Authorization %q, want none", got)
	}
	t.Setenv("JVMUP_REPO_CORP_USERNAME", "e")
	t.Setenv("JVMUP_REPO_CORP_PASSWORD", "v")
	c = NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "ant", Build: build})
	c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}, "g", "a")
	if got, want := seen()[2:3], [][]string{{hex.EncodeToString([]byte("e:v"))}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Authorization %q, want %q", got, want)
	}
}

// Ivy in Ant and Groovy Grape reads no settings.xml: neither its mirrors
// nor its servers apply to the repositories it reads, while the Resolver
// Ant tasks and JBang, read by the same tools, use both (#43; observed
// with Ant 1.10.18 and Ivy 2.5.3, and Groovy 6.0.1).
func TestIvyReadsNoSettingsXML(t *testing.T) {
	for _, k := range []string{"JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	repo, seenRepo := ivyRepo(t, 401, `Basic realm="r"`)
	mirror, seenMirror := ivyRepo(t, 401, `Basic realm="r"`)
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": fmt.Sprintf(`<settings>
<servers><server><id>corp</id><username>sx</username><password>sy</password></server></servers>
<mirrors><mirror><id>mir</id><mirrorOf>*</mirrorOf><url>%s/mirror/</url></mirror></mirrors></settings>`, mirror.URL)})
	for _, tool := range []string{"ant", "scripts"} {
		for _, client := range []string{model.ClientIvy, model.ClientIvyHTTPClient, ""} {
			t.Run(tool+" "+client, func(t *testing.T) {
				beforeRepo, beforeMirror := len(seenRepo()), len(seenMirror())
				c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tool})
				_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: repo.URL + "/m2/", Client: client}, "g", "a")
				gotRepo, gotMirror := seenRepo()[beforeRepo:], seenMirror()[beforeMirror:]
				if client == "" {
					// The tool's other resolver: the mirror, with the server's credentials.
					if len(gotRepo) != 0 || len(gotMirror) == 0 {
						t.Errorf("repository %q, mirror %q: want the mirror", gotRepo, gotMirror)
					}
					return
				}
				if len(gotMirror) != 0 || !reflect.DeepEqual(gotRepo, [][]string{nil}) {
					t.Errorf("repository %q, mirror %q: want the repository, without credentials", gotRepo, gotMirror)
				}
				name := map[string]string{"ant": "Ivy", "scripts": "Groovy Grape"}[tool]
				if err == nil || !strings.Contains(err.Error(), "settings.xml mirror mir not used: "+name+" does not read settings.xml mirrors") {
					t.Errorf("error %v", err)
				}
			})
		}
	}
}

// A POM is read once per client for each way the tool reads the
// repository: an sbt build's Ivy and coursier send the same credentials as
// different bytes, so a POM that Ivy cannot read (a 401) is still read for
// coursier, and its relocation found (#43).
func TestPOMCachePerClient(t *testing.T) {
	const pom = `<project><distributionManagement><relocation><groupId>g2</groupId></relocation></distributionManagement></project>`
	utf8 := wireHex(utf8Bytes, wireUser, wirePass)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if basicHex(r.Header.Get("Authorization")) != utf8 {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, pom)
	}))
	t.Cleanup(srv.Close)
	// sbt 1.11.7 matches its credentials by host name alone (#80).
	host, _, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	cred := model.Credential{Host: host, Username: wireUser, Password: wirePass, Source: "src"}
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.11.7", Build: &model.BuildConfig{Credentials: []model.Credential{cred}}})
	ivy := model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}
	if _, err := c.Relocation(t.Context(), ivy, "g", "a", "1"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("Ivy: error %v, want a 401", err)
	}
	coursier := ivy
	coursier.Client = ""
	rel, err := c.Relocation(t.Context(), coursier, "g", "a", "1")
	if err != nil || rel == nil || rel.Group != "g2" {
		t.Errorf("coursier: relocation %v, error %v", rel, err)
	}
}
