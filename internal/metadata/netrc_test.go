package metadata

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	osuser "os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// Which Bazel lookups read ~/.netrc, and how (observed with
// rules_jvm_external 6.7 and 7.2 on Bazel 7.7.3 and 8.9.0 through a logging
// repository): the coursier resolver only with
// use_credentials_from_home_netrc_file = True, after coursier's own
// credentials; the maven and gradle resolvers always.
// rules_jvm_external's coursier holds them back until a 4xx, as coursier's
// own (#44); JVMUP_REPO_<ID>_USERNAME alone then goes with no password.
// Its coursier (2.1.24 and older) asks once more without credentials when
// a 401 names a realm and it has none to send (oldHops) (#104).
func TestBazelNetrc(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION",
		"XDG_CONFIG_HOME", "LOCALAPPDATA", "COURSIER_URL", "COURSIER_SHA256")
	var got []string
	challenge := ""
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		got = append(got, user+":"+pass)
		if user == "" {
			if challenge != "none" {
				w.Header().Set("WWW-Authenticate", cmp.Or(challenge, `Basic realm="r"`))
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
	}))
	defer s.Close()
	u, _ := url.Parse(s.URL)
	host := u.Hostname()
	const id = "corp"
	repo := model.Repository{ID: id, URL: s.URL + "/maven"}
	file := "machine other.example login x password y\nmachine " + host + " login nu password np account acct\n"
	for _, tc := range []struct {
		name     string
		mode     string // the repository's BazelNetrc mode
		resolver string
		rje      string
		netrc    string
		files    map[string]string // in the project
		env      map[string]string
		nilBuild bool
		// challenge is the 401's WWW-Authenticate ("none" for none).
		challenge string
		want      string // what the requests sent, user:password each
		err       string // in the lookup's error
		// warned puts err in the warnings, with no error: rules_jvm_external's
		// maven resolver from 7.1 takes the 401 as "not found" (#181).
		warned bool
	}{
		{name: "coursier without use_credentials_from_home_netrc_file", netrc: file, want: ":,:",
			err: "or a machine " + host + " entry in ~/.netrc with use_credentials_from_home_netrc_file = True"},
		{name: "coursier with it, over http too", mode: "coursier", netrc: file, want: ":,nu:np"},
		{name: "coursier before 4.5", mode: "coursier", rje: "4.2", netrc: file, want: ":,:"},
		{name: "coursier: the last entry of a machine wins", mode: "coursier", netrc: file + "machine " + host + " login n2 password p2\n", want: ":,n2:p2"},
		{name: "coursier: COURSIER_CREDENTIALS wins, over http too", mode: "coursier", netrc: file, env: map[string]string{"COURSIER_CREDENTIALS": host + " cu:cp"}, want: ":,cu:cp"},
		{name: "coursier: JVMUP_REPO_* wins", mode: "coursier", netrc: file, env: map[string]string{"JVMUP_REPO_CORP_USERNAME": "envuser"}, want: "envuser:"},
		// parse_netrc also reads the file for Bazel's own archive
		// downloads, whatever the installs say: Bazel stops (observed with
		// 8.9.0).
		{name: "a token parse_netrc does not know stops Bazel", mode: "coursier", netrc: file + "port 443\n",
			err: "Bazel stops: ~/.netrc has an unexpected token on line 3"},
		{name: "a # inside a line stops it too", mode: "coursier", netrc: "machine " + host + " login nu password np # note\n",
			err: "Bazel stops: ~/.netrc has an unexpected token on line 1"},
		// Never a part of the password in the error.
		{name: "the rest of a quoted password", mode: "coursier", netrc: "machine " + host + " login nu password \"np secret-half\"\n",
			err: "Bazel stops: ~/.netrc has an unexpected token on line 1"},
		{name: "the maven resolver's build stops too", mode: "resolver", resolver: "maven", netrc: file + "port 443\n",
			err: "Bazel stops: ~/.netrc has an unexpected token on line 3"},
		// The repository rule's HOME, which .bazelrc may change
		// (get_home_netrc_contents in coursier.bzl).
		{name: "coursier: HOME of the repository rule", mode: "coursier", netrc: file,
			files: map[string]string{".bazelrc": "build --repo_env=HOME=HOMEDIR/isolated\n", "HOME/isolated/.netrc": "machine " + host + " login iso password ip\n"}, want: ":,iso:ip"},
		// Bazelisk's 8.x: whether Bazel reads the import, which moves HOME,
		// depends on the exact version, so nothing is sent.
		{name: "coursier: a conditional import and no exact version", mode: "coursier", netrc: file,
			files: map[string]string{".bazelversion": "8.x", ".bazelrc": "try-import-if-bazel-version >=8.7.0 %workspace%/iso.rc\n", "iso.rc": "build --repo_env=HOME=/isolated\n"},
			err:   "jvmup stops: "},
		{name: "coursier: HOME of the repository rule without .netrc", mode: "coursier", netrc: file,
			files: map[string]string{".bazelrc": "build --repo_env=HOME=HOMEDIR/empty\n", "HOME/empty/x": ""}, want: ":,:"},
		{name: "coursier on Bazel 7: UTF-8 read as ISO-8859-1", mode: "coursier", files: map[string]string{".bazelversion": "7.7.3"},
			netrc: "machine " + host + " login nu password né\n", want: ":,nu:nÃ©"},
		{name: "coursier on Bazel 8: unchanged", mode: "coursier", files: map[string]string{".bazelversion": "8.9.0"},
			netrc: "machine " + host + " login nu password né\n", want: ":,nu:né"},
		{name: "a repository of another install", mode: "", resolver: "coursier", netrc: file, want: ":,:"},
		// The maven and gradle resolvers answer a Basic 401 (observed with
		// 7.2 through a logging repository): the first request goes
		// without.
		{name: "maven resolver: always", mode: "resolver", resolver: "maven", rje: "7.0", netrc: file, want: ":,nu:np"},
		{name: "maven resolver from 7.1: the account", mode: "resolver", resolver: "maven", rje: "7.2", netrc: file, want: ":,acct:np"},
		{name: "gradle resolver: the login", mode: "resolver", resolver: "gradle", rje: "7.2", netrc: file, want: ":,nu:np"},
		// coursier's http default of rules_jvm_external's coursier is for
		// its installs only: the maven resolver reads no coursier
		// credentials, and jvmup keeps its own https-only default.
		{name: "maven resolver: no coursier credentials over http", mode: "resolver", resolver: "maven", rje: "7.2",
			env: map[string]string{"COURSIER_CREDENTIALS": host + " cu:cp"}, want: ":"},
		{name: "resolver: no Basic challenge, no credentials", mode: "resolver", resolver: "maven", rje: "7.2", netrc: file, challenge: "none", want: ":"},
		{name: "maven resolver: ISO-8859-1", mode: "resolver", resolver: "maven", rje: "7.2",
			netrc: "machine " + host + " login nu password né\n", want: ":,nu:n\xe9"},
		{name: "maven resolver: UTF-8 when the challenge asks for it", mode: "resolver", resolver: "maven", rje: "7.2", challenge: `Basic realm="r", charset="UTF-8"`,
			netrc: "machine " + host + " login nu password né\n", want: ":,nu:né"},
		{name: "gradle resolver: US-ASCII whatever the challenge asks for", mode: "resolver", resolver: "gradle", rje: "7.2", challenge: `Basic realm="r", charset="UTF-8"`,
			netrc: "machine " + host + " login nu password né\n", want: ":,nu:n?"},
		// parse_netrc reads a machine without a name; NetrcParser does not.
		{name: "resolver: a file NetrcParser refuses gives nothing", mode: "resolver", resolver: "maven", rje: "7.2", netrc: file + "machine\n", want: ":",
			err: "~/.netrc cannot be parsed (an unexpected end of the file)", warned: true},
		{name: "resolver: a # line is a comment, a later entry wins", mode: "resolver", resolver: "gradle",
			netrc: "# c\n" + file + "machine " + host + " login n2 password p2\n", want: ":,n2:p2"},
		{name: "resolver: the pin JVM's user.home", mode: "resolver", resolver: "gradle", netrc: file,
			env: map[string]string{"JDK_JAVA_OPTIONS": "-Duser.home=HOME/other"}, files: map[string]string{"HOME/other/.netrc": "machine " + host + " login o password op\n"}, want: ":,o:op"},
		{name: "--model: none", nilBuild: true, netrc: file, want: ":,:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, dir := t.TempDir(), t.TempDir()
			writeFiles(t, home, map[string]string{".netrc": tc.netrc})
			for name, content := range tc.files {
				if rest, ok := strings.CutPrefix(name, "HOME/"); ok {
					writeFiles(t, home, map[string]string{rest: content})
				} else {
					writeFiles(t, dir, map[string]string{name: content})
				}
			}
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			for k, v := range tc.env {
				t.Setenv(k, strings.ReplaceAll(v, "HOME", home))
			}
			for name, content := range tc.files {
				if name == ".bazelrc" {
					// A backslash in .bazelrc escapes the next character, and
					// on Windows the rule reads USERPROFILE.
					content = strings.ReplaceAll(content, "HOMEDIR", filepath.ToSlash(home))
					if runtime.GOOS == "windows" {
						content = strings.ReplaceAll(content, "--repo_env=HOME=", "--repo_env=USERPROFILE=")
					}
					writeFiles(t, dir, map[string]string{name: content})
				}
			}
			challenge = tc.challenge
			resolver := tc.resolver
			if resolver == "" {
				resolver = "coursier"
			}
			build := &model.BuildConfig{RulesJVMExternal: tc.rje}
			if tc.mode != "" {
				build.BazelNetrc = map[string]string{id: tc.mode}
			}
			if tc.nilBuild {
				build = nil
			}
			got = nil
			c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: dir, Build: build, BazelResolver: resolver})
			_, err := c.Versions(context.Background(), repo, "g", "a")
			if sent := strings.Join(got, ","); sent != tc.want {
				t.Errorf("sent %q, want %q (err %v)", sent, tc.want, err)
			}
			warnings := strings.Join(c.Warnings(), "\n")
			switch {
			case tc.warned && (err != nil || !strings.Contains(warnings, tc.err)):
				t.Errorf("error %v, warnings %q, want %q in the warnings", err, warnings, tc.err)
			case !tc.warned && tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
				t.Errorf("error %v, want %q", err, tc.err)
			}
			if text := fmt.Sprint(err) + "\n" + warnings; strings.Contains(text, "np") || strings.Contains(text, "secret") {
				t.Errorf("error or warnings show the password: %v, %q", err, warnings)
			}
		})
	}
}

