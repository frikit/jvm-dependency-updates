package extract

import (
	"net"
	"net/url"
)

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
