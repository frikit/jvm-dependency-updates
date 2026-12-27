package redact

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestText(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://u:p@host/x", "https://host/x"},
		{"https://tok@host/x", "https://host/x"},
		// A password with an unencoded /, ?, # or @ goes whole.
		{"https://u:pa/ss@host/x", "https://host/x"},
		{"https://u:12/34@host:8443/m2", "https://host:8443/m2"},
		{"https://AbC/dEf+==@host/m2", "https://host/m2"},
		{"https://u:p?w#x@host/m2", "https://host/m2"},
		{"https://u:p@ss/w@host/m2", "https://host/m2"},
		// An @ in a path or query reads as the end of userinfo too.
		{"https://host/path@v2", "https://v2"},
		{"https://host/path%40v2", "https://host/path%40v2"},
		// Each URL ends at whitespace, a quote or an angle bracket.
		{"see https://u:p@host and mail a@b.example", "see https://host and mail a@b.example"},
		{`'https://a@h1' "http://b@h2" <ftp://c@h3> ` + "`s3://d@h4`", `'https://h1' "http://h2" <ftp://h3> ` + "`s3://h4`"},
		{"mvn:https://u:p@host:8443/m2:g:a", "mvn:https://host:8443/m2:g:a"},
		// RFC 3986 userinfo may hold sub-delims, ' among them: a quote
		// before the @ does not end the URL.
		{"https://user:pa'ss@repo.example/m2", "https://repo.example/m2"},
		{"https://u:!$&'()*+,;=@repo.example/m2", "https://repo.example/m2"},
		{"https://u:a:b%40c%2F@repo.example/m2", "https://repo.example/m2"},
		{"https://u%40x.example:p'w@repo.example/m2", "https://repo.example/m2"},
		{"https://'tok'@repo.example/m2", "https://repo.example/m2"},
		{"https://u:pa'ss/x@repo.example/m2", "https://repo.example/m2"},
		{"https://u:p@ss'w@repo.example/m2", "https://repo.example/m2"},
		{`"https://u:pa'ss@h1/m2"`, `"https://h1/m2"`},
		{`'https://u:pa'ss@h1/m2'`, `'https://h1/m2'`},
		{"(https://u:pa'ss@h1/m2)", "(https://h1/m2)"},
		{"<https://u:pa'ss@h1/m2>", "<https://h1/m2>"},
		{"maven(https://u:pa'ss@h1/m2) at 'x'", "maven(https://h1/m2) at 'x'"},
		{"Could not GET 'https://u:pa'ss@h1/m2/a.pom'. Received status code 401", "Could not GET 'https://h1/m2/a.pom'. Received status code 401"},
		// A quote ends a URL only when no @ follows before whitespace: a
		// single-quoted URL followed at once by text with an @ is hidden up
		// to that @. Hiding too much is safe.
		{"'https://h1/m2','u@h2'", "'https://h2'"},
		{"'https://h1/m2', 'u@h2'", "'https://h1/m2', 'u@h2'"},
		{"git+ssh://git@github.com:x/y", "git+ssh://github.com:x/y"},
		{"https://host/x", "https://host/x"},
		{"user@host", "user@host"},
		// Text leaves // without a scheme alone: Bazel labels start with it.
		{"//app:lib,@maven//:guava", "//app:lib,@maven//:guava"},
		{"see //tok@host", "see //tok@host"},
		{"", ""},
	} {
		if got := Text(tc.in); got != tc.want {
			t.Errorf("Text(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if HasUserinfo(tc.want) {
			t.Errorf("HasUserinfo(%q)", tc.want)
		}
	}
}

func TestURL(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://u:p@host/x?q=1", "https://host/x?q=1"},
		{"https://u:p%2Fq@host/x", "https://host/x"},
		// net/url reads host "u" and port "12"; the rest is still userinfo.
		{"https://u:12/34@host/x", "https://host/x"},
		// net/url rejects the port "pa": redacted as text.
		{"https://u:pa/ss@host/x", "https://host/x"},
		{"https://u:p@ss/w@host/x", "https://host/x"},
		{"https://u:p@host:port/m2", "https://host:port/m2"},
		// A whole scheme-relative URL loses its userinfo.
		{"//u:p%@host/x", "//host/x"},
		{"//@A://%@0", "//0"},
		{"//app:lib,@maven//:guava", "//maven//:guava"},
		// The fragment holds the rest of the password for net/url.
		{"https://u:@#secret@host/x", "https://host/x"},
		{"a://u:@#secret@0", "a://0"},
		// Without userinfo the URL is kept as written.
		{"${REPO_URL}", "${REPO_URL}"},
		{"https://host/a b", "https://host/a b"},
		// Quotes and spaces do not end a whole URL.
		{"https://u:p'w x@host/x", "https://host/x"},
		{"//'@//'@0#@'@//'@0", "//0"},
		{"mvn:https://u:p@h/m2:g:a", "mvn:https://h/m2:g:a"},
		{"file:///C:/m2", "file:///C:/m2"},
	} {
		got := URL(tc.in)
		if got != tc.want || URLHasUserinfo(got) {
			t.Errorf("URL(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if u, err := url.Parse(got); err == nil && u.User != nil {
			t.Errorf("URL(%q) = %q: net/url reads userinfo %q", tc.in, got, u.User)
		}
	}
}