// Other tools never read ~/.netrc.
func TestNetrcForBazelOnly(t *testing.T) {
	clearProxyEnv(t)
	var got []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		got = append(got, user+":"+pass)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer s.Close()
	u, _ := url.Parse(s.URL)
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".netrc": "machine " + u.Hostname() + " login nu password np\n"})
	c := NewClient(Options{HomeDir: home, Tool: "maven", ProjectDir: t.TempDir()})
	_, err := c.Versions(context.Background(), model.Repository{ID: "corp", URL: s.URL + "/maven"}, "g", "a")
	if len(got) == 0 || got[0] != ":" || err == nil || strings.Contains(err.Error(), "netrc") {
		t.Errorf("sent %q, error %v", got, err)
	}
}

// A build tool that stops before it resolves fails every lookup.
func TestBuildStop(t *testing.T) {
	c := NewClient(Options{HomeDir: t.TempDir(), Tool: "pants", ProjectDir: t.TempDir(), Build: &model.BuildConfig{Stop: "Pants stops: x"}})
	_, err := c.Versions(context.Background(), model.Repository{ID: "corp", URL: "https://repo.example.com/m2"}, "g", "a")
	if err == nil || !strings.Contains(err.Error(), "Pants stops: x") {
		t.Errorf("error %v", err)
	}
	// Every module stops, BOM-managed rows included (#50).
	if got, stop := c.ModuleStop(model.Module{Name: "any"}), c.BuildStop(); got != "Pants stops: x" || stop != got {
		t.Errorf("module stop %q, build stop %q", got, stop)
	}
}

