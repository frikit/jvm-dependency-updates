package netrc

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

func TestParse(t *testing.T) {
	text := `# comment
machine Repo.Example.com login alice password s3cret
machine other.example.com
  login bob
  password p#ss # trailing comment
macdef init
  machine evil.example.com login x password y

default login anon password anon
machine nologin.example.com password lonely
machine last.example.com login carol password pw account acct`
	got := Parse(text, "~/.netrc")
	want := []model.Credential{
		{Host: "repo.example.com", Username: "alice", Password: "s3cret", Source: "~/.netrc"},
		{Host: "other.example.com", Username: "bob", Password: "p#ss", Source: "~/.netrc"},
		{Host: "last.example.com", Username: "carol", Password: "pw", Source: "~/.netrc"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v\nwant %v", got, want)
	}
	if got := Parse("machine a.example.com login", "x"); got != nil {
		t.Errorf("truncated entry: %v", got)
	}
}

func TestPathAndRead(t *testing.T) {
	home := t.TempDir()
	f := Path(home)
	if f != filepath.Join(home, ".netrc") {
		t.Errorf("Path = %q", f)
	}
	if c, err := Read(f, "x"); err != nil || c != nil {
		t.Errorf("missing file: %v, %v", c, err)
	}
	if err := os.WriteFile(f, []byte("machine h.example.com login u password p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Read(f, "~/.netrc")
	if err != nil || len(c) != 1 || c[0].Username != "u" {
		t.Errorf("Read = %v, %v", c, err)
	}
	if _, err := Read(home, "x"); err == nil {
		t.Error("a directory: want an error")
	}
}
