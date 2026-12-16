package ant

import (
	"os"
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
// alone, as Ivy asks it for module descriptors: chains in order, the
// descriptor side of a dual (its first resolver), resolver references,
// each repository once, and Ivy's stock resolvers by their own names
// (public, shared, local, main, default in Ivy 2.5.3). What the chain
// reaches and jvmup cannot read, or a reference to a resolver nobody
// defines, makes the list incomplete; a name the settings do not define
// gives none and says why (#43; Grape asks only downloadGrapes, observed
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
		{"a chain", `<resolvers>` + resolvers + `<chain name="downloadGrapes"><resolver ref="a"/><resolver ref="inner"/><dual name="d"><ibiblio name="c" m2compatible="true" root="https://c.example.com/m2/"/><ibiblio name="artifacts" m2compatible="true" root="https://artifacts.example.com/m2/"/></dual><resolver ref="downloadGrapes"/></chain></resolvers>`,
			[]model.Repository{repo("a"), repo("b"), repo("c")}, ""},
		{"no such resolver", `<resolvers>` + resolvers + `</resolvers>`, nil, "no resolver named downloadGrapes"},
		{"stock public", `<include url="${ivy.default.settings.dir}/ivysettings-public.xml"/><resolvers>` + resolvers + `<chain name="downloadGrapes"><resolver ref="public"/></chain></resolvers>`,
			[]model.Repository{model.MavenCentral}, ""},
		{"stock local only", `<include url="${ivy.default.settings.dir}/ivysettings.xml"/><resolvers><chain name="downloadGrapes"><resolver ref="local"/></chain></resolvers>`,
			nil, ""},
		{"stock default chain", `<include url="${ivy.default.settings.dir}/ivysettings.xml"/><resolvers><chain name="downloadGrapes"><resolver ref="default"/><resolver ref="a"/></chain>` + resolvers + `</resolvers>`,
			[]model.Repository{model.MavenCentral, repo("a")}, ""},
		{"stock settings without downloadGrapes", `<include url="${ivy.default.settings.dir}/ivysettings.xml"/>`, nil, "no resolver named downloadGrapes"},
		{"an undefined reference", `<resolvers>` + resolvers + `<chain name="downloadGrapes"><resolver ref="a"/><resolver ref="nowhere"/></chain></resolvers>`,
			[]model.Repository{repo("a")}, `resolver "nowhere"`},
		{"a url resolver", `<resolvers>` + resolvers + `<chain name="downloadGrapes"><resolver ref="a"/><url name="private"><ivy pattern="https://private.example.com/[module]/ivy.xml"/></url></chain></resolvers>`,
			[]model.Repository{repo("a")}, `"private"`},
		{"a Maven 1 ibiblio", `<resolvers>` + resolvers + `<chain name="downloadGrapes"><ibiblio name="m1" root="https://m1.example.com/"/><resolver ref="a"/></chain></resolvers>`,
			[]model.Repository{repo("a")}, `"m1"`},
		{"a local filesystem", `<resolvers>` + resolvers + `<chain name="downloadGrapes"><filesystem name="cache"><ivy pattern="/tmp/[module].xml"/></filesystem><ibiblio name="m2local" m2compatible="true" root="file:/tmp/m2/"/><resolver ref="a"/></chain></resolvers>`,
			[]model.Repository{repo("a")}, ""},
		// <modules> routing goes per dependency (IvySettings.Route): the
		// list is complete.
		{"modules", `<resolvers>` + resolvers + `<chain name="downloadGrapes"><resolver ref="a"/></chain></resolvers><modules><module organisation="com.example" resolver="outside"/></modules>`,
			[]model.Repository{repo("a")}, ""},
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

// Ivy's <modules> send matching modules to a resolver of their own; a
// missing attribute matches any value, and the default matcher is
// exactOrRegexp (Ivy's settings documentation). Ivy takes the rules of
// other matchers before exact ones, and exact ones for the module before
// those with a "*" (MatcherLookup in Ivy 2.5.3) (#43).
func TestIvyModuleRoutes(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"grapeConfig.xml": `<ivysettings><resolvers><ibiblio name="a" m2compatible="true" root="https://a.example.com/m2/"/>
<chain name="downloadGrapes"><resolver ref="a"/></chain></resolvers>
<modules><module organisation="com.example" name="lib" resolver="private"/><module organisation="org\.corp\..*" resolver="corp"/>
<module organisation="com.glob" name="x-*" matcher="glob" resolver="globbed"/><module organisation="com.rev" revision="2.0" resolver="rev"/>
<module organisation="com.same" resolver="downloadGrapes"/>
<module organisation="com.order" matcher="exact" resolver="exact-any"/><module organisation="com.order" name="a" matcher="exact" resolver="exact-module"/>
<module organisation="com.order" name="b" matcher="exact" resolver="exact-b"/><module organisation="com.order" name="b" resolver="regexp-b"/>
<module organisation="com.java" name="(?!x).*" resolver="lookahead"/></modules></ivysettings>`})
	s, err := ReadIvySettings(filepath.Join(dir, "grapeConfig.xml"), nil, false, "downloadGrapes")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ group, artifact, version, want string }{
		{"com.example", "lib", "1.0", "private"},
		{"com.example", "other", "1.0", ""},
		{"org.corp.util", "x", "1", "corp"},
		{"org-corp-util", "x", "1", ""},
		{"com.glob", "x-core", "1", "globbed"},
		{"com.glob", "y-core", "1", ""},
		{"com.rev", "a", "2.0", "rev"},
		{"com.rev", "a", "1.0", ""},
		// The chain itself is no other resolver.
		{"com.same", "a", "1", ""},
		{"com.order", "a", "1", "exact-module"},
		{"com.order", "b", "1", "regexp-b"},
		{"com.order", "c", "1", "exact-any"},
		// Java's lookahead may match.
		{"com.java", "x", "1", "lookahead"},
	} {
		if got, _ := s.Route(tc.group, tc.artifact, tc.version, "downloadGrapes"); got != tc.want {
			t.Errorf("Route(%s:%s:%s) = %q, want %q", tc.group, tc.artifact, tc.version, got, tc.want)
		}
	}
	// Ivy expands properties in the attributes (XmlSettingsParser); a rule
	// with one that is not defined, or settings jvmup could not read all
	// of (an include over HTTPS), may send any module elsewhere (#43).
	write(t, dir, map[string]string{"props.xml": `<ivysettings><property name="private.org" value="com.private"/>
<resolvers><ibiblio name="a" m2compatible="true" root="https://a.example.com/m2/"/><chain name="downloadGrapes"><resolver ref="a"/></chain></resolvers>
<modules><module organisation="${private.org}" matcher="exact" resolver="private"/></modules></ivysettings>`,
		"undefined.xml": `<ivysettings><resolvers><ibiblio name="a" m2compatible="true" root="https://a.example.com/m2/"/><chain name="downloadGrapes"><resolver ref="a"/></chain></resolvers>
<modules><module organisation="${undefined.org}" matcher="exact" resolver="unknown"/></modules></ivysettings>`,
		"include.xml": `<ivysettings><include url="https://settings.example.com/ivysettings.xml"/>
<resolvers><ibiblio name="a" m2compatible="true" root="https://a.example.com/m2/"/><chain name="downloadGrapes"><resolver ref="a"/></chain></resolvers></ivysettings>`})
	props, err := ReadIvySettings(filepath.Join(dir, "props.xml"), nil, false, "downloadGrapes")
	if err != nil {
		t.Fatal(err)
	}
	if got, unknown := props.Route("com.private", "x", "1", "downloadGrapes"); got != "private" || unknown != "" {
		t.Errorf("expanded rule: %q %q", got, unknown)
	}
	if got, unknown := props.Route("org.other", "x", "1", "downloadGrapes"); got != "" || unknown != "" {
		t.Errorf("other module: %q %q", got, unknown)
	}
	undefined, err := ReadIvySettings(filepath.Join(dir, "undefined.xml"), nil, false, "downloadGrapes")
	if err != nil {
		t.Fatal(err)
	}
	// Ivy also reads Java's system properties, which jvmup does not know:
	// the rule may match any module.
	if _, unknown := undefined.Route("org.other", "x", "1", "downloadGrapes"); !strings.Contains(unknown, "${undefined.org}") {
		t.Errorf("undefined property: %q", unknown)
	}
	inc, err := ReadIvySettings(filepath.Join(dir, "include.xml"), nil, false, "downloadGrapes")
	if err != nil {
		t.Fatal(err)
	}
	if _, unknown := inc.Route("org.other", "x", "1", "downloadGrapes"); !strings.Contains(unknown, "https://settings.example.com/ivysettings.xml") {
		t.Errorf("unread include: %q", unknown)
	}
	// An Ivy <property> overrides an earlier value unless override="false",
	// and counts only when its ifset and unlessset allow
	// (XmlSettingsParser.propertyStarted, IvySettings.setVariable) (#43).
	write(t, dir, map[string]string{"override.xml": `<ivysettings><property name="private.org" value="com.first"/><property name="private.org" value="com.private"/>
<property name="kept" value="com.kept"/><property name="kept" value="com.other" override="false"/>
<property name="gated" value="com.gated"/><property name="gated" value="com.ifset" ifset="kept"/><property name="gated" value="com.unlessset" unlessset="kept"/>
<resolvers><ibiblio name="a" m2compatible="true" root="https://a.example.com/m2/"/><chain name="downloadGrapes"><resolver ref="a"/></chain></resolvers>
<modules><module organisation="${private.org}" matcher="exact" resolver="private"/><module organisation="${kept}" matcher="exact" resolver="kept"/><module organisation="${gated}" matcher="exact" resolver="gated"/></modules></ivysettings>`})
	over, err := ReadIvySettings(filepath.Join(dir, "override.xml"), nil, false, "downloadGrapes")
	if err != nil {
		t.Fatal(err)
	}
	for group, want := range map[string]string{"com.private": "private", "com.first": "", "com.kept": "kept", "com.other": "", "com.gated": "", "com.ifset": "gated", "com.unlessset": ""} {
		if got, unknown := over.Route(group, "x", "1", "downloadGrapes"); got != want || unknown != "" {
			t.Errorf("Route(%s) = %q %q, want %q", group, got, unknown, want)
		}
	}
	// ifset or unlessset on a variable jvmup does not know (Ivy also reads
	// Java's system properties): the value is not certain, so every grab
	// is unchecked (#43).
	for _, attr := range []string{"ifset", "unlessset"} {
		write(t, dir, map[string]string{attr + ".xml": `<ivysettings><property name="org" value="com.a"/><property name="org" value="com.b" ` + attr + `="sys.flag"/>
<resolvers><ibiblio name="a" m2compatible="true" root="https://a.example.com/m2/"/><chain name="downloadGrapes"><resolver ref="a"/></chain></resolvers>
<modules><module organisation="${org}" matcher="exact" resolver="private"/></modules></ivysettings>`})
		cond, err := ReadIvySettings(filepath.Join(dir, attr+".xml"), nil, false, "downloadGrapes")
		if err != nil {
			t.Fatal(err)
		}
		for _, group := range []string{"com.a", "com.b", "org.other"} {
			if _, unknown := cond.Route(group, "x", "1", "downloadGrapes"); !strings.Contains(unknown, "sys.flag") {
				t.Errorf("%s: Route(%s) unknown %q", attr, group, unknown)
			}
		}
	}
	// An include that exists but that jvmup cannot parse (here UTF-16,
	// which Ivy reads) may hold <modules> rules too (#43).
	utf16 := []byte{0xff, 0xfe}
	for _, r := range `<?xml version="1.0" encoding="UTF-16"?><ivysettings><modules><module organisation="com.private" resolver="private"/></modules></ivysettings>` {
		utf16 = append(utf16, byte(r), 0)
	}
	if err := os.WriteFile(filepath.Join(dir, "utf16.xml"), utf16, 0o644); err != nil {
		t.Fatal(err)
	}
	write(t, dir, map[string]string{"parsefail.xml": `<ivysettings><include file="utf16.xml"/>
<resolvers><ibiblio name="a" m2compatible="true" root="https://a.example.com/m2/"/><chain name="downloadGrapes"><resolver ref="a"/></chain></resolvers></ivysettings>`})
	pf, err := ReadIvySettings(filepath.Join(dir, "parsefail.xml"), nil, false, "downloadGrapes")
	if err != nil {
		t.Fatal(err)
	}
	if got, unknown := pf.Route("com.private", "x", "1", "downloadGrapes"); got != "private" && unknown == "" {
		t.Errorf("an include jvmup cannot parse: %q %q", got, unknown)
	}
	// The first rule that matches decides, also when it names the default
	// chain itself (IvySettings.getResolverName) (#43).
	write(t, dir, map[string]string{"first.xml": `<ivysettings><resolvers><ibiblio name="a" m2compatible="true" root="https://a.example.com/m2/"/><chain name="downloadGrapes"><resolver ref="a"/></chain></resolvers>
<modules><module organisation="com.x" resolver="downloadGrapes"/><module organisation="com.x" name="a" matcher="exact" resolver="private"/></modules></ivysettings>`})
	first, err := ReadIvySettings(filepath.Join(dir, "first.xml"), nil, false, "downloadGrapes")
	if err != nil {
		t.Fatal(err)
	}
	if got, unknown := first.Route("com.x", "a", "1", "downloadGrapes"); got != "" || unknown != "" {
		t.Errorf("a rule for the default chain first: %q %q", got, unknown)
	}
	// A matcher jvmup does not know may match anything.
	custom := moduleRoute{organisation: "com.custom", matcher: "mine", resolver: "custom"}
	if !custom.matches("org.other", "a", "1") {
		t.Error("an unknown matcher does not match")
	}
}
