package netrc

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// sample has what the two parsers read differently: a # inside a line, a
// macdef, a machine named twice, entries after default.
const sample = `# comment
machine Repo.Example.com login alice password s3cret
machine other.example.com
  login bob
  password p#ss
macdef init
  machine evil.example.com login x password y

machine Repo.Example.com login alice2 password again
machine nologin.example.com password lonely
default login anon password anon
machine last.example.com login carol password pw account acct`

func TestParseStarlark(t *testing.T) {
	got, err := ParseStarlark(sample)
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{
		{Machine: "Repo.Example.com", Login: "alice2", Password: "again", HasLogin: true, HasPassword: true},
		{Machine: "other.example.com", Login: "bob", Password: "p#ss", HasLogin: true, HasPassword: true},
		{Machine: "nologin.example.com", Password: "lonely", HasPassword: true},
		{Machine: "", Login: "anon", Password: "anon", HasLogin: true, HasPassword: true},
		{Machine: "last.example.com", Login: "carol", Password: "pw", Account: "acct", HasLogin: true, HasPassword: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	for text, want := range map[string]string{
		// A # after the start of a line is a token, which stops the rule
		// (Bazel: Unexpected token '#' while reading a .netrc file).
		"machine a.example.com login u password p # comment": "an unexpected token on line 1",
		"machine a.example.com\nport 443":                    "an unexpected token on line 2",
		// The rest of a quoted password is a token: never in the error.
		"machine a.example.com login u password \"pass secret-half\"": "an unexpected token on line 1",
	} {
		if _, err := ParseStarlark(text); err == nil || err.Error() != want {
			t.Errorf("%q: error %v, want %q", text, err, want)
		}
	}
	// A value before any machine is dropped; a command at the end of the
	// file is not an error.
	if got, err := ParseStarlark("login early\nmachine a.example.com login u password p\nmachine"); err != nil || len(got) != 1 || got[0].Login != "u" {
		t.Errorf("got %+v, %v", got, err)
	}
	// Tabs and \r\n separate tokens too.
	if got, err := ParseStarlark("machine\ta.example.com\r\nlogin u\tpassword p\r\n"); err != nil || len(got) != 1 || got[0].Password != "p" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestParseJava(t *testing.T) {
	machines, def, err := ParseJava(sample)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Entry{
		"Repo.Example.com":    {Machine: "Repo.Example.com", Login: "alice2", Password: "again", HasLogin: true, HasPassword: true},
		"other.example.com":   {Machine: "other.example.com", Login: "bob", Password: "p#ss", HasLogin: true, HasPassword: true},
		"nologin.example.com": {Machine: "nologin.example.com", Password: "lonely", HasPassword: true},
	}
	if !reflect.DeepEqual(machines, want) {
		t.Errorf("got  %+v\nwant %+v", machines, want)
	}
	// Parsing ends at default: last.example.com is not read.
	if def == nil || def.Login != "anon" {
		t.Errorf("default %+v", def)
	}
	for _, text := range []string{
		"machine a.example.com login u password p # comment",
		"machine a.example.com port 443",
		"login u",
		"machine a.example.com login",
		"machine",
	} {
		if m, _, err := ParseJava(text); err == nil {
			t.Errorf("%q: no error (%+v)", text, m)
		}
	}
	for text, want := range map[string]string{
		"machine a.example.com login u password \"pass secret-half\"": "an unexpected item on line 1",
		"machine a.example.com login u\nsecret-half":                  "an unexpected item on line 2",
		"secret-half": "an unexpected token on line 1",
	} {
		if _, _, err := ParseJava(text); err == nil || err.Error() != want {
			t.Errorf("%q: error %v, want %q", text, err, want)
		}
	}
	// A comment line in a macro is no empty line: the macro goes on
	// (NetrcParser's CommentToken).
	m, _, err := ParseJava("macdef init\ncd /tmp\n# note\nput file\n\nmachine a.example.com login u password p\n")
	if err != nil || m["a.example.com"].Password != "p" {
		t.Errorf("macdef with a comment: %+v, %v", m, err)
	}
	m, _, err = ParseJava("machine a.example.com\fpassword p\r\n\r\nmachine b.example.com account acct")
	if err != nil || m["a.example.com"].Password != "p" || m["b.example.com"].Account != "acct" {
		t.Errorf("got %+v, %v", m, err)
	}
}

func TestPathAndRead(t *testing.T) {
	home := t.TempDir()
	f := Path(home)
	if f != filepath.Join(home, ".netrc") {
		t.Errorf("Path = %q", f)
	}
	if text, err := Read(f); err != nil || text != "" {
		t.Errorf("missing file: %q, %v", text, err)
	}
	if err := os.WriteFile(f, []byte("machine h.example.com login u password p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if text, err := Read(f); err != nil || text != "machine h.example.com login u password p\n" {
		t.Errorf("Read = %q, %v", text, err)
	}
	if _, err := Read(home); err == nil {
		t.Error("a directory: want an error")
	}
}
