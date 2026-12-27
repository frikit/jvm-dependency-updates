package metadata

import (
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// readsServers reports whether the build tool itself sends the login of a
// settings.xml <server> to the repository with its ID: Maven, the Clojure
// CLI, JBang and Kotlin scripts, and the Maven Resolver Ant Tasks. For the
// others, and for a model of a tool jvmup does not know, only jvmup matches
// a server to a repository, whose URL the build names: such a login is held
// back more (unreadServer, unreadRefusal) (#291).
func readsServers(tool string) bool {
	switch tool {
	case "maven", "clojure", "scripts", "ant":
		return true
	}
	return false
}

// bindServers scopes the servers' logins to the origins that the settings
// declare for their IDs, as Maven 3.10 does (mavenSession), for a tool that
// does not read them. Only the settings themselves choose another scope,
// never a file of the project.
func (s *settings) bindServers() {
	s.credentialScope = scopeOrigin
	switch scope := s.profileProperties(nil, "")["maven.repository.credentialScope"]; scope {
	case scopeStrict, scopeID:
		s.credentialScope = scope
	}
	s.repositoryOrigins = true
	s.origins = s.declaredOrigins()
}

// unreadServer is the login of server v for the repository at u, for a tool
// that does not read settings.xml: it waits, headers included, for the
// repository to ask.
func (s *settings) unreadServer(v server, u *url.URL) server {
	v.unread, v.afterBasic = true, true
	v.source = serverName(v)
	v.originWarning = s.unreadWarning(v, u)
	return v
}

// ownLogin reports whether the tool itself has a login for u, which a server
// it does not read never replaces: c, when it is from ~/.netrc or sbt's
// files, the one in the repository's URL, or an entry of its coursier.
func (s *settings) ownLogin(c server, sc credScope, u *url.URL, scheme string) bool {
	return c.sends() && (s.tool == "sbt" || c.source == "~/.netrc") || sc.urlLogin || s.coursierHasEntry(sc, u, scheme)
}

// unreadTool names the tool of a build that does not read settings.xml.
func (s *settings) unreadTool() string {
	if s.tool == "" {
		return "a build tool"
	}
	return toolName(s.tool)
}

// variablesFor names the variables that give repository id a login.
func variablesFor(id string) string {
	return envPrefix(id) + "USERNAME and " + envPrefix(id) + "PASSWORD"
}

// unreadRefusal says why the login of server v never goes to u for a tool
// that does not read settings.xml: over plain HTTP, but to this machine, and
// to an origin other than those the settings declare for its ID; "" when it
// may go.
func (s *settings) unreadRefusal(v server, u *url.URL) string {
	target, declared := requestOrigin(u), s.origins[v.ID]
	why := ""
	switch {
	case !strings.EqualFold(u.Scheme, "https") && !loopback(u.Hostname()):
		why = "over plain HTTP"
	case s.credentialScope == scopeID:
	case len(declared) > 0 && !slices.Contains(declared, target):
		why = "as the origins declared for this ID are " + strings.Join(declared, ", ")
	case len(declared) == 0 && s.credentialScope == scopeStrict:
		why = "with maven.repository.credentialScope=strict, as no origin is declared for this ID"
	}
	if why == "" {
		return ""
	}
	return serverName(v) + ": " + s.unreadTool() + " does not read settings.xml, and jvmup does not send its login to " + target + " " + why +
		"; set " + variablesFor(v.ID) + " to send one"
}

// unreadWarning is originWarning for a tool that does not read settings.xml.
func (s *settings) unreadWarning(v server, u *url.URL) string {
	if s.credentialScope != scopeOrigin || len(s.origins[v.ID]) > 0 {
		return ""
	}
	target := requestOrigin(u)
	return serverName(v) + ": " + s.unreadTool() + " does not read settings.xml; jvmup sent its login to " + target +
		", which asked for one, only because the build gives that repository the same ID, and the settings declare no repository, mirror or <repositoryOrigins> for it; add " +
		target + " to the server's <repositoryOrigins> to bind the login there, or set " + variablesFor(v.ID) + " instead"
}

// loopback reports whether host is this machine.
func loopback(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

// asksForUnread reports whether resp asks for login cred of a server the
// tool does not read: a 401 that asks for Basic authentication, any 401 for
// one with headers only.
func (w wire) asksForUnread(resp *http.Response, cred server) bool {
	return resp.StatusCode == http.StatusUnauthorized &&
		(cred.Username == "" || w.asksForBasic(resp.Header.Values("WWW-Authenticate"), resp.ProtoMajor == 2))
}

// unreadNote says why held, a server's login that waits (unread) or does
// not go at all (refusal), was not sent to repo.
func (s *settings) unreadNote(repo model.Repository, held server) string {
	if held.refusal != "" {
		return held.refusal
	}
	return "credentials from " + held.source + " not sent: " + s.unreadTool() +
		" does not read settings.xml, and jvmup sends them only after a 401 that asks for Basic authentication; set " +
		variablesFor(repo.ID) + " to send a login with the first request"
}

// unreadAnswered records the status of an answer to a lookup in repo that
// went without held (unreadNote), as heldAnswered does: a 404 is a warning
// for the run, unless the repository answered such a request with a file.
// A login for Maven Central is not one for reading it.
func (c *Client) unreadAnswered(repo model.Repository, held server, status int) {
	key := repoKey(repo)
	switch {
	case status == http.StatusOK:
		c.heldReads.Store(key, true)
	case status == http.StatusNotFound && repo.ID != model.MavenCentral.ID:
		c.held404.LoadOrStore(key, "repository "+repo.ID+" answered HTTP 404 to requests without a login, and answered no such request with a file: what it has only for a login is not found; "+c.settings.unreadNote(repo, held))
	}
}