// A saved model's stop (jvmup check --model, no Build) fails every lookup
// and stops every module too, before Bazel's own setup is read; a check
// that ran the build takes its Build's (#90).
func TestModelStop(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "NETRC")
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1) }))
	defer srv.Close()
	const lock = "Bazel stops: The version of MODULE.bazel.lock is not supported by this version of Bazel."
	for _, tc := range []struct {
		name  string
		build *model.BuildConfig
		want  string
	}{
		{"a saved model", nil, lock},
		{"a check that ran the build", &model.BuildConfig{Stop: "Bazel stops: other"}, "Bazel stops: other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// No home directory is needed: os.UserHomeDir fails without
			// HOME (USERPROFILE on Windows, home on Plan 9).
			t.Setenv("HOME", "")
			t.Setenv("USERPROFILE", "")
			t.Setenv("home", "")
			c := NewClient(Options{Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "maven", Stop: lock, Build: tc.build})
			_, err := c.Versions(t.Context(), model.Repository{ID: "corp", URL: srv.URL + "/m2"}, "g", "a")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
			if got := c.ModuleStop(model.Module{Name: "maven"}); got != tc.want || c.BuildStop() != tc.want {
				t.Errorf("module stop %q, build stop %q", got, c.BuildStop())
			}
		})
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("%d requests", n)
	}
}

// A stop of Bazel itself, such as the .netrc of its archive downloads,
// stops every module, not only those whose coursier reads ~/.netrc (#50).
func TestBazelBuildStop(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "NETRC")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeFiles(t, home, map[string]string{".netrc": "machine a.example\nport 443\n"})
	c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "coursier", Build: &model.BuildConfig{}})
	want := "Bazel stops: ~/.netrc has an unexpected token on line 2"
	if got := c.ModuleStop(model.Module{Name: "maven"}); got != want || c.BuildStop() != want {
		t.Errorf("module stop %q, build stop %q", got, c.BuildStop())
	}
	writeFiles(t, home, map[string]string{".netrc": "machine a.example login u password p\n"})
	c = NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "coursier", Build: &model.BuildConfig{}})
	if got := c.ModuleStop(model.Module{Name: "maven"}); got != "" || c.BuildStop() != "" {
		t.Errorf("a good ~/.netrc: module stop %q, build stop %q", got, c.BuildStop())
	}
}

// A ~/.netrc that stops rules_jvm_external's coursier fails the lookups of
// the installs that read it only.
func TestBazelNetrcStopScope(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
	}))
	defer s.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// $NETRC points Bazel's archive downloads at another file: only the
	// installs that read ~/.netrc stop.
	writeFiles(t, home, map[string]string{".netrc": "machine a.example port 443\n", "archives.netrc": ""})
	t.Setenv("NETRC", filepath.Join(home, "archives.netrc"))
	c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(),
		BazelResolver: "coursier", Build: &model.BuildConfig{BazelNetrc: map[string]string{"reads": "coursier"}}})
	if _, err := c.Versions(t.Context(), model.Repository{ID: "reads", URL: s.URL + "/a"}, "g", "a"); err == nil || !strings.Contains(err.Error(), "rules_jvm_external stops") {
		t.Errorf("reads: error %v", err)
	}
	if v, err := c.Versions(t.Context(), model.Repository{ID: "other", URL: s.URL + "/b"}, "g", "a"); err != nil || len(v) != 1 {
		t.Errorf("other: %v, %v", v, err)
	}
}

