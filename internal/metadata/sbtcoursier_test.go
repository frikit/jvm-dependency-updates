package metadata

import (
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The coursier inside each sbt, as far as its credentials go (#80).
func TestSbtCoursierVersion(t *testing.T) {
	for v, want := range map[string]string{
		"": "", "1.9.9": "2.1.23", "1.11.7": "2.1.23", "1.13.1": "2.1.23", "1.13.2": "2.1.27", "1.14.0": "2.1.27",
		"2.0.0-RC1": "2.1.25-M26", "2.0.0-M5": "2.1.25-M26", "2.0.9": "2.1.25-M26", "2.0.10": "2.1.26", "2.1.0-RC2": "2.1.26",
		"2.1.0": "2.1.26", "2.1.1": "2.1.27", "2.1.3": "2.1.27",
	} {
		if got := sbtCoursierVersion(v); got != want {
			t.Errorf("sbt %q: %q, want %q", v, got, want)
		}
	}
}

// Before 2.1.27, coursier compares an entry's host, as written, with the
// URL's host, whatever the port: one with a port or a scheme never
// matches, and neither does one in another case (#80).
func TestCoursierHostOnly(t *testing.T) {
	for _, tc := range []struct {
		host, url    string
		httpsOnly    bool
		old, current bool
	}{
		{"repo.example", "https://repo.example:8443/m2", true, true, true},
		{"repo.example", "http://repo.example/m2", false, true, true},
		{"repo.example", "http://repo.example/m2", true, false, false},
		{"repo.example:8443", "https://repo.example:8443/m2", true, false, true},
		{"https://repo.example", "https://repo.example/m2", true, false, true},
		// That coursier compares case too, but sbt's exporter gives the
		// host in lower case, so jvmup ignores it.
		{"Repo.Example", "https://repo.example/m2", true, true, true},
		{"[::1]", "http://[::1]:8080/m2", false, true, true},
		{"::1", "http://[::1]:8080/m2", false, false, true},
	} {
		u, _ := url.Parse(tc.url)
		cc := newCoursierCredential(tc.host, "u", "p", "src")
		cc.httpsOnly = tc.httpsOnly
		if got := cc.matches(u); got != tc.current {
			t.Errorf("%s for %s: %v, want %v", tc.host, tc.url, got, tc.current)
		}
		cc.hostOnly = true
		if got := cc.matches(u); got != tc.old {
			t.Errorf("%s for %s, host only: %v, want %v", tc.host, tc.url, got, tc.old)
		}
	}
}

// sbt's credentials for host:port go with sbt's coursier from 2.1.27
// (sbt 1.13.2 and 2.1.1), never before and never with sbt's Ivy; a 401
// then says why (observed with sbt 1.13.1, 1.13.2, 2.1.0 and 2.1.1, and
// Ivy in sbt 1.13.2, against a logging repository) (#80).
func TestSbtHostPortCredential(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR", "COURSIER_CREDENTIALS")
	for _, tc := range []struct {
		version, client string
		sent            bool
		note            string
	}{
		{"1.11.7", "", false, "sbt's coursier matches credentials by host name alone"},
		{"1.13.1", "", false, "sbt's coursier matches credentials by host name alone"},
		{"2.0.9", "", false, "sbt's coursier matches credentials by host name alone"},
		{"2.1.0", "", false, "sbt's coursier matches credentials by host name alone"},
		{"1.13.2", "", true, ""},
		{"2.1.1", "", true, ""},
		{"", "", true, ""},
		{"1.13.2", model.ClientIvy, false, "sbt's Ivy matches credentials by host name alone"},
	} {
		// The same entry in a credentials file of ~/.sbt, which jvmup also
		// reads, does not go either (#80).
		for _, file := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s %s file=%v", tc.version, tc.client, file), func(t *testing.T) {
				unsetRepoEnv(t, "corp")
				fakeRetryClock(t)
				var mu sync.Mutex
				var seen []string
				s := chainServer(t, "u", "p", `Basic realm="R"`, func() string { return "" }, &seen, &mu)
				hostPort := strings.TrimPrefix(s.URL, "http://")
				creds := []model.Credential{{Host: hostPort, Realm: "R", Username: "u", Password: "p", Source: "sbt's credentials for host " + hostPort, Optional: true}}
				home := t.TempDir()
				if file {
					writeFile(t, filepath.Join(home, ".sbt", ".credentials"), "realm=R\nhost="+hostPort+"\nuser=u\npassword=p\n")
				}
				c := NewClient(Options{HomeDir: home, ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: tc.version, Concurrency: 1,
					Build: &model.BuildConfig{Credentials: creds}})
				repo := model.Repository{ID: "corp", URL: s.URL + "/m2", Client: tc.client}
				if got := c.SendsCredentials(repo); tc.client == "" && got != tc.sent {
					t.Errorf("SendsCredentials: %v", got)
				}
				vs, err := c.Versions(t.Context(), repo, "org.example", "lib")
				mu.Lock()
				defer mu.Unlock()
				if sent := slices.Contains(seen, "u:p"); sent != tc.sent {
					t.Errorf("requests %q (%v, %v), sent %v", seen, vs, err, tc.sent)
				}
				if tc.note != "" && (err == nil || !strings.Contains(err.Error(), hostPort+" (sbt's credentials for host "+hostPort+") not sent: "+tc.note)) {
					t.Errorf("error %v", err)
				}
			})
		}
	}
}

