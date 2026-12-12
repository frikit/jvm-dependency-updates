package metadata

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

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
		if w := wireFor(tc.tool, tc.version); w.basic != tc.basic || w.header != tc.header {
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
