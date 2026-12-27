package leiningen

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/edn"
	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/readfile"
)

// gpgTimeout bounds gpg: without a terminal it cannot ask for a passphrase,
// but an agent or pinentry may still wait.
var gpgTimeout = 10 * time.Second

// leinHome is Leiningen's home directory, as leiningen.core.user/
// leiningen-home finds it: LEIN_HOME, else ~/.lein if it exists, else
// $XDG_CONFIG_HOME/leiningen (~/.config/leiningen) if it exists, else ~/.lein.
func leinHome() string {
	if dir := os.Getenv("LEIN_HOME"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	dot := filepath.Join(home, ".lein")
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = filepath.Join(home, ".config")
	}
	xdg = filepath.Join(xdg, "leiningen")
	if isDir(dot) || !isDir(xdg) {
		return dot
	}
	return xdg
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// authEntry is one key of a credentials map: :repository-auth in the :auth
// profile, or ~/.lein/credentials.clj.gpg. Leiningen looks a repository's
// URL up as a string key first, then takes the first regex key that finds a
// match in it.
type authEntry struct {
	url      string         // a string key
	re       *regexp.Regexp // a regex key
	settings edn.Value      // {:username ... :password ...}
}

type authMap struct {
	file    string
	entries []authEntry
}

// match returns the settings for url, as leiningen.core.user's
// match-credentials does.
func (a *authMap) match(url string) (edn.Value, bool) {
	if a == nil {
		return edn.Value{}, false
	}
	for _, e := range a.entries {
		if e.re == nil && e.url == url {
			return e.settings, true
		}
	}
	for _, e := range a.entries {
		if e.re != nil && e.re.MatchString(url) {
			return e.settings, true
		}
	}
	return edn.Value{}, false
}

// readAuthMap reads a credentials map. Keys jvmup cannot use are skipped
// with a warning naming the key, which is a URL or pattern, never a value.
func readAuthMap(file string, v edn.Value, warn func(string)) *authMap {
	a := &authMap{file: file}
	if v.Kind != edn.Map {
		warn(fmt.Sprintf("%s: the credentials are not a literal map; not used", file))
		return a
	}
	for i := 0; i+1 < len(v.Items); i += 2 {
		k, settings := v.Items[i], v.Items[i+1]
		if settings.Kind != edn.Map {
			continue
		}
		switch k.Kind {
		case edn.String:
			a.entries = append(a.entries, authEntry{url: k.Str, settings: settings})
		case edn.Regex:
			re, err := regexp.Compile(k.Str)
			if err != nil {
				warn(fmt.Sprintf("%s: credentials pattern %s uses Java regex syntax Go cannot read; not used", file, k))
				continue
			}
			a.entries = append(a.entries, authEntry{re: re, settings: settings})
		}
	}
	return a
}

// profileAuth reads :repository-auth of the user's :auth profile: the :auth
// key of profiles.clj in Leiningen's home, or profiles.d/auth.clj. Leiningen
// skips user profiles when LEIN_NO_USER_PROFILES is set.
func profileAuth(home string, warn func(string)) *authMap {
	if _, off := os.LookupEnv("LEIN_NO_USER_PROFILES"); off || home == "" {
		return nil
	}
	read := func(file string) (edn.Value, bool) {
		data, err := readfile.Read(file)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				warn(fmt.Sprintf("%s cannot be read; its :auth profile is not used", file))
			}
			return edn.Value{}, false
		}
		v, err := edn.ReadOne(data)
		if err != nil {
			// The parser's message could quote a secret.
			warn(fmt.Sprintf("%s cannot be read; its :auth profile is not used", file))
			return edn.Value{}, false
		}
		return v, true
	}
	file := filepath.Join(home, "profiles.clj")
	if profiles, ok := read(file); ok {
		if auth, ok := profiles.Get("auth"); ok {
			if repoAuth, ok := auth.Get("repository-auth"); ok {
				return readAuthMap(file, repoAuth, warn)
			}
			return nil
		}
	}
	file = filepath.Join(home, "profiles.d", "auth.clj")
	if auth, ok := read(file); ok {
		if repoAuth, ok := auth.Get("repository-auth"); ok {
			return readAuthMap(file, repoAuth, warn)
		}
	}
	return nil
}

// gpgCredentials decrypts credentials.clj.gpg in Leiningen's home once, as
// leiningen.core.user/credentials does: with LEIN_GPG (default gpg)
// --quiet --batch --decrypt, and GNUPGHOME from the environment.
type gpgCredentials struct {
	ctx  context.Context
	file string
	done bool
	auth *authMap
	err  error // why the file could not be used; never quotes gpg's output
}

func (g *gpgCredentials) get(warn func(string)) (*authMap, error) {
	if g.done {
		return g.auth, g.err
	}
	g.done = true
	if _, err := os.Stat(g.file); err != nil {
		// Leiningen uses no credentials when the file is missing.
		g.err = fmt.Errorf("%s does not exist", g.file)
		return nil, g.err
	}
	out, err := decrypt(g.ctx, g.file)
	if err != nil {
		g.err = fmt.Errorf("%s could not be decrypted: %v", g.file, err)
		return nil, g.err
	}
	v, err := edn.ReadOne(out)
	if err != nil {
		g.err = fmt.Errorf("%s does not hold a readable map", g.file)
		return nil, g.err
	}
	g.auth = readAuthMap(g.file, v, warn)
	return g.auth, nil
}

// decrypt runs gpg; tests replace it.
var decrypt = func(ctx context.Context, file string) ([]byte, error) {
	program := os.Getenv("LEIN_GPG")
	if program == "" {
		program = "gpg"
	}
	ctx, cancel := context.WithTimeout(ctx, gpgTimeout)
	defer cancel()
	cmd := extract.Command(ctx, "", program, "--quiet", "--batch", "--decrypt", "--", file)
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "LANGUAGE=") }), "LANGUAGE=en")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return nil, fmt.Errorf("%s timed out after %s", program, gpgTimeout)
	case errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound):
		return nil, fmt.Errorf("%s was not found", program)
	case err != nil:
		return nil, fmt.Errorf("%s failed (%v)", program, err)
	}
	return stdout.Bytes(), nil
}