// Each repository of a Bazel build is looked up as the resolver of its
// installs does (model.BuildConfig's BazelResolvers): one ~/.netrc entry
// goes as ISO-8859-1 for the maven resolver, US-ASCII for the gradle
// resolver and not at all for coursier without
// use_credentials_from_home_netrc_file.
func TestBazelResolverPerRepository(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "COURSIER_URL", "COURSIER_SHA256")
	var mu sync.Mutex
	sent := map[string][]string{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		mu.Lock()
		repo := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")[0]
		sent[repo] = append(sent[repo], user+":"+pass)
		mu.Unlock()
		if user == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
	}))
	defer s.Close()
	u, _ := url.Parse(s.URL)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeFiles(t, home, map[string]string{".netrc": "machine " + u.Hostname() + " login nu password né\n"})
	c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "coursier", Build: &model.BuildConfig{RulesJVMExternal: "7.2",
		BazelResolvers: map[string]string{"m": "maven", "g": "gradle", "c": "coursier"},
		BazelNetrc:     map[string]string{"m": "resolver", "g": "resolver"}}})
	for _, id := range []string{"m", "g", "c"} {
		c.Versions(t.Context(), model.Repository{ID: id, URL: s.URL + "/" + id}, "g", "a")
	}
	// coursier 2.1.24 asks once more when the 401 names a realm (oldHops).
	want := map[string][]string{"m": {":", "nu:n\xe9"}, "g": {":", "nu:n?"}, "c": {":", ":"}}
	for id, w := range want {
		if !slices.Equal(sent[id], w) {
			t.Errorf("%s: sent %q, want %q", id, sent[id], w)
		}
	}
}

// The maven and gradle resolvers answer a 401 with a machine's entry only
// when a header field starts with a Basic challenge: the maven resolver as
// the JDK's HttpClient reads it, in UTF-8 when that field has charset=UTF-8
// (#56, #74; observed with JDK 21.0.13 and 25 through a logging repository),
// the gradle resolver as Apache HttpClient 4.5 reads it, the field's text
// up to its first white space (observed with Maven 3.10.3's HttpClient
// through a logging proxy).
func TestBazelNetrcChallenge(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION")
	const latin1, utf8, ascii = "nu:n\xe9", "nu:n\xc3\xa9", "nu:n?"
	for _, tc := range []struct {
		challenge     string
		maven, gradle string // what each sends after the 401, "" for nothing
	}{
		{`Basic realm="r"`, latin1, ascii},
		{"Basic\trealm=\"r\", charset=UTF-8", utf8, ascii},
		{`Basic realm="r", Digest charset=UTF-8`, utf8, ascii},
		{`Basic realm="r" , charset = UTF-8`, latin1, ascii},
		{`Basic="x"`, latin1, ""},
		{`Basic,realm="r"`, latin1, ""},
		{`Basic realm="unterminated`, latin1, ascii},
		{`Negotiate, Basic realm="r"`, "", ""},
		{`, Basic realm="r"`, "", ""},
		{`Basic;realm="r"`, "", ""},
		{`Digest realm="r", Basic = "x"`, "", ""},
	} {
		t.Run(tc.challenge, func(t *testing.T) {
			var mu sync.Mutex
			sent := map[string][]string{}
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, pass, _ := r.BasicAuth()
				mu.Lock()
				repo := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")[0]
				sent[repo] = append(sent[repo], user+":"+pass)
				mu.Unlock()
				if user == "" {
					w.Header().Set("WWW-Authenticate", tc.challenge)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
			}))
			defer s.Close()
			u, _ := url.Parse(s.URL)
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			writeFiles(t, home, map[string]string{".netrc": "machine " + u.Hostname() + " login nu password né\n"})
			c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "coursier", Build: &model.BuildConfig{RulesJVMExternal: "7.2",
				BazelResolvers: map[string]string{"m": "maven", "g": "gradle"},
				BazelNetrc:     map[string]string{"m": "resolver", "g": "resolver"}}})
			for _, id := range []string{"m", "g"} {
				c.Versions(t.Context(), model.Repository{ID: id, URL: s.URL + "/" + id}, "g", "a")
			}
			for id, after := range map[string]string{"m": tc.maven, "g": tc.gradle} {
				want := []string{":"}
				if after != "" {
					want = append(want, after)
				}
				if !slices.Equal(sent[id], want) {
					t.Errorf("%s: sent %q, want %q", id, sent[id], want)
				}
			}
		})
	}
}

