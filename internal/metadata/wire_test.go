package metadata

import (
	"cmp"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Each charset gives the bytes its tool sends for "é" (U+00E9), "€" (U+20AC)
// and U+0085 (a C1 control, which HttpCore replaces).
func TestEncode(t *testing.T) {
	const in = "p-é€\u0085"
	for _, tc := range []struct {
		cs       charset
		http2    bool
		want     string // hex
		replaced bool
		err      bool
	}{
		{cs: utf8Bytes, want: hex.EncodeToString([]byte(in))},
		{cs: latin1Bytes, want: "702de93f85", replaced: true},
		{cs: asciiBytes, want: "702d3f3f3f", replaced: true},
		{cs: httpcoreBytes, want: "702de93f3f", replaced: true},
		{cs: jdkBytes, err: true},
		{cs: jdkBytes, http2: true, err: true},
	} {
		out, replaced, err := encode(in, tc.cs, tc.http2)
		if got := hex.EncodeToString([]byte(out)); got != tc.want || replaced != tc.replaced || (err != nil) != tc.err {
			t.Errorf("charset %d http2 %v: got %s %v %v, want %s %v err %v", tc.cs, tc.http2, got, replaced, err, tc.want, tc.replaced, tc.err)
		}
	}
	// The JDK's HttpClient: '?' over HTTP/1.1, the byte over HTTP/2.
	for _, tc := range []struct {
		http2 bool
		want  string
	}{{false, "742d3f"}, {true, "742de9"}} {
		if out, _, err := encode("t-é", jdkBytes, tc.http2); hex.EncodeToString([]byte(out)) != tc.want || err != nil {
			t.Errorf("jdk http2 %v: got %x %v", tc.http2, out, err)
		}
	}
	// A byte that is not UTF-8 was U+FFFD in Java.
	if out, replaced, _ := encode("a\xff", latin1Bytes, false); out != "a?" || !replaced {
		t.Errorf("invalid UTF-8: %q", out)
	}
}

func TestWireFor(t *testing.T) {
	for _, tc := range []struct {
		tool, version string
		basic, header charset
	}{
		{"gradle", "9.9.4", asciiBytes, httpcoreBytes},
		{"maven", "3.10.3", latin1Bytes, httpcoreBytes},
		{"maven", "3.9.0", latin1Bytes, httpcoreBytes},
		{"maven", "", latin1Bytes, httpcoreBytes},
		{"maven", "3.8.8", utf8Bytes, httpcoreBytes},
		{"jeka", "", utf8Bytes, jdkBytes},
		{"leiningen", "", latin1Bytes, httpcoreBytes},
		{"clojure", "", latin1Bytes, httpcoreBytes},
		{"scripts", "", latin1Bytes, httpcoreBytes},
		{"ant", "", latin1Bytes, httpcoreBytes},
		{"sbt", "1.11.7", utf8Bytes, utf8Bytes},
		{"mill", "", utf8Bytes, utf8Bytes},
		{"bld", "", utf8Bytes, utf8Bytes},
		{"amper", "", utf8Bytes, utf8Bytes},
		{"bazel", "", utf8Bytes, utf8Bytes},
		{"", "", utf8Bytes, utf8Bytes},
	} {
		if w := wireFor(tc.tool, tc.version, wireOptions{}); w.basic != tc.basic || w.header != tc.header {
			t.Errorf("%s %s: got %d %d, want %d %d", tc.tool, tc.version, w.basic, w.header, tc.basic, tc.header)
		}
	}
}

// jvmup sends credentials with the bytes the build tool sends (#18): the
// Basic payload and header values are checked byte for byte, as a server
// sees them. A password the tool sends with '?' is rejected by the server,
// and the error says why without showing the password.
func TestCredentialsOnTheWire(t *testing.T) {
	const pass = "s3cret-é€"
	var mu sync.Mutex
	var auth []string
	var token string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth, token = r.Header.Values("Authorization"), r.Header.Get("X-Token")
		mu.Unlock()
		// Only the UTF-8 password is right.
		if len(auth) == 0 || auth[0] != "Basic "+base64.StdEncoding.EncodeToString([]byte("u:"+pass)) {
			// Maven 3.9 and later answer it (#175), and Wagon (#167).
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	basic := func(hexed string) string {
		b, _ := hex.DecodeString(hexed)
		return "Basic " + base64.StdEncoding.EncodeToString(b)
	}
	for _, tc := range []struct {
		tool, version string
		cred          model.Credential
		auth          []string
		token         string // hex
		err           string
	}{
		{tool: "gradle", version: "9.9.4", cred: model.Credential{Username: "u", Password: pass},
			auth: []string{basic("753a7333637265742d3f3f")},
			err:  "Gradle sends some characters of the password as '?', and so did jvmup"},
		{tool: "maven", version: "3.10.3", cred: model.Credential{Username: "u", Password: pass},
			auth: []string{basic("753a7333637265742de93f")}, err: "Maven sends some characters of the password as '?'"},
		{tool: "maven", version: "3.8.8", cred: model.Credential{Username: "u", Password: pass},
			auth: []string{basic(hex.EncodeToString([]byte("u:" + pass)))}},
		{tool: "sbt", cred: model.Credential{Username: "u", Password: pass},
			auth: []string{basic(hex.EncodeToString([]byte("u:" + pass)))}},
		{tool: "jeka", cred: model.Credential{Username: "u", Password: pass},
			auth: []string{basic(hex.EncodeToString([]byte("u:" + pass)))}},
		{tool: "gradle", cred: model.Credential{Headers: map[string]string{"X-Token": "t-é€"}},
			token: "742de93f", err: "Gradle sends some characters of header X-Token as '?'"},
		// Plain HTTP: the JDK's HttpClient uses HTTP/1.1.
		{tool: "jeka", cred: model.Credential{Username: "u", Password: pass, Headers: map[string]string{"X-Token": "t-é"}},
			auth: []string{basic(hex.EncodeToString([]byte("u:" + pass)))}, token: "742d3f"},
		{tool: "jeka", cred: model.Credential{Username: "u", Password: pass, Headers: map[string]string{"X-Token": "t-€"}},
			err: "header X-Token from src has a character above U+00FF, which JeKa cannot send: the build fails on it too"},
		// A JeKa named repository sends Basic, then its own Authorization.
		{tool: "jeka", cred: model.Credential{Username: "u", Password: pass, ExtraAuthorization: "Bearer tok"},
			auth: []string{basic(hex.EncodeToString([]byte("u:" + pass))), "Bearer tok"}},
	} {
		t.Run(tc.tool+" "+tc.version+" "+tc.err, func(t *testing.T) {
			tc.cred.RepositoryID, tc.cred.Host, tc.cred.Source = "corp", host, "src"
			mu.Lock()
			auth, token = nil, ""
			mu.Unlock()
			c := NewClient(Options{HomeDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version, Build: &model.BuildConfig{Credentials: []model.Credential{tc.cred}}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/"}, "g", "a")
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("got error %v, want %q", err, tc.err)
			}
			if err != nil && (strings.Contains(err.Error(), "s3cret") || strings.ContainsAny(err.Error(), "é€") || strings.Contains(err.Error(), "tok")) {
				t.Errorf("the error shows a secret: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if strings.Contains(tc.err, "U+00FF") {
				if auth != nil {
					t.Errorf("a request was sent: %q", auth)
				}
				return
			}
			if !slices.Equal(auth, tc.auth) {
				t.Errorf("Authorization %q, want %q", auth, tc.auth)
			}
			if got := hex.EncodeToString([]byte(token)); got != tc.token {
				t.Errorf("X-Token %s, want %s", got, tc.token)
			}
		})
	}
}

// The test credentials: é (U+00E9) is one byte in ISO-8859-1 and two in
// UTF-8, € (U+20AC) has no ISO-8859-1 byte.
const (
	wireUser = "ué"
	wirePass = "pé€"
)

// wireHex is user:pass as charset cs sends it, in hex.
func wireHex(cs charset, user, pass string) string {
	raw, _, _ := encode(user+":"+pass, cs, false)
	return hex.EncodeToString([]byte(raw))
}

// basicHex decodes a Basic header value to hex ("" for anything else).
func basicHex(v string) string {
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(v, "Basic "))
	if err != nil || !strings.HasPrefix(v, "Basic ") {
		return ""
	}
	return hex.EncodeToString(b)
}

func TestWireForProxyAndUserinfo(t *testing.T) {
	for _, tc := range []struct {
		tool, version             string
		o                         wireOptions
		basic, proxy              charset
		challenge, proxyChallenge bool
		userinfo                  userinfoMode
	}{
		{tool: "gradle", basic: asciiBytes, proxy: asciiBytes},
		{tool: "maven", version: "3.10.3", basic: latin1Bytes, proxy: latin1Bytes},
		{tool: "maven", version: "3.8.8", basic: utf8Bytes, proxy: asciiBytes, userinfo: userinfoRaw},
		{tool: "sbt", userinfo: userinfoNone},
		{tool: "mill", proxy: latin1Bytes, proxyChallenge: true, userinfo: userinfoRaw},
		{tool: "scala-cli", proxy: latin1Bytes, proxyChallenge: true, userinfo: userinfoRaw},
		{tool: "pants", proxy: latin1Bytes, proxyChallenge: true, userinfo: userinfoRaw},
		{tool: "bazel", proxy: latin1Bytes, proxyChallenge: true, userinfo: userinfoRaw},
		{tool: "jeka", userinfo: userinfoNone},
		{tool: "bleep", userinfo: userinfoNone},
		{tool: "amper", userinfo: userinfoNone},
		{tool: "bld", userinfo: userinfoNone},
		{tool: "buck2", userinfo: userinfoNone},
		{tool: "please"},
		{tool: ""},
	} {
		w := wireFor(tc.tool, tc.version, tc.o).forRepo("corp")
		if w.basic != tc.basic || w.proxy != tc.proxy || w.challenge != tc.challenge || w.proxyChallenge != tc.proxyChallenge || w.userinfo != tc.userinfo {
			t.Errorf("%s %s: got %+v", tc.tool, tc.version, w)
		}
	}
}

// Maven 3.9 and later send credentials as maven-resolver's configuration
// says (observed with Maven 3.9.11, 3.9.16, 3.10.2 and 3.10.3, and
// 4.0.0-alpha-3 to rc-7; 3.9.0 and alpha-3 have no preemptiveAuth) (#233).
func TestMavenForRepo(t *testing.T) {
	apache := func(props ...string) map[string]string {
		m := map[string]string{"maven.resolver.transport": "apache"}
		for _, p := range props {
			k, v, _ := strings.Cut(p, "=")
			m[k] = v
		}
		return m
	}
	const preemptive, utf8Encoding = "aether.transport.http.preemptiveAuth=true", "aether.transport.http.credentialEncoding=UTF-8"
	for _, tc := range []struct {
		name, version string
		props         map[string]string
		basic, proxy  charset
		userinfo      userinfoMode
	}{
		{name: "default", version: "3.10.3", basic: latin1Bytes, proxy: latin1Bytes},
		{name: "unknown version", basic: latin1Bytes, proxy: latin1Bytes},
		{name: "wagon", version: "3.9.11", props: map[string]string{"maven.resolver.transport": "wagon"}, basic: utf8Bytes, proxy: asciiBytes, userinfo: userinfoRaw},
		{name: "wagon ignores the resolver's options", version: "3.10.3",
			props: map[string]string{"maven.resolver.transport": "wagon", "aether.transport.http.credentialEncoding": "US-ASCII", "aether.transport.http.preemptiveAuth": "true"},
			basic: utf8Bytes, proxy: asciiBytes, userinfo: userinfoRaw},
		{name: "3.10 credentialEncoding", version: "3.10.3", props: map[string]string{"aether.transport.http.credentialEncoding": "UTF-8"}, basic: utf8Bytes, proxy: utf8Bytes},
		{name: "3.10 ignores the 3.9 name", version: "3.10.3", props: map[string]string{"aether.connector.http.credentialEncoding": "UTF-8"}, basic: latin1Bytes, proxy: latin1Bytes},
		{name: "3.9 credentialEncoding for the repository", version: "3.9.11", props: map[string]string{"aether.connector.http.credentialEncoding.corp": "utf8", "aether.connector.http.credentialEncoding": "US-ASCII"}, basic: utf8Bytes, proxy: utf8Bytes},
		{name: "3.9 credentialEncoding for another repository", version: "3.9.11", props: map[string]string{"aether.connector.http.credentialEncoding.other": "UTF-8"}, basic: latin1Bytes, proxy: latin1Bytes},
		{name: "an unknown charset changes nothing", version: "3.10.3", props: map[string]string{"aether.transport.http.credentialEncoding": "x-unknown"}, basic: latin1Bytes, proxy: latin1Bytes},
		{name: "3.9 preemptiveAuth: US-ASCII, proxy unchanged", version: "3.9.16", props: map[string]string{"aether.connector.http.preemptiveAuth": "true", "aether.connector.http.credentialEncoding": "UTF-8"}, basic: asciiBytes, proxy: utf8Bytes},
		{name: "3.10.2 preemptiveAuth", version: "3.10.2", props: map[string]string{"aether.transport.http.preemptiveAuth": "TRUE"}, basic: asciiBytes, proxy: latin1Bytes},
		// Observed with 3.10.0 (resolver 2.0.24) and 3.10.1 (2.0.25), also
		// with the .corp suffix (#37).
		{name: "3.10.0 preemptiveAuth over credentialEncoding", version: "3.10.0", props: map[string]string{"aether.transport.http.preemptiveAuth": "true", "aether.transport.http.credentialEncoding": "UTF-8"}, basic: asciiBytes, proxy: utf8Bytes},
		{name: "3.10.1 preemptiveAuth for the repository", version: "3.10.1", props: map[string]string{"aether.transport.http.preemptiveAuth.corp": "true", "aether.transport.http.credentialEncoding.corp": "UTF-8"}, basic: asciiBytes, proxy: utf8Bytes},
		{name: "3.10.3 preemptiveAuth follows credentialEncoding", version: "3.10.3", props: map[string]string{"aether.transport.http.preemptiveAuth": "true", "aether.transport.http.credentialEncoding": "UTF-8"}, basic: utf8Bytes, proxy: utf8Bytes},
		// Every Maven 4 with the 3.10 names has a resolver before 2.0.27
		// (#230).
		{name: "rc-7 preemptiveAuth", version: "4.0.0-rc-7", props: apache(preemptive), basic: asciiBytes, proxy: latin1Bytes},
		{name: "rc-7 preemptiveAuth over credentialEncoding", version: "4.0.0-rc-7", props: apache(preemptive, utf8Encoding), basic: asciiBytes, proxy: utf8Bytes},
		{name: "rc-7 preemptiveAuth for the repository", version: "4.0.0-rc-7", props: apache("aether.transport.http.preemptiveAuth.corp=true", utf8Encoding), basic: asciiBytes, proxy: utf8Bytes},
		{name: "rc-7 credentialEncoding", version: "4.0.0-rc-7", props: apache(utf8Encoding), basic: utf8Bytes, proxy: utf8Bytes},
		{name: "rc-6 preemptiveAuth over credentialEncoding", version: "4.0.0-rc-6", props: apache(preemptive, utf8Encoding), basic: asciiBytes, proxy: utf8Bytes},
		{name: "rc-5 preemptiveAuth over credentialEncoding", version: "4.0.0-rc-5", props: apache(preemptive, utf8Encoding), basic: asciiBytes, proxy: utf8Bytes},
		{name: "alpha-9 preemptiveAuth over credentialEncoding", version: "4.0.0-alpha-9", props: apache(preemptive, utf8Encoding), basic: asciiBytes, proxy: utf8Bytes},
		{name: "alpha-8 ignores the 3.10 name", version: "4.0.0-alpha-8", props: map[string]string{"aether.transport.http.preemptiveAuth": "true"}, basic: latin1Bytes, proxy: latin1Bytes},
		{name: "alpha-8 reads the 3.9 names", version: "4.0.0-alpha-8", props: map[string]string{"aether.connector.http.preemptiveAuth": "true", "aether.connector.http.credentialEncoding": "UTF-8"}, basic: asciiBytes, proxy: utf8Bytes},
		{name: "alpha-3 credentialEncoding", version: "4.0.0-alpha-3", props: map[string]string{"aether.connector.http.credentialEncoding": "UTF-8"}, basic: utf8Bytes, proxy: utf8Bytes},
		{name: "alpha-3 has no preemptiveAuth", version: "4.0.0-alpha-3", props: map[string]string{"aether.connector.http.preemptiveAuth": "true"}, basic: latin1Bytes, proxy: latin1Bytes},
		{name: "3.9.0 has no preemptiveAuth", version: "3.9.0", props: map[string]string{"aether.connector.http.preemptiveAuth": "true"}, basic: latin1Bytes, proxy: latin1Bytes},
		{name: "rc-5 JDK transport reads no option", version: "4.0.0-rc-5", props: map[string]string{"aether.transport.http.preemptiveAuth": "true"}, basic: latin1Bytes, proxy: latin1Bytes, userinfo: userinfoNone},
		{name: "unknown version as 3.10.3", props: apache(preemptive, utf8Encoding), basic: utf8Bytes, proxy: utf8Bytes},
		{name: "a later Maven 4 as 3.10.3", version: "4.0.0", props: apache(preemptive, utf8Encoding), basic: utf8Bytes, proxy: utf8Bytes},
		{name: "3.10.2 ignores the 3.9 name", version: "3.10.2", props: map[string]string{"aether.connector.http.preemptiveAuth": "true"}, basic: latin1Bytes, proxy: latin1Bytes},
		{name: "preemptiveAuth false", version: "3.9.11", props: map[string]string{"aether.connector.http.preemptiveAuth": "false"}, basic: latin1Bytes, proxy: latin1Bytes},
	} {
		w := wireFor("maven", tc.version, wireOptions{maven: tc.props, mavenTransport: mavenTransportOf(tc.version, tc.props, nil, nil)}).forRepo("corp")
		if w.basic != tc.basic || w.proxy != tc.proxy || w.userinfo != tc.userinfo {
			t.Errorf("%s: got basic %d proxy %d userinfo %d", tc.name, w.basic, w.proxy, w.userinfo)
		}
	}
}

// Which Maven versions' native transport holds the repository's credentials
// for a 401, and keeps an answer by host (observed with 3.9.11, 3.10.3,
// 4.0.0-rc-7, rc-6 and rc-5; alpha-13 holds them, its cache by host taken
// from rc-5; #226), and with 3.9.0, 3.9.16, 4.0.0-alpha-3, alpha-5 and
// alpha-8 (#233). Those of a version jvmup does not know go with
// the first request, so that a repository that answers 404 without them is
// read.
func TestMavenHoldsCredentials(t *testing.T) {
	apache := map[string]string{"maven.resolver.transport": "apache"}
	preemptive39 := map[string]string{"aether.connector.http.preemptiveAuth": "true"}
	for _, tc := range []struct {
		version      string
		props        map[string]string
		held, byHost bool
	}{
		{version: "3.9.11", held: true, byHost: true},
		{version: "3.10.3", held: true},
		{version: "3.9.0", props: preemptive39, held: true, byHost: true},
		{version: "3.9.1", props: preemptive39},
		{version: "4.0.0-alpha-2"},
		{version: "4.0.0-alpha-3", held: true, byHost: true},
		{version: "4.0.0-alpha-4", props: preemptive39, held: true, byHost: true},
		{version: "4.0.0-alpha-5", props: preemptive39},
		{version: "4.0.0-alpha-8", held: true, byHost: true},
		{version: "4.0.0-alpha-13", props: apache, held: true, byHost: true},
		{version: "4.0.0-rc-5", props: apache, held: true, byHost: true},
		{version: "4.0.0-rc-6", held: true},
		{version: "4.0.0-rc-7", held: true},
		{version: "4.0.0-rc-7", props: map[string]string{"aether.transport.http.preemptiveAuth.corp": "true"}},
		{version: "4.0.0-rc-7", props: map[string]string{"aether.connector.http.preemptiveAuth": "true"}, held: true},
		{version: "4.0.0", held: true},
		{version: ""},
	} {
		w := wireFor("maven", tc.version, wireOptions{maven: tc.props, mavenTransport: mavenTransportOf(tc.version, tc.props, nil, nil)}).forRepo("corp")
		if w.configuredAfterBasic != tc.held || w.userinfoAfterBasic != tc.held || w.keepsAnswer != tc.held || w.answerByHost != tc.byHost {
			t.Errorf("%q %v: held %v, userinfo %v, kept %v, by host %v; want held %v, by host %v", tc.version, tc.props,
				w.configuredAfterBasic, w.userinfoAfterBasic, w.keepsAnswer, w.answerByHost, tc.held, tc.byHost)
		}
	}
}

// The user and password in a repository's URL win over a settings.xml
// server's in the native transport of Maven 3.9 and of 4 before rc-7 only,
// not in Wagon or the JDK transport (observed with 3.9.0, 3.9.9 and 3.9.16,
// 4.0.0-alpha-2 to rc-7, 3.10.0 and 3.10.3) (#230, #233).
func TestMavenUserinfoFirst(t *testing.T) {
	for _, tc := range []struct {
		version, transport string
		want               bool
	}{
		{"4.0.0-alpha-2", "", false},
		{"4.0.0-alpha-3", "", true},
		{"4.0.0-alpha-9", "apache", true},
		{"4.0.0-alpha-9", "", false},
		{"4.0.0-rc-5", "apache", true},
		{"4.0.0-rc-5", "", false},
		{"4.0.0-rc-5", "wagon", false},
		{"4.0.0-rc-6", "", true},
		{"4.0.0-rc-6", "wagon", false},
		{"4.0.0-rc-7", "", false},
		{"4.0.0", "", false},
		{"3.10.0", "", false},
		{"3.10.3", "", false},
		{"3.9.0", "", true},
		{"3.9.16", "", true},
		{"3.9.16", "wagon", false},
		{"3.8.8", "", false},
		{"", "", false},
	} {
		props := map[string]string{}
		if tc.transport != "" {
			props["maven.resolver.transport"] = tc.transport
		}
		w := wireFor("maven", tc.version, wireOptions{maven: props, mavenTransport: mavenTransportOf(tc.version, props, nil, nil)}).forRepo("corp")
		if w.userinfoFirst != tc.want {
			t.Errorf("%q %s: userinfoFirst %v, want %v", tc.version, tc.transport, w.userinfoFirst, tc.want)
		}
	}
}

// The resolver's options come from the JVM's system properties and, over
// them, from .mvn/maven.config and MAVEN_ARGS.
func TestMavenResolverProperties(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		".mvn/maven.config": "-Daether.connector.http.credentialEncoding=UTF-8\n-Dmaven.resolver.transport=native\n",
		".mvn/jvm.config":   "-Daether.connector.http.preemptiveAuth=true -Dother=x",
	})
	env := mavenEnv{goos: "linux", version: "3.9.11", getenv: func(k string) string {
		return map[string]string{"MAVEN_OPTS": "-Dmaven.resolver.transport=wagon", "MAVEN_ARGS": "-D aether.connector.http.credentialEncoding.corp=ISO-8859-1"}[k]
	}}
	got := mavenResolverProperties(dir, env)
	want := map[string]string{"aether.connector.http.credentialEncoding": "UTF-8", "maven.resolver.transport": "native",
		"aether.connector.http.preemptiveAuth": "true", "aether.connector.http.credentialEncoding.corp": "ISO-8859-1"}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// Maven 3.9, 3.10 and 4 also read the resolver options from the
// properties of the requested settings.xml profiles, below the system
// properties and -D options (credentialEncoding observed with 3.9.11,
// 3.10.3 and 4.0.0-rc-7) (#35).
func TestMavenResolverOptionsFromSettingsProfiles(t *testing.T) {
	isolateMaven(t)
	const pass = "p€ss"
	profile := func(key, value, activation string) string {
		return `<profiles><profile><id>p</id>` + activation + `<properties><` + key + `>` + value + `</` + key + `></properties></profile></profiles>`
	}
	active := `<activeProfiles><activeProfile>p</activeProfile></activeProfiles>`
	utf8 := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:"+pass))
	latin1 := "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p?ss"))
	for _, tc := range []struct {
		name, version, profiles string
		files, env              map[string]string
		effective               bool
		want                    string
	}{
		{name: "Maven 3.10", version: "3.10.3", profiles: profile("aether.transport.http.credentialEncoding", "UTF-8", "") + active, want: utf8},
		{name: "Maven 3.10, effective settings", version: "3.10.3", effective: true, profiles: profile("aether.transport.http.credentialEncoding", "UTF-8", "") + active, want: utf8},
		{name: "Maven 4", version: "4.0.0-rc-7", profiles: profile("aether.transport.http.credentialEncoding", "UTF-8", "") + active, want: utf8},
		{name: "Maven 3.9", version: "3.9.11", profiles: profile("aether.connector.http.credentialEncoding", "UTF-8", "") + active, want: utf8},
		{name: "for the repository", version: "3.10.3", profiles: profile("aether.transport.http.credentialEncoding.corp", "UTF-8", "") + active, want: utf8},
		{name: "active by default", version: "3.10.3", profiles: profile("aether.transport.http.credentialEncoding", "UTF-8", "<activation><activeByDefault>true</activeByDefault></activation>"), want: utf8},
		{name: "named with -P", version: "3.10.3", files: map[string]string{".mvn/maven.config": "-Pp\n"}, profiles: profile("aether.transport.http.credentialEncoding", "UTF-8", ""), want: utf8},
		{name: "not requested", version: "3.10.3", profiles: profile("aether.transport.http.credentialEncoding", "UTF-8", ""), want: latin1},
		{name: "turned off with -P", version: "3.10.3", files: map[string]string{".mvn/maven.config": "-P!p\n"},
			profiles: profile("aether.transport.http.credentialEncoding", "UTF-8", "<activation><activeByDefault>true</activeByDefault></activation>"), want: latin1},
		{name: "MAVEN_OPTS wins", version: "3.10.3", env: map[string]string{"MAVEN_OPTS": "-Daether.transport.http.credentialEncoding=ISO-8859-1"},
			profiles: profile("aether.transport.http.credentialEncoding", "UTF-8", "") + active, want: latin1},
		{name: ".mvn/maven.config wins", version: "3.10.3", files: map[string]string{".mvn/maven.config": "-Daether.transport.http.credentialEncoding=ISO-8859-1\n"},
			profiles: profile("aether.transport.http.credentialEncoding", "UTF-8", "") + active, want: latin1},
		{name: "Wagon from a profile", version: "3.10.3", profiles: profile("maven.resolver.transport", "wagon", "") + active, want: utf8},
		// Wagon that cannot load leaves the native transport and its
		// encoding (observed with 3.9.16 and 3.10.3) (#110).
		{name: "Wagon that cannot load", version: "3.10.3", files: map[string]string{".mvn/maven.config": "-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class=\n"},
			profiles: profile("maven.resolver.transport", "wagon", "") + active, want: latin1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			// Maven 3.9 and 3.10 send them after a 401 that asks for Basic
			// authentication (#175), and so does Wagon (#167).
			s := newHeaderServer(t, func(h http.Header) bool { return h.Get("Authorization") != "" })
			s.setChallenge(`Basic realm="r"`)
			u, _ := url.Parse(s.URL)
			text := `<settings><servers><server><id>corp</id><username>u</username><password>` + pass + `</password>
<repositoryOrigins><repositoryOrigin>http://` + u.Host + `</repositoryOrigin></repositoryOrigins></server></servers>` + tc.profiles + `</settings>`
			files := maps.Clone(tc.files)
			if files == nil {
				files = map[string]string{}
			}
			opts := Options{ToolVersion: tc.version}
			if tc.effective {
				opts.Build = &model.BuildConfig{MavenSettings: []byte(text)}
			} else {
				files[".m2/settings.xml"] = text
			}
			mavenRequest(t, s, "corp", files, opts)
			reqs := s.requests()
			if got := reqs[len(reqs)-1]; got.Get("Authorization") != tc.want {
				t.Errorf("Authorization %q, want %q", got.Get("Authorization"), tc.want)
			}
		})
	}
}

