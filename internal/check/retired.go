package check

import (
	"net/url"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// retiredHosts are repository hosts with addresses that no longer serve
// artifacts. Sonatype shut down OSSRH in June 2025: its Nexus addresses
// below /service/local/ (sbt's Opts.resolver.sonatypeReleases, for one)
// answer every request with HTTP 402, while /content/repositories/releases
// redirects to Maven Central and snapshots answer 404. Those addresses are
// not searched: a build that still declares one gets a warning, not an
// error on every lookup.
var retiredHosts = map[string]bool{"oss.sonatype.org": true, "s01.oss.sonatype.org": true}

// retired returns why the repository's address is retired, or "".
func retired(repo model.Repository) string {
	u, err := url.Parse(repo.URL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if !retiredHosts[host] || !strings.HasPrefix(u.EscapedPath(), "/service/local/") {
		return ""
	}
	return "Sonatype shut down OSSRH (" + host + ") in June 2025 and this address answers every request with HTTP 402; its releases are on Maven Central"
}

// liveRepositories leaves out retired repositories, recording each one once
// in seen (by repository name) with the reason.
func liveRepositories(repos []model.Repository, seen map[string]string) []model.Repository {
	var live []model.Repository
	for i, r := range repos {
		why := retired(r)
		if why == "" {
			if live != nil {
				live = append(live, r)
			}
			continue
		}
		if live == nil {
			live = append([]model.Repository{}, repos[:i]...)
		}
		seen[repoLabel(r)] = why
	}
	if live == nil {
		return repos
	}
	return live
}