// sbt's coursier before 2.1.26 holds back the entry it picks for the
// challenge's realm for one more request, and asks once more without
// credentials when it has none for a realm it had not seen; from 2.1.26
// neither (observed with sbt 1.13.1 and 2.0.9, and 1.13.2 and 2.1.0,
// against a logging repository) (#80).
func TestSbtOldHops(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CREDENTIALS", "COURSIER_CONFIG_DIR")
	unsetRepoEnv(t, "corp")
	for _, tc := range []struct {
		version     string
		realm, none []string
	}{
		{"1.13.1", []string{"", "", "u"}, []string{"", ""}},
		{"2.0.9", []string{"", "", "u"}, []string{"", ""}},
		{"1.13.2", []string{"", "u"}, []string{""}},
		{"2.0.10", []string{"", "u"}, []string{""}},
		{"2.1.0", []string{"", "u"}, []string{""}},
	} {
		for _, entryRealm := range []string{"Realm", "Other"} {
			t.Run(tc.version+" "+entryRealm, func(t *testing.T) {
				fakeRetryClock(t)
				s, seen := heldServer(t, 401)
				creds := []model.Credential{{Host: "127.0.0.1", Realm: entryRealm, Username: "u", Password: "p", Source: "sbt's credentials", Optional: true}}
				c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: tc.version,
					Build: &model.BuildConfig{Credentials: creds}})
				c.Versions(t.Context(), model.Repository{ID: "corp", URL: s.URL}, "org.example", "lib")
				var got []string
				for _, a := range seen() {
					if a != "" {
						a = "u"
					}
					got = append(got, a)
				}
				want := tc.realm
				if entryRealm == "Other" {
					want = tc.none
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("requests %q, want %q", got, want)
				}
			})
		}
	}
}