// wireProxy is an HTTP proxy that records the Proxy-Authorization of each
// request (hex of the Basic payloads, joined with +; CONNECT requests
// prefixed with "CONNECT "). With challenge set it answers 407 with that challenge
// until the credentials are want, then serves metadata (a CONNECT gets
// 403, so the tunnel ends there).
func wireProxy(t *testing.T, challenge, want string) (*httptest.Server, func() []string) {
	var mu sync.Mutex
	var seen []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var all []string
		for _, v := range r.Header.Values("Proxy-Authorization") {
			all = append(all, basicHex(v))
		}
		got := strings.Join(all, "+")
		mu.Lock()
		if r.Method == http.MethodConnect {
			seen = append(seen, "CONNECT "+got)
		} else {
			seen = append(seen, got)
		}
		mu.Unlock()
		if challenge != "" && got != want {
			// A newline separates header fields.
			for c := range strings.SplitSeq(challenge, "\n") {
				w.Header().Add("Proxy-Authenticate", c)
			}
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(s.Close)
	return s, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// Proxy credentials go as the build tool encodes them (#22), observed
// through a logging proxy: Gradle 9.9.4 and Maven 3.8.8 (and Maven 3.9 or
// later with Wagon) send US-ASCII, Maven 3.9.11 and 3.10.3 ISO-8859-1 or
// their credentialEncoding, Mill 1.4.1 and scala-cli 1.19.0 (the JDK's
// Authenticator) ISO-8859-1, or UTF-8 once the proxy asks for it. Neither
// Gradle nor Maven follows that. The JDK answers only the proxy's 407, in
// the charset it asks for (#111; observed with Mill 1.4.1 and scala-cli
// 1.20.0).
func TestProxyCredentialsOnTheWire(t *testing.T) {
	isolateMaven(t) // its settings block external http:// repositories
	clearProxyEnv(t)
	const utf8Challenge, plain = `Basic realm="proxy", charset="UTF-8"`, `Basic realm="proxy"`
	const digestFirst = `Digest realm="d", nonce="n", ` + utf8Challenge
	ascii, latin1, utf8 := wireHex(asciiBytes, wireUser, wirePass), wireHex(latin1Bytes, wireUser, wirePass), wireHex(utf8Bytes, wireUser, wirePass)
	for _, tc := range []struct {
		name, tool, version, scheme string
		maven                       bool   // a settings.xml proxy, else JVM properties
		mavenConfig                 string // .mvn/maven.config
		challenge                   string
		accept                      string // the credentials the proxy takes; UTF-8 by default
		jvm                         model.JVMProperties
		want                        []string
		ok                          bool
		err                         string // in the error
	}{
		// Gradle sends them only once the proxy asks (observed with 9.9.4,
		// #105).
		{name: "Gradle", tool: "gradle", version: "9.9.4", challenge: plain, accept: ascii, want: []string{"", ascii}, ok: true},
		{name: "Gradle: none to a proxy that does not ask", tool: "gradle", version: "9.9.4", want: []string{""}, ok: true},
		{name: "Gradle ignores the charset", tool: "gradle", challenge: utf8Challenge, want: []string{"", ascii}},
		{name: "Gradle CONNECT", tool: "gradle", scheme: "https", challenge: plain, accept: ascii, want: []string{"CONNECT ", "CONNECT " + ascii}},
		{name: "Gradle CONNECT: none to a proxy that does not ask", tool: "gradle", scheme: "https", want: []string{"CONNECT "}},
		// Gradle reads the 407 as Apache HttpClient 4.5 does (observed with
		// 9.9.4).
		{name: "Gradle answers a malformed Basic", tool: "gradle", challenge: `Basic realm="p`, accept: ascii, want: []string{"", ascii}, ok: true},
		{name: "Gradle: no answer to Negotiate, Basic in one header", tool: "gradle", challenge: `Negotiate, Basic realm="p"`, accept: ascii, want: []string{""}, err: "not where the build tool reads one"},
		{name: "Gradle CONNECT answers a malformed Basic", tool: "gradle", scheme: "https", challenge: `Basic realm="p`, accept: ascii, want: []string{"CONNECT ", "CONNECT " + ascii}},
		{name: "Gradle CONNECT: no answer to Negotiate, Basic in one header", tool: "gradle", scheme: "https", challenge: `Negotiate, Basic realm="p"`, accept: ascii, want: []string{"CONNECT "}, err: "not where the build tool reads one"},
		// Maven 3.9 and later send settings.xml proxy credentials only
		// once the proxy asks (observed with 3.9.11 and 3.10.3).
		{name: "Maven 3.10.3", tool: "maven", version: "3.10.3", maven: true, challenge: plain, accept: latin1, want: []string{"", latin1}, ok: true},
		{name: "Maven 3.10.3: none to a proxy that does not ask", tool: "maven", version: "3.10.3", maven: true, want: []string{""}, ok: true},
		{name: "Maven 3.9.11", tool: "maven", version: "3.9.11", maven: true, challenge: plain, accept: latin1, want: []string{"", latin1}, ok: true},
		{name: "Maven 3.10.3 CONNECT", tool: "maven", version: "3.10.3", maven: true, scheme: "https", challenge: plain, accept: latin1, want: []string{"CONNECT ", "CONNECT " + latin1}},
		{name: "Maven 3.10.3 CONNECT: none to a proxy that does not ask", tool: "maven", version: "3.10.3", maven: true, scheme: "https", want: []string{"CONNECT "}},
		{name: "Maven 3.10.3 ignores the charset", tool: "maven", version: "3.10.3", maven: true, challenge: utf8Challenge, want: []string{"", latin1}},
		{name: "Maven 3.10.3 credentialEncoding", tool: "maven", version: "3.10.3", maven: true, mavenConfig: "-Daether.transport.http.credentialEncoding=UTF-8", challenge: plain, accept: utf8, want: []string{"", utf8}, ok: true},
		{name: "Maven 3.10.3 credentialEncoding CONNECT", tool: "maven", version: "3.10.3", maven: true, scheme: "https", mavenConfig: "-Daether.transport.http.credentialEncoding.corp=UTF-8", challenge: plain, accept: utf8, want: []string{"CONNECT ", "CONNECT " + utf8}},
		{name: "Maven 3.10.3 Wagon", tool: "maven", version: "3.10.3", maven: true, mavenConfig: "-Dmaven.resolver.transport=wagon", want: []string{ascii}, ok: true},
		{name: "Maven 3.8.8", tool: "maven", version: "3.8.8", maven: true, want: []string{ascii}, ok: true},
		{name: "Mill: none to a proxy that does not ask", tool: "mill", want: []string{""}, ok: true},
		{name: "Mill: UTF-8 when the proxy asks", tool: "mill", challenge: utf8Challenge, want: []string{"", utf8}, ok: true},
		{name: "Mill CONNECT: UTF-8 when the proxy asks", tool: "mill", scheme: "https", challenge: utf8Challenge, want: []string{"CONNECT ", "CONNECT " + utf8}},
		{name: "Mill CONNECT: none to a proxy that does not ask", tool: "mill", scheme: "https", want: []string{"CONNECT "}},
		{name: "scala-cli: no charset, no second try", tool: "scala-cli", challenge: `Basic realm="proxy"`, want: []string{"", latin1}},
		// The JDK's HttpURLConnection keeps the last Basic challenge, with
		// its charset (#74; observed with JDK 21.0.13 and 25).
		{name: "Mill: the last Basic challenge asks for UTF-8", tool: "mill", challenge: "Basic realm=\"a\"\n" + utf8Challenge, want: []string{"", utf8}, ok: true},
		{name: "Mill: an earlier Basic challenge's charset", tool: "mill", challenge: utf8Challenge + "\n" + plain, want: []string{"", latin1}},
		// With Digest disabled, the JDK answers the Basic challenge of a
		// proxy that offers both, in its charset (#98; observed with JDK
		// 21.0.13 and 25 through a logging proxy).
		{name: "Mill: Digest first", tool: "mill", challenge: digestFirst, want: []string{""}},
		{name: "Mill: Digest disabled", tool: "mill", challenge: digestFirst, jvm: model.JVMProperties{"jdk.http.auth.proxying.disabledSchemes": "Digest"}, want: []string{"", utf8}, ok: true},
		{name: "Mill: Digest disabled for tunnels only", tool: "mill", challenge: digestFirst, jvm: model.JVMProperties{"jdk.http.auth.tunneling.disabledSchemes": "Digest"}, want: []string{""}},
		{name: "Mill CONNECT: Digest disabled", tool: "mill", scheme: "https", challenge: digestFirst, jvm: model.JVMProperties{"jdk.http.auth.tunneling.disabledSchemes": "NTLM , digest ,"}, want: []string{"CONNECT ", "CONNECT " + utf8}},
		// The JDK splits the list at commas only: " digest" names no scheme.
		{name: "Mill CONNECT: a space before Digest", tool: "mill", scheme: "https", challenge: digestFirst, jvm: model.JVMProperties{"jdk.http.auth.tunneling.disabledSchemes": " digest ,"}, want: []string{"CONNECT "}},
		{name: "Mill CONNECT: Digest disabled for plain requests only", tool: "mill", scheme: "https", challenge: digestFirst, jvm: model.JVMProperties{"jdk.http.auth.proxying.disabledSchemes": "Digest"}, want: []string{"CONNECT "}},
		// scala-cli's native image reads no such property.
		{name: "scala-cli: Digest disabled", tool: "scala-cli", challenge: digestFirst, jvm: model.JVMProperties{"jdk.http.auth.proxying.disabledSchemes": "Digest"}, want: []string{""}},
		// -Dhttp.auth.preference picks the scheme the JDK answers first;
		// Negotiate then sends nothing without a Kerberos login. The native
		// scala-cli ignores it (#111; observed with Mill 1.4.1, scala-cli
		// 1.20.0 and JDK 21.0.13 and 25 through a logging proxy).
		{name: "Mill: Basic preferred to Digest", tool: "mill", challenge: digestFirst, jvm: model.JVMProperties{"http.auth.preference": "basic"}, want: []string{"", utf8}, ok: true},
		{name: "Mill CONNECT: Basic preferred to Digest", tool: "mill", scheme: "https", challenge: digestFirst, jvm: model.JVMProperties{"http.auth.preference": "BASIC"}, want: []string{"CONNECT ", "CONNECT " + utf8}},
		{name: "Mill: Negotiate preferred", tool: "mill", challenge: "Negotiate\n" + utf8Challenge, jvm: model.JVMProperties{"http.auth.preference": "spnego"}, want: []string{""}},
		{name: "scala-cli ignores the preference", tool: "scala-cli", challenge: digestFirst, jvm: model.JVMProperties{"http.auth.preference": "basic"}, want: []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := ""
			if tc.challenge != "" {
				want = cmp.Or(tc.accept, utf8)
			}
			p, seen := wireProxy(t, tc.challenge, want)
			pu, _ := url.Parse(p.URL)
			home, dir := t.TempDir(), t.TempDir()
			opts := Options{HomeDir: home, ProjectDir: dir, Tool: tc.tool, ToolVersion: tc.version}
			if tc.maven {
				writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>p</id><host>` + pu.Hostname() + `</host><port>` + pu.Port() +
					`</port><username>u&#xe9;</username><password>p&#xe9;&#x20ac;</password></proxy></proxies></settings>`})
				if tc.mavenConfig != "" {
					writeFiles(t, dir, map[string]string{".mvn/maven.config": tc.mavenConfig + "\n"})
				}
			} else {
				props := model.JVMProperties{"http.nonProxyHosts": ""}
				for _, s := range []string{"http", "https"} {
					props[s+".proxyHost"], props[s+".proxyPort"] = pu.Hostname(), pu.Port()
					props[s+".proxyUser"], props[s+".proxyPassword"] = wireUser, wirePass
				}
				if tc.tool != "gradle" {
					// coursier's Authenticator answers for http.proxyHost.
					props["http.proxyProtocol"] = "http"
				}
				maps.Copy(props, tc.jvm)
				opts.Build = &model.BuildConfig{ProxyProperties: props}
			}
			scheme := cmp.Or(tc.scheme, "http")
			c := NewClient(opts)
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: scheme + "://repo.example.invalid/m2/"}, "g", "a")
			if (err == nil) != tc.ok || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("error %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "pé") {
				t.Errorf("the error shows the password: %v", err)
			}
			if got := seen(); !slices.Equal(got, tc.want) {
				t.Errorf("proxy saw %q, want %q", got, tc.want)
			}
		})
	}
}