func TestRepository(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://u:p@nexus.example.com/m2/", "https://nexus.example.com/m2/"},
		{" https://tok@nexus.example.com:8443/m2 ", "https://nexus.example.com:8443/m2"},
		{"https://u:p@ss@nexus.example.com/m2", "https://nexus.example.com/m2"},
		// An @ after a dotted host without a port stays in the path or query.
		{"https://nexus.example.com/path@v2", "https://nexus.example.com/path@v2"},
		{"https://nexus.example.com/m2?q=a@b#c@d", "https://nexus.example.com/m2?q=a@b#c@d"},
		{"http://10.0.0.1/m2@v2", "http://10.0.0.1/m2@v2"},
		{"http://[::1]/m2@v2", "http://[::1]/m2@v2"},
		{"https://nexus/m2", "https://nexus/m2"},
		{"https://host/path@v2", "https://host/path@v2"},
		// The remedies the refusal names: a percent-encoded password, or @.
		{"https://u:12%2FZq9@host.example/m2", "https://host.example/m2"},
		{"https://nexus.example.com:8443/m2%40v2", "https://nexus.example.com:8443/m2%40v2"},
		// Known gap: a token with a / and no colon reads as a valid host and
		// a path, and is kept.
		{"https://first.last/tok@host.example", "https://first.last/tok@host.example"},
		{"file:///home/me/.m2/repository", "file:///home/me/.m2/repository"},
		{"ivy2Local", "ivy2Local"},
		// A quoted URL in the query, and an @ later in it.
		{"https://repo.example/m2?next='https://download.example/m2'&contact=ops@example.com", "https://repo.example/m2?next='https://download.example/m2'&contact=ops@example.com"},
		{"https://repo.example/m2?next='https://download.example:8443/m2'&contact=ops@example.com", "https://repo.example/m2?next='https://download.example:8443/m2'&contact=ops@example.com"},
	} {
		u, err := Repository(tc.in)
		if err != nil || u.String() != tc.want {
			t.Errorf("Repository(%q) = %v, %v, want %s", tc.in, u, err, tc.want)
		}
	}
	for _, in := range []string{
		"https://u:12/Zq9@nexus.example.com/m2",
		"https://u:Zq9/x@nexus.example.com/m2",
		"https://u:Zq9?x@nexus.example.com/m2",
		"https://u:12#Zq9@nexus.example.com/m2",
		"https://u:Zq9%zz@nexus.example.com/m2",
		"https://first.last:12/Zq9@nexus.example.com/m2",
		// Refused though no password moved the host: an @ after a host
		// with a port cannot be told apart from https://user:12/pass@host.
		"https://nexus.example.com:8443/m2@v2",
		// No host, or userinfo and an @ after the host.
		"mvn:https://u:Zq9@host/m2:g:a",
		"A://u:@#Zq9@0",
		"//::A://u:0Zq9@0",
		"http://[::1]:/Zq9@host.example",
		"//.# A://u:Zq9@0",
		"https://a..b/Zq9@host.example",
		"https://a'b/Zq9@host.example",
		"https://a.example/m2#see:https://u:Zq9@host.example",
		"file:///home/me/.m2@x/repository",
		"https://u:@nexus.example.com#Zq9@host.example",
		// A quoted URL with userinfo after the host.
		"https://repo.example/m2?next=https://u:pa'Zq9@host.example",
		"https://repo.example/m2?next=https://u:12/Zq9@host.example",
		"https://repo.example/m2?next='https://u:Zq9@host.example/m2'",
		"https://repo.example/m2?next=https://u:pa'Zq9/x@host.example",
		"//0# A://u:'#Zq9@0",
		"https://repo.example/m2?next='https://u:Zq9@host.example",
		"https://repo.example/m2?next='https://localhost/m2'&to=Zq9@host.example",
		// Each quoted URL is read on its own: the second has userinfo.
		"https://repo.example/m2?next='https://download.example/m2'&other=https://user:Zq9@host.example",
		"https://repo.example/m2?next='https://download.example/m2'&other='https://user:Zq9@host.example/m2'",
		"//0# A://u:#'Zq9@0",
	} {
		u, err := Repository(in)
		if !Refused(err) || u != nil || strings.Contains(err.Error(), "Zq9") ||
			!strings.Contains(err.Error(), "is not searched") || !strings.Contains(err.Error(), "JVMUP_REPO_") {
			t.Errorf("Repository(%q) = %v, %v", in, u, err)
		}
	}
	// A URL with userinfo in the query of a repository URL whose host
	// stands: the message names the repository as declared, without that
	// userinfo, not the host of the URL in it (#52).
	for in, want := range map[string]string{
		"https://repo.example/m2?next=https://u:Zq9@cdn.example/m2":       "repository https://repo.example/m2?next=https://cdn.example/m2 is not searched: a URL in its path or query has user information",
		"https://repo.example/m2?next='https://u:Zq9@cdn.example/m2'&x=1": "repository https://repo.example/m2?next='https://cdn.example/m2'&x=1 is not searched: a URL in its path or query",
		// An @ in the path is written %40.
		"https://repo.example/m2@v2?next=https://u:Zq9@cdn.example/m2": "repository https://repo.example/m2%40v2?next=https://cdn.example/m2 is not searched: a URL in its path or query",
		// A host a password may have given: all up to the last @ goes.
		"https://u:p@repo.example/m2?next=https://x:Zq9@cdn.example/m2": "repository https://cdn.example/m2 is not searched: a password",
	} {
		if _, err := Repository(in); !Refused(err) || !strings.HasPrefix(err.Error(), want) || strings.Contains(err.Error(), "Zq9") {
			t.Errorf("Repository(%q): %v", in, err)
		}
	}
	// Other parse errors are not refusals, and quote no URL.
	if _, err := Repository("http://[::1"); err == nil || Refused(err) || strings.Contains(err.Error(), "::1") {
		t.Errorf("got %v", err)
	}
	if Refused(nil) || Refused(errors.New("x")) {
		t.Error("Refused")
	}
}

