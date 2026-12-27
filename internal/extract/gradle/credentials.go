package gradle

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

// repoCredential is one entry of the credentials files the init script
// writes next to the exports (credentials.json for the main build,
// credentials-<hash>.json for a nested build): the username and password
// Gradle resolved for one of the build's Maven repositories, or the HTTP
// header it sends to one with an HttpHeaderAuthentication. Unsent marks HTTP
// header credentials it holds but does not send (model.Credential's Unsent);
// Fails names why every request of Gradle to the repository fails, or goes
// in a form jvmup cannot send (failReasons, resolutionFails). Schemes are
// those of the repository's authentication { } (basic, digest, header), for
// a username and password and for a failure of its authentication { }.
// Library marks a failure of a repository the projects resolve their
// dependencies through, which counts per project (scopeFailingRepositories).
type repoCredential struct {
	ID          string   `json:"id"`
	URL         string   `json:"url"`
	Username    string   `json:"username"`
	Password    string   `json:"password"`
	HeaderName  string   `json:"headerName"`
	HeaderValue string   `json:"headerValue"`
	Unsent      bool     `json:"unsent"`
	Fails       string   `json:"fails"`
	Schemes     []string `json:"schemes"`
	Library     bool     `json:"library"`
}

// failReasons are the reasons the init script gives for a repository
// Gradle fails every request to before it sends anything (observed with
// Gradle 8.5 and 9.9.4 through a logging server: no request reached it),
// as model.Credential's Fails says them.
var failReasons = map[string]string{
	// Apache HttpClient takes the URL's user information as the
	// credentials of its host, which the HttpHeaderAuthentication refuses:
	// "Only HttpClientHttpHeaderCredentials supported for AuthScheme
	// HttpHeaderAuthScheme, got UsernamePasswordCredentials".
	"userinfoWithHeader": "Gradle fails every request to this repository: its URL has user information and its authentication { } an HttpHeaderAuthentication; remove one of them",
	// HttpHeaderCredentials without a name, with or without an
	// HttpHeaderAuthentication: "Name may not be null".
	"headerWithoutName": "Gradle fails every request to this repository: its HttpHeaderCredentials have no name",
	// HttpHeaderCredentials with an empty name and an
	// HttpHeaderAuthentication: Gradle sends the header line ": value"
	// (observed with Gradle 8.5 and 9.9.4), which net/http cannot send and
	// a server that follows RFC 9110 answers with 400 (net/http's does).
	"headerWithEmptyName": "Gradle sends the HttpHeaderCredentials of this repository, whose name is empty, as a header line HTTP does not allow, which jvmup cannot send and a repository answers with 400 Bad Request; give the header a name",
}

// resolutionFails are the reasons the init script gives for a repository
// whose authentication { } Gradle refuses when it first resolves through
// it: Gradle then fails the resolution of every configuration that uses
// the repository, before any request, also to the repositories listed
// before it (observed with Gradle 8.5 and 9.9.4 through a logging server).
// The userinfo forms are for a repository with an HttpHeaderAuthentication
// and user information in its URL, which fails too once the credentials
// are right (failReasons' userinfoWithHeader).
var resolutionFails = map[string]string{
	// "You cannot configure authentication schemes for this repository
	// type if no credentials are provided."
	"authenticationWithoutCredentials":          "its authentication { } needs credentials and it has none; give it the credentials its authentication { } takes, or remove the authentication { }",
	"authenticationWithoutCredentials/userinfo": "its authentication { } has an HttpHeaderAuthentication and it has no credentials; give it HttpHeaderCredentials and remove the user information from its URL, or remove the HttpHeaderAuthentication",
	// "Credentials type of '…' is not supported by authentication scheme '…'"
	"credentialsNotSupported":          "its credentials are not of the kind its authentication { } takes: HttpHeaderCredentials for an HttpHeaderAuthentication, a username and password for a BasicAuthentication or DigestAuthentication",
	"credentialsNotSupported/userinfo": "its credentials are not of the kind its HttpHeaderAuthentication takes; give it HttpHeaderCredentials and remove the user information from its URL, or remove the HttpHeaderAuthentication",
	// "You cannot configure multiple authentication schemes of the same
	// type."
	"authenticationTwice": "its authentication { } has two schemes of the same kind",
}

