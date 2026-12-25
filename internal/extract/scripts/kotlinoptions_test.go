package scripts

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// The logins that Kotlin 2.5.0 sends for the options of @file:Repository,
// observed through a logging server (#241).
func TestKotlinOptions(t *testing.T) {
	for name, value := range map[string]string{"OWNUSER": "own", "OWNPASS": "ownpass", "EMPTY": "", "DOLLAR": "$OWNPASS", "ODD": "p@s=s \u00e9", "NOTSET": "", "notAvariable": ""} {
		t.Setenv(name, value)
	}
	os.Unsetenv("NOTSET")
	const malformed = "cannot parse them"
	for _, tc := range []struct{ options, user, pass, why string }{
		{`["username=own", "password=ownpass"]`, "own", "ownpass", ""},
		{`arrayOf("username=own", "password=ownpass")`, "own", "ownpass", ""},
		{"[\n  \"username=own\", // \"a\"\n  \"password=ownpass\",\n] /* b */", "own", "ownpass", ""},
		{`["""username=own""", """password=ownpass"""]`, "own", "ownpass", ""},
		{`["username=own", "password=own" + "pass"]`, "own", "ownpass", ""},
		{`["username=own password=ownpass"]`, "own", "ownpass", ""},
		{`[" username = own ", "password  =  ownpass"]`, "own", "ownpass", ""},
		{`["username\t=\town", "password=ownpass"]`, "own", "ownpass", ""},
		{`["foo=bar", "username=own", "username=own", "password=ownpass"]`, "own", "ownpass", ""},
		{`["username=own", "password=own\\ pass\\\\x"]`, "own", `own pass\x`, ""},
		{`["username=own", """password=own\ pass"""]`, "own", "own pass", ""},
		{`["username=own", "password=own pass"]`, "own", "own", ""},
		{`["username=own", "password=aZ0-_,/.:\$x"]`, "own", "aZ0-_,/.:$x", ""},
		{`["username=own", "password"]`, "own", "true", ""},
		{`["username=own", "password=ownpass", "key_file=/x"]`, "own", "ownpass", ""},
		{`["username=own"]`, "own", "null", ""},
		{"/* a = \"b\" */ [\"username=own\", /* , */ \"password=ownpass\"]", "own", "ownpass", ""},
		// Environment variables.
		{`["username=\$OWNUSER", "password=\$OWNPASS"]`, "own", "ownpass", ""},
		{`["username=own", "password=\$ODD"]`, "own", "p@s=s \u00e9", ""},
		{`["username=own", "password=\$DOLLAR"]`, "own", "$OWNPASS", ""},
		{`["username=own", "password=a\$OWNPASS"]`, "own", "a$OWNPASS", ""},
		{`["username=own", "password=\u0024OWNPASS"]`, "own", "ownpass", ""},
		{`["username=own", "password=${'$'}OWNPASS"]`, "own", "ownpass", ""},
		{`["username=own", """password=${'$'}OWNPASS"""]`, "own", "ownpass", ""},
		{`["username=own", $$"password=$OWNPASS"]`, "own", "ownpass", ""},
		{`["username=own", $$"""password=$OWNPASS"""]`, "own", "ownpass", ""},
		{`["username=own", "password=\$NOTSET"]`, "", "", "environment variable NOTSET for the password is not set"},
		{`["username=\$EMPTY", "password=ownpass"]`, "", "", "environment variable EMPTY for the username is not set"},
		{`["username=own", "password=ownpass", "key_file=\$NOTSET"]`, "", "", "environment variable NOTSET for the key_file is not set"},
		// It may be a password with a dollar sign.
		{`["username=own", "password=\$notAvariable"]`, "", "", "the environment variable for the password is not set"},
		// Kotlin fails, or sends nothing.
		{`["password=ownpass"]`, "", "", "no username"},
		{`["key_file=/x"]`, "", "", "no username"},
		{`["username=own", "username=other", "password=ownpass"]`, "", "", "two values"},
		{`["username=own,password=ownpass"]`, "", "", malformed},
		{`["username=own\npassword=ownpass"]`, "", "", malformed},
		{`["username=own", "password=own=pass"]`, "", "", malformed},
		{`["username=own", "password=p@ss"]`, "", "", malformed},
		{`["username=own", "password="]`, "", "", malformed},
		{`["username=own", "password=\${OWNPASS}"]`, "", "", malformed},
		// Script code.
		{`["username=own", "password=$OWNPASS"]`, "", "", "not plain strings"},
		{`["username=own", $$"password=$$OWNPASS"]`, "", "", "not plain strings"},
		{`["username=own", "password=" + secret]`, "", "", "not plain strings"},
		{`["username=own", secret("a")]`, "", "", "not plain strings"},
		{`login`, "", "", "not plain strings"},
		{`['username=own', 'password=ownpass']`, "", "", "not plain strings"},
		// No login.
		{`["Username=own", "PASSWORD=ownpass"]`, "", "", ""},
		{`["foo=bar"]`, "", "", ""},
		{`[]`, "", "", ""},
	} {
		t.Run(tc.options, func(t *testing.T) {
			s := newScanner(`@file:Repository("https://repo.example/m2/", options = `+tc.options+`)`, true)
			s.kotlin = true
			anns, err := s.annotations("Repository")
			if err != nil || len(anns) != 1 {
				t.Fatalf("%+v, %v", anns, err)
			}
			got := kotlinLoginOf(anns[0])
			if got.user != tc.user || got.pass != tc.pass || (got.why == "") != (tc.why == "") || !strings.Contains(got.why, tc.why) {
				t.Errorf("%+v", got)
			}
			if strings.Contains(got.why, "ownpass") || strings.Contains(got.why, "notAvariable") {
				t.Errorf("a value in %q", got.why)
			}
		})
	}
}