// FuzzRedact checks that a secret written as userinfo never survives Text or
// URL, whatever the characters around it, that Text is idempotent, and that
// net/url never finds userinfo in what URL returns.
func FuzzRedact(f *testing.F) {
	for _, s := range [][3]string{
		{"https://", "user", "host/x"},
		{"see http://", "a/b?c#d@e", "host:8443/m2 and more"},
		{"mvn:https://", "", "host/m2:g:a"},
		{"'s3://", "x", "bucket/path@v2'"},
	} {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, before, pass, after string) {
		// Whatever the string, net/url finds no userinfo in what URL returns.
		for _, in := range []string{before + pass + after, before + "@" + after, pass} {
			if u, err := url.Parse(URL(in)); err == nil && u.User != nil {
				t.Fatalf("URL(%q) = %q: net/url reads userinfo %q", in, URL(in), u.User)
			}
			if u, err := Repository(in); err == nil && u.User != nil || Refused(err) && HasUserinfo(err.Error()) {
				t.Fatalf("Repository(%q) = %v, %v", in, u, err)
			}
		}
		const marker = "S3CR3T"
		if strings.ContainsAny(pass, " \t\n\r\f\v\"`<>") || strings.Contains(before+after, marker) ||
			!strings.HasSuffix(before, "://") || len(before) < 4 {
			t.Skip()
		}
		scheme := before[:len(before)-3]
		if i := strings.LastIndexAny(scheme, " \t\n\r\f\v\"'`<>:"); i >= 0 {
			scheme = scheme[i+1:]
		}
		if scheme == "" || !(scheme[0] >= 'a' && scheme[0] <= 'z' || scheme[0] >= 'A' && scheme[0] <= 'Z') ||
			strings.IndexFunc(scheme, func(r rune) bool {
				return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '+' || r == '.' || r == '-')
			}) >= 0 {
			t.Skip()
		}
		s := before + "u:" + pass + marker + "@" + after
		for name, got := range map[string]string{"Text": Text(s), "URL": URL(s)} {
			if strings.Contains(got, marker) {
				t.Fatalf("%s(%q) = %q keeps the secret", name, s, got)
			}
		}
		// Repository keeps the secret neither in the URL nor in its error.
		if u, err := Repository(s); err != nil && strings.Contains(err.Error(), marker) ||
			err == nil && (u.User != nil || strings.Contains(u.String(), marker)) {
			t.Fatalf("Repository(%q) = %v, %v", s, u, err)
		}
		for _, in := range []string{s, before + after} {
			r := Text(in)
			if again := Text(r); again != r {
				t.Fatalf("Text(%q) = %q, but Text of that is %q", in, r, again)
			}
			if HasUserinfo(r) {
				t.Fatalf("Text(%q) = %q still has userinfo", in, r)
			}
		}
	})
}