// HttpURLConnection keeps the credentials a proxy took for that proxy, and
// sends them with every later request through it, to any host: the second
// repository gets them at once (#111; observed with JDK 21.0.13 and 25,
// plain and CONNECT, and with scala-cli 1.20.0 through a logging proxy).
func TestProxyCredentialsKeptForTheProxy(t *testing.T) {
	clearProxyEnv(t)
	latin1 := wireHex(latin1Bytes, wireUser, wirePass)
	for _, scheme := range []string{"http", "https"} {
		t.Run(scheme, func(t *testing.T) {
			p, seen := wireProxy(t, `Basic realm="proxy"`, latin1)
			pu, _ := url.Parse(p.URL)
			props := model.JVMProperties{"http.nonProxyHosts": "", "http.proxyProtocol": "http", "jdk.http.auth.tunneling.disabledSchemes": ""}
			for _, s := range []string{"http", "https"} {
				props[s+".proxyHost"], props[s+".proxyPort"] = pu.Hostname(), pu.Port()
				props[s+".proxyUser"], props[s+".proxyPassword"] = wireUser, wirePass
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "mill", Build: &model.BuildConfig{ProxyProperties: props}})
			c.Versions(t.Context(), model.Repository{ID: "a", URL: scheme + "://a.example.invalid/m2/"}, "g", "a")
			c.Versions(t.Context(), model.Repository{ID: "b", URL: scheme + "://b.example.invalid/m2/"}, "g", "a")
			want := []string{"", latin1, latin1}
			if scheme == "https" {
				want = []string{"CONNECT ", "CONNECT " + latin1, "CONNECT " + latin1}
			}
			if got := seen(); len(got) < 3 || !slices.Equal(got[:2], want[:2]) || !slices.Contains(got[2:], want[2]) || slices.Contains(got[2:], want[0]) {
				t.Errorf("proxy saw %q, want %q", got, want)
			}
		})
	}
}