// failReason is the reason of entry e that Gradle fails every request to
// its repository, or sends what jvmup cannot send, "" if none; known is
// false for a reason this jvmup does not know. resolution says that Gradle
// fails every resolution through the repository (resolutionFails).
func failReason(e repoCredential) (reason string, resolution, known bool) {
	if e.Fails == "" {
		return "", false, true
	}
	if r, ok := failReasons[e.Fails]; ok {
		return r, false, true
	}
	if r, ok := resolutionReason(e.Fails, e.Schemes, urlHasUserinfo(e.URL)); ok {
		return "Gradle fails every resolution that uses this repository: " + r, true, true
	}
	return "", false, false
}

// resolutionReason is the reason (resolutionFails) of code for a
// repository with these authentication schemes, whose URL has user
// information or not; ok is false for a code this jvmup does not know.
func resolutionReason(code string, schemes []string, userinfo bool) (reason string, ok bool) {
	if slices.Contains(schemes, "header") && userinfo {
		if r, ok := resolutionFails[code+"/userinfo"]; ok {
			return r, true
		}
	}
	r, ok := resolutionFails[code]
	return r, ok
}

// urlHasUserinfo reports whether raw has user information.
func urlHasUserinfo(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.User != nil
}

// readCredentials reads every credentials file in dir. A file that cannot
// be read or decoded is skipped; ok is false when that happened.
func readCredentials(dir string) (entries []repoCredential, ok bool) {
	return readEntries(dir, "credentials*.json")
}

// readSecrets reads the files the init script writes, in the same form,
// for a build that failed before it was exported (secrets.json,
// secrets-<hash>.json): their credentials are only masked in Gradle's
// output, never matched to the model's repositories. ok is as for
// readFiles.
func readSecrets(dir string) (entries []repoCredential, ok bool) {
	return readEntries(dir, "secrets*.json")
}