// After a redirect, the maven resolver answers the 401 of the URL that
// asked with the ~/.netrc entry of its host, whatever its port, and
// sends nothing to the URL that redirected (#56; rules_jvm_external 7.2's
// HttpDownloader follows redirects and its Authenticator looks the entry
// up by the requesting host).
func TestBazelNetrcAfterRedirect(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION")
	var mu sync.Mutex
	var sent []string
	record := func(r *http.Request) string {
		user, _, _ := r.BasicAuth()
		mu.Lock()
		sent = append(sent, r.URL.Path+" "+user)
		mu.Unlock()
		return user
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if record(r) == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(fixture))
	}))
	defer other.Close()
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := record(r)
		switch {
		case strings.HasPrefix(r.URL.Path, "/same/"):
			http.Redirect(w, r, "/target/"+strings.TrimPrefix(r.URL.Path, "/same/"), http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/away/"):
			http.Redirect(w, r, other.URL+"/target/"+strings.TrimPrefix(r.URL.Path, "/away/"), http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/named/"):
			to := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
			http.Redirect(w, r, to+"/target/"+strings.TrimPrefix(r.URL.Path, "/named/"), http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/port/") && user != "":
			// Asks, then sends the client on to another port that asks too.
			http.Redirect(w, r, other.URL+"/target/"+strings.TrimPrefix(r.URL.Path, "/port/"), http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/both/") && user != "":
			// Asks, then sends the client on to another host that asks too.
			to := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
			http.Redirect(w, r, to+"/target/"+strings.TrimPrefix(r.URL.Path, "/both/"), http.StatusFound)
		case user == "":
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.Write([]byte(fixture))
		}
	}))
	defer s.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// One entry for both servers: 127.0.0.1, on two ports.
	u, _ := url.Parse(s.URL)
	origin := "machine " + u.Hostname() + " login nu password p\n"
	for _, tc := range []struct {
		name, path, netrc, resolver, rje string
		want                             []string
		hint                             string
	}{
		// Each host along the chain that asks gets its own entry (#50).
		{"both ask", "both", origin + "machine localhost login lu password lp\n", "maven", "", []string{"/both/g/a/maven-metadata.xml ", "/both/g/a/maven-metadata.xml nu",
			"/target/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml lu"}, ""},
		// Before 7.1 maven-resolver's own transport sends the entry of the
		// repository's host only.
		{"7.0, the target's only", "named", "machine localhost login lu password lp\n", "maven", "7.0", []string{"/named/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml "}, ""},
		{"same", "same", origin, "maven", "", []string{"/same/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml nu"}, ""},
		{"away", "away", origin, "maven", "", []string{"/away/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml nu"}, ""},
		{"named", "named", origin, "maven", "", []string{"/named/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml "}, ""},
		{"named, both", "named", origin + "machine localhost login lu password lp\n", "maven", "", []string{"/named/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml lu"}, ""},
		// An entry for the target alone answers its 401 too (#50).
		{"named, the target's only", "named", "machine localhost login lu password lp\n", "maven", "", []string{"/named/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml lu"}, ""},
		// Gradle gets the entry of the repository's host only.
		{"gradle, the target's only", "named", "machine localhost login lu password lp\n", "gradle", "", []string{"/named/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml "}, ""},
		// The gradle resolver and the maven resolver before 7.1 bind it to
		// that host: another host gets nothing, even with an entry of its
		// own; Gradle binds it to the port the repository's URL names,
		// maven-resolver 1.9 to any port (#90; observed with Gradle 9.9.4).
		{"gradle, named, both", "named", origin + "machine localhost login lu password lp\n", "gradle", "", []string{"/named/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml "},
			"the ~/.netrc entry for 127.0.0.1 is not sent to localhost:"},
		{"7.0, named, both", "named", origin + "machine localhost login lu password lp\n", "maven", "7.0", []string{"/named/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml "},
			"gives it to the repository's host only"},
		// A repository that asks, then redirects to another port that asks
		// too: maven-resolver 1.9 answers both, Gradle the first only.
		{"7.0, both ask, another port", "port", origin, "maven", "7.0", []string{"/port/g/a/maven-metadata.xml ", "/port/g/a/maven-metadata.xml nu",
			"/target/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml nu"}, ""},
		{"gradle, both ask, another port", "port", origin, "gradle", "", []string{"/port/g/a/maven-metadata.xml ", "/port/g/a/maven-metadata.xml nu",
			"/target/g/a/maven-metadata.xml "}, "the repository's host and the port its URL names only"},
		{"gradle, same", "same", origin, "gradle", "", []string{"/same/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml nu"}, ""},
		{"7.0, same", "same", origin, "maven", "7.0", []string{"/same/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml nu"}, ""},
		{"gradle, away: another port", "away", origin, "gradle", "", []string{"/away/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml "}, ""},
		{"7.0, away: another port", "away", origin, "maven", "7.0", []string{"/away/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml ", "/target/g/a/maven-metadata.xml nu"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFiles(t, home, map[string]string{".netrc": tc.netrc})
			mu.Lock()
			sent = nil
			mu.Unlock()
			c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: tc.resolver, Build: &model.BuildConfig{RulesJVMExternal: cmp.Or(tc.rje, "7.2"),
				BazelNetrc: map[string]string{"r": "resolver"}}})
			_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: s.URL + "/" + tc.path}, "g", "a")
			if tc.hint != "" && (err == nil || !strings.Contains(err.Error(), tc.hint)) {
				t.Errorf("error %v, want %q", err, tc.hint)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(sent, tc.want) {
				t.Errorf("sent %q, want %q", sent, tc.want)
			}
		})
	}
}

// Where the gradle resolver and the maven resolver before 7.1 send the
// ~/.netrc entry of the repository's host after a redirect: Gradle on the
// port the repository's URL names, any port when it names none (observed
// with Gradle 9.9.4: http://a/m2/ sent it to http://a:8081/,
// http://a:8080/m2/ did not), maven-resolver 1.9 on any port; any scheme,
// the host's case ignored, never another host (#90).
func TestNetrcBound(t *testing.T) {
	for _, tc := range []struct {
		resolver, repo, at string
		want               bool
	}{
		{"gradle", "http://a.example/m2/", "http://a.example:8081/x", true},
		{"gradle", "http://a.example/m2/", "https://A.EXAMPLE/x", true},
		{"gradle", "http://a.example:8080/m2/", "http://a.example:8081/x", false},
		{"gradle", "http://a.example:8080/m2/", "http://A.example:8080/x", true},
		{"gradle", "http://a.example:80/m2/", "http://a.example/x", true},
		{"gradle", "http://a.example:080/m2/", "http://a.example/x", true},
		{"gradle", "https://a.example:443/m2/", "http://a.example/x", false},
		{"gradle", "http://a.example/m2/", "http://b.example/x", false},
		{"maven", "http://a.example:8080/m2/", "https://a.example:8443/x", true},
		{"maven", "http://a.example/m2/", "http://b.example/x", false},
	} {
		c := &Client{}
		c.settings.bazel = &bazelSetup{resolver: tc.resolver}
		repo, _ := url.Parse(tc.repo)
		at, _ := url.Parse(tc.at)
		if got := c.netrcBound(repo, at); got != tc.want {
			t.Errorf("%s: %s to %s: %v, want %v", tc.resolver, tc.repo, tc.at, got, tc.want)
		}
	}
}