// A redirect does not take the proxy's credentials along to a repository
// reached directly.
func TestProxyCredentialsNotRedirected(t *testing.T) {
	clearProxyEnv(t)
	var leaked []string
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = append(leaked, r.Header.Values("Proxy-Authorization")...)
		fmt.Fprint(w, fixture)
	}))
	defer direct.Close()
	var asked []string
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Header.Get("Proxy-Authorization"))
		// Gradle sends them only once the proxy asks (#105).
		if r.Header.Get("Proxy-Authorization") == "" {
			w.Header().Set("Proxy-Authenticate", `Basic realm="p"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		http.Redirect(w, r, direct.URL+"/m2/g/a/maven-metadata.xml", http.StatusFound)
	}))
	defer p.Close()
	pu, _ := url.Parse(p.URL)
	c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "gradle", Build: &model.BuildConfig{ProxyProperties: model.JVMProperties{
		"http.proxyHost": pu.Hostname(), "http.proxyPort": pu.Port(), "http.proxyUser": "u", "http.proxyPassword": "s3cret"}}})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: "http://repo.example.invalid/m2/"}, "g", "a"); err != nil {
		t.Fatal(err)
	}
	if leaked != nil {
		t.Errorf("the repository got %q", leaked)
	}
	if len(asked) != 2 || asked[1] == "" {
		t.Errorf("the proxy got %q, want none, then the credentials", asked)
	}
}

// wireRepo is a repository that records the Authorization values of each
// request (hex of Basic payloads, the value itself otherwise) and answers
// 401 with challenge unless the first is want.
func wireRepo(t *testing.T, challenge, want string) (*httptest.Server, func() [][]string) {
	var mu sync.Mutex
	var seen [][]string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got []string
		for _, v := range r.Header.Values("Authorization") {
			got = append(got, cmp.Or(basicHex(v), v))
		}
		mu.Lock()
		seen = append(seen, got)
		mu.Unlock()
		if len(got) == 0 || got[0] != want {
			w.Header().Set("WWW-Authenticate", challenge)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	t.Cleanup(s.Close)
	return s, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// The user and password written into a repository URL go as the tool
// sends them (#22): Gradle 9.9.4 percent-decoded as US-ASCII, over the
// repository's credentials; Maven 3.9.11 and 3.10.3 decoded as their
// credentialEncoding, Maven 3.8.8 and Wagon as written; Mill and scala-cli
// as written; Bazel (rules_jvm_external 6.7) as written (#36); sbt
// 1.11.7 not at all. Configured credentials win in Maven,
// and JVMUP_REPO_* everywhere. The bytes are the same whether the URL
// still holds them (a repository given to Versions directly) or
// extract.MoveUserinfo moved them to the build's credentials, as it does
// for every model (#33).
func TestUserinfoOnTheWire(t *testing.T) {
	for _, k := range []string{"JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	const userinfo = "u%C3%A9:p%C3%A9%E2%82%AC"
	raw := hex.EncodeToString([]byte(userinfo))
	build := func() *model.BuildConfig {
		return &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", Username: "r", Password: "s", Source: "the build"}}}
	}
	rs := hex.EncodeToString([]byte("r:s"))
	wagon := map[string]string{".mvn/maven.config": "-Dmaven.resolver.transport=wagon\n"}
	for _, tc := range []struct {
		name, tool, version, settings string
		build                         func() *model.BuildConfig
		project                       map[string]string // files of the project
		env, ivy, after401            bool
		want                          []string
	}{
		// #147: Gradle sends the userinfo after a 401 that asks for Basic
		// authentication, and with the first request when the
		// repository's authentication { } has a BasicAuthentication, which
		// its own credentials say (observed with Gradle 8.5 and 9.9.4).
		{after401: true, name: "Gradle", tool: "gradle", want: []string{wireHex(asciiBytes, wireUser, wirePass)}},
		{name: "Gradle: userinfo wins over the build's credentials", tool: "gradle", build: build, want: []string{wireHex(asciiBytes, wireUser, wirePass)}},
		{after401: true, name: "Gradle: userinfo wins over credentials that wait for a 401", tool: "gradle", build: func() *model.BuildConfig {
			b := build()
			b.Credentials[0].AfterBasic = true
			return b
		}, want: []string{wireHex(asciiBytes, wireUser, wirePass)}},
		{after401: true, name: "Gradle: userinfo next to credentials that go only as Digest", tool: "gradle", build: func() *model.BuildConfig {
			return &model.BuildConfig{Credentials: []model.Credential{{RepositoryID: "corp", Unsent: true, DigestOnly: true, Source: "the build"}}}
		}, want: []string{wireHex(asciiBytes, wireUser, wirePass)}},
		{name: "Gradle: JVMUP_REPO_* wins over userinfo", tool: "gradle", env: true, want: []string{hex.EncodeToString([]byte("e:v"))}},
		// Maven 3.9 and 3.10 send the userinfo after a 401 that asks for
		// Basic authentication (observed with 3.9.11 and 3.10.3) (#175).
		{after401: true, name: "Maven 3.10.3", tool: "maven", version: "3.10.3", want: []string{wireHex(latin1Bytes, wireUser, wirePass)}},
		{after401: true, name: "Maven 3.10.3: the build's credentials win", tool: "maven", version: "3.10.3", build: build, want: []string{rs}},
		{after401: true, name: "Maven 3.10.3: the settings.xml server wins", tool: "maven", version: "3.10.3", settings: `<servers><server><id>corp</id><username>r</username><password>s</password></server></servers>`, want: []string{rs}},
		// Wagon sends userinfo after the 401 too (observed with Maven 3.8.8
		// and 3.9.16 with Wagon) (#167).
		{after401: true, name: "Maven 3.9.11 with Wagon", tool: "maven", version: "3.9.11", project: wagon, want: []string{raw}},
		// The native transport reads it then, and waits for the 401 too.
		{after401: true, name: "Maven 3.9.16 with Wagon that cannot load", tool: "maven", version: "3.9.16",
			project: map[string]string{".mvn/maven.config": "-Dmaven.resolver.transport=wagon\n-Dmaven.wagon.http.serviceUnavailableRetryStrategy.class=\n"}, want: []string{wireHex(latin1Bytes, wireUser, wirePass)}},
		{after401: true, name: "Maven 3.8.8", tool: "maven", version: "3.8.8", want: []string{raw}},
		{name: "Mill", tool: "mill", version: "1.4.1", want: []string{raw}},
		{name: "scala-cli", tool: "scala-cli", want: []string{raw}},
		{name: "Bazel", tool: "bazel", want: []string{raw}},
		{name: "sbt", tool: "sbt", want: nil},
		{name: "sbt with Ivy", tool: "sbt", ivy: true, want: nil},
		{name: "Groovy Grape (observed with Groovy 6.0.1)", tool: "scripts", ivy: true, want: nil},
		// #43: observed with Leiningen 2.13.1, Clojure CLI 1.12.8.1686 and
		// JBang 0.145.0.
		{after401: true, name: "Leiningen: userinfo wins over :username and :password", tool: "leiningen", build: build, want: []string{wireHex(latin1Bytes, wireUser, wirePass)}},
		{after401: true, name: "Clojure CLI: userinfo wins over the settings.xml server", tool: "clojure", settings: `<servers><server><id>corp</id><username>r</username><password>s</password></server></servers>`, want: []string{wireHex(latin1Bytes, wireUser, wirePass)}},
		{after401: true, name: "JBang: decoded, ISO-8859-1", tool: "scripts", want: []string{wireHex(latin1Bytes, wireUser, wirePass)}},
		// #175: the server's credentials wait for the 401 too (observed with
		// JBang 0.145.0).
		{after401: true, name: "JBang: the settings.xml server wins", tool: "scripts", settings: `<servers><server><id>corp</id><username>r</username><password>s</password></server></servers>`, want: []string{rs}},
		{name: "Ant's Ivy", tool: "ant", ivy: true, want: nil},
		{name: "an unknown tool: decoded, UTF-8", tool: "", want: []string{wireHex(utf8Bytes, wireUser, wirePass)}},
	} {
		for _, moved := range []bool{false, true} {
			name := tc.name
			if moved {
				name += ", moved"
			}
			t.Run(name, func(t *testing.T) {
				srv, seen := wireRepo(t, `Basic realm="r"`, "none")
				home, dir := t.TempDir(), t.TempDir()
				if tc.settings != "" {
					writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings>" + tc.settings + "</settings>"})
				}
				writeFiles(t, dir, tc.project)
				if tc.env {
					t.Setenv("JVMUP_REPO_CORP_USERNAME", "e")
					t.Setenv("JVMUP_REPO_CORP_PASSWORD", "v")
				}
				p := model.Project{Tool: tc.tool, ToolVersion: tc.version, Modules: []model.Module{{Name: "app", Repositories: []model.Repository{
					{ID: "corp", URL: strings.Replace(srv.URL, "://", "://"+userinfo+"@", 1) + "/m2/", Client: ivyClient(tc.ivy)}}}}}
				if tc.build != nil {
					p.Build = tc.build()
				}
				if moved {
					extract.MoveUserinfo(&p)
					if got, want := p.Modules[0].Repositories[0].URL, srv.URL+"/m2/"; got != want {
						t.Fatalf("URL %q, want %q", got, want)
					}
				}
				c := NewClient(Options{HomeDir: home, ProjectDir: dir, Tool: tc.tool, ToolVersion: tc.version, Build: p.Build})
				_, err := c.Versions(t.Context(), p.Modules[0].Repositories[0], "g", "a")
				if err == nil || strings.Contains(err.Error(), "%C3") {
					t.Errorf("error %v", err)
				}
				got := seen()
				if tc.after401 {
					// First without, then after the 401.
					if len(got) < 2 || got[0] != nil || !slices.Equal(got[1], tc.want) {
						t.Errorf("Authorization %q, want none, then %q", got, tc.want)
					}
					return
				}
				if len(got) == 0 || !slices.Equal(got[0], tc.want) {
					t.Errorf("Authorization %q, want %q", got, tc.want)
				}
			})
		}
	}
}

// The user information moved out of a URL goes to that repository alone:
// not to another repository on the same host, nor to a settings.xml mirror
// that stands in for it, nor with another ID on the same URL (#33), nor to
// a declaration of it without user information (#46).
func TestMovedUserinfoStaysWithItsRepository(t *testing.T) {
	for _, k := range []string{"JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD", "JVMUP_REPO_OTHER_USERNAME", "JVMUP_REPO_OTHER_PASSWORD"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	srv, seen := wireRepo(t, `Basic realm="r"`, "none")
	p := model.Project{Tool: "gradle", Modules: []model.Module{{Name: "app", Repositories: []model.Repository{
		{ID: "corp", URL: strings.Replace(srv.URL, "://", "://u:p@", 1) + "/m2"}}}}}
	extract.MoveUserinfo(&p)
	moved := hex.EncodeToString([]byte("u:p"))
	own := p.Modules[0].Repositories[0]
	own.URL += "/"
	for _, tc := range []struct {
		name     string
		repo     model.Repository
		settings string
		want     []string
	}{
		{"its repository", own, "", []string{moved}},
		// The same repository declared without user information is another
		// declaration, which the build sends none (#46).
		{"its repository declared without it", model.Repository{ID: "corp", URL: srv.URL + "/m2"}, "", nil},
		{"another path on the host", model.Repository{ID: "corp", URL: srv.URL + "/other/"}, "", nil},
		{"another ID", model.Repository{ID: "other", URL: srv.URL + "/m2"}, "", nil},
		{"a mirror", model.Repository{ID: "corp", URL: srv.URL + "/m2"},
			"<mirrors><mirror><id>m</id><mirrorOf>corp</mirrorOf><url>" + srv.URL + "/m2</url></mirror></mirrors>", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if tc.settings != "" {
				writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings>" + tc.settings + "</settings>"})
			}
			tool := "gradle"
			if tc.settings != "" {
				tool = "maven"
			}
			before := len(seen())
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: tool, ToolVersion: "3.10.3", Build: p.Build})
			c.Versions(t.Context(), tc.repo, "g", "a")
			got := seen()[before:]
			// Gradle sends the userinfo after the 401 (#147).
			if len(got) == 0 || !slices.Equal(got[len(got)-1], tc.want) || tc.want != nil && got[0] != nil {
				t.Errorf("Authorization %q, want none, then %q", got, tc.want)
			}
		})
	}
}

// A tool whose Basic authentication answers a challenge through the JDK's
// Authenticator or sbt's Ivy sends ISO-8859-1, and UTF-8 when the
// challenge has charset="UTF-8" (#22; observed with sbt 1.11.7 and
// useCoursier := false, and with Ivy 2.6.0 in Groovy's Grape on JDK 21),
// whatever the credentials' source. Maven, coursier and maven-resolver in
// JBang, Leiningen and the Clojure CLI do not follow the challenge (#37;
// observed with JBang 0.145.0, Leiningen 2.13.1 and tools.deps 0.33).
func TestChallengeCharset(t *testing.T) {
	for _, k := range []string{"JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	const utf8Challenge = `Basic realm="r", charset="utf-8"`
	latin1, utf8 := wireHex(latin1Bytes, wireUser, wirePass), wireHex(utf8Bytes, wireUser, wirePass)
	cred := model.Credential{RepositoryID: "corp", Username: wireUser, Password: wirePass, Source: "src"}
	ivyCred := cred
	ivyCred.RepositoryID, ivyCred.Ivy, ivyCred.Realm = "", true, "r"
	for _, tc := range []struct {
		name, tool, version, challenge string
		build                          *model.BuildConfig
		ivy, env                       bool
		want                           [][]string
		ok                             bool
	}{
		{name: "sbt with Ivy", tool: "sbt", challenge: utf8Challenge, build: &model.BuildConfig{Credentials: []model.Credential{cred}}, ivy: true,
			want: [][]string{{latin1}, {utf8}}, ok: true},
		{name: "sbt with Ivy, no charset", tool: "sbt", challenge: `Basic realm="r"`, build: &model.BuildConfig{Credentials: []model.Credential{cred}}, ivy: true,
			want: [][]string{{latin1}}},
		{name: "Groovy Grape: JVMUP_REPO_*", tool: "scripts", challenge: utf8Challenge, ivy: true, env: true,
			want: [][]string{{latin1}, {utf8}}, ok: true},
		{name: "JBang, Kotlin scripts: JVMUP_REPO_*", tool: "scripts", challenge: utf8Challenge, env: true,
			want: [][]string{{latin1}}},
		// After the 401 (#175).
		{name: "Leiningen", tool: "leiningen", challenge: utf8Challenge, build: &model.BuildConfig{Credentials: []model.Credential{cred}},
			want: [][]string{nil, {latin1}}},
		{name: "sbt with coursier", tool: "sbt", challenge: utf8Challenge, build: &model.BuildConfig{Credentials: []model.Credential{cred}},
			want: [][]string{{utf8}}, ok: true},
		{name: "Ant: Ivy's credentials, after the challenge", tool: "ant", challenge: `Basic charset=UTF-8 , realm="r"`, build: &model.BuildConfig{Credentials: []model.Credential{ivyCred}}, ivy: true,
			want: [][]string{nil, {utf8}}, ok: true},
		{name: "Ant: Ivy's credentials, no charset", tool: "ant", challenge: `Basic realm="r"`, build: &model.BuildConfig{Credentials: []model.Credential{ivyCred}}, ivy: true,
			want: [][]string{nil, {latin1}}},
		{name: "Ant: other credentials", tool: "ant", challenge: utf8Challenge, build: &model.BuildConfig{Credentials: []model.Credential{cred}},
			want: [][]string{{latin1}}},
		{name: "Maven", tool: "maven", version: "3.10.3", challenge: utf8Challenge, build: &model.BuildConfig{Credentials: []model.Credential{cred}},
			want: [][]string{nil, {latin1}}},
		{name: "another scheme's charset", tool: "sbt", challenge: `Bearer charset="UTF-8"`, build: &model.BuildConfig{Credentials: []model.Credential{cred}}, ivy: true,
			want: [][]string{{latin1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := wireRepo(t, tc.challenge, utf8)
			if tc.env {
				t.Setenv("JVMUP_REPO_CORP_USERNAME", wireUser)
				t.Setenv("JVMUP_REPO_CORP_PASSWORD", wirePass)
			}
			build := tc.build
			if build != nil && build.Credentials[0].Ivy {
				// Ivy's entries are keyed by host.
				ic := build.Credentials[0]
				ic.Host = "127.0.0.1"
				build = &model.BuildConfig{Credentials: []model.Credential{ic}}
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: tc.tool, ToolVersion: tc.version, Build: build})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: ivyClient(tc.ivy)}, "g", "a")
			if (err == nil) != tc.ok {
				t.Errorf("error %v", err)
			}
			if got := seen(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Authorization %q, want %q", got, tc.want)
			}
		})
	}
}

// An sbt build whose projects resolve with Ivy has its plugins resolved by
// the meta-build's coursier (observed with sbt 1.11.7): the same repository
// is asked once as each, and a mirror is read as the repository it stands
// in for (#37). Both hold sbt's credentials until the repository asks, and
// answer its challenge for UTF-8 in UTF-8 (#53).
func TestChallengeCharsetPerRepository(t *testing.T) {
	utf8 := wireHex(utf8Bytes, wireUser, wirePass)
	srv, seen := wireRepo(t, `Basic realm="r", charset="UTF-8"`, utf8)
	// sbt's Ivy matches the host name alone, so the entry names no port
	// (#53).
	cred := model.Credential{Host: "127.0.0.1", Username: wireUser, Password: wirePass, Source: "src", Optional: true}
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><mirrors><mirror><id>m</id><mirrorOf>https://elsewhere.invalid/m2</mirrorOf><url>` + srv.URL + `/m2/</url></mirror></mirrors></settings>`})
	t.Setenv("COURSIER_MAVEN_SETTINGS", "")
	t.Setenv("CS_MAVEN_HOME", "")
	t.Setenv("MAVEN_HOME", "")
	for _, tc := range []struct {
		name, version string
		mirrored      bool
		want          [][]string
	}{
		{"sbt", "1.11.7", false, [][]string{nil, {utf8}, nil, {utf8}}},
		{"a mirror", "1.13.2", true, [][]string{nil, {utf8}, nil, {utf8}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(seen())
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: tc.version, Build: &model.BuildConfig{Credentials: []model.Credential{cred}}})
			ivy := model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}
			if tc.mirrored {
				ivy.URL = "https://elsewhere.invalid/m2/"
			}
			other := ivy
			other.Client = ""
			if _, err := c.Versions(t.Context(), ivy, "g", "a"); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Versions(t.Context(), other, "g", "a"); err != nil {
				t.Errorf("error %v", err)
			}
			if got := seen()[before:]; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Authorization %q, want %q", got, tc.want)
			}
		})
	}
}

