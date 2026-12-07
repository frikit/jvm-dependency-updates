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