// Text masks the values of password-like system properties in -D options,
// as the JVM prints them when it picks up JAVA_TOOL_OPTIONS,
// JDK_JAVA_OPTIONS or _JAVA_OPTIONS, and leaves other options alone.
func TestTextProperties(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=secret", "Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=***"},
		{"NOTE: Picked up JDK_JAVA_OPTIONS: -Dhttp.proxyPassword=s3 -Dhttp.proxyUser=me", "NOTE: Picked up JDK_JAVA_OPTIONS: -Dhttp.proxyPassword=*** -Dhttp.proxyUser=me"},
		{"Picked up _JAVA_OPTIONS: -Xmx1g -Dmy.SECRET=x -Dgpr.token=y -Dapi_key=z -Dkey.PassPhrase=w -Dpasswd=v", "Picked up _JAVA_OPTIONS: -Xmx1g -Dmy.SECRET=*** -Dgpr.token=*** -Dapi_key=*** -Dkey.PassPhrase=*** -Dpasswd=***"},
		// The JVM reads quotes anywhere in an option; a quoted value may
		// hold spaces.
		{`Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword="S3 pw" -Da=b`, `Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=*** -Da=b`},
		{`x -Dp.password=ab"c d"e -Da=b`, `x -Dp.password=*** -Da=b`},
		{`x -Dp.password='a b' -Da=b`, `x -Dp.password=*** -Da=b`},
		{`x "-Dp.password=a b" -Da=b`, `x "-Dp.password=***" -Da=b`},
		{`x '-Dp.password=a "b' -Da=b`, `x '-Dp.password=***' -Da=b`},
		// Quotes in the name, as the JVM reads them.
		{`x -D"p.password=a b" -Da=b`, `x -D"p.password=***" -Da=b`},
		{`x -Dp.pass"word"=v -Da=b`, `x -Dp.pass"word"=*** -Da=b`},
		{`x -J-Dp.password=v -J-Da=b`, `x -J-Dp.password=*** -J-Da=b`},
		{`x-J-Dp.password=v`, `x-J-Dp.password=v`},
		// Where the reading is unsure, more is masked: a quote after a
		// backslash closes nothing, and an option a quote opened runs to
		// that quote and whitespace, or the end of the line.
		{`x -Dp.password="a\" b" -Da=b`, `x -Dp.password=*** -Da=b`},
		{`x "-Dp.password="a b"c -Da=b` + "\nnext", `x "-Dp.password=***` + "\nnext"},
		{`"-Dtoken="S3 S3"0`, `"-Dtoken=***`},
		{`x "-Dp.password=a b"c d`, `x "-Dp.password=***"`},
		{`"-Dtoken=S3 S3" "S3"0 -Da=b`, `"-Dtoken=***"`},
		{`x -Dp.password=a -Dq="b`, `x -Dp.password=***`},
		{`x "-Dp.password=a b" -Da=b "c"`, `x "-Dp.password=***" -Da=b "c"`},
		{`x "-Dp.password=" -Da=b`, `x "-Dp.password=" -Da=b`},
		// An unterminated quote masks to the end of the line.
		{"x -Dp.password=\"a b\n-Da=b", "x -Dp.password=***\n-Da=b"},
		{"JAVA_TOOL_OPTIONS=-Dp.token=t;-Da=b", "JAVA_TOOL_OPTIONS=-Dp.token=***"},
		{"-Dp.password=", "-Dp.password="},
		// Not a -D option, or not a password-like name.
		{"x-Dp.password=v", "x-Dp.password=v"},
		{"-Dmaven.repo.local=/tmp/m2 -Dhttps.proxyHost=proxy.example -Duser.name=me", "-Dmaven.repo.local=/tmp/m2 -Dhttps.proxyHost=proxy.example -Duser.name=me"},
		{"-Dpassword", "-Dpassword"},
		{"https.proxyPassword=v", "https.proxyPassword=v"},
		// URLs lose their userinfo too.
		{"-Drepo.url=https://u:p@h/m2 -Drepo.password=https://u:p@h", "-Drepo.url=https://h/m2 -Drepo.password=***"},
		// Both are found in the text as written: the quote that the
		// userinfo removal would take still ends the value.
		{`x -Drepo.password=https://'user@host SECRET' -Da=b`, `x -Drepo.password=*** -Da=b`},
		// The quote that opens a single-quoted URL with userinfo goes with
		// it, so the quote that closed it opens one, and more is masked.
		{`x -Drepo.url=https://'u:p@h/m2' -Dq.token="https://u:p@h a" -Da=b`, `x -Drepo.url=https://h/m2' -Dq.token=***`},
		{`x " -"D -Dtoken="S3 -XS3""`, `x " -"D -Dtoken=***`},
		// In a JVM startup line a quoted value goes on across lines, as
		// the JVM reads it (JDK 21 and 25: p.password = first\nSECOND).
		{"Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=\"first\nSECOND\" -Da=b\nnext", "Picked up JAVA_TOOL_OPTIONS: -Dhttps.proxyPassword=*** -Da=b\nnext"},
		{"Picked up JDK_JAVA_OPTIONS: '-Dp.password=first\r\nSECOND' -Da=b", "Picked up JDK_JAVA_OPTIONS: '-Dp.password=***' -Da=b"},
		{"Picked up _JAVA_OPTIONS: -Dp.password=\"first\nSECOND", "Picked up _JAVA_OPTIONS: -Dp.password=***"},
		{"Picked up JAVA_TOOL_OPTIONS: -Da=b\r\n\r\n-Dp.password=\"first\r\nSECOND\"\r\nnext", "Picked up JAVA_TOOL_OPTIONS: -Da=b\r\n\r\n-Dp.password=***\r\nnext"},
		// The JVM splits the variable at line breaks too, and prints it as
		// it is: lines that start with an option go on with the record
		// (JDK 21 and 25: p.password = first\nSECOND).
		{"Picked up JAVA_TOOL_OPTIONS: -Da=b\n-Dp.password=\"first\nSECOND\"\n  -Dq.token=t\nOpenJDK 64-Bit Server VM\n-Dx.token=\"a\nb\"", "Picked up JAVA_TOOL_OPTIONS: -Da=b\n-Dp.password=***\n  -Dq.token=***\nOpenJDK 64-Bit Server VM\n-Dx.token=***\nb\""},
		// A line that holds an option after a word that is none goes on
		// with the record too: with -XX:+IgnoreUnrecognizedVMOptions the
		// JVM reads it (JDK 21: p.password = first\nSECOND) (#52).
		{"Picked up JAVA_TOOL_OPTIONS: -Da=b\n-XX:+IgnoreUnrecognizedVMOptions foo \"-Dp.password=first\nSECOND\"\nnext", "Picked up JAVA_TOOL_OPTIONS: -Da=b\n-XX:+IgnoreUnrecognizedVMOptions foo \"-Dp.password=***\"\nnext"},
		{"Picked up JAVA_TOOL_OPTIONS: -XX:+IgnoreUnrecognizedVMOptions\nfoo \"-Dp.password=first\nSECOND\"\nnext", "Picked up JAVA_TOOL_OPTIONS: -XX:+IgnoreUnrecognizedVMOptions\nfoo \"-Dp.password=***\"\nnext"},
		{"NOTE: Picked up JDK_JAVA_OPTIONS: -Da=b\nfoo -Xmx1g\n-Dp.password='first\nSECOND'\nnext", "NOTE: Picked up JDK_JAVA_OPTIONS: -Da=b\nfoo -Xmx1g\n-Dp.password=***\nnext"},
		{"Picked up JAVA_TOOL_OPTIONS: -Da=b\nfoo -\"D\"p.password=\"first\nSECOND\"\nnext", "Picked up JAVA_TOOL_OPTIONS: -Da=b\nfoo -\"D\"p.password=***\nnext"},
		{"Picked up JAVA_TOOL_OPTIONS: -Da=b\nx --add-opens=a ''-Dp.password=\"first\nSECOND\"\nnext", "Picked up JAVA_TOOL_OPTIONS: -Da=b\nx --add-opens=a ''-Dp.password=***\nnext"},
		// A word before a colon may be one of the variable: only a
		// message level makes the line a message (#52).
		{"Picked up JAVA_TOOL_OPTIONS: -XX:+IgnoreUnrecognizedVMOptions\nignored: \"-Dp.password=first\nSECOND\"\nnext", "Picked up JAVA_TOOL_OPTIONS: -XX:+IgnoreUnrecognizedVMOptions\nignored: \"-Dp.password=***\"\nnext"},
		// A line with no option ends the record: --- and -1 are none.
		{"Picked up JAVA_TOOL_OPTIONS: -Da=b\n[INFO] --- -1 x\n-Dx.token=\"a\nb\"", "Picked up JAVA_TOOL_OPTIONS: -Da=b\n[INFO] --- -1 x\n-Dx.token=***\nb\""},
		// Quotes in the -D itself, which the JVM also reads (JDK 21 and 25).
		{`x -"D"p.password=SECRET -Da=b`, `x -"D"p.password=*** -Da=b`},
		{`x '-D'p.password=SECRET -Da=b`, `x '-D'p.password=*** -Da=b`},
		{`x "-J"-Dp.password=SECRET`, `x "-J"-Dp.password=***`},
		{`x -"X"p.password=v`, `x -"X"p.password=v`},
		{"x -\n-Dp.password=v", "x -\n-Dp.password=***"},
		// However many quotes (JDK 21 and 25 read 18 as none).
		{`x -""""""""""""""""Dp.password=v`, `x -""""""""""""""""Dp.password=***`},
		{`x -` + strings.Repeat(`""`, 500) + `Dp.password=v -Da=b`, `x -` + strings.Repeat(`""`, 500) + `Dp.password=*** -Da=b`},
		// A line of whitespace alone goes on with the record (JDK 21 and
		// 25: p.password = first\nSECRET).
		{"Picked up JAVA_TOOL_OPTIONS: -Da=b\n  \t\n-Dp.password=\"first\nSECRET\"\nnext", "Picked up JAVA_TOOL_OPTIONS: -Da=b\n  \t\n-Dp.password=***\nnext"},
		{"Picked up JAVA_TOOL_OPTIONS: -Da=b\r\n \f\v\r\n-Dp.password=\"first\r\nSECRET\"\r\nnext", "Picked up JAVA_TOOL_OPTIONS: -Da=b\r\n \f\v\r\n-Dp.password=***\r\nnext"},
		// An element of a list ends at its closing quote; the JVM reads
		// "-Dp.password=a","-Dq=b" as one value, which is masked whole in
		// a startup line.
		{`["-Dhttps.proxyPassword=SECRET","-Dhttps.proxyHost=proxy.example"]`, `["-Dhttps.proxyPassword=***","-Dhttps.proxyHost=proxy.example"]`},
		{`args = ('-Dp.token=SECRET', '-Da=b')`, `args = ('-Dp.token=***', '-Da=b')`},
		{`see ("-Dp.token=SECRET") "S3"`, `see ("-Dp.token=***"`},
		// The list's own quotes and separators end an element, whatever
		// the next one holds.
		{`["-Dp.token=SECRET","S3"]`, `["-Dp.token=***","S3"]`},
		{`["-Dp.password=SECRET","com.example.Main"]`, `["-Dp.password=***","com.example.Main"]`},
		{`['-Dp.password=SECRET', 'com.example.Main']`, `['-Dp.password=***', 'com.example.Main']`},
		{`f("-Dp.token=SECRET");`, `f("-Dp.token=***");`},
		{`Picked up JAVA_TOOL_OPTIONS: "-Dp.password=a","-Dq=b" -Dr=c`, `Picked up JAVA_TOOL_OPTIONS: "-Dp.password=***" -Dr=c`},
		// Credentials in a URL's query.
		{"GET https://repo.example/m2?access_token=SECRET&x=1/com/example/lib/maven-metadata.xml failed", "GET https://repo.example/m2?access_token=***&x=1/com/example/lib/maven-metadata.xml failed"},
		{"https://repo.example/m2?x=1&Private_Token=SECRET#f https://h/?sig=S&X-Amz-Signature=T", "https://repo.example/m2?x=1&Private_Token=***#f https://h/?sig=***&X-Amz-Signature=***"},
		{"https://repo.example/m2?monkey=x&tokens=y", "https://repo.example/m2?monkey=x&tokens=y"},
		// A percent-encoded name, read as the model reads it.
		{"GET https://repo.example/m2?%74oken=SECRET&x=1 failed", "GET https://repo.example/m2?%74oken=***&x=1 failed"},
		{"https://repo.example/m2?access%5Ftoken=SECRET", "https://repo.example/m2?access%5Ftoken=***"},
		// An apostrophe in a value, unless a quote opened the URL: then
		// the last one before whitespace closes it.
		{"GET https://repo.example/m2?token=first'SECRET&x=1", "GET https://repo.example/m2?token=***&x=1"},
		{"Could not GET 'https://repo.example/m2?token=abc'. Received 401", "Could not GET 'https://repo.example/m2?token=***'. Received 401"},
		{"x='https://repo.example/m2?token=first'SECRET' next", "x='https://repo.example/m2?token=***' next"},
		{"see <https://repo.example/m2?token=abc' next", "see <https://repo.example/m2?token=***' next"},
	} {
		got := Text(tc.in)
		if got != tc.want {
			t.Errorf("Text(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if again := Text(got); again != got {
			t.Errorf("Text(%q) = %q, Text of that %q", tc.in, got, again)
		}
	}
}