// JeKa's HTTP client (the JDK's) sends a header value's ISO-8859-1 byte
// over HTTP/2 and '?' over HTTP/1.1 (observed with JeKa 0.11.79 over TLS).
// A repository that speaks only HTTP/1.1 is asked again with '?', and
// later requests to it go with '?' at once.
func TestJeKaHeaderProtocol(t *testing.T) {
	for _, tc := range []struct {
		name  string
		h2    bool
		first []string // X-Token of the first lookup's requests, hex
		next  []string
	}{
		{"HTTP/2", true, []string{"742de9"}, []string{"742de9"}},
		{"HTTP/1.1 only", false, []string{"742de9", "742d3f"}, []string{"742d3f"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, hex.EncodeToString([]byte(r.Header.Get("X-Token"))))
				mu.Unlock()
				if (r.ProtoMajor == 2) != tc.h2 {
					t.Errorf("protocol %s", r.Proto)
				}
				fmt.Fprint(w, fixture)
			}))
			srv.EnableHTTP2 = tc.h2
			srv.StartTLS()
			defer srv.Close()
			pool := x509.NewCertPool()
			pool.AddCert(srv.Certificate())
			cred := model.Credential{RepositoryID: "corp", Headers: map[string]string{"X-Token": "t-é"}, Source: "src"}
			c := NewClient(Options{HomeDir: t.TempDir(), Tool: "jeka", Build: &model.BuildConfig{Credentials: []model.Credential{cred}}})
			c.tlsConfig = &tls.Config{RootCAs: pool}
			repo := model.Repository{ID: "corp", URL: srv.URL + "/m2/"}
			for i, want := range [][]string{tc.first, tc.next} {
				mu.Lock()
				seen = nil
				mu.Unlock()
				if _, err := c.Versions(t.Context(), repo, "g", fmt.Sprint("a", i)); err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				if !slices.Equal(seen, want) {
					t.Errorf("lookup %d: X-Token %q, want %q", i, seen, want)
				}
				mu.Unlock()
			}
		})
	}
}

