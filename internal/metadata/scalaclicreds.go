package metadata

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

// scalaCliSource names the entries of scala-cli's configuration in
// messages.
const scalaCliSource = "scala-cli's repositories.credentials"

// scalaCliEntry is an entry of repositories.credentials in scala-cli's
// configuration (RepositoryCredentialsAsJson in scala-cli's config module
// 1.1.3, which coursier 2.1.24 reads).
type scalaCliEntry struct {
	Host           *string `json:"host"`
	User           *string `json:"user"`
	Password       *string `json:"password"`
	Realm          *string `json:"realm"`
	Optional       *bool   `json:"optional"`
	MatchHost      *bool   `json:"matchHost"`
	HTTPSOnly      *bool   `json:"httpsOnly"`
	PassOnRedirect *bool   `json:"passOnRedirect"`
}

// readScalaCliCredentials reads repositories.credentials of scala-cli's
// configuration file, which coursier from 2.1.0-RC1 reads before
// COURSIER_CREDENTIALS or its credentials files, whichever it reads
// (CacheDefaults.credentials, from the bytecode of coursier-cache 2.1.0-RC1
// to 2.1.27; observed with scala-cli 1.20.0 and Mill 1.4.1, whose entry
// went before a COURSIER_CREDENTIALS one for the same host) (#120). A user
// or password is value:<text>, env:<variable> (lookupEnv), file:<path>
// (the whole file, UTF-8; relative to dir) or command:<command>, which
// jvmup does not run: such an entry is skipped, with a note. Coursier
// stops the tool on a file it cannot read, one that is not valid, an
// entry without a host, a value of another form, an unset variable or a
// missing file; then jvmup sends none of the entries and returns a
// warning. dropped are the entries not used, whose secrets are masked all
// the same.
func readScalaCliCredentials(file, dir string, lookupEnv func(string) (string, bool)) (creds, dropped []coursierCredential, notes []string, warning string) {
	if file == "" {
		return nil, nil, nil, ""
	}
	data, err := readfile.Read(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil, ""
	}
	stop := func(why string) string {
		return "scala-cli configuration " + file + ": " + why + "; coursier stops on it, so jvmup sends none of its repositories.credentials"
	}
	if err != nil {
		return nil, nil, nil, stop("it cannot be read")
	}
	var doc struct {
		Repositories struct {
			Credentials json.RawMessage `json:"credentials"`
		} `json:"repositories"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, nil, nil, stop("it is not valid JSON")
	}
	if len(doc.Repositories.Credentials) == 0 || string(doc.Repositories.Credentials) == "null" {
		return nil, nil, nil, ""
	}
	var entries []scalaCliEntry
	if err := json.Unmarshal(doc.Repositories.Credentials, &entries); err != nil {
		return nil, nil, nil, stop("repositories.credentials is not a list of entries")
	}
	var problem string
	for i, e := range entries {
		name := fmt.Sprintf("%s entry %d", scalaCliSource, i+1)
		host := ""
		if e.Host != nil {
			host = *e.Host
		} else if problem == "" {
			problem = fmt.Sprintf("entry %d has no host", i+1)
		}
		user, userCmd, userErr := scalaCliValue(e.User, dir, lookupEnv)
		pass, passCmd, passErr := scalaCliValue(e.Password, dir, lookupEnv)
		if err := cmp.Or(userErr, passErr); err != nil && problem == "" {
			field := "user"
			if userErr == nil {
				field = "password"
			}
			problem = fmt.Sprintf("the %s of entry %d %v", field, i+1, err)
		}
		c := newCoursierCredential(host, user, pass, scalaCliSource)
		if e.Realm != nil {
			c.realm = *e.Realm
		}
		if e.Optional != nil {
			c.optional = *e.Optional
		}
		if e.MatchHost != nil {
			c.auto = *e.MatchHost
		}
		if e.HTTPSOnly != nil {
			c.httpsOnly, c.httpsOnlySet = *e.HTTPSOnly, true
		}
		if e.PassOnRedirect != nil {
			c.passOnRedirect = *e.PassOnRedirect
		}
		switch {
		case userCmd || passCmd:
			notes = append(notes, name+" not used: its user or password is a command:, which jvmup does not run")
			dropped = append(dropped, c)
		case e.User == nil || e.Password == nil:
			missing := "password"
			if e.User == nil {
				missing = "user"
			}
			notes = append(notes, name+" ignored: no "+missing)
			dropped = append(dropped, c)
		default:
			creds = append(creds, c)
		}
	}
	if problem != "" {
		return nil, append(dropped, creds...), nil, stop(problem)
	}
	return creds, dropped, notes, ""
}

// scalaCliValue is a user or password of scala-cli's configuration
// (scalaCliSecret): "" for none; command is true for a command:, which is
// not run.
func scalaCliValue(v *string, dir string, lookupEnv func(string) (string, bool)) (value string, command bool, err error) {
	if v == nil {
		return "", false, nil
	}
	if strings.HasPrefix(*v, "command:") {
		return "", true, nil
	}
	value, err = scalaCliSecret(*v, dir, lookupEnv)
	return value, false, err
}