func TestQueryCredential(t *testing.T) {
	for name, want := range map[string]bool{"access_token": true, "Private_Token": true, "X-Amz-Signature": true, "sig": true, "tokens": false, "x": false} {
		if QueryCredential(name) != want {
			t.Errorf("QueryCredential(%q) != %v", name, want)
		}
	}
}

// A query value that is itself a URL with credentials: its credential
// parameters are masked as in the URL around it, and one percent-encoded
// is masked whole (#46).
func TestNestedURLInQuery(t *testing.T) {
	for in, want := range map[string]string{
		"GET https://repo.example/m2?next=https://cdn.example/m2?token=S3CR3T1 failed":                "GET https://repo.example/m2?next=https://cdn.example/m2?token=*** failed",
		"GET https://repo.example/m2?x=1&next=https://cdn.example/m2?a=b&token=S3CR3T1 failed":        "GET https://repo.example/m2?x=1&next=https://cdn.example/m2?a=b&token=*** failed",
		"GET https://repo.example/m2?next=https%3A%2F%2Fcdn.example%2Fm2%3Ftoken%3DS3CR3T1 failed":    "GET https://repo.example/m2?next=*** failed",
		"GET https://repo.example/m2?next=https%3A%2F%2Fu%3AS3CR3T1%40cdn.example%2Fm2 failed":        "GET https://repo.example/m2?next=*** failed",
		"GET https://repo.example/m2?next=https%3A%2F%2Fcdn.example%2Fm2%3Fx%3D1 failed":              "GET https://repo.example/m2?next=https%3A%2F%2Fcdn.example%2Fm2%3Fx%3D1 failed",
		"GET https://repo.example/m2?next=https%253A%252F%252Fcdn.example%253Ftoken%253DS3CR3T1 fail": "GET https://repo.example/m2?next=*** fail",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q)\n = %q\nwant %q", in, got, want)
		}
	}
	for v, want := range map[string]bool{
		"https://cdn.example/m2?token=S3CR3T1":         true,
		"https%3A%2F%2Fu%3AS3CR3T1%40cdn.example%2Fm2": true,
		"https://u:S3CR3T1@cdn.example/m2":             true,
		"https://cdn.example/m2?x=1":                   false,
		"plain":                                        false,
	} {
		if got := NestedCredentials(v); got != want {
			t.Errorf("NestedCredentials(%q) = %v", v, got)
		}
	}
}