// A repository listed by installs with different resolvers gets no
// resolver's own credentials: coursier's (COURSIER_CREDENTIALS) only go
// to repositories of coursier installs, also after a 401 with a realm and
// on a redirect. The maven and gradle resolvers never read them.
func TestBazelMixedResolvers(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "COURSIER_URL", "COURSIER_SHA256")
	var mu sync.Mutex
	sent := map[string][]string{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, _ := r.BasicAuth()
		mu.Lock()
		repo := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")[0]
		sent[repo] = append(sent[repo], user)
		mu.Unlock()
		if user == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
	}))
	defer s.Close()
	u, _ := url.Parse(s.URL)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// rules_jvm_external's coursier (2.1.24) sends an entry over http unless
	// it says https-only, and reads no port in an inline entry (#104).
	t.Setenv("COURSIER_CREDENTIALS", u.Hostname()+" cu:cp\n"+u.Hostname()+"(r) ru:rp")
	for _, tc := range []struct {
		name     string
		resolver string
		build    *model.BuildConfig
		want     map[string][]string
	}{
		{"maven and gradle installs share a repository", "coursier", &model.BuildConfig{RulesJVMExternal: "7.2", BazelResolvers: map[string]string{"shared": model.BazelMixedResolvers, "c": "coursier"}},
			map[string][]string{"shared": {"", ""}, "c": {"", "cu"}}},
		{"maven installs only", "maven", &model.BuildConfig{RulesJVMExternal: "7.2", BazelResolvers: map[string]string{"shared": "maven"}},
			map[string][]string{"shared": {""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clear(sent)
			c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), Build: tc.build, BazelResolver: tc.resolver})
			for id := range tc.want {
				c.Versions(t.Context(), model.Repository{ID: id, URL: s.URL + "/" + id}, "g", "a")
			}
			if !maps.EqualFunc(sent, tc.want, slices.Equal) {
				t.Errorf("sent %q, want %q", sent, tc.want)
			}
		})
	}
	// After a redirect to another repository coursier would send it its own
	// entry; not for a mixed one.
	redirect := httptest.NewServer(http.RedirectHandler(s.URL+"/shared/g/a/maven-metadata.xml", http.StatusFound))
	defer redirect.Close()
	clear(sent)
	c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "coursier", Build: &model.BuildConfig{RulesJVMExternal: "7.2",
		BazelResolvers: map[string]string{"r": model.BazelMixedResolvers}}})
	c.Versions(t.Context(), model.Repository{ID: "r", URL: redirect.URL + "/r"}, "g", "a")
	if !slices.Equal(sent["shared"], []string{"", ""}) {
		t.Errorf("after a redirect: sent %q", sent["shared"])
	}
}

// A ~/.netrc that stops rules_jvm_external's coursier stops each install
// that reads it, also when another install, which does not, lists all its
// repositories: such a repository has no "coursier" mode of its own.
func TestBazelNetrcModuleStop(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeFiles(t, home, map[string]string{".netrc": "machine a.example port 443\n", "archives.netrc": ""})
	t.Setenv("NETRC", filepath.Join(home, "archives.netrc"))
	c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(),
		BazelResolver: "coursier", Build: &model.BuildConfig{BazelNetrcModules: []string{"private"}}})
	if got := c.ModuleStop(model.Module{Name: "private"}); !strings.Contains(got, "rules_jvm_external stops") {
		t.Errorf("private: %q", got)
	}
	if got := c.ModuleStop(model.Module{Name: "public"}); got != "" {
		t.Errorf("public: %q", got)
	}
	writeFiles(t, home, map[string]string{".netrc": "machine a.example login u password p\n"})
	c = NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(),
		BazelResolver: "coursier", Build: &model.BuildConfig{BazelNetrcModules: []string{"private"}}})
	if got := c.ModuleStop(model.Module{Name: "private"}); got != "" {
		t.Errorf("a readable .netrc: %q", got)
	}
}

