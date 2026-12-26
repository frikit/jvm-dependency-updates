package scripts

import (
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/model"
	"github.com/frikit/jvm-dependency-updates/internal/redact"
)

// kotlinLogin is the login in the options of a Kotlin script's
// @file:Repository; the zero value when they have none.
type kotlinLogin struct {
	user, pass string
	// why says why the options give no login that can be sent, never with a
	// value.
	why string
	// noServer is set for a repository without a login whose settings.xml
	// server Kotlin does not find. The script runs, so only a 401 says so.
	noServer bool
}

// noKotlinLogin comes before a kotlinLogin's why.
const noKotlinLogin = "no credentials sent from the options of its @file:Repository: "

// kotlinLogins gives the repositories of all Kotlin scripts of a run the
// logins of their options (#241).
type kotlinLogins struct {
	seen        []kotlinLogin
	credentials []model.Credential
}

// give adds login to the credentials, for repository r alone: a repository
// with other options, in this script or another, has another scope. Without
// a login that can be sent, a settings.xml server is not asked for either,
// as in Kotlin, whose resolver looks for one only without options that have
// a login, and the URL's login does not go (observed with 2.5.0).
func (k *kotlinLogins) give(r *model.Repository, login kotlinLogin) {
	if k == nil || login == (kotlinLogin{}) {
		return
	}
	i := slices.Index(k.seen, login)
	if i < 0 {
		i = len(k.seen)
		k.seen = append(k.seen, login)
	}
	r.Scope = "options " + strconv.Itoa(i+1)
	c := model.Credential{RepositoryID: r.ID, RepositoryScope: r.Scope, Username: login.user, Password: login.pass, Source: "the options of its @file:Repository"}
	if u, err := url.Parse(r.URL); err == nil {
		c.Host = strings.ToLower(u.Host)
	}
	switch {
	case login.noServer:
		c.Unsent, c.Source = true, "no credentials sent: Kotlin finds no settings.xml server for a URL with a blank before or after it"
	case login.why != "":
		c.Unsent, c.Source = true, noKotlinLogin+login.why
	}
	if !slices.ContainsFunc(k.credentials, c.Equal) {
		k.credentials = append(k.credentials, c)
	}
}

// envName is a variable name that cannot be mistaken for a word written with a
// leading $.
var envName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// kotlinRepositoryID is the maven_repository_id in the options of
// @file:Repository, "" without one: the ID that Kotlin looks up in
// settings.xml, as written, also when it starts with $ (observed with 2.5.0)
// (#245). A line break or tab in it becomes a blank, as jvmup prints the ID.
func kotlinRepositoryID(a annotation) string {
	raw, _ := a.raw("options")
	list, ok := kotlinStrings(raw)
	if !ok {
		return ""
	}
	options, _ := kotlinOptions(list)
	return strings.NewReplacer("\n", " ", "\t", " ").Replace(options["maven_repository_id"])
}

// kotlinLoginOf reads the login in the options of @file:Repository as
// MavenDependenciesResolver does (observed with Kotlin 2.5.0): a value that
// starts with $ names an environment variable, which must be set and not
// empty; a username without a password goes with the password null, and a
// password or a key without a username is not sent, nor anything else.
func kotlinLoginOf(a annotation) kotlinLogin {
	raw, ok := a.raw("options")
	if !ok {
		return kotlinLogin{}
	}
	list, ok := kotlinStrings(raw)
	if !ok {
		return kotlinLogin{why: "they are not plain strings"}
	}
	options, why := kotlinOptions(list)
	if why != "" {
		return kotlinLogin{why: why}
	}
	for _, name := range []string{"username", "password", "key_file", "key_passphrase"} {
		variable, ok := strings.CutPrefix(options[name], "$")
		if !ok {
			continue
		}
		value := os.Getenv(variable)
		if value == "" {
			// Kotlin refuses it; the text may be the password itself (#245).
			if name == "password" || name == "key_passphrase" || !envName.MatchString(variable) {
				return kotlinLogin{why: "the environment variable for the " + name + " is not set"}
			}
			return kotlinLogin{why: "environment variable " + variable + " for the " + name + " is not set"}
		}
		options[name] = value
	}
	user, hasUser := options["username"]
	pass, hasPass := options["password"]
	_, hasKey := options["key_file"]
	// Masked from here on.
	redact.Credentials(user, pass)
	switch {
	case !hasUser && (hasPass || hasKey):
		return kotlinLogin{why: "they have no username"}
	case hasUser && !hasPass:
		pass = "null"
	}
	return kotlinLogin{user: user, pass: pass}
}