// Nested and encoded URLs in a query take time linear in their length:
// decoding each value again inside the next took exponential time.
func TestNestedURLInQueryLinear(t *testing.T) {
	in := "GET https://repo.example/m2?n=" + strings.Repeat("%3A//?a=", 2000) + "%" + strings.Repeat("25", 60) +
		" https://repo.example/m2?n=" + strings.Repeat("https://x.example/?a=", 2000) + "https://y.example/?token=S3CR3T1"
	done := make(chan string, 1)
	go func() { done <- Text(in) }()
	select {
	case got := <-done:
		if strings.Contains(got, "S3CR3T1") {
			t.Errorf("token kept: %.200q", got[len(got)-200:])
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Text takes more than 10s")
	}
	// Deeper than four URLs, a value with credentials is masked whole.
	deep := "https://repo.example/m2?n=" + strings.Repeat("https://x.example/?a=", 6) + "https://y.example/?token=S3CR3T1"
	if got := Text(deep); strings.Contains(got, "S3CR3T1") {
		t.Errorf("deep: %q", got)
	}
}

// FuzzProperties checks that the value of a password-like -D option never
// survives Text, whatever it holds, after text without quotes, or after a
// quote that opens the option.
func FuzzProperties(f *testing.F) {
	f.Add("Picked up JAVA_TOOL_OPTIONS: ", "https.proxyPassword", `pa"ss w'd`, " -Da=b")
	f.Add("", "gpr.token", "x", "")
	f.Add(`"`, "token", " ", "0")
	f.Add(`"-D `, "token", " ", "0")
	f.Add("'", `p.pass"word"`, `a "b`, " -Da=b")
	f.Fuzz(func(t *testing.T, before, name, value, after string) {
		const marker = "S3CR3T"
		low := strings.ToLower(name)
		if strings.ContainsAny(value, "\n\r") || strings.ContainsAny(name, " \t\n\r\f\v\"'=") ||
			strings.Contains(before+name+after, marker) || before != "" && !strings.ContainsAny(before[len(before)-1:], " \t\"'") ||
			!strings.Contains(low, "password") && !strings.Contains(low, "token") && !strings.Contains(low, "secret") {
			t.Skip()
		}
		// The value as one option: quoted, or without spaces and quotes.
		bare := strings.Map(func(r rune) rune {
			if strings.ContainsRune(" \t\f\v\"'", r) {
				return -1
			}
			return r
		}, value)
		// A quote that before leaves open (one that opens the option)
		// closes at the first such quote in the value, as the JVM reads it:
		// what follows is no longer the value, so forms with that quote
		// are left out, and the value has none.
		var open string
		for i, c := range before {
			switch {
			case c == '\n' || c == '\r':
				// Outside a JVM startup line, each line is read alone.
				open = ""
			case open != "" && string(c) == open:
				open = ""
				if i == len(before)-1 {
					// It closes a quote and joins the option to what
					// came before it: no option the JVM reads.
					t.Skip()
				}
			case open == "" && (c == '"' || c == '\''):
				open = string(c)
			}
		}
		if open != "" && before[len(before)-1:] != open {
			// A quote opened earlier and still open: the option does not
			// start the JVM's option there.
			t.Skip()
		}
		if open != "" {
			value = strings.ReplaceAll(value, open, "")
		}
		dq, sq := strings.ReplaceAll(value, `"`, ""), strings.ReplaceAll(value, "'", "")
		var forms []string
		for _, v := range []string{marker + bare + marker, `"` + marker + dq + marker + `"`, "'" + marker + sq + marker + "'",
			marker + `"` + dq + `"` + marker, marker + bare + `'` + sq + `'` + marker} {
			if open == "" || !strings.Contains(v, open) {
				forms = append(forms, v)
			}
		}
		for _, jvm := range []bool{false, true} {
			prefix := ""
			if jvm && strings.ContainsAny(before, "\n\r") {
				// The JVM reads before's quotes across lines (they were
				// read a line at a time above), and a line of the startup
				// record that holds no option cannot be told from the
				// output that follows it, nor one that reads as a message
				// ("warning: -D..."): known limits. The last line holds
				// the option.
				lines := strings.Split(strings.ReplaceAll(before, "\r", "\n"), "\n")
				last := len(lines) - 1
				if strings.ContainsAny(before, `"'`) || slices.ContainsFunc(lines[1:last], func(l string) bool {
					return strings.Trim(l, " \t\f\v") != "" && !optionLine(l)
				}) || strings.Trim(lines[last], " \t\f\v") != "" && !optionLine(lines[last]+"-Dx") {
					continue
				}
			}
			if jvm {
				// A startup line, whose quoted values go on across lines: a
				// quote the value opens, or the quote before the option. (A
				// quote before the option that the value closes leaves its
				// own quote open: the JVM refuses that, and reads no value
				// on the next line; so does a quote earlier in before. An
				// option on a later line of the startup line, after a line
				// break outside quotes, is read as other text: a known
				// limit.)
				prefix = "Picked up JAVA_TOOL_OPTIONS: "
				switch open := before[max(len(before)-1, 0):]; {
				case strings.ContainsAny(before[:max(len(before)-1, 0)], `"'`):
				case open == `"` || open == "'":
					v := strings.ReplaceAll(value, open, "")
					forms = append(forms, marker+v+"\n"+v+marker+open)
				default:
					forms = append(forms, `"`+marker+dq+"\n"+dq+marker+`"`, marker+"'"+sq+"\r\n"+marker+"'")
				}
			}
			for _, v := range forms {
				s := prefix + before + "-D" + name + "=" + v + after
				got := Text(s)
				if strings.Contains(got, marker) {
					t.Fatalf("Text(%q) = %q keeps the value", s, got)
				}
				if again := Text(got); again != got {
					t.Fatalf("Text(%q) = %q, but Text of that is %q", s, got, again)
				}
			}
		}
	})
}

// userinfoChars are the characters RFC 3986 allows in userinfo, unescaped:
// unreserved, sub-delims, ":" and the "%" of a percent escape.
const userinfoChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~!$&'()*+,;=:%"

// FuzzUserinfo checks that a user and password made of the characters RFC
// 3986 allows in userinfo never survive Text, wherever the URL stands:
// alone, in quotes, in brackets, as maven(...) or at the end of a line.
// Markers at both ends of the password catch a prefix and a suffix left
// behind.
func FuzzUserinfo(f *testing.F) {
	f.Add([]byte("user"), []byte("pa'ss"), uint8(0))
	f.Add([]byte(""), []byte("!$&'()*+,;=:"), uint8(3))
	f.Add([]byte("u%40x"), []byte("%41:b'"), uint8(5))
	f.Fuzz(func(t *testing.T, user, pass []byte, wrap uint8) {
		valid := func(b []byte) string {
			s := make([]byte, len(b))
			for i, c := range b {
				if s[i] = c; !strings.ContainsRune(userinfoChars, rune(c)) {
					s[i] = userinfoChars[int(c)%len(userinfoChars)]
				}
			}
			return string(s)
		}
		const head, tail = "HEADMARK", "TAILMARK"
		url := "https://" + valid(user) + ":" + head + valid(pass) + tail + "@repo.example/m2"
		wraps := []string{"%s", `"%s"`, "'%s'", "(%s)", "<%s>", "maven(%s)", "see %s and a@b.example", "[%s]", "'%s',"}
		s := strings.Replace(wraps[int(wrap)%len(wraps)], "%s", url, 1)
		got := Text(s)
		if strings.Contains(got, head) || strings.Contains(got, tail) || HasUserinfo(got) {
			t.Fatalf("Text(%q) = %q keeps the password", s, got)
		}
		if !strings.Contains(got, "repo.example/m2") {
			t.Fatalf("Text(%q) = %q loses the host", s, got)
		}
		if again := Text(got); again != got {
			t.Fatalf("Text(%q) = %q, but Text of that is %q", s, got, again)
		}
	})
}

// SplitUserinfo finds the user information net/url reads and keeps the rest
// of the URL as written.
func TestSplitUserinfo(t *testing.T) {
	for _, tc := range []struct {
		in, bare, user, pass string
		ok                   bool
	}{
		{"https://u%40x:p%2Fy@host/m2", "https://host/m2", "u%40x", "p%2Fy", true},
		{"https://u:p@ss@host/m2?q=a@b#f@g", "https://host/m2?q=a@b#f@g", "u", "p@ss", true},
		{"https://user@host", "https://host", "user", "", true},
		{"https://u:a:b@host:8443", "https://host:8443", "u", "a:b", true},
		{"//tok@host/m2", "//host/m2", "tok", "", true},
		{"HTTP://@host/", "HTTP://host/", "", "", true},
		{"https://host/m2@x", "https://host/m2@x", "", "", false},
		{"https://host?u@x", "https://host?u@x", "", "", false},
		{"mvn:https://u@host/m2", "mvn:https://u@host/m2", "", "", false},
		{"1x://u@host", "1x://u@host", "", "", false},
		{"host/u@x", "host/u@x", "", "", false},
	} {
		bare, user, pass, ok := SplitUserinfo(tc.in)
		if bare != tc.bare || user != tc.user || pass != tc.pass || ok != tc.ok {
			t.Errorf("SplitUserinfo(%q) = %q %q %q %v", tc.in, bare, user, pass, ok)
		}
		// net/url agrees on what is user information.
		if u, err := url.Parse(tc.in); err == nil && (u.User != nil) != tc.ok {
			t.Errorf("%q: net/url reads user information %v", tc.in, u.User)
		}
	}
}

// The scheme stays as the build writes it, userinfo still dropped (#120).
func TestRepositoryURL(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{" HTTP://u:p@Repo.Example:8080/m2/ ", "HTTP://Repo.Example:8080/m2/"},
		{"Https://repo.example/m2", "Https://repo.example/m2"},
		{"https://repo.example/m2", "https://repo.example/m2"},
	} {
		u, err := Repository(tc.raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := RepositoryURL(tc.raw, u); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.raw, got, tc.want)
		}
	}
}