// maskedValue is one entry of the files the init script writes for the
// other credentials Gradle sends to the repositories (masked.json,
// masked-<hash>.json): the value of an HTTP header, an AWS secret key or
// session token, or the password credentials of an Ivy repository. They are
// only masked in Gradle's output, never put in the model.
type maskedValue struct {
	Header   string `json:"header"`
	Secret   string `json:"secret"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// readMasked reads the masked files in dir; a file that cannot be read or
// decoded is skipped, and ok is then false, as it is when dir could not be
// listed.
func readMasked(dir string) (entries []maskedValue, ok bool) {
	return readFiles[maskedValue](dir, "masked*.json")
}

// readEntries reads the files in dir that match pattern.
func readEntries(dir, pattern string) (entries []repoCredential, ok bool) {
	return readFiles[repoCredential](dir, pattern)
}

// readFiles reads the files in dir that match pattern, each a JSON list of
// T. ok is false when one could not be read or decoded, or dir could not
// be listed (entries are then those of the files found).
func readFiles[T any](dir, pattern string) (entries []T, ok bool) {
	files, err := matchingFiles(dir, pattern)
	ok = err == nil
	for _, file := range files {
		data, err := readfile.Read(file)
		if err != nil {
			ok = false
			continue
		}
		var list []T
		// The error is not shown: it could quote a secret.
		if json.Unmarshal(data, &list) != nil {
			ok = false
			continue
		}
		entries = append(entries, list...)
	}
	return entries, ok
}

// userPass is what Gradle sends to a repository: a username and password,
// or an HTTP header; or that it sends nothing it holds (unsent). A username
// and password wait for a 401 that asks for Basic authentication
// (afterBasic), or go only as Digest authentication (digestOnly).
type userPass struct {
	username, password, headerName, headerValue string
	unsent, digestOnly, afterBasic              bool
	fails                                       string
}

// passwordTiming sets when Gradle sends c's username and password, from
// the schemes of the repository's authentication { } (observed with Gradle
// 8.5 and 9.9.4 through a logging server): with the first request when
// they hold basic (Gradle's preemptive authentication), after a 401 that
// asks for Basic authentication when there are none (Apache HttpClient
// answers the challenge; Digest too, which jvmup cannot send), and with
// digest and no basic only as Digest authentication, which jvmup cannot
// send: nothing goes then.
func (c *userPass) passwordTiming(schemes []string) {
	switch {
	case c.username == "" || slices.Contains(schemes, "basic"):
	case len(schemes) == 0:
		c.afterBasic = true
	case slices.Contains(schemes, "digest"):
		// Kept for JVMUP_REPO_<ID>_USERNAME or …PASSWORD alone to
		// complete; the lookups do not send them (metadata's fromBuild).
		c.unsent, c.digestOnly = true, true
	}
}

// credential is c as a credential of the model, for jvmup to send as Gradle
// does: the header with every request to the repository's host and port,
// as the username and password are.
func (c userPass) credential(source string) model.Credential {
	cred := model.Credential{Username: c.username, Password: c.password, Source: source, Unsent: c.unsent,
		DigestOnly: c.digestOnly, AfterBasic: c.afterBasic, Fails: c.fails}
	if c.headerName != "" && c.fails == "" {
		cred.Headers = map[string]string{c.headerName: c.headerValue}
	}
	return cred
}

// buildCredentials matches the credentials Gradle resolved to the
// repositories of the merged model p. Gradle names repositories per
// repository handler, and unnamed ones are all "maven", so two repositories
// of the build tree can share a name. A credential is keyed by repository
// ID only when every repository with that ID gets the same one; otherwise
// by the ID and URL of each repository that gets one, never by host alone:
// another repository on that host may be on another port, and Gradle sends
// a repository's credentials to that repository alone. Credentials that two
// declarations of one ID and URL disagree on are not used, with a warning.
func buildCredentials(p *model.Project, entries []repoCredential) ([]model.Credential, []string) {
	// The model's repositories: the URLs of each ID.
	var ids []string
	urlsOf := map[string][]string{}
	add := func(r model.Repository) {
		u := normURL(r.URL)
		if _, ok := urlsOf[r.ID]; !ok {
			ids = append(ids, r.ID)
		}
		if !slices.Contains(urlsOf[r.ID], u) {
			urlsOf[r.ID] = append(urlsOf[r.ID], u)
		}
	}
	for _, m := range p.Modules {
		for _, r := range m.Repositories {
			add(r)
		}
		for _, r := range m.PluginRepositories {
			add(r)
		}
	}
	// An entry is keyed by its repository's name and URL when the model has
	// that repository; otherwise by its URL alone, for the model's
	// repositories of that URL that have no entry of their own: where the
	// buildscript repositories have the plugin repositories' URLs, the
	// model has the plugin repositories alone, under their names.
	type key struct{ id, url string }
	byKey := map[key]userPass{}
	conflict := map[key]bool{}
	for _, e := range entries {
		fails, resolution, known := failReason(e)
		if !known || resolution || fails != "" && e.Library {
			// A reason this jvmup does not know: the entry says nothing
			// else. A refused authentication { } leaves the dependencies of
			// the projects that resolve through the repository unchecked
			// (markUnresolvable) and nothing else: another project may
			// declare a repository of the same name and URL without it, and
			// resolve through that one with its own credentials. So does a
			// library repository Gradle fails every request to: it fails
			// the lookups of the projects whose own list holds it
			// (scopeFailingRepositories, scopedFailures).
			continue
		}
		if e.Username == "" && e.HeaderName == "" && !e.Unsent && fails == "" || e.URL == "" {
			continue
		}
		k := key{e.ID, normURL(e.URL)}
		if !slices.Contains(urlsOf[e.ID], k.url) {
			k.id = ""
		}
		c := userPass{username: e.Username, password: e.Password, headerName: e.HeaderName, headerValue: e.HeaderValue,
			unsent: e.Unsent, fails: fails}
		if fails == "" {
			c.passwordTiming(e.Schemes)
		} else {
			c.username, c.password, c.headerName, c.headerValue = "", "", "", ""
		}
		if old, ok := byKey[k]; ok && old != c {
			conflict[k] = true
		}
		byKey[k] = c
	}
	// keyFor is the key of the entry for repository id at u, if it has one.
	keyFor := func(id, u string) (key, bool) {
		k := key{id, normURL(u)}
		if _, ok := byKey[k]; ok {
			return k, true
		}
		k.id = ""
		_, ok := byKey[k]
		return k, ok
	}
	credentialFor := func(id, u string) (userPass, bool) {
		k, ok := keyFor(id, u)
		return byKey[k], ok && !conflict[k]
	}
	// same returns the credential every URL of id gets, if they all get one.
	same := func(id string, urls []string) (userPass, bool) {
		var first userPass
		for i, u := range urls {
			c, ok := credentialFor(id, u)
			if !ok || i > 0 && c != first {
				return userPass{}, false
			}
			first = c
		}
		return first, len(urls) > 0
	}
	var creds []model.Credential
	var warnings []string
	for _, id := range ids {
		if id == "" {
			continue
		}
		urls := urlsOf[id]
		if c, ok := same(id, urls); ok {
			cred := c.credential("Gradle's credentials for repository " + id)
			cred.RepositoryID = id
			if hosts := distinctHosts(urls); len(hosts) == 1 {
				cred.Host = hosts[0]
			}
			creds = append(creds, cred)
			continue
		}
		for _, u := range urls {
			if k, ok := keyFor(id, u); ok && conflict[k] {
				warnings = append(warnings, fmt.Sprintf("Gradle's credentials for repository %s are not used: declarations of it at the same URL get different credentials; give the repository a name of its own", id))
				continue
			}
			if c, ok := credentialFor(id, u); ok {
				// To this repository alone (extract.MoveUserinfo takes the
				// user information out of RepositoryURL with the model's).
				cred := c.credential("Gradle's credentials for repository " + id)
				cred.RepositoryID, cred.RepositoryURL, cred.Host = id, u, host(u)
				creds = append(creds, cred)
			}
		}
	}
	return append(creds, scopedFailures(p)...), slices.Compact(warnings)
}

// failScope is the prefix of the model.Repository Scope of a library
// repository Gradle fails every request to, for the projects whose own list
// holds it, followed by the reason's code (failReasons).
const failScope = "gradle-fails:"

// scopeFailingRepositories gives the repositories of the modules of one
// build's export p that Gradle fails every request to, as the init script
// reports them with each project (extras, by module), a scope of their own:
// their lookups fail for those projects (scopedFailures), while another
// project's repository of the same name and URL, declared without the
// failure, is looked up with its own credentials. Gradle 8.5 resolves that
// one whatever the order; Gradle 9.9.4 when it resolves it alone or before
// the failing one, and fails it with no request after, as it disables the
// repository for the rest of the build (observed through a logging server).
// Nested builds are scoped per export, before they are merged.
func scopeFailingRepositories(p *model.Project, extras *exportExtras) {
	for mi := range p.Modules {
		if mi >= len(extras.Modules) {
			break
		}
		for _, f := range extras.Modules[mi].FailingRepositories {
			if _, known := failReasons[f.Fails]; !known {
				continue
			}
			for ri := range p.Modules[mi].Repositories {
				r := &p.Modules[mi].Repositories[ri]
				if r.ID == f.Repository && normURL(r.URL) == normURL(f.URL) && r.Scope == "" {
					r.Scope = failScope + f.Fails
				}
			}
		}
	}
}

// scopedFailures are the credentials that make the lookups of the
// repositories scopeFailingRepositories scoped fail with the reason, one
// per repository name, scope and URL.
func scopedFailures(p *model.Project) []model.Credential {
	var creds []model.Credential
	for _, m := range p.Modules {
		for _, r := range m.Repositories {
			code, ok := strings.CutPrefix(r.Scope, failScope)
			if !ok {
				continue
			}
			u := normURL(r.URL)
			if slices.ContainsFunc(creds, func(c model.Credential) bool {
				return c.RepositoryID == r.ID && c.RepositoryScope == r.Scope && c.RepositoryURL == u
			}) {
				continue
			}
			creds = append(creds, model.Credential{RepositoryID: r.ID, RepositoryScope: r.Scope, RepositoryURL: u, Host: host(u),
				Fails: failReasons[code], Source: "Gradle's credentials for repository " + r.ID})
		}
	}
	return creds
}

func normURL(u string) string { return strings.TrimRight(u, "/") }

// host returns the host and port of a repository URL, or "".
func host(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "file" {
		return ""
	}
	return strings.ToLower(u.Host)
}

func distinctHosts(urls []string) []string {
	var hosts []string
	for _, u := range urls {
		if h := host(u); h != "" && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

// credentialProblem is one entry of the problems files the init script
// writes next to the exports (problems.json, problems-<hash>.json): a
// repository whose credentials it could not read on this Gradle version.
// It holds class names only, never a message or a value.
type credentialProblem struct {
	Repository string `json:"repository"`
	Provider   string `json:"provider"` // a credentials provider of a kind the script does not know
	Error      string `json:"error"`    // the class of the exception the script caught
}

// problemWarnings reads the problems files in dir and turns them into
// warnings for the Gradle version that wrote them.
func problemWarnings(dir, gradleVersion string) []string {
	files, err := matchingFiles(dir, "problems*.json")
	what := "Gradle"
	if gradleVersion != "" {
		what += " " + gradleVersion
	}
	var warnings []string
	if err != nil {
		warnings = append(warnings, "the problems "+what+" had reading repository credentials could not be read")
	}
	for _, file := range files {
		data, err := readfile.Read(file)
		var list []credentialProblem
		if err != nil || json.Unmarshal(data, &list) != nil {
			warnings = append(warnings, "the problems "+what+" had reading repository credentials could not be read")
			continue
		}
		for _, e := range list {
			repo := "the repositories"
			if e.Repository != "" {
				repo = "repository " + e.Repository
			}
			var w string
			switch {
			case e.Provider != "":
				w = fmt.Sprintf("%s keeps the credentials of %s in a way jvmup does not know (%s), so they were not read", what, repo, e.Provider)
			default:
				w = fmt.Sprintf("reading the credentials of %s failed on %s (%s)", repo, what, e.Error)
			}
			warnings = append(warnings, w+"; jvmup uses the credential files it reads itself")
		}
	}
	slices.Sort(warnings)
	return slices.Compact(warnings)
}

// addBuildCredentials reads the credentials files in dir and puts what
// Gradle resolved into p.Build. Nothing here fails the export.
func addBuildCredentials(p *model.Project, dir string) {
	entries, ok := readCredentials(dir)
	if !ok {
		p.Warnings = append(p.Warnings, "Gradle's repository credentials could not be read; jvmup uses the credential files it reads itself")
	}
	p.Warnings = append(p.Warnings, problemWarnings(dir, p.ToolVersion)...)
	creds, warnings := buildCredentials(p, entries)
	p.Warnings = append(p.Warnings, warnings...)
	if len(creds) > 0 {
		if p.Build == nil {
			p.Build = &model.BuildConfig{}
		}
		p.Build.Credentials = append(p.Build.Credentials, creds...)
	}
}

// refusedRepository is the first repository a project resolves its
// dependencies through whose authentication { } Gradle refuses, as the init
// script reports it with the project (refusedRepository in the script):
// its name, the reason (resolutionFails), the schemes of its
// authentication { }, and whether its URL has user information.
type refusedRepository struct {
	Repository string   `json:"repository"`
	Fails      string   `json:"fails"`
	Schemes    []string `json:"schemes"`
	Userinfo   bool     `json:"userinfo"`
}

// markUnresolvable marks unchecked the dependencies of the modules of one
// build's export p whose repositories hold one whose authentication { }
// Gradle refuses (extras, by module): Gradle fails each of their
// resolutions as a whole, so jvmup looks none of them up, in the other
// repositories either. Maven and Ivy repositories count alike (observed
// with Gradle 8.5 and 9.9.4). Those are the dependencies of the module's
// library repositories: plugins and the buildscript classpath, which have
// repositories of their own, resolve while Gradle configures the build, and
// a refused repository there fails the export. Each module counts only its
// own list: a repository of the same name and URL in another project's list
// without that authentication { } leaves that project alone (observed with
// Gradle 8.5 and 9.9.4).
func markUnresolvable(p *model.Project, extras *exportExtras) {
	for mi := range p.Modules {
		if mi >= len(extras.Modules) || extras.Modules[mi].RefusedRepository == nil {
			continue
		}
		r := extras.Modules[mi].RefusedRepository
		why, ok := resolutionReason(r.Fails, r.Schemes, r.Userinfo)
		if !ok {
			continue
		}
		reason := "Gradle cannot resolve the dependencies of this project through repository " + r.Repository + ": " + why
		m := &p.Modules[mi]
		for di := range m.Dependencies {
			d := &m.Dependencies[di]
			if (d.Kind == model.KindPlugin || d.Kind == model.KindBuildDep) && len(m.PluginRepositories) > 0 {
				continue
			}
			d.UncheckedReason = reason
		}
	}
}

// failingRepository is a repository of a project's own list that Gradle
// fails every request to, as the init script reports it with the project
// (failingRepositories in the script): its name, URL and the reason's code
// (failReasons).
type failingRepository struct {
	Repository string `json:"repository"`
	URL        string `json:"url"`
	Fails      string `json:"fails"`
}
