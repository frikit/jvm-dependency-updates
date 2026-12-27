package redact

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// known resets the values jvmup knows for a test.
func knownValues(t *testing.T, values ...string) {
	t.Helper()
	ForgetSecrets()
	t.Cleanup(ForgetSecrets)
	Secret(values...)
}

// The Basic authentication of a pair with characters beyond ASCII is
// masked in each charset a build tool sends it in: UTF-8, ISO-8859-1 (Maven
// 3.9 and later, Ivy) with ? for what it cannot hold, ISO-8859-1 without
// U+0080 to U+009F (Gradle), and US-ASCII (#52).
func TestCredentialsBasicCharsets(t *testing.T) {
	knownValues(t)
	Credentials("d\u00e9ployer", "p\u00e4ss\u20acw\u0085rd")
	// A token as the user, without a password: Basic of "token:" (#52),
	// and of "token:null", as Apache HttpClient sends a Location's (#151).
	Credentials("t\u00f6ken-52", "")
	for _, pair := range []string{
		"t\u00f6ken-52:", "t\xf6ken-52:", "t?ken-52:",
		"t\u00f6ken-52:null", "t\xf6ken-52:null", "t?ken-52:null",
		"d\u00e9ployer:p\u00e4ss\u20acw\u0085rd",
		"d\xe9ployer:p\xe4ss?w\x85rd",
		"d\xe9ployer:p\xe4ss?w?rd",
		"d?ployer:p?ss?w?rd",
	} {
		form := base64.StdEncoding.EncodeToString([]byte(pair))
		if got := Values("Authorization: Basic " + form); got != "Authorization: Basic ***" {
			t.Errorf("%q: %q", pair, got)
		}
	}
}

// The Basic authentication of a pair is masked also when its password alone
// is too short to be; a pair that is short as a whole is not (#293).
func TestCredentialsShortPassword(t *testing.T) {
	knownValues(t)
	Credentials("sh", "pw12")
	Credentials("a", "b")
	for in, want := range map[string]string{
		"Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("sh:pw12")): "Authorization: Basic ***",
		"pw12": "pw12",
		base64.StdEncoding.EncodeToString([]byte("a:b")): "YTpi",
	} {
		if got := Values(in); got != want {
			t.Errorf("%q gave %q", in, got)
		}
	}
}

// A value is masked with every reserved character percent-encoded, as
// Java's URLEncoder and JavaScript's encodeURIComponent write it too, and
// escaped as XML (#293).
func TestSecretStrictForms(t *testing.T) {
	knownValues(t, `Pa ss+w&r<d>~*"q'z`)
	for _, form := range []string{
		"Pa%20ss%2Bw%26r%3Cd%3E%7E%2A%22q%27z",
		"Pa%20ss%2bw%26r%3cd%3e%7e%2a%22q%27z",
		"Pa%20ss%2Bw%26r%3Cd%3E~%2A%22q%27z",
		"Pa+ss%2Bw%26r%3Cd%3E%7E*%22q%27z", // URLEncoder
		"Pa%20ss%2Bw%26r%3Cd%3E~*%22q'z",   // encodeURIComponent
		`Pa ss+w&amp;r&lt;d>~*"q'z`,
		`Pa ss+w&amp;r&lt;d&gt;~*"q'z`,
		`Pa ss+w&amp;r&lt;d&gt;~*&quot;q'z`,
		`Pa ss+w&amp;r&lt;d&gt;~*&quot;q&apos;z`,
		`Pa ss+w&amp;r&lt;d&gt;~*&quot;q&#39;z`,
		`Pa ss+w&amp;r&lt;d&gt;~*&#34;q&#39;z`,
	} {
		if got := Values("x " + form + " y"); got != "x *** y" {
			t.Errorf("%q gave %q", form, got)
		}
	}
}