// A JeKa URL repository gets its Basic authentication twice, as JeKa
// sends it (observed with 0.11.79).
func TestJeKaBasicTwice(t *testing.T) {
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("r:s"))
	srv, seen := wireRepo(t, `Basic realm="r"`, hex.EncodeToString([]byte("r:s")))
	cred := model.Credential{RepositoryID: "corp", Username: "r", Password: "s", ExtraAuthorization: basic, Source: "src"}
	c := NewClient(Options{HomeDir: t.TempDir(), Tool: "jeka", Build: &model.BuildConfig{Credentials: []model.Credential{cred}}})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/"}, "g", "a"); err != nil {
		t.Fatal(err)
	}
	if got, rs := seen(), hex.EncodeToString([]byte("r:s")); !reflect.DeepEqual(got, [][]string{{rs, rs}}) {
		t.Errorf("Authorization %q", got)
	}
}

func TestRawUserinfo(t *testing.T) {
	for _, tc := range []struct{ in, user, pass string }{
		{"https://u%40x:p%2Fy@host/m2", "u%40x", "p%2Fy"},
		{"https://u:p@ss@host/m2?q=a@b#f@g", "u", "p@ss"},
		{"https://user@host", "user", ""},
	} {
		if u, p, ok := rawUserinfo(tc.in); !ok || u != tc.user || p != tc.pass {
			t.Errorf("%s: %q %q %v", tc.in, u, p, ok)
		}
	}
	if _, _, ok := rawUserinfo("https://host/m2@x"); ok {
		t.Error("an @ in the path is not userinfo")
	}
}

// A settings.xml mirror whose URL has both userinfo and a query: Maven
// 3.10.3 puts the path after the query, and sends the userinfo still
// (#46), with Wagon, after a 401 that asks for Basic authentication (#167,
// #175).
func TestMirrorUserinfoWithQuery(t *testing.T) {
	srv, seen := wireRepo(t, `Basic realm="r"`, "none")
	mirror := strings.Replace(srv.URL, "://", "://u:p@", 1) + "/m2?x=1"
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".m2/settings.xml": "<settings><mirrors><mirror><id>m</id><mirrorOf>*</mirrorOf><url>" +
		mirror + "</url></mirror></mirrors></settings>"})
	c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "3.10.3"})
	c.Versions(t.Context(), model.Repository{ID: "corp", URL: "https://repo.example/m2"}, "g", "a")
	if got := seen(); len(got) < 2 || got[0] != nil || !slices.Equal(got[1], []string{hex.EncodeToString([]byte("u:p"))}) {
		t.Errorf("Authorization %q, want none, then u:p", got)
	}
}

// ivyClient is model.ClientIvy when ivy is set.
func ivyClient(ivy bool) string {
	if ivy {
		return model.ClientIvy
	}
	return ""
}

// The maven resolver's one JDK HttpClient keeps the proxy's answer per
// proxy: after one 407, the first request for another repository carries
// the credentials at once (JDK 21's AuthenticationFilter cache; observed
// with JDK 21.0.13's HttpClient and rules_jvm_external 7.2's
// Authenticator through a logging proxy) (#50). Gradle keeps it per
// repository for a repository with credentials, and not at all for one
// without: each of its requests waits for a 407 of its own (observed
// with Gradle 9.9.4 through a logging proxy) (#90).
func TestBazelResolverProxyAnswerKept(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	latin1, ascii := wireHex(latin1Bytes, "pu", "pp"), wireHex(asciiBytes, "pu", "pp")
	for _, tc := range []struct {
		resolver, jdkOptions, netrc string
		want                        []string
	}{
		{"maven", "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT", "machine HOST login pu password pp\n", []string{"", latin1, latin1, latin1, latin1}},
		// Repository a has a ~/.netrc entry, so Gradle has credentials for
		// it; b has none.
		{"gradle", "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT -Dhttp.proxyUser=pu -Dhttp.proxyPassword=pp", "machine a.example.invalid login ru password rp\n",
			[]string{"", ascii, ascii, "", ascii, "", ascii}},
	} {
		t.Run(tc.resolver, func(t *testing.T) {
			want := latin1
			if tc.resolver == "gradle" {
				want = ascii
			}
			p, seen := wireProxy(t, `Basic realm="p"`, want)
			pu, _ := url.Parse(p.URL)
			fix := strings.NewReplacer("HOST", pu.Hostname(), "PORT", pu.Port()).Replace
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".netrc": fix(tc.netrc)})
			t.Setenv("JDK_JAVA_OPTIONS", fix(tc.jdkOptions))
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "bazel", Concurrency: 1,
				BazelResolver: tc.resolver, Build: &model.BuildConfig{RulesJVMExternal: "7.2", BazelNetrc: map[string]string{"a": "resolver", "b": "resolver"}}})
			for _, r := range []struct{ id, url, artifact string }{
				{"a", "http://a.example.invalid/m2/", "x"}, {"a", "http://a.example.invalid/m2/", "y"},
				{"b", "http://b.example.invalid/m2/", "z"}, {"b", "http://b.example.invalid/m2/", "w"},
			} {
				if _, err := c.Versions(t.Context(), model.Repository{ID: r.id, URL: r.url}, "g", r.artifact); err != nil {
					t.Errorf("%s: %v", r.id, err)
				}
			}
			if got := seen(); !slices.Equal(got, tc.want) {
				t.Errorf("proxy saw %q, want %q", got, tc.want)
			}
		})
	}
}

