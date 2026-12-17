package ant

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
	"github.com/frikit/jvm-dependency-updates/internal/model"
)

const ivySecret = "s3cret-ivy-91c4"

func TestIvyCredentials(t *testing.T) {
	ivy := `<ivy-module version="2.0"><dependencies><dependency org="a" name="b" rev="1"/></dependencies></ivy-module>`
	cred := func(host, user, pass, file string) model.Credential {
		return model.Credential{Host: host, Username: user, Password: pass, Ivy: true, Source: file + " credentials for host " + host}
	}
	inRealm := func(c model.Credential, realm string) model.Credential {
		c.Realm, c.Source = realm, c.Source+" and realm "+strconv.Quote(realm)
		return c
	}
	for _, tc := range []struct {
		name     string
		files    map[string]string
		want     []model.Credential
		warnings []string
	}{
		{"none", map[string]string{"ivysettings.xml": `<ivysettings><resolvers><ibiblio name="c" m2compatible="true"/></resolvers></ivysettings>`}, nil, nil},
		{"no settings file", map[string]string{}, nil, nil},
		// One per realm and host, the last; Ivy picks one by the
		// challenge's realm (#43). Hosts are kept as written: Ivy keys
		// them case and all (#111).
		{"literal and properties, last per realm and host", map[string]string{
			"ivy.properties": "corp.pass=" + ivySecret + "\n",
			"ivysettings.xml": `<ivysettings>
  <property name="corp.host" value="Repo.Example.com"/>
  <property name="corp.user" value="reader"/>
  <properties file="ivy.properties"/>
  <credentials host="repo.example.com" realm="Old" username="old" passwd="old"/>
  <credentials host="repo.example.com" realm="Artifactory Realm" username="first" passwd="first"/>
  <credentials host="${corp.host}" realm="Artifactory Realm" username="${corp.user}" passwd="${corp.pass}"/>
  <credentials host="repo.example.com" username="any" passwd="any"/>
  <credentials host="other.example.com" username="nopass"/>
  <credentials host="nouser.example.com" passwd="x"/>
  <credentials username="nohost" passwd="x"/>
</ivysettings>`}, []model.Credential{
			inRealm(cred("repo.example.com", "old", "old", "ivysettings.xml"), "Old"),
			inRealm(cred("repo.example.com", "first", "first", "ivysettings.xml"), "Artifactory Realm"),
			inRealm(cred("Repo.Example.com", "reader", ivySecret, "ivysettings.xml"), "Artifactory Realm"),
			cred("repo.example.com", "any", "any", "ivysettings.xml"),
			cred("other.example.com", "nopass", "", "ivysettings.xml"),
		}, nil},
		// As java.util.Properties reads them (#10).
		{"properties file escapes and trailing space", map[string]string{
			"ivy.properties": "corp.host=repo.example.com \ncorp.user=\\u0061lice\ncorp.pass=p\\u0040ss \n",
			"ivysettings.xml": `<ivysettings><properties file="ivy.properties"/>
  <credentials host="${corp.host}" username="${corp.user}" passwd="${corp.pass}"/>
</ivysettings>`}, []model.Credential{cred("repo.example.com", "alice", "p@ss ", "ivysettings.xml")}, nil},
		{"through a defined property", map[string]string{
			"ivy.properties": "corp.pass=p\\u0040ss \n",
			"ivysettings.xml": `<ivysettings><properties file="ivy.properties"/>
  <property name="pass" value="${corp.pass}"/>
  <credentials host="repo.example.com" username="u" passwd="${pass}"/>
</ivysettings>`}, []model.Credential{cred("repo.example.com", "u", "p@ss ", "ivysettings.xml")}, nil},
		{"included file", map[string]string{
			"ivysettings.xml": `<ivysettings><include file="corp.xml"/></ivysettings>`,
			"corp.xml":        `<ivysettings><credentials host="repo.example.com" username="u" passwd="` + ivySecret + `"/></ivysettings>`,
		}, []model.Credential{cred("repo.example.com", "u", ivySecret, "corp.xml")}, nil},
		{"unresolved property", map[string]string{
			"ivysettings.xml": `<ivysettings>
  <credentials host="repo.example.com" username="u" passwd="` + ivySecret + `${missing.pass}"/>
  <credentials host="b.example.com" username="${missing.user}" passwd="` + ivySecret + `"/>
  <credentials host="${undefined.host}" username="u" passwd="p"/>
  <credentials host="c.example.com" username="${empty}" passwd="p"/>
  <property name="empty" value=""/>
  <credentials host="d.example.com" username="${empty}" passwd="p"/>
</ivysettings>`}, nil, []string{
			`ivysettings.xml:2: Ivy credentials not used: passwd of host "repo.example.com" has unresolved ${missing.pass}`,
			`ivysettings.xml:3: Ivy credentials not used: username of host "b.example.com" has unresolved ${missing.user}`,
			`ivysettings.xml:4: Ivy credentials not used: host of host "${undefined.host}" has unresolved ${undefined.host}`,
			`ivysettings.xml:5: Ivy credentials not used: username of host "c.example.com" has unresolved ${empty}`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.files["ivy.xml"] = ivy
			write(t, dir, tc.files)
			p, err := Extractor{}.Extract(t.Context(), dir, extract.Options{})
			if err != nil {
				t.Fatal(err)
			}
			var got []model.Credential
			if p.Build != nil {
				got = p.Build.Credentials
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
			if len(p.Warnings) != len(tc.warnings) {
				t.Fatalf("warnings %q", p.Warnings)
			}
			for i, w := range tc.warnings {
				if !strings.HasSuffix(p.Warnings[i], w) {
					t.Errorf("warning %q, want suffix %q", p.Warnings[i], w)
				}
			}
			exported, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			for what, text := range map[string]string{"model": string(exported), "warnings": strings.Join(p.Warnings, "\n"),
				"%v": fmt.Sprintf("%v %+v %#v", p, p, p.Build)} {
				if strings.Contains(text, ivySecret) {
					t.Errorf("the password is in the %s: %s", what, text)
				}
			}
			skipped, err := Extractor{}.Extract(t.Context(), dir, extract.Options{SkipBuildConfig: true})
			if err != nil {
				t.Fatal(err)
			}
			if skipped.Build != nil || len(skipped.Warnings) != 0 {
				t.Errorf("SkipBuildConfig: build %v, warnings %q", skipped.Build, skipped.Warnings)
			}
			skipped.Warnings = p.Warnings
			if again, _ := json.Marshal(skipped); string(again) != string(exported) {
				t.Errorf("SkipBuildConfig: model %s, want %s", again, exported)
			}
		})
	}
}

// Values keep trailing spaces for credentials (#10) and lose them elsewhere.
func TestExpandExact(t *testing.T) {
	p := &props{}
	p.sources = append(p.sources, propSource{file: []byte("v=1.0 \n")})
	p.define("d", "2.0 ")
	if got, _ := p.expand("${v}/${d}"); got != "1.0/2.0" {
		t.Errorf("expand = %q", got)
	}
	if got, _ := p.expandExact("${v}/${d}"); got != "1.0 /2.0 " {
		t.Errorf("expandExact = %q", got)
	}
}