// A value jvmup knows is masked wherever it appears, in each form it may be
// written in; nothing shorter than MinSecret, and no placeholder (#46).
func TestSecret(t *testing.T) {
	const v = "p4ss w/rd&<x>"
	knownValues(t, v, "short", "${env.TOKEN}", "first line\nsecond line")
	Credentials("deployer", v)
	for _, form := range []string{v, url.QueryEscape(v), url.PathEscape(v), strings.ToLower(url.QueryEscape(v)),
		url.UserPassword("u", v).String()[2:], base64.StdEncoding.EncodeToString([]byte(v)),
		base64.StdEncoding.EncodeToString([]byte("deployer:" + v)), "first line", "second line"} {
		for _, read := range []func(string) string{Text, Values, Partial} {
			if got := read("x " + form + " y"); got != "x *** y" {
				t.Errorf("%q gave %q", form, got)
			}
		}
	}
	for _, s := range []string{"short", "${env.TOKEN}", "a line"} {
		if got := Text("x " + s); got != "x "+s {
			t.Errorf("%q gave %q", s, got)
		}
	}
	// A query value is known decoded as a query decodes it too: + is a
	// space (#46).
	Credential(model.Credential{Query: "token=alpha+bravo%21"})
	if got := Text("x alpha bravo! y"); got != "x *** y" {
		t.Errorf("decoded query value: %q", got)
	}
	// A URL with credentials as the value of a parameter: the value and
	// the secrets in it (#46).
	Credential(model.Credential{Query: "next=https%3A%2F%2Fnu%3ANestedPw1%40cdn.example%2Fm2%3Fsig%3DNestedSig1"})
	if got := Text("a NestedPw1 b NestedSig1 c"); got != "a *** b *** c" {
		t.Errorf("nested URL in a query: %q", got)
	}
	// The start of a value at the end of output cut short.
	if got := Partial("x p4ss w"); got != "x ***" {
		t.Errorf("Partial: %q", got)
	}
	if got := Partial("x p4s"); got != "x p4s" {
		t.Errorf("Partial: %q", got)
	}
	// In userinfo that goes anyway, the value adds no mask.
	if got := Text("https://u:" + url.PathEscape(v) + "@h/x"); got != "https://h/x" {
		t.Errorf("userinfo: %q", got)
	}
}

// JSON masks values in strings, as encoding/json escapes them, and leaves
// keys and everything else alone.
func TestJSON(t *testing.T) {
	knownValues(t, `se"cret<1>`, "status")
	data, _ := json.Marshal(map[string]any{"status": "ok", "reason": `got se"cret<1> back`, "n": 1, "list": []string{"status", `status`}})
	got := string(JSON(data))
	if got != `{"list":["***","***"],"n":1,"reason":"got *** back","status":"ok"}` {
		t.Errorf("%s", got)
	}
	ForgetSecrets()
	if got := string(JSON(data)); got != string(data) {
		t.Errorf("none known: %s", got)
	}
	// A value that takes part of an escape takes the whole string.
	knownValues(t, "u00e9xyz")
	if got := string(JSON([]byte(`{"a":"\u00e9xyz","b":"unterminated`))); got != `{"a":"***","b":"unterminated` {
		t.Errorf("%s", got)
	}
}

// The values of password-like -D options are read as the JVM reads them,
// and so are the secrets of a credential.
func TestJVMOptionsAndCredential(t *testing.T) {
	knownValues(t)
	JVMOptions(`-Xmx1g -"D"p.password="a b c d" -J-Dq.token=t0ken1 -Duser.name=someone -Dbare`)
	Property("corpPassword", "gradlePw1")
	Property("corpUsername", "someone2")
	Credential(model.Credential{Headers: map[string]string{"Authorization": "Bearer h3ader1"}, Query: "x=1&access_token=qu3ry1&bad"})
	Credential(model.Credential{FromURL: "https://h/m2", Username: "t0kenUser"})
	// A user sent without a password is a token wherever it was written
	// (#135); a user with a password is not a secret.
	Credential(model.Credential{Username: "t0kenUser2", ExtraAuthorization: "Basic ZXh0cmE6cGFzcw=="})
	Credential(model.Credential{Username: "notsecret", Password: "pAssw0rd1"})
	got := Text("a b c d t0ken1 someone gradlePw1 someone2 h3ader1 qu3ry1 t0kenUser t0kenUser2 notsecret pAssw0rd1 ZXh0cmE6cGFzcw==")
	if want := "*** *** someone *** someone2 *** *** *** *** notsecret *** ***"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	// The Basic authentication of a user without a password too.
	if got := Text(base64.StdEncoding.EncodeToString([]byte("t0kenUser2:"))); got != "***" {
		t.Errorf("Basic of a user alone: %q", got)
	}
	// None for no user and no password.
	ForgetSecrets()
	Credential(model.Credential{RepositoryID: "corp"})
	if got := knownForms(); len(got) != 0 {
		t.Errorf("an empty credential took %q", got)
	}
}

// A Writer reads known values too, also where the record it goes on with
// would hold one; a ValueWriter masks them a line at a time, and in a line
// that goes on past lineLimit.
func TestValueWriters(t *testing.T) {
	knownValues(t, "JAVA_TOOL_OPTIONS")
	_, after := write(t, false, "Picked up JAVA_TOOL_OPTIONS: -Dnote="+strings.Repeat("x", heldLimit)+"\n", "-Dp.password=\"first\n", "SECRET\"\n", "next\n")
	if strings.Contains(after, "SECRET") || !strings.HasSuffix(after, "-Dp.password=***\nnext\n") {
		t.Errorf("%.100q", after[max(0, len(after)-100):])
	}
	knownValues(t, "s3cretValue")
	var out strings.Builder
	w := NewValueWriter(&out)
	w.Write([]byte("a s3cret"))
	w.Write([]byte("Value b\nc " + strings.Repeat("y", lineLimit) + " s3cretVal"))
	w.Write([]byte("ue"))
	w.Close()
	if got := out.String(); strings.Contains(got, "s3cret") || !strings.HasPrefix(got, "a *** b\nc yyy") || !strings.HasSuffix(got, "yyy ***") {
		t.Errorf("%.100q ... %.100q", got, got[len(got)-100:])
	}
}

