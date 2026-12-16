package ant

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// ReadIvySettings reads a settings file as Groovy's Grape loads it: with
// Ivy's ivy.settings.dir and the caller's variables, its resolvers and
// <credentials> (#43).
func TestReadIvySettings(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"grapeConfig.xml": `<ivysettings><include file="${ivy.settings.dir}/more.xml"/>
<credentials host="repo.example.com" realm="r" username="${who}" passwd="pw"/>
<resolvers><chain name="downloadGrapes"><ibiblio name="corp" m2compatible="true" root="https://repo.example.com/m2/"/>
<filesystem name="local"><artifact pattern="${user.home}/x"/></filesystem></chain></resolvers></ivysettings>`,
		"more.xml": `<ivysettings><credentials host="other.example.com" username="o" passwd="p"/></ivysettings>`,
	})
	file := filepath.Join(dir, "grapeConfig.xml")
	got, err := ReadIvySettings(file, map[string]string{"who": "u", "user.home": dir}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []model.Repository{{ID: "corp", URL: "https://repo.example.com/m2/"}}; !reflect.DeepEqual(got.Repositories, want) {
		t.Errorf("repositories %+v", got.Repositories)
	}
	if len(got.Credentials) != 2 || got.Credentials[0].Host != "other.example.com" ||
		got.Credentials[1].Username != "u" || got.Credentials[1].Realm != "r" || !got.Credentials[1].Ivy {
		t.Errorf("credentials %+v", got.Credentials)
	}
	if skipped, _ := ReadIvySettings(file, nil, true, ""); len(skipped.Credentials) != 0 {
		t.Errorf("skipCredentials: %+v", skipped.Credentials)
	}
	if _, err := ReadIvySettings(filepath.Join(dir, "missing.xml"), nil, false, ""); err == nil {
		t.Error("a missing file read")
	}
}

// With a chain, ReadIvySettings returns the repositories of that resolver
// alone, as Ivy asks them: chains, duals and resolver references in order,
// each repository once; a name the settings do not define gives none and
// says why, unless Ivy's stock settings are included; <modules> routing
// makes the list incomplete (#43; Grape asks only downloadGrapes, observed
// with Groovy 6.0.1).
func TestReadIvySettingsChain(t *testing.T) {
	const resolvers = `<ibiblio name="a" m2compatible="true" root="https://a.example.com/m2/"/>
<ibiblio name="outside" m2compatible="true" root="https://outside.example.com/m2/"/>
<chain name="inner"><ibiblio name="b" m2compatible="true" root="https://b.example.com/m2/"/><resolver ref="a"/></chain>`
	repo := func(id string) model.Repository {
		return model.Repository{ID: id, URL: "https://" + id + ".example.com/m2/"}
	}
	for _, tc := range []struct {
		name, settings string
		want           []model.Repository
		incomplete     string
	}{
		{"a chain", `<resolvers>` + resolvers + `<chain name="downloadGrapes"><resolver ref="a"/><resolver ref="inner"/><dual name="d"><ibiblio name="c" m2compatible="true" root="https://c.example.com/m2/"/></dual><resolver ref="downloadGrapes"/></chain></resolvers>`,
			[]model.Repository{repo("a"), repo("b"), repo("c")}, ""},
		{"no such resolver", `<resolvers>` + resolvers + `</resolvers>`, nil, "no resolver named downloadGrapes"},
		{"stock settings", `<include url="${ivy.default.settings.dir}/ivysettings-public.xml"/><resolvers>` + resolvers + `<chain name="downloadGrapes"><resolver ref="public"/></chain></resolvers>`,
			[]model.Repository{model.MavenCentral}, ""},
		{"modules", `<resolvers>` + resolvers + `<chain name="downloadGrapes"><resolver ref="a"/></chain></resolvers><modules><module organisation="com.example" resolver="outside"/></modules>`,
			[]model.Repository{repo("a")}, "sends some modules to resolvers of their own"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, map[string]string{"grapeConfig.xml": `<ivysettings>` + tc.settings + `</ivysettings>`})
			got, err := ReadIvySettings(filepath.Join(dir, "grapeConfig.xml"), nil, false, "downloadGrapes")
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Repositories, tc.want) {
				t.Errorf("repositories %+v, want %+v", got.Repositories, tc.want)
			}
			if tc.incomplete == "" && got.Incomplete != "" || !strings.Contains(got.Incomplete, tc.incomplete) {
				t.Errorf("incomplete %q", got.Incomplete)
			}
		})
	}
}