var kotlinArray = regexp.MustCompile(`^\s*(?:\[|(?:kotlin\s*\.\s*)?arrayOf\s*(?:<\s*String\s*>\s*)?\()`)

// kotlinStrings evaluates src, a list of string literals ([...] or
// arrayOf(...)), which + may join. ok is false for anything else.
func kotlinStrings(src string) (list []string, ok bool) {
	open := kotlinArray.FindString(src)
	if open == "" {
		return nil, false
	}
	end := byte(']')
	if strings.HasSuffix(open, "(") {
		end = ')'
	}
	s := newScanner(src, true)
	s.kotlin = true
	var item string
	closed, have, join := false, false, false // have: item holds a string; join: + waits for one
	for i := len(open); i < len(src); {
		j, lit := s.skip(i)
		if lit != nil {
			if closed || lit.template || have && !join || src[i] == '\'' {
				return nil, false
			}
			item, have, join = item+lit.value, true, false
		}
		if j != i {
			i = j
			continue
		}
		switch c := src[i]; {
		case strings.IndexByte(" \t\r\n", c) >= 0:
		case c == '$' && !closed && strings.HasPrefix(strings.TrimLeft(src[i:], "$"), `"`): // $$"..."
		case c == '+' && have && !join && !closed:
			join = true
		case (c == ',' || c == end) && !join && !closed && (have || c == end):
			if have {
				list = append(list, item)
			}
			item, have, closed = "", false, c == end
		default:
			return nil, false
		}
		i++
	}
	return list, closed
}

// The tokens of an option, as SimpleExternalDependenciesResolverOptionsParser
// reads them (Kotlin 2.5.0).
var (
	optionName     = regexp.MustCompile(`^[ \t\v\f]*([a-zA-Z][a-zA-Z0-9_-]*)[ \t\v\f]?`)
	optionEquals   = regexp.MustCompile(`^[ \t\v\f]*=`)
	optionValue    = regexp.MustCompile(`^[ \t\v\f]*((?:[a-zA-Z0-9_,/$.:-]|\\[\\ nt])+)[ \t\v\f]?`)
	optionUnescape = strings.NewReplacer(`\\`, `\`, `\ `, " ", `\n`, "\n", `\t`, "\t")
)

// kotlinOptions parses options, each of which may hold several, name=value
// or a name alone (true), with white space between them. why says why Kotlin
// refuses them, never with their text.
func kotlinOptions(list []string) (options map[string]string, why string) {
	const malformed = "Kotlin cannot parse them (a value has letters, digits and -_,/$.: only; an environment variable, $NAME, may hold any other)"
	options = map[string]string{}
	for _, rest := range list {
		take := func(token *regexp.Regexp) (string, bool) {
			m := token.FindStringSubmatch(rest)
			if m == nil {
				return "", false
			}
			rest = rest[len(m[0]):]
			return m[len(m)-1], true
		}
		for strings.TrimSpace(rest) != "" {
			name, ok := take(optionName)
			if !ok {
				return nil, malformed
			}
			value := "true"
			if _, ok := take(optionEquals); ok {
				if value, ok = take(optionValue); !ok {
					return nil, malformed
				}
				value = optionUnescape.Replace(value)
			}
			if old, ok := options[name]; ok && old != value {
				return nil, "they give one option two values"
			}
			options[name] = value
		}
	}
	return options, ""
}
