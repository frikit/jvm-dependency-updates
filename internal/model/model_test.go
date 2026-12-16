package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// The field names of jvmup 0.6 and earlier are refused with the new name,
// alone, beside the new name, nested in a model, and in any letter case.
func TestOldFieldNamesRefused(t *testing.T) {
	for _, in := range []string{`{"unchecked":"local project"}`, `{"uncheckedReason":"new","unchecked":"old"}`, `{"Unchecked":""}`, `{"unchecked":null}`} {
		var d Dependency
		err := json.Unmarshal([]byte(in), &d)
		if err == nil || !strings.Contains(err.Error(), `"unchecked" was renamed "uncheckedReason" in jvmup 0.7.0`) {
			t.Errorf("Dependency %s: %v, %+v", in, err, d)
		}
	}
	for _, in := range []string{`{"group":"g","module":"a"}`, `{"group":"g","artifact":"a","module":"b"}`} {
		var r ContentRule
		err := json.Unmarshal([]byte(in), &r)
		if err == nil || !strings.Contains(err.Error(), `"module" was renamed "artifact"`) {
			t.Errorf("ContentRule %s: %v, %+v", in, err, r)
		}
	}
	for _, in := range []string{
		`{"modules":[{"dependencies":[{"group":"g","artifact":"a","version":"1","unchecked":"project dependency"}]}]}`,
		`{"modules":[{"crossBuilds":[{"scalaVersion":"3.3.1","dependencies":[{"unchecked":"file"}]}]}]}`,
		`{"modules":[{"repositories":[{"url":"https://r.invalid/","content":{"exclude":[{"group":"g","module":"m"}]}}]}]}`,
	} {
		var p Project
		if err := json.Unmarshal([]byte(in), &p); err == nil || !strings.Contains(err.Error(), "was renamed") {
			t.Errorf("Project %s: %v", in, err)
		}
	}
}

// The current names decode and are written back unchanged.
func TestFieldNames(t *testing.T) {
	var d Dependency
	if err := json.Unmarshal([]byte(`{"uncheckedReason":"local project"}`), &d); err != nil || d.UncheckedReason != "local project" {
		t.Errorf("dependency %+v, %v", d, err)
	}
	var r ContentRule
	if err := json.Unmarshal([]byte(`{"group":"g","artifact":"a","match":"regex"}`), &r); err != nil || r != (ContentRule{Group: "g", Artifact: "a", Match: MatchRegex}) {
		t.Errorf("rule %+v, %v", r, err)
	}
}

// A value of the wrong type fails the decode rather than being dropped.
func TestFieldNamesWrongType(t *testing.T) {
	for _, in := range []string{
		`[]`, `"x"`, `{"group":1}`, `{"uncheckedReason":true}`, `{"source":"build.sbt"}`,
	} {
		var d Dependency
		if err := json.Unmarshal([]byte(in), &d); err == nil {
			t.Errorf("Dependency %s: decoded as %+v", in, d)
		}
	}
	for _, in := range []string{`[]`, `{"artifact":[]}`, `{"match":{}}`} {
		var r ContentRule
		if err := json.Unmarshal([]byte(in), &r); err == nil {
			t.Errorf("ContentRule %s: decoded as %+v", in, r)
		}
	}
	// null is an empty dependency. (A plain Go struct would keep its old
	// value; models are always decoded into new values, so that never shows.)
	d := Dependency{Group: "g"}
	if err := json.Unmarshal([]byte(`null`), &d); err != nil || d != (Dependency{}) {
		t.Errorf("null: %+v, %v", d, err)
	}
}

// Optional fields are left out when empty, and kind is not filled in: the
// model's kind defaults to library only when it is checked.
func TestMinimalModelRoundTrip(t *testing.T) {
	in := `{"schemaVersion":1,"tool":"x","modules":[{"name":"m","dependencies":[{"group":"g","artifact":"a","version":"1"}]}]}`
	var p Project
	if err := json.Unmarshal([]byte(in), &p); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != in {
		t.Errorf("got  %s\nwant %s", out, in)
	}
}

// FuzzModel decodes any JSON as a model. A model that decodes encodes to
// JSON that decodes and encodes to the same bytes, never with a 0.6 name.
func FuzzModel(f *testing.F) {
	for _, s := range []string{
		`{"schemaVersion":1,"tool":"sbt","toolVersion":"1.9.9","root":"/x","modules":[{"name":"app","build":":b","scalaVersion":"2.13.12","scalaBinaryVersion":"2.13",
		  "crossBuilds":[{"scalaVersion":"3.3.1","dependencies":[{"group":"g","artifact":"a_3","version":"1"}]}],
		  "dependencies":[{"group":"g","artifact":"a_2.13","name":"a","version":"1","kind":"plugin","scope":"compile","crossVersion":"binary",
		    "managedBy":"bom x","source":{"file":"build.sbt","line":3},"ivyModule":"a/scala_2.12/sbt_1.0","uncheckedReason":"r"}],
		  "repositories":[{"id":"r","url":"https://r.invalid/","layout":"ivy","content":{"include":[{"group":"g","artifact":"a","match":"regex"}],"exclude":[{"group":"h"}],"releasesOnly":true,"snapshotsOnly":true}}],
		  "pluginRepositories":[{"url":"https://p.invalid/"}]}],"warnings":["w"]}`,
		`{"modules":[{"dependencies":[{"unchecked":"old"}],"repositories":[{"content":{"include":[{"module":"m"}]}}]}]}`,
		`{"warnings":[],"modules":[]}`,
		`{"modules":null}`,
		`{"modules":[{"dependencies":[{"source":{}}]}]}`,
		`{"Tool":"case","MODULES":[{"Name":"m"}]}`,
		`{"tool":"a\u0000\ud800b"}`,
		`[]`, `null`, `1`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var p Project
		if json.Unmarshal(data, &p) != nil {
			return
		}
		first, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("encode %+v: %v", p, err)
		}
		var again Project
		if err := json.Unmarshal(first, &again); err != nil {
			t.Fatalf("decode of %s: %v", first, err)
		}
		second, err := json.Marshal(again)
		if err != nil {
			t.Fatal(err)
		}
		if string(first) != string(second) {
			t.Fatalf("not stable:\n%s\n%s", first, second)
		}
		for _, old := range []string{`"unchecked":`, `"module":`} {
			if strings.Contains(string(first), old) {
				t.Fatalf("written with a 0.6 name: %s", first)
			}
		}
	})
}

