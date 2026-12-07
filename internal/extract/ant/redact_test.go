package ant

import (
	"encoding/json"
	"strings"
	"testing"
)

// A URL whose password holds an unencoded / gets its host from the password
// as net/url reads it: the repository is refused with a warning that quotes
// it without the password, and is never looked up.
func TestSlashPasswordsNeverInModel(t *testing.T) {
	p := extractDir(t, map[string]string{
		"build.xml": `<project xmlns:resolver="antlib:org.apache.maven.resolver.ant">
  <resolver:remoterepos id="repos">
    <resolver:remoterepo id="one" url="https://u:Zq9/a@maven.example.com/r1/"/>
    <resolver:remoterepo id="two" url="https://u:12/Zq9b@maven.example.com/r2/"/>
    <resolver:remoterepo id="three" url="https://u:Zq9@c/d@maven.example.com/r3/"/>
    <resolver:remoterepo id="four" url="ftp://u:Zq9/e@maven.example.com/r4/"/>
  </resolver:remoterepos>
  <resolver:dependencies id="compile">
    <resolver:dependency coords="a:b:1"/>
  </resolver:dependencies>
  <target name="resolve"><resolver:resolve dependenciesref="compile"><resolver:remoterepos refid="repos"/></resolver:resolve></target>
</project>`,
		"ivysettings.xml": `<ivysettings><resolvers><chain name="main">
  <ibiblio name="five" m2compatible="true" root="https://u:Zq9/f@maven.example.com/r5/"/>
  <ibiblio name="six" m2compatible="true" root="ftp://u:Zq9/g@maven.example.com/r6/"/>
</chain></resolvers></ivysettings>`,
		"ivy.xml": `<ivy-module version="2.0"><info organisation="o" module="m"/><dependencies><dependency org="a" name="b" rev="1"/></dependencies></ivy-module>`,
	})
	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "Zq9") {
		t.Errorf("credentials in the model:\n%s", out)
	}
	var got []string
	for _, m := range p.Modules {
		got = append(got, urls(m.Repositories)...)
	}
	if strings.Contains(strings.Join(got, " "), "example.com") {
		t.Errorf("repositories %q", got)
	}
	if len(p.Warnings) != 6 {
		t.Fatalf("warnings %q, want one per repository", p.Warnings)
	}
	for i, n := range []string{"r5", "r6", "r1", "r2", "r3", "r4"} {
		if !strings.Contains(p.Warnings[i], "maven.example.com/"+n+"/ is not searched") {
			t.Errorf("warning %q", p.Warnings[i])
		}
	}
}

// An @ in the path of a URL with a dotted host keeps that host.
func TestAtInPathKeepsHost(t *testing.T) {
	r, err := repository("corp", "https://maven.example.com/r@v2/")
	if err != nil || r.URL != "https://maven.example.com/r@v2/" || r.ID != "corp" {
		t.Errorf("got %+v, %v", r, err)
	}
}
