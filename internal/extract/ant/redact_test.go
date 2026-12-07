package ant

import (
	"encoding/json"
	"strings"
	"testing"
)

// A password with an unencoded / or @ is removed whole from repository URLs,
// IDs and warnings, though net/url reads part of it as host, port or path.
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
	for _, want := range []string{"https://maven.example.com/r1/", "https://maven.example.com/r2/", "https://maven.example.com/r3/", "https://maven.example.com/r5/"} {
		if !strings.Contains(strings.Join(got, " "), want) {
			t.Errorf("no repository %s in %q", want, got)
		}
	}
	if len(p.Warnings) != 2 {
		t.Errorf("warnings %q, want one each for the ftp URLs", p.Warnings)
	}
}