// Build configuration never prints or encodes its secrets.
func TestBuildConfigSecrets(t *testing.T) {
	b := &BuildConfig{
		Credentials: []Credential{{RepositoryID: "corp", Host: "repo.example", Username: "u-secret", Password: "p-secret",
			Headers: map[string]string{"X-Token": "h-secret"}, ExtraAuthorization: "Bearer a-secret", Source: "src"}},
		MavenSettings:   []byte("<password>p-secret</password>"),
		ProxyProperties: JVMProperties{"https.proxyHost": "proxy.example", "https.proxyPassword": "x-secret"},
	}
	p := Project{SchemaVersion: 1, Tool: "maven", Build: b}
	for _, out := range []string{
		fmt.Sprint(b), fmt.Sprintf("%+v", b), fmt.Sprintf("%#v", b), fmt.Sprintf("%#v", *b),
		fmt.Sprint(b.Credentials), fmt.Sprintf("%+v %#v", b.Credentials[0], b.Credentials[0]), fmt.Sprintf("%+v", p),
		fmt.Sprint(b.ProxyProperties), fmt.Sprintf("%v %+v %#v", b.ProxyProperties, b.ProxyProperties, b.ProxyProperties),
	} {
		if strings.Contains(out, "secret") {
			t.Errorf("printed a secret: %s", out)
		}
	}
	if got := fmt.Sprintf("%#v", *b); !strings.Contains(got, "JVMProperties[https.proxyHost https.proxyPassword]") {
		t.Errorf("GoString %q", got)
	}
	if got := b.Credentials[0].String(); got != "Credential{corp repo.example src}" {
		t.Errorf("String %q", got)
	}
	data, err := json.Marshal(p)
	if err != nil || strings.Contains(string(data), "secret") || strings.Contains(string(data), "uild") {
		t.Errorf("encoded %s, %v", data, err)
	}
}

func TestCredentialEqualEmpty(t *testing.T) {
	a := Credential{RepositoryID: "corp", Headers: map[string]string{"X-Token": "t"}}
	b := a
	b.Headers = map[string]string{"X-Token": "t"}
	if !a.Equal(b) || a.Empty() {
		t.Error("same headers")
	}
	b.Headers["X-Token"] = "u"
	if a.Equal(b) {
		t.Error("different headers are equal")
	}
	b.Headers["X-Token"] = "t"
	b.ExtraAuthorization = "Bearer x"
	if a.Equal(b) {
		t.Error("different second Authorization headers are equal")
	}
	if !(Credential{RepositoryID: "corp", Password: "p"}).Empty() || (Credential{Username: "u"}).Empty() {
		t.Error("Empty")
	}
}

func TestRepositoryIvy(t *testing.T) {
	for layout, want := range map[string]bool{"": false, "maven": false, LayoutIvy: true, LayoutIvyOrgPath: true} {
		if got := (Repository{URL: "https://repo.example.com/", Layout: layout}).Ivy(); got != want {
			t.Errorf("layout %q: Ivy() = %v, want %v", layout, got, want)
		}
	}
}

// The client a build tool reads a repository with is part of the model, so
// that a model saved by jvmup export and checked later sends credentials
// as the tool does (#43); it is left out when it is the tool's usual one.
func TestRepositoryClientJSON(t *testing.T) {
	for _, tc := range []struct {
		repo Repository
		json string
		ivy  bool
	}{
		{Repository{ID: "corp", URL: "https://repo.example.com/m2/"}, `{"id":"corp","url":"https://repo.example.com/m2/"}`, false},
		{Repository{ID: "corp", URL: "https://repo.example.com/m2/", Client: ClientIvy}, `{"id":"corp","url":"https://repo.example.com/m2/","client":"ivy"}`, true},
		{Repository{ID: "corp", URL: "https://repo.example.com/m2/", Client: ClientIvyHTTPClient}, `{"id":"corp","url":"https://repo.example.com/m2/","client":"ivy-httpclient"}`, true},
	} {
		data, err := json.Marshal(tc.repo)
		if err != nil || string(data) != tc.json {
			t.Errorf("%+v: %s %v, want %s", tc.repo, data, err, tc.json)
		}
		var back Repository
		if err := json.Unmarshal(data, &back); err != nil || back != tc.repo {
			t.Errorf("%s: read back %+v %v", data, back, err)
		}
		if back.ReadByIvy() != tc.ivy {
			t.Errorf("%s: ReadByIvy %v", data, back.ReadByIvy())
		}
	}
}