// sbt-scalafmt before 2.6 downloads scalafmt with scalafmt-dynamic's own
// coursier (2.1.24): the credentials sbt-scalafmt keys to a repository go
// with the first request and are dropped at a redirect, and at each hop
// it picks coursier's own entries by host as written, also over HTTP,
// never sbt's; it asks once more without credentials when a 4xx names a
// realm it had not seen (observed with sbt 1.13.2 and sbt-scalafmt 2.5.6,
// COURSIER_CREDENTIALS and credentials.properties, against a logging
// repository) (#80).
func TestScalafmtDynamicHops(t *testing.T) {
	clearProxyEnv(t)
	unsetEnv(t, "CI", "COURSIER_CONFIG_DIR")
	unsetRepoEnv(t, "corp")
	for _, tc := range []struct {
		name, start, coursier string
		keyed, sbtEntry       bool
		want                  []string
	}{
		{"the repository's own, then nothing of sbt's after a redirect", "{A}/s1", "", true, true,
			[]string{"A /s1 uA", "B /s1b -", "B /s1b -"}},
		{"the repository's own, then coursier's for the target", "{A}/s1", "localhost uB:pB", true, false,
			[]string{"A /s1 uA", "B /s1b -", "B /s1b uB"}},
		{"coursier's for a realm, after one more request", "{B}/s4", "localhost(R2) u2:p2", false, false,
			[]string{"B /s4 -", "B /s4 -", "B /s4 u2"}},
		{"coursier's host with a port does not match", "{B}/s4", "{Bhost}(R2) u2:p2", false, false,
			[]string{"B /s4 -", "B /s4 -"}},
		// That coursier ignores the whole inline value when one line
		// names a port or a scheme (observed with sbt-scalafmt 2.5.6).
		{"an inline line with a port drops the others", "{A}/s1", "{Ahost} x:y\nlocalhost uB:pB", true, false,
			[]string{"A /s1 uA", "B /s1b -", "B /s1b -"}},
		{"an inline line with a scheme drops the others", "{A}/s1", "{A} x:y\nlocalhost uB:pB", true, false,
			[]string{"A /s1 uA", "B /s1b -", "B /s1b -"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeRetryClock(t)
			a, b, seen := hopRepos(t, hopRules)
			r := strings.NewReplacer("{Ahost}", strings.TrimPrefix(a, "http://"), "{A}", a, "{B}", b, "{Bhost}", strings.TrimPrefix(b, "http://"))
			t.Setenv("COURSIER_CREDENTIALS", r.Replace(tc.coursier))
			repo := model.Repository{ID: "corp", URL: r.Replace(tc.start), Client: model.ClientScalafmtDynamic}
			var creds []model.Credential
			if tc.keyed {
				creds = append(creds, model.Credential{RepositoryID: "corp", RepositoryURL: repo.URL, Host: strings.TrimPrefix(a, "http://"),
					Username: "uA", Password: "pA", Client: model.ClientScalafmtDynamic, CoursierRedirects: true, Source: "sbt-scalafmt's credentials"})
			}
			if tc.sbtEntry {
				creds = append(creds, model.Credential{Host: "localhost", Username: "uB", Password: "pB", Source: "sbt's credentials for host localhost", Optional: true})
			}
			c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.13.2", Concurrency: 1,
				Build: &model.BuildConfig{Credentials: creds}})
			c.Versions(t.Context(), repo, "org.example", "lib")
			if got := seen(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("requests %q, want %q", got, tc.want)
			}
		})
	}
	// credentials.properties too, and SendsCredentials counts its entries.
	t.Run("credentials.properties", func(t *testing.T) {
		fakeRetryClock(t)
		unsetEnv(t, "COURSIER_CREDENTIALS")
		_, b, seen := hopRepos(t, hopRules)
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"credentials.properties": "r.host=localhost\nr.username=u0\nr.password=p0\n"})
		t.Setenv("COURSIER_CONFIG_DIR", dir)
		c := NewClient(Options{HomeDir: t.TempDir(), ProjectDir: t.TempDir(), Tool: "sbt", ToolVersion: "1.13.2", Concurrency: 1})
		repo := model.Repository{ID: "corp", URL: b + "/s7", Client: model.ClientScalafmtDynamic}
		if !c.SendsCredentials(repo) {
			t.Error("SendsCredentials: false")
		}
		vs, err := c.Versions(t.Context(), repo, "org.example", "lib")
		if got, want := seen(), []string{"B /s7 -", "B /s7 u0"}; !reflect.DeepEqual(got, want) || vs == nil || err != nil {
			t.Errorf("requests %q (%v, %v), want %q", got, vs, err, want)
		}
		// sbt itself does not send them.
		if c.SendsCredentials(model.Repository{ID: "corp", URL: b + "/s7"}) {
			t.Error("SendsCredentials for sbt's own coursier: true")
		}
	})
}