// The value of a session or credential parameter in a URL's path is
// masked, and nothing else of the path (#293).
func TestPathCredentials(t *testing.T) {
	for in, want := range map[string]string{
		"https://repo.example/x/;jsessionid=abc-1?page=1":        "https://repo.example/x/;jsessionid=***?page=1",
		"https://repo.example/x;JSESSIONID=abc/y;token=t1;v=2/z": "https://repo.example/x;JSESSIONID=***/y;token=***;v=2/z",
		"https://repo.example/x;%74oken=abc#f":                   "https://repo.example/x;%74oken=***#f",
		"'https://repo.example/x;sessionid=abc' failed":          "'https://repo.example/x;sessionid=***' failed",
		"https://repo.example/x;sessionid=it's failed":           "https://repo.example/x;sessionid=*** failed",
		"https://repo.example/a;v=1/b?x=;token=2":                "https://repo.example/a;v=1/b?x=;token=2",
		"a;token=abc":                        "a;token=abc",
		"https://repo.example/x;jsessionid=": "https://repo.example/x;jsessionid=",
	} {
		if got := Text(in); got != want {
			t.Errorf("%q gave %q, want %q", in, got, want)
		}
	}
}

func TestWithoutPathCredentials(t *testing.T) {
	for in, want := range map[string]string{
		"corp": "corp",
		"https://repo.example/m2;jsessionid=A1B2;v=2/x;token=t1": "https://repo.example/m2;jsessionid=;v=2/x;token=",
	} {
		if got := WithoutPathCredentials(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}