// The maven resolver's JDK HttpClient keeps the charset a proxy asked for
// per proxy and scheme, as it keeps the proxy's answer: after a 407 for
// UTF-8 to an http:// request, a CONNECT whose own 407 names no charset
// is answered in ISO-8859-1 (AuthenticationFilter in JDK 21 and 25;
// observed with both, Basic tunnelling enabled). Other clients keep it per
// proxy (#90).
func TestBazelMavenResolverProxyCharsetPerScheme(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	latin1, utf8 := wireHex(latin1Bytes, "pu", "pé"), wireHex(utf8Bytes, "pu", "pé")
	var mu sync.Mutex
	var seen []string
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := basicHex(r.Header.Get("Proxy-Authorization"))
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodConnect {
			seen = append(seen, "CONNECT "+got)
			if got != latin1 {
				w.Header().Set("Proxy-Authenticate", `Basic realm="p"`)
				w.WriteHeader(http.StatusProxyAuthRequired)
				return
			}
			w.WriteHeader(http.StatusForbidden)
			return
		}
		seen = append(seen, got)
		if got != utf8 {
			w.Header().Set("Proxy-Authenticate", `Basic realm="p", charset="UTF-8"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		fmt.Fprint(w, fixture)
	}))
	defer p.Close()
	pu, _ := url.Parse(p.URL)
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".netrc": "machine " + pu.Hostname() + " login pu password pé\n"})
	t.Setenv("JDK_JAVA_OPTIONS", strings.NewReplacer("HOST", pu.Hostname(), "PORT", pu.Port()).Replace(
		"-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT -Dhttps.proxyHost=HOST -Dhttps.proxyPort=PORT -Djdk.http.auth.tunneling.disabledSchemes="))
	c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "bazel", Concurrency: 1,
		BazelResolver: "maven", Build: &model.BuildConfig{RulesJVMExternal: "7.2"}})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "a", URL: "http://a.example.invalid/m2/"}, "g", "x"); err != nil {
		t.Errorf("http: %v", err)
	}
	if _, err := c.Versions(t.Context(), model.Repository{ID: "b", URL: "https://b.example.invalid/m2/"}, "g", "y"); err == nil {
		t.Error("https: no error")
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"", utf8, "CONNECT ", "CONNECT " + latin1}; !slices.Equal(seen, want) {
		t.Errorf("proxy saw %q, want %q", seen, want)
	}
}

// A Bazel build's lookups encode credentials as its resolver does
// (observed with rules_jvm_external 7.2 on Bazel 8.9.0 through a logging
// proxy and repository): the gradle resolver as Gradle, US-ASCII (é goes
// as ?); the maven resolver (the JDK's HttpClient, from 7.1) ISO-8859-1,
// to the repository and to the proxy, whose credentials come from
// ~/.netrc; coursier as before.
func TestBazelResolverWire(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	for _, tc := range []struct {
		resolver     string
		basic, proxy charset
	}{
		{"coursier", utf8Bytes, latin1Bytes},
		{"maven", latin1Bytes, latin1Bytes},
		{"gradle", asciiBytes, asciiBytes},
	} {
		w := wireFor("bazel", "", wireOptions{bazelResolver: tc.resolver})
		if w.basic != tc.basic || w.proxy != tc.proxy {
			t.Errorf("%s: basic %d proxy %d, want %d %d", tc.resolver, w.basic, w.proxy, tc.basic, tc.proxy)
		}
	}
	ascii, latin1 := wireHex(asciiBytes, wireUser, wirePass), wireHex(latin1Bytes, wireUser, wirePass)
	for _, tc := range []struct {
		name, resolver, jdkOptions, netrc, bazel, bazelrc string
		challenge                                         string // the proxy's 407, Basic by default
		https                                             bool   // an https repository: a CONNECT tunnel
		want                                              []string
	}{
		{name: "gradle: -Dhttp.proxyUser as US-ASCII", resolver: "gradle",
			jdkOptions: "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT -Dhttp.proxyUser=" + wireUser + " -Dhttp.proxyPassword=" + wirePass, want: []string{"", ascii}},
		{name: "gradle: US-ASCII whatever the 407 asks for", resolver: "gradle", challenge: `Basic realm="p", charset="UTF-8"`,
			jdkOptions: "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT -Dhttp.proxyUser=" + wireUser + " -Dhttp.proxyPassword=" + wirePass, want: []string{"", ascii}},
		// The pin's JVM takes the first word of the fetch-time
		// JDK_JAVA_OPTIONS too, which Bazel 7.7.3 passes on with each UTF-8
		// byte read as a character: é goes as ?? (observed with the gradle
		// resolver of 7.2; 8.9.0 sends ?).
		{name: "gradle on Bazel 7: each UTF-8 byte as ?", resolver: "gradle", bazel: "7.7.3",
			jdkOptions: "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT -Dhttp.proxyUser=u -Dhttp.proxyPassword=ascii",
			bazelrc:    "build --repo_env=JDK_JAVA_OPTIONS=-Dhttp.proxyPassword=pé\n", want: []string{"", "753a703f3f"}},
		{name: "gradle on Bazel 8", resolver: "gradle", bazel: "8.9.0",
			jdkOptions: "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT -Dhttp.proxyUser=u -Dhttp.proxyPassword=ascii",
			bazelrc:    "build --repo_env=JDK_JAVA_OPTIONS=-Dhttp.proxyPassword=pé\n", want: []string{"", "753a703f"}},
		{name: "maven: ~/.netrc as ISO-8859-1", resolver: "maven", jdkOptions: "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT",
			netrc: "machine HOST login " + wireUser + " password " + wirePass + "\n", want: []string{"", latin1}},
		{name: "maven: UTF-8 when the 407 asks for it", resolver: "maven", jdkOptions: "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT", challenge: `Basic realm="p", charset="UTF-8"`,
			netrc: "machine HOST login " + wireUser + " password " + wirePass + "\n", want: []string{"", wireHex(utf8Bytes, wireUser, wirePass)}},
		// Through a CONNECT tunnel the gradle resolver answers the 407
		// (observed with 7.2); the maven resolver's JDK client sends nothing,
		// as Basic is disabled for tunnels (observed: the pin fails).
		{name: "gradle: CONNECT", resolver: "gradle", https: true,
			jdkOptions: "-Dhttps.proxyHost=HOST -Dhttps.proxyPort=PORT -Dhttps.proxyUser=" + wireUser + " -Dhttps.proxyPassword=" + wirePass, want: []string{"CONNECT ", "CONNECT " + ascii}},
		{name: "maven: no credentials on a CONNECT", resolver: "maven", https: true, jdkOptions: "-Dhttps.proxyHost=HOST -Dhttps.proxyPort=PORT",
			netrc: "machine HOST login " + wireUser + " password " + wirePass + "\n", want: []string{"CONNECT "}},
		{name: "maven: nothing without a Basic 407", resolver: "maven", jdkOptions: "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT", challenge: "none",
			netrc: "machine HOST login " + wireUser + " password " + wirePass + "\n", want: []string{""}},
		// Both resolvers read only a Basic challenge that starts its field,
		// as the JDK's HttpClient and Apache HttpClient do (#56; observed
		// with JDK 21.0.13 and 25 and with Maven 3.10.3 through a logging
		// proxy).
		{name: "maven: nothing for Basic after Negotiate", resolver: "maven", jdkOptions: "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT", challenge: `Negotiate, Basic realm="p"`,
			netrc: "machine HOST login " + wireUser + " password " + wirePass + "\n", want: []string{""}},
		{name: "gradle: nothing for Basic after Negotiate", resolver: "gradle", challenge: `Negotiate, Basic realm="p"`,
			jdkOptions: "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT -Dhttp.proxyUser=" + wireUser + " -Dhttp.proxyPassword=" + wirePass, want: []string{""}},
		{name: "maven: the key Basic before =", resolver: "maven", jdkOptions: "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT", challenge: `Basic="p"`,
			netrc: "machine HOST login " + wireUser + " password " + wirePass + "\n", want: []string{"", latin1}},
		{name: "gradle: no scheme Basic before =", resolver: "gradle", challenge: `Basic="p"`,
			jdkOptions: "-Dhttp.proxyHost=HOST -Dhttp.proxyPort=PORT -Dhttp.proxyUser=" + wireUser + " -Dhttp.proxyPassword=" + wirePass, want: []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			challenge := cmp.Or(tc.challenge, `Basic realm="p"`)
			if challenge == "none" {
				challenge = ""
			}
			last := strings.TrimPrefix(tc.want[len(tc.want)-1], "CONNECT ")
			if len(tc.want) == 1 {
				last = "never"
			}
			p, seen := wireProxy(t, challenge, last)
			pu, _ := url.Parse(p.URL)
			fix := strings.NewReplacer("HOST", pu.Hostname(), "PORT", pu.Port()).Replace
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".netrc": fix(tc.netrc)})
			t.Setenv("JDK_JAVA_OPTIONS", fix(tc.jdkOptions))
			if tc.bazel != "" {
				t.Setenv("USE_BAZEL_VERSION", tc.bazel)
			}
			ws := t.TempDir()
			writeFiles(t, ws, map[string]string{".bazelrc": tc.bazelrc})
			c := NewClient(Options{HomeDir: home, ProjectDir: ws, Tool: "bazel",
				BazelResolver: tc.resolver, Build: &model.BuildConfig{RulesJVMExternal: "7.2"}})
			repo := "http://repo.example.invalid/m2/"
			if tc.https {
				// The proxy refuses the tunnel (403) once it lets it through.
				repo = "https://repo.example.invalid/m2/"
			}
			if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: repo}, "g", "a"); err != nil && !tc.https && len(tc.want) > 1 {
				t.Errorf("error %v", err)
			}
			if got := seen(); !slices.Equal(got, tc.want) {
				t.Errorf("proxy saw %q, want %q", got, tc.want)
			}
		})
	}
}

// The JDK counts the 401 that asks again for UTF-8 against its redirect
// limit too: with http.maxRedirects=1 sbt's Ivy does not send the UTF-8
// answer (#97).
func TestChallengeCharsetRedirectBudget(t *testing.T) {
	for _, k := range []string{"JVMUP_REPO_CORP_USERNAME", "JVMUP_REPO_CORP_PASSWORD", "JAVA_TOOL_OPTIONS"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	latin1, utf8 := wireHex(latin1Bytes, wireUser, wirePass), wireHex(utf8Bytes, wireUser, wirePass)
	cred := model.Credential{RepositoryID: "corp", Username: wireUser, Password: wirePass, Source: "src"}
	for _, tc := range []struct {
		max  string
		want [][]string
	}{
		{"1", [][]string{{latin1}}},
		{"2", [][]string{{latin1}, {utf8}}},
	} {
		t.Run(tc.max, func(t *testing.T) {
			srv, seen := wireRepo(t, `Basic realm="r", charset="UTF-8"`, utf8)
			build := &model.BuildConfig{Credentials: []model.Credential{cred}, ProxyProperties: map[string]string{"http.maxRedirects": tc.max}}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.11.7", Build: build})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2/", Client: model.ClientIvy}, "g", "a")
			if got := seen(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Authorization %q, want %q", got, tc.want)
			}
		})
	}
}

// Maven 4's JDK transport (4.0.0-alpha-9 to rc-5) sends what the JDK's
// HttpClient does, whatever the resolver's options say: Basic after the
// 401, ISO-8859-1 or the challenge's UTF-8, and a header's é as ?; it
// routes through the JVM's proxy without useSystemProperties, and not
// through -DsocksProxyHost (observed with rc-5 on JDK 21 through a logging
// server and proxy; rc-7, without a JDK transport, waits for the 401 too)
// (#125, #226).
func TestMavenJDKTransportWire(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	const pass = "pé"
	for _, tc := range []struct {
		name, version, opts, challenge string
		auth                           []string // hex
		header                         string   // hex
	}{
		{"ISO-8859-1 after the 401", "4.0.0-rc-5", "", `Basic realm="r"`, []string{"", "753a70e9"}, "743f"},
		{"credentialEncoding is not read", "4.0.0-rc-5", "-Daether.transport.http.credentialEncoding=UTF-8", `Basic realm="r"`, []string{"", "753a70e9"}, "743f"},
		{"UTF-8 when the 401 asks for it", "4.0.0-rc-5", "", `Basic realm="r", charset="UTF-8"`, []string{"", "753a70c3a9"}, "743f"},
		{"rc-7: the native transport", "4.0.0-rc-7", "", `Basic realm="r"`, []string{"", "753a70e9"}, "74e9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", tc.opts)
			want := tc.auth[len(tc.auth)-1]
			var mu sync.Mutex
			var auth []string
			var header string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got := basicHex(r.Header.Get("Authorization"))
				mu.Lock()
				auth, header = append(auth, got), hex.EncodeToString([]byte(r.Header.Get("X-Team")))
				mu.Unlock()
				if got != want {
					w.Header().Set("WWW-Authenticate", tc.challenge)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				fmt.Fprint(w, fixture)
			}))
			defer srv.Close()
			cred := model.Credential{RepositoryID: "corp", Host: strings.TrimPrefix(srv.URL, "http://"), Source: "src",
				Username: "u", Password: pass, Headers: map[string]string{"X-Team": "té"}}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version,
				Build: &model.BuildConfig{Credentials: []model.Credential{cred}}})
			if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/"}, "g", "a"); err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(auth, tc.auth) || header != tc.header {
				t.Errorf("Authorization %q, X-Team %s; want %q, %s", auth, header, tc.auth, tc.header)
			}
		})
	}
	u, _ := url.Parse("http://repo.example/m2/")
	for _, tc := range []struct {
		name, version, opts, want string
	}{
		{"the JVM's proxy", "4.0.0-rc-5", "-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128", "http://p.example:3128"},
		{"rc-7: not without useSystemProperties", "4.0.0-rc-7", "-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128", ""},
		{"no SOCKS", "4.0.0-rc-5", "-DsocksProxyHost=s.example", ""},
		{"rc-7: SOCKS", "4.0.0-rc-7", "-DsocksProxyHost=s.example", "socks5://s.example:1080"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", tc.opts)
			s, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version, ProjectDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			r, err := s.route(u, "corp")
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			switch {
			case r.http != nil:
				got = r.http.proxy.String()
			case r.socks != nil:
				got = r.socks.proxy.String()
			}
			if got != tc.want {
				t.Errorf("route %q, want %q", got, tc.want)
			}
		})
	}
}

// A settings.xml proxy under Maven 4's JDK transport gets its credentials
// after a Basic 407, in the charset the 407 asks for, and none on an https
// repository's tunnel, where the JDK disables Basic (#125).
func TestMavenJDKTransportSettingsProxy(t *testing.T) {
	isolateMaven(t) // its settings block external http:// repositories
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	for _, tc := range []struct {
		name, challenge, opts string
		https                 bool
		want                  []string
	}{
		{name: "ISO-8859-1 after the 407", want: []string{"", wireHex(latin1Bytes, wireUser, wirePass)}},
		{name: "UTF-8 when the 407 asks for it", challenge: `Basic realm="p", charset="UTF-8"`, want: []string{"", wireHex(utf8Bytes, wireUser, wirePass)}},
		{name: "no Basic on a tunnel", https: true, want: []string{"CONNECT "}},
		{name: "Basic on a tunnel when enabled", https: true, opts: "-Djdk.http.auth.tunneling.disabledSchemes=",
			want: []string{"CONNECT ", "CONNECT " + wireHex(latin1Bytes, wireUser, wirePass)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", tc.opts)
			last := strings.TrimPrefix(tc.want[len(tc.want)-1], "CONNECT ")
			if len(tc.want) == 1 {
				last = "never"
			}
			p, seen := wireProxy(t, cmp.Or(tc.challenge, `Basic realm="p"`), last)
			pu, _ := url.Parse(p.URL)
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>p</id><protocol>http</protocol><host>` +
				pu.Hostname() + `</host><port>` + pu.Port() + `</port><username>` + wireUser + `</username><password>` + wirePass +
				`</password></proxy></proxies></settings>`})
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "4.0.0-rc-5"})
			repo := "http://repo.example.invalid/m2/"
			if tc.https {
				repo = "https://repo.example.invalid/m2/"
			}
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: repo}, "g", "a")
			if got := seen(); !slices.Equal(got, tc.want) {
				t.Errorf("proxy saw %q, want %q", got, tc.want)
			}
		})
	}
}