// A coursier mirror replaces a repository's ID with its host: the
// repository's ~/.netrc opt-in still applies, matched against the mirror's
// host, and a repository without it shares no lookup with it.
func TestBazelNetrcThroughMirror(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "COURSIER_EXTRA_MIRRORS", "COURSIER_URL", "COURSIER_SHA256")
	var mu sync.Mutex
	var sent []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, _ := r.BasicAuth()
		mu.Lock()
		sent = append(sent, user)
		mu.Unlock()
		if user == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="r"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
	}))
	defer s.Close()
	u, _ := url.Parse(s.URL)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeFiles(t, home, map[string]string{
		".netrc":             "machine " + u.Hostname() + " login nu password np\n",
		"mirrors.properties": "m.from=https://a.example/m2;https://b.example/m2\nm.to=" + s.URL + "/m2\nm.type=maven\n",
	})
	t.Setenv("COURSIER_MIRRORS", filepath.Join(home, "mirrors.properties"))
	c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "coursier", Build: &model.BuildConfig{RulesJVMExternal: "7.2",
		BazelNetrc: map[string]string{"https://a.example/m2": "coursier"}}})
	for _, id := range []string{"https://a.example/m2", "https://b.example/m2"} {
		// b's 401 gets no ~/.netrc entry.
		if _, err := c.Versions(t.Context(), model.Repository{ID: id, URL: id}, "g", "a"); (err != nil) != (id == "https://b.example/m2") {
			t.Fatalf("%s: %v", id, err)
		}
	}
	// b's lookup asks once more, as coursier 2.1.24 does (oldHops).
	if !slices.Equal(sent, []string{"", "nu", "", ""}) {
		t.Errorf("sent %q", sent)
	}
}

// Bazel's archive downloads read $NETRC, else ~/.netrc, for every build:
// a file parse_netrc stops at stops every lookup, with the line.
func TestBazelArchiveNetrc(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "NETRC")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeFiles(t, home, map[string]string{".netrc": "machine a.example login u password p\n", "bad.netrc": "machine a.example\nport 443\n"})
	lookup := func() error {
		c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "coursier", Build: &model.BuildConfig{}})
		_, err := c.Versions(t.Context(), model.Repository{ID: "r", URL: "https://127.0.0.1:1/m2"}, "g", "a")
		return err
	}
	t.Setenv("NETRC", filepath.Join(home, "bad.netrc"))
	if err := lookup(); err == nil || !strings.Contains(err.Error(), "Bazel stops: $NETRC has an unexpected token on line 2") {
		t.Errorf("$NETRC: %v", err)
	}
	// A $NETRC naming no file stops every fetch; it does not fall back to
	// ~/.netrc (observed with Bazel 7.7.1 and 9.3.3).
	t.Setenv("NETRC", filepath.Join(home, "missing.netrc"))
	if err := lookup(); err == nil || !strings.Contains(err.Error(), "Bazel stops: $NETRC cannot be read") {
		t.Errorf("a missing $NETRC: %v", err)
	}
	unsetEnv(t, "NETRC")
	if err := lookup(); err != nil && strings.Contains(err.Error(), "stops") {
		t.Errorf("a good ~/.netrc: %v", err)
	}
}

// A $NETRC that is set is read as given: an empty or relative one names
// a file in the folder of the repository being fetched, which does not
// exist yet (observed with Bazel 7.7.1 and 9.3.3); only an unset one falls
// back to ~/.netrc, which may be missing.
func TestBazelArchiveNetrcSet(t *testing.T) {
	home := t.TempDir()
	writeFiles(t, home, map[string]string{".netrc": "machine a.example login u password p\n", "good.netrc": "machine b.example login u password p\n"})
	// An output base whose files a path from external/<repository> reaches.
	ob := t.TempDir()
	writeFiles(t, ob, map[string]string{"good.netrc": "machine b.example login u password p\n", "bad.netrc": "machine a.example\nport 443\n"})
	for _, tc := range []struct {
		name       string
		env        map[string]string
		stop       string
		outputBase string
	}{
		{"empty", map[string]string{"NETRC": "", "HOME": home, "USERPROFILE": home}, "Bazel stops: $NETRC is set but empty", ob},
		// A relative path that leaves the repository's folder names a file
		// of the output base (observed with Bazel 9.3.3: ../../x read, and
		// stopped at, <output base>/x).
		{"up to the output base", map[string]string{"NETRC": "../../good.netrc"}, "", ob},
		{"up to a bad file", map[string]string{"NETRC": "../../bad.netrc"}, "Bazel stops: $NETRC has an unexpected token on line 2", ob},
		{"up to no file", map[string]string{"NETRC": "../../none.netrc"}, "Bazel stops: $NETRC cannot be read", ob},
		{"up, no output base known", map[string]string{"NETRC": "../../good.netrc"}, "jvmup stops: $NETRC is a relative path", ""},
		{"down and up, still inside", map[string]string{"NETRC": "x/../good.netrc"}, "Bazel stops: $NETRC is a relative path", ob},
		{"relative", map[string]string{"NETRC": "good.netrc", "HOME": home, "USERPROFILE": home}, "Bazel stops: $NETRC is a relative path", ob},
		{"missing", map[string]string{"NETRC": filepath.Join(home, "missing.netrc")}, "Bazel stops: $NETRC cannot be read", ob},
		{"a folder", map[string]string{"NETRC": home}, "Bazel stops: $NETRC cannot be read", ob},
		{"good", map[string]string{"NETRC": filepath.Join(home, "good.netrc")}, "", ob},
		{"unset, no ~/.netrc", map[string]string{"HOME": filepath.Join(home, "none"), "USERPROFILE": filepath.Join(home, "none")}, "", ob},
		{"unset, no home", map[string]string{}, "", ob},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &bazelSetup{outputBase: tc.outputBase, lookupEnv: func(name string) (string, bool) { v, ok := tc.env[name]; return v, ok }}
			if got := b.archiveNetrcStop(); tc.stop == "" && got != "" || !strings.HasPrefix(got, tc.stop) {
				t.Errorf("stop %q, want %q", got, tc.stop)
			}
		})
	}
}

