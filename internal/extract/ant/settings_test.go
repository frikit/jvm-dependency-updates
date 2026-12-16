package ant

import (
	"path/filepath"
	"reflect"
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
	got, err := ReadIvySettings(file, map[string]string{"who": "u", "user.home": dir}, false)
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
	if skipped, _ := ReadIvySettings(file, nil, true); len(skipped.Credentials) != 0 {
		t.Errorf("skipCredentials: %+v", skipped.Credentials)
	}
	if _, err := ReadIvySettings(filepath.Join(dir, "missing.xml"), nil, false); err == nil {
		t.Error("a missing file read")
	}
}