// FuzzSecret checks that no known value survives Text, Values, Partial or
// a Writer, in any of its forms, whatever text is around it, and that
// masking twice gives what masking once does.
func FuzzSecret(f *testing.F) {
	f.Add("s3cret value/x", "x https://u:", "@h/m2")
	f.Add("abcdef", "abcde", "fabcdef")
	f.Add(`"-Dp.password=`, `Picked up JAVA_TOOL_OPTIONS: `, `" x`)
	f.Add("alpha+bravo", "GET https://repo.example/m2?next=https://cdn.example/m2?token=", "&x=%3A//?a=%2525 y")
	f.Fuzz(func(t *testing.T, v, before, after string) {
		if len(v) < MinSecret || strings.ContainsAny(v, "*\r\n") || placeholder.MatchString(v) {
			t.Skip()
		}
		ForgetSecrets()
		defer ForgetSecrets()
		Secret(v)
		for _, form := range []string{v, url.QueryEscape(v), url.PathEscape(v), base64.StdEncoding.EncodeToString([]byte(v))} {
			s := before + form + after
			for name, read := range map[string]func(string) string{"Text": Text, "Values": Values, "Partial": Partial} {
				got := read(s)
				if strings.Contains(got, v) || strings.Contains(got, form) {
					t.Fatalf("%s(%q) = %q holds %q", name, s, got, form)
				}
				if name != "Partial" && read(got) != got {
					t.Fatalf("%s(%q) = %q, then %q", name, s, got, read(got))
				}
			}
			var out strings.Builder
			w := NewWriter(&out)
			w.Write([]byte(s))
			w.Close(false)
			if strings.Contains(out.String(), v) || strings.Contains(out.String(), form) {
				t.Fatalf("Writer: %q gave %q", s, out.String())
			}
		}
	})
}

// SecretName tells the names of -D options whose values jvmup masks.
func TestSecretName(t *testing.T) {
	for name, want := range map[string]bool{"repo.password": true, "x.Pass_Word": true, "ci.token": true, "a.api-key": true, "repo.url": false, "": false} {
		if SecretName(name) != want {
			t.Errorf("%q: %v", name, !want)
		}
	}
}

// A value known but for a version between its parts is masked with any
// version there, in the forms Secret masks but base64, wherever it ends in
// output cut short, and in a long line of a ValueWriter; parts too short
// together are not taken, and ForgetSecrets forgets it (#130).
func TestSecretAround(t *testing.T) {
	knownValues(t)
	SecretAround("a/b", "c&d")
	SecretAround("ab", "c")
	for _, s := range []string{"a/b1.0.6c&d", "a%2Fb1.0.6c%26d", "a%2fb0.13.0-M1-28-c9e4f1c%26d", `a/b1.1.0-RC2c&d`} {
		for _, read := range []func(string) string{Text, Values, Partial} {
			if got := read("x " + s + " y"); got != "x *** y" {
				t.Errorf("%q gave %q", s, got)
			}
		}
	}
	for _, s := range []string{"a/b c&d", "a/bc&d", "a/b1 0c&d", "ab1.0.6c", "a/b" + strings.Repeat("1", maxVersion+1) + "c&d", "a/b1." + strings.Repeat("1", maxVersion) + "c&d"} {
		if got := Text("x " + s); got != "x "+s {
			t.Errorf("%q gave %q", s, got)
		}
	}
	for in, want := range map[string]string{"x a/b1.0.6c": "x ***", "x a/b1.0": "x a/b1.0", "x a/b": "x a/b", "x 1.0.6": "x 1.0.6", "x a/b1.0.6c&d y": "x *** y"} {
		if got := Partial(in); got != want {
			t.Errorf("Partial %q: %q, want %q", in, got, want)
		}
	}
	if got := string(JSON([]byte(`{"k":"a/b1.0.6c&d"}`))); got != `{"k":"***"}` {
		t.Errorf("JSON: %s", got)
	}
	var out strings.Builder
	w := NewValueWriter(&out)
	w.Write([]byte("c " + strings.Repeat("y", lineLimit) + " a/b1.0.6"))
	w.Write([]byte("c&d"))
	w.Close()
	if got := out.String(); strings.Contains(got, "a/b") || !strings.HasSuffix(got, "yyy ***") {
		t.Errorf("ValueWriter: ... %.100q", got[len(got)-100:])
	}
	ForgetSecrets()
	if got := Text("x a/b1.0.6c&d"); got != "x a/b1.0.6c&d" {
		t.Errorf("forgotten: %q", got)
	}
}

