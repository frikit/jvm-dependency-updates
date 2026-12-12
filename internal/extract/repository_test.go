package extract

import (
	"net/url"
	"testing"
)

func TestHostID(t *testing.T) {
	cases := []struct{ url, want string }{
		{"https://repo.example.com/maven2/", "repo.example.com"},
		{"https://reader:secret@repo.example.com/maven2/", "repo.example.com"},
		{"https://repo.example.com:443/maven2/", "repo.example.com"},
		{"http://repo.example.com:80/maven2/", "repo.example.com"},
		{"https://repo.example.com:8443/maven2/", "repo.example.com:8443"},
		{"http://repo.example.com:8081/maven2/", "repo.example.com:8081"},
		{"https://repo.example.com:80/", "repo.example.com:80"},
		{"http://[::1]:8081/m2/", "[::1]:8081"},
		{"http://[::1]/m2/", "::1"},
		{"HTTPS://Repo.Example.com/", "Repo.Example.com"},
	}
	for _, c := range cases {
		u, err := url.Parse(c.url)
		if err != nil {
			t.Fatal(err)
		}
		if got := HostID(u); got != c.want {
			t.Errorf("HostID(%s) = %q, want %q", c.url, got, c.want)
		}
	}
}

func TestEnvPrefix(t *testing.T) {
	for id, want := range map[string]string{
		"corp":               "JVMUP_REPO_CORP_",
		"company-releases":   "JVMUP_REPO_COMPANY_RELEASES_",
		"github://acme/libs": "JVMUP_REPO_GITHUB___ACME_LIBS_",
		"mySecure9":          "JVMUP_REPO_MYSECURE9_",
	} {
		if got := EnvPrefix(id); got != want {
			t.Errorf("EnvPrefix(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestValidHeader(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		want        bool
	}{
		{"X-Token", "a b\tc", true},
		{"x.token", "v", true},
		{"", "v", false},
		{"Bad Name", "v", false},
		{"Bad:Name", "v", false},
		{"X-é", "v", false},
		{"X-Token", "line\nbreak", false},
		{"X-Token", "del\x7f", false},
		{"X-Token", "café", true},
	} {
		if got := ValidHeader(tc.name, tc.value); got != tc.want {
			t.Errorf("ValidHeader(%q, %q) = %v", tc.name, tc.value, got)
		}
	}
}
