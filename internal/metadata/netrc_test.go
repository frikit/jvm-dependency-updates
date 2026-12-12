package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestNetrcForBazelOnly(t *testing.T) {
	clearProxyEnv(t)
	var got []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		got = append(got, user+":"+pass)
		if user == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`<metadata><versioning><versions><version>1.0</version></versions></versioning></metadata>`))
	}))
	defer s.Close()
	u, _ := url.Parse(s.URL)
	repo := model.Repository{ID: "corp", URL: s.URL + "/maven"}
	for _, tc := range []struct {
		tool, env, want string
	}{
		{"bazel", "", "nu:np"},
		{"maven", "", ":"},
		// Every other source overrides ~/.netrc.
		{"bazel", "JVMUP_REPO_CORP_USERNAME", "envuser:np"},
	} {
		t.Run(tc.tool+tc.env, func(t *testing.T) {
			home := t.TempDir()
			writeFiles(t, home, map[string]string{".netrc": "machine other.example login x password y\nmachine " + u.Hostname() + " login nu password np\n"})
			if tc.env != "" {
				t.Setenv(tc.env, "envuser")
			}
			got = nil
			c := NewClient(Options{HomeDir: home, Tool: tc.tool, ProjectDir: t.TempDir()})
			_, err := c.Versions(context.Background(), repo, "g", "a")
			if len(got) == 0 || got[0] != tc.want {
				t.Errorf("sent %q, want %q (err %v)", got, tc.want, err)
			}
			if err != nil && strings.Contains(err.Error(), "np") {
				t.Errorf("error shows the password: %v", err)
			}
		})
	}
	t.Run("the 401 hint names ~/.netrc", func(t *testing.T) {
		c := NewClient(Options{HomeDir: t.TempDir(), Tool: "bazel", ProjectDir: t.TempDir()})
		_, err := c.Versions(context.Background(), repo, "g", "a")
		if err == nil || !strings.Contains(err.Error(), "or a machine "+u.Hostname()+" entry in ~/.netrc") {
			t.Errorf("error %v", err)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		home := t.TempDir()
		writeFiles(t, home, map[string]string{".netrc/x": ""})
		c := NewClient(Options{HomeDir: home, Tool: "bazel", ProjectDir: t.TempDir()})
		_, err := c.Versions(context.Background(), repo, "g", "a")
		if err == nil || !strings.Contains(err.Error(), "~/.netrc cannot be read") {
			t.Errorf("error %v", err)
		}
	})
}