// The version between the parts is one: digits, a dot and a digit first,
// so an ordinary word between short parts is not masked, in full or where
// output cut short ends (#149). Before, any letters were taken.
func TestSecretAroundVersionShape(t *testing.T) {
	knownValues(t)
	SecretAround("ab12", "cd")
	for in, want := range map[string]string{
		"ab12hellocd ab12 cd ab12.cd ab121.cd":  "ab12hellocd ab12 cd ab12.cd ab121.cd",
		"ab121.0.6cd ab120.13.0-M1-28-c9e4f1cd": "*** ***",
		"x ab1212345678901234567.1cd":           "x ab1212345678901234567.1cd",
	} {
		if got := Values(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"x ab12he": "x ab12he", "x ab12": "x ***", "x ab121": "x ***", "x ab121.": "x ***", "x ab121.0-M": "x ***", "x ab121.x": "x ab121.x", "x ab121.0c": "x ***"} {
		if got := Partial(in); got != want {
			t.Errorf("Partial %q: %q, want %q", in, got, want)
		}
	}
	// The limit is that of the whole version, 64 bytes, whatever its start.
	v50, v64, v65 := "1.0"+strings.Repeat("a", 47), "1.0"+strings.Repeat("a", 61), "1.0"+strings.Repeat("a", 62)
	lead := strings.Repeat("1", maxLead) + ".0" + strings.Repeat("a", maxVersion-maxLead-2)
	for in, want := range map[string]string{"ab12" + v50 + "cd": "***", "ab12" + v64 + "cd": "***", "ab12" + v65 + "cd": "ab12" + v65 + "cd", "ab12" + lead + "cd": "***"} {
		if got := Values(in); got != want {
			t.Errorf("%d-byte version: got %q", len(in)-6, got)
		}
	}
	if got := Partial("x ab12" + v64); got != "x ***" {
		t.Errorf("Partial 64: %q", got)
	}
	if got := Partial("x ab12" + v65); got != "x ab12"+v65 {
		t.Errorf("Partial 65: %q", got)
	}
	for v, want := range map[string]bool{v50: true, v64: true, v65: false, lead: true, "1.0.6": true, "0.13.0-M1-28-c9e4f1": true, "1.1.0-RC2": true, "hello": false, "1": false, "1.": false, "v1.0": false, "1.0 x": false} {
		if IsVersion(v) != want {
			t.Errorf("IsVersion(%q) = %v", v, !want)
		}
	}
}

// Review cases for SecretAround (#130): a part that is not UTF-8 once
// decoded neither panics nor stays visible; parts that decode too short
// are not taken; many versions in a row with a near miss at the end of
// cut output take little time; a value that a ValueWriter's cut in a long
// line would split stays whole.
func TestSecretAroundEdges(t *testing.T) {
	knownValues(t)
	SecretAround("Ab%FF", "Xyz")
	if got := Text("x Ab\xff1.0.6Xyz y"); got != "x *** y" {
		t.Errorf("not UTF-8: %q", got)
	}
	if got := Text("x Ab%FF1.0.6Xyz y"); got != "x *** y" {
		t.Errorf("as written: %q", got)
	}
	knownValues(t)
	SecretAround("%61", "%74")
	if got := Text("artifact a1.0.6t"); got != "artifact a1.0.6t" {
		t.Errorf("decoded too short: %q", got)
	}
	knownValues(t)
	parts := append([]string{"Head-"}, slices.Repeat([]string{""}, 40)...)
	SecretAround(append(parts, "Tail")...)
	start := time.Now()
	Partial("x Head-" + strings.Repeat("1.", 1000) + "Tai!")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Partial took %v", d)
	}
	knownValues(t)
	SecretAround("Abc12", "Xyz34")
	var out strings.Builder
	w := NewValueWriter(&out)
	// The cut falls inside the value, which the line holds whole.
	w.Write([]byte("c " + strings.Repeat("y", lineLimit) + " Abc121.0.6Xyz34" + strings.Repeat("z", 60)))
	w.Close()
	if got := out.String(); strings.Contains(got, "Abc12") || strings.Contains(got, "Xyz34") || !strings.Contains(got, "yyy ***zzz") {
		t.Errorf("ValueWriter: ... %.120q", got[max(0, len(got)-120):])
	}
}
