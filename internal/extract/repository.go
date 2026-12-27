package extract

import (
	"net"
	"net/url"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// EnvPrefix is JVMUP_REPO_<ID>_ for repository id, as jvmup reads it, for
// messages that tell how to give credentials. An ID that is a URL gives a
// name without the sessions in its path (redact.WithoutPathCredentials):
// messages show the name (#293).
func EnvPrefix(id string) string {
	id = redact.WithoutPathCredentials(id)
	return "JVMUP_REPO_" + strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, strings.ToUpper(id)) + "_"
}

// HostID is the repository ID for a URL the build gives no usable name: its
// host, with the port when it is not the scheme's default
// (repo.example.com, repo.example.com:8443). It never holds credentials.
func HostID(u *url.URL) string {
	host, port := u.Hostname(), u.Port()
	if port == "" || u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80" {
		return host
	}
	return net.JoinHostPort(host, port)
}

// ValidHeader reports whether net/http can send the header that a build
// gives a repository: a token name and a value without control characters
// other than tab.
func ValidHeader(name, value string) bool {
	if name == "" {
		return false
	}
	for _, c := range []byte(name) {
		if c <= ' ' || c >= 0x7f || strings.IndexByte(`"(),/:;<=>?@[\]{}`, c) >= 0 {
			return false
		}
	}
	for _, c := range []byte(value) {
		if c < ' ' && c != '\t' || c == 0x7f {
			return false
		}
	}
	return true
}