// With a password, the JDK transport leaves out an Authorization header the
// server configures; without one, it sends it (observed with 4.0.0-rc-5 on
// JDK 21) (#125).
func TestMavenJDKTransportAuthorizationHeader(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	for _, tc := range []struct {
		name, user string
		want       []string
	}{
		{"with a password", "u", []string{"", "Basic " + base64.StdEncoding.EncodeToString([]byte("u:p"))}},
		{"without one", "", []string{"Bearer tok"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var seen []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got := strings.Join(r.Header.Values("Authorization"), "+")
				mu.Lock()
				seen = append(seen, got)
				mu.Unlock()
				if got == "" {
					w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				fmt.Fprint(w, fixture)
			}))
			defer srv.Close()
			cred := model.Credential{RepositoryID: "corp", Host: strings.TrimPrefix(srv.URL, "http://"), Source: "src",
				Headers: map[string]string{"Authorization": "Bearer tok"}}
			if tc.user != "" {
				cred.Username, cred.Password = tc.user, "p"
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: "4.0.0-rc-5",
				Build: &model.BuildConfig{Credentials: []model.Credential{cred}}})
			if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/"}, "g", "a"); err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(seen, tc.want) {
				t.Errorf("Authorization %q, want %q", seen, tc.want)
			}
		})
	}
}

// A repository that Maven reads with another transport than the others,
// as the build's transport refuses its URL's query (mavenTransport.forURL),
// is routed as that transport routes: in rc-5 the native transport takes
// no JVM proxy without useSystemProperties and goes through
// -DsocksProxyHost; in 3.10 and rc-7 Wagon takes the JVM's proxy (observed
// with rc-5 on JDK 21 through a logging proxy: http://repo.example/m2?x=1
// went direct, http://repo.example/m2 through -Dhttp.proxyHost; a
// connection to a LAN address went to -DsocksProxyHost for the first only)
// (#153).
func TestMavenRoutePerRepositoryTransport(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	const jvmProxy = "-Dhttp.proxyHost=p.example -Dhttp.proxyPort=3128"
	for _, tc := range []struct {
		name, version, opts string
		query               bool
		want                string
	}{
		{"rc-5 JDK transport: the JVM's proxy", "4.0.0-rc-5", jvmProxy, false, "http://p.example:3128"},
		{"rc-5 native transport: no JVM proxy", "4.0.0-rc-5", jvmProxy, true, ""},
		{"rc-5 native transport: the JVM's proxy with useSystemProperties", "4.0.0-rc-5", jvmProxy + " -Daether.transport.apache.useSystemProperties=true", true, "http://p.example:3128"},
		{"rc-5 JDK transport: no SOCKS", "4.0.0-rc-5", "-DsocksProxyHost=s.example", false, ""},
		{"rc-5 native transport: SOCKS", "4.0.0-rc-5", "-DsocksProxyHost=s.example", true, "socks5://s.example:1080"},
		{"3.10 native transport: no JVM proxy", "3.10.3", jvmProxy, false, ""},
		{"3.10 Wagon: the JVM's proxy", "3.10.3", jvmProxy, true, "http://p.example:3128"},
		{"rc-7 Wagon: the JVM's proxy", "4.0.0-rc-7", jvmProxy, true, "http://p.example:3128"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", tc.opts)
			s, err := readSettings(Options{HomeDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version, ProjectDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			u, _ := url.Parse("http://repo.example/m2/g/a/maven-metadata.xml")
			repo := model.Repository{ID: "corp", URL: "http://repo.example/m2"}
			if tc.query {
				repo.URL += "?x=1"
			}
			r, err := s.routeFor(u, repo)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			switch {
			case r.http != nil:
				got = r.http.proxy.String()
			case r.socks != nil:
				got = r.socks.proxy.String()
			}
			if got != tc.want {
				t.Errorf("route %q, want %q", got, tc.want)
			}
		})
	}
}

// A settings.xml proxy gets its Basic credentials on an https repository's
// tunnel in rc-5 for a repository the native transport reads, after the
// 407, while the JDK transport sends none there; in 3.10 a repository Wagon
// reads gets them at once, as US-ASCII (observed with rc-5 on JDK 21 through a logging
// proxy: CONNECT without, then with them for https://repo.example/m2?x=1,
// twice without for https://repo.example/m2) (#153).
func TestMavenSettingsProxyPerRepositoryTransport(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	basic := wireHex(latin1Bytes, wireUser, wirePass)
	for _, tc := range []struct {
		name, version, url string
		want               []string
	}{
		{"rc-5 JDK transport", "4.0.0-rc-5", "https://repo.example.invalid/m2/", []string{"CONNECT "}},
		{"rc-5 native transport", "4.0.0-rc-5", "https://repo.example.invalid/m2?x=1", []string{"CONNECT ", "CONNECT " + basic}},
		{"3.10 native transport", "3.10.3", "https://repo.example.invalid/m2/", []string{"CONNECT ", "CONNECT " + basic}},
		{"3.10 Wagon", "3.10.3", "https://repo.example.invalid/m2?x=1", []string{"CONNECT " + wireHex(asciiBytes, wireUser, wirePass)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			last := strings.TrimPrefix(tc.want[len(tc.want)-1], "CONNECT ")
			if len(tc.want) == 1 && last == "" {
				last = "never"
			}
			p, seen := wireProxy(t, `Basic realm="p"`, last)
			pu, _ := url.Parse(p.URL)
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".m2/settings.xml": `<settings><proxies><proxy><id>p</id><protocol>http</protocol><host>` +
				pu.Hostname() + `</host><port>` + pu.Port() + `</port><username>` + wireUser + `</username><password>` + wirePass +
				`</password></proxy></proxies></settings>`})
			c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version})
			c.Versions(t.Context(), model.Repository{ID: "corp", URL: tc.url}, "g", "a")
			if got := seen(); !slices.Equal(got, tc.want) {
				t.Errorf("proxy saw %q, want %q", got, tc.want)
			}
		})
	}
}

// Maven 4.0.0-rc-5's JDK transport does not take the JVM's SOCKS proxy,
// while its native transport, which reads a repository with a query,
// does. net/http pools connections by origin and HTTP proxy only, so a
// connection must not carry a request of the other route: each has a
// transport of its own (routing.transport) (#153).
func TestMavenMixedSocksRoutes(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "MAVEN_OPTS", "MAVEN_ARGS")
	for _, tc := range []struct {
		name, version, opts string
		want                bool
	}{
		{"rc-5 with a SOCKS proxy", "4.0.0-rc-5", "-DsocksProxyHost=s.example", true},
		{"rc-5 without", "4.0.0-rc-5", "-Dhttp.proxyHost=p.example", false},
		{"3.10: Wagon and the native transport both take it", "3.10.3", "-DsocksProxyHost=s.example", false},
		{"rc-7", "4.0.0-rc-7", "-DsocksProxyHost=s.example", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("JAVA_TOOL_OPTIONS", tc.opts)
			c := NewClient(Options{HomeDir: t.TempDir(), Tool: "maven", ToolVersion: tc.version, ProjectDir: t.TempDir()})
			c.once.Do(c.init)
			if c.initErr != nil {
				t.Fatal(c.initErr)
			}
			u, _ := url.Parse("http://repo.example/m2/")
			var used []*http.Transport
			for _, repo := range []string{"http://repo.example/m2", "http://repo.example/m2?x=1"} {
				rt, err := c.settings.routeFor(u, model.Repository{ID: "corp", URL: repo})
				if err != nil {
					t.Fatal(err)
				}
				used = append(used, c.http.Transport.(routing).transport(rt))
			}
			if got := used[0] != used[1]; got != tc.want {
				t.Errorf("transports of their own %v, want %v", got, tc.want)
			}
		})
	}
	// The JDK transport's repository, read directly, keeps its connection.
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
	}))
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	t.Setenv("JAVA_TOOL_OPTIONS", "-DsocksProxyHost=s.example")
	c := NewClient(Options{HomeDir: t.TempDir(), Tool: "maven", ToolVersion: "4.0.0-rc-5", ProjectDir: t.TempDir(), Concurrency: 1})
	for _, a := range []string{"a", "b"} {
		if _, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2"}, "g", a); err != nil {
			t.Fatal(err)
		}
	}
	if n := conns.Load(); n != 1 {
		t.Errorf("%d connections for 2 requests, want 1", n)
	}
}