// A comment before or in an argument's name does not hide the options (#241).
func TestKotlinOptionsAfterComment(t *testing.T) {
	const own = `["username=own", "password=ownpass"]`
	for _, args := range []string{
		"\"https://repo.example/m2/\", // internal, = \"x\"\n  options = " + own,
		"\"https://repo.example/m2/\",\n  /* the login */\n  options = " + own + " // end\n",
		"\"https://repo.example/m2/\", options /* c */ = " + own,
		"/* first */ options = " + own + ", repositoriesCoordinates = [\"https://repo.example/m2/\" /* http://x */]",
	} {
		p := extractDir(t, map[string]string{"a.main.kts": "@file:Repository(" + args + ")\n@file:DependsOn(\"com.example:lib:1\")\n"})
		if p.Build == nil || len(p.Build.Credentials) != 1 || p.Build.Credentials[0].Username != "own" || p.Build.Credentials[0].Password != "ownpass" || len(p.Warnings) != 0 {
			t.Errorf("%s: %+v, warnings %q", args, p.Build, p.Warnings)
		}
		if rs := module(t, p, "a.main.kts").Repositories; len(rs) != 1 || rs[0].URL != "https://repo.example/m2/" {
			t.Errorf("%s: %+v", args, rs)
		}
	}
}

// Each login goes to its own declaration only: the same URL without options,
// or with others, is another lookup. The model for jvmup export holds
// neither logins nor two such repositories.
func TestKotlinOptionsScopes(t *testing.T) {
	const at, dep = `@file:Repository("https://repo.example/m2/"`, "\n@file:DependsOn(\"com.example:lib:1\")\n"
	const own = `, options = ["username=own", "password=ownpass"])`
	files := map[string]string{
		"a.main.kts": at + own + "\n" + at + `, options = ["username=other", "password=x"])` + "\n" + at + ")\n" + at + own + dep,
		"b.main.kts": at + ")" + dep,
		"c.main.kts": at + own + dep,
		"d.main.kts": at + `, options = ["password=x"])` + dep,
		"e.main.kts": `@file:Repository("https://repo.maven.apache.org/maven2/"` + own + dep,
	}
	p := extractDir(t, files)
	extract.MoveUserinfo(p)
	logins := map[string]string{}
	for _, c := range p.Build.Credentials {
		if c.RepositoryID != "repo.example" && c.RepositoryID != "repo.maven.apache.org" || c.Host != c.RepositoryID || c.Unsent != (c.Username == "") {
			t.Errorf("credential %+v, unsent %t", c, c.Unsent)
		}
		logins[c.RepositoryID+" "+c.RepositoryScope] = c.Username + ":" + c.Password
	}
	for name, want := range map[string][]string{
		"a.main.kts": {"own:ownpass", "other:x", ""}, "b.main.kts": {""}, "c.main.kts": {"own:ownpass"}, "d.main.kts": {":"}, "e.main.kts": {"own:ownpass"},
	} {
		var got []string
		for _, r := range module(t, p, name).Repositories {
			got = append(got, logins[r.ID+" "+r.Scope])
		}
		equal(t, name, got, want)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "d.main.kts:1: repository https://repo.example/m2/: no credentials sent from the options of its @file:Repository: they have no username") {
		t.Errorf("warnings %q", p.Warnings)
	}

	dir := t.TempDir()
	write(t, dir, files)
	p, err := Extractor{}.Extract(context.Background(), dir, extract.Options{SkipBuildConfig: true})
	if err != nil || p.Build != nil || p.Warnings != nil {
		t.Fatalf("export: %v, build %v, warnings %q", err, p.Build, p.Warnings)
	}
	if rs := module(t, p, "a.main.kts").Repositories; len(rs) != 1 || rs[0] != (model.Repository{ID: "repo.example", URL: "https://repo.example/m2/", Client: model.ClientKotlinScript}) {
		t.Errorf("export: %+v", rs)
	}
}