// The maven and gradle resolvers read .netrc in the user.home of the
// pin's JVM, which the JDK takes from the account, not from $HOME
// (observed with Bazel 8.9.0 and rules_jvm_external 7.2 on macOS and
// Linux); -Duser.home changes it.
func TestBazelResolverNetrcHome(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "USE_BAZEL_VERSION", "NETRC", "JVM_FLAGS", "_JAVA_OPTIONS")
	home, account := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeFiles(t, home, map[string]string{".netrc": "machine repo.example.com login fromhome password p\n"})
	writeFiles(t, account, map[string]string{".netrc": "machine repo.example.com login fromaccount password p\n"})
	saved := accountHome
	t.Cleanup(func() { accountHome = saved })
	accountHome = func(string) (string, bool) { return account, true }
	var warnings []string
	user := func() string {
		c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir(), BazelResolver: "maven", Build: &model.BuildConfig{RulesJVMExternal: "7.2",
			BazelNetrc: map[string]string{"r": "resolver"}}})
		c.once.Do(c.init)
		if c.initErr != nil {
			t.Fatal(c.initErr)
		}
		warnings = c.settings.warnings
		return c.settings.netrcResolver["repo.example.com"].Login
	}
	if got := user(); got != "fromaccount" {
		t.Errorf("the account's home: %q", got)
	}
	// Without the system's user database jvmup cannot tell the account's
	// home: it sends no ~/.netrc credentials, and says why.
	accountHome = func(string) (string, bool) { return "", false }
	if got := user(); got != "" {
		t.Errorf("an unknown account home: %q", got)
	}
	if w := strings.Join(warnings, "\n"); !strings.Contains(w, "the home directory of this account is not known") {
		t.Errorf("warnings %q", w)
	}
	// Quoted, for a temporary folder with a space in its path.
	t.Setenv("JAVA_TOOL_OPTIONS", "-Duser.home='"+home+"'")
	if got := user(); got != "fromhome" {
		t.Errorf("-Duser.home: %q", got)
	}
	accountHome = func(string) (string, bool) { return account, true }
	if got := user(); got != "fromhome" {
		t.Errorf("-Duser.home: %q", got)
	}
	// JVM_FLAGS and _JAVA_OPTIONS reach the pin's JVM too, after
	// JAVA_TOOL_OPTIONS (#178).
	flags, under := t.TempDir(), t.TempDir()
	writeFiles(t, flags, map[string]string{".netrc": "machine repo.example.com login fromflags password p\n"})
	writeFiles(t, under, map[string]string{".netrc": "machine repo.example.com login fromunder password p\n"})
	if strings.ContainsAny(flags, " \t\n") {
		// The launcher splits JVM_FLAGS at white space, quotes included:
		// such a path cannot be passed there.
		t.Logf("JVM_FLAGS not checked: the temporary folder %q has white space", flags)
	} else {
		t.Setenv("JVM_FLAGS", "-Duser.home="+flags)
		if got := user(); got != "fromflags" {
			t.Errorf("JVM_FLAGS -Duser.home: %q", got)
		}
	}
	t.Setenv("_JAVA_OPTIONS", "-Duser.home='"+under+"'")
	if got := user(); got != "fromunder" {
		t.Errorf("_JAVA_OPTIONS -Duser.home: %q", got)
	}
	unsetEnv(t, "JVM_FLAGS", "_JAVA_OPTIONS")
	// The JDK's own choice: the account's home directory, whatever $HOME
	// says; $HOME only without an account record (as Go's lookup, also
	// without cgo: checked on Linux with and without a passwd entry).
	if u, err := osuser.Current(); err == nil && len(u.HomeDir) >= 2 {
		if got, ok := jvmUserHome(home); ok && got != u.HomeDir {
			t.Errorf("jvmUserHome = %q, want %q", got, u.HomeDir)
		}
	}
	// Checked on Linux without cgo, as a user with no /etc/passwd entry.
	if _, err := osuser.LookupId(strconv.Itoa(os.Getuid())); err != nil && !accountDatabase && runtime.GOOS != "windows" {
		if got, ok := jvmUserHome(home); ok {
			t.Errorf("no /etc/passwd entry, no user database: jvmUserHome = %q, want unknown", got)
		}
	}
}

// The JDK takes user.home from the account's record (getpwuid), $HOME
// when that is missing or shorter than two characters. Go without cgo on
// Linux reads only /etc/passwd: no record there may be an account of
// another source (LDAP, SSSD), whose home jvmup cannot tell.
func TestAccountHome(t *testing.T) {
	missing := osuser.UnknownUserIdError(1000)
	for _, tc := range []struct {
		name     string
		u        *osuser.User
		err      error
		database bool
		want     string
		ok       bool
	}{
		{"a record", &osuser.User{HomeDir: "/home/a"}, nil, false, "/home/a", true},
		{"a short home", &osuser.User{HomeDir: "/"}, nil, true, "/env", true},
		{"no record, the system's database", nil, missing, true, "/env", true},
		{"no record in /etc/passwd only", nil, missing, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := userHome(tc.u, tc.err, tc.database, "/env")
			if got != tc.want || ok != tc.ok {
				t.Errorf("userHome = %q, %v; want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}
