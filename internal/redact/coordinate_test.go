package redact

import "testing"

// A user name without a password that is an ordinary word stays in a marked
// coordinate and is masked anywhere else; every other secret is masked in a
// marked coordinate too (#213).
func TestCoordinate(t *testing.T) {
	mark := func(parts ...string) string {
		refs := make([]*string, len(parts))
		for i := range parts {
			refs[i] = &parts[i]
		}
		Coordinate(refs...)
		s := parts[0]
		for _, p := range parts[1:] {
			s += ":" + p
		}
		return s
	}
	for _, tc := range []struct {
		name  string
		learn func()
		parts []string
		want  string
	}{
		{"a user", func() { Credentials("jenkins", "") }, []string{"io.jenkins.plugins", "jenkinsfile-api_2.13", "1.0-jenkins+2"}, "io.jenkins.plugins:jenkinsfile-api_2.13:1.0-jenkins+2"},
		{"a user of two words", func() { Credentials("corp-deployer", "") }, []string{"com.corp-deployer"}, "com.corp-deployer"},
		{"the group is the user", func() { Credentials("jenkins", "") }, []string{"jenkins", "jenkins"}, "jenkins:jenkins"},
		// It may be a token.
		{"with a digit", func() { Credentials("jenkins2", "") }, []string{"io.jenkins2", "a"}, "io.***:a"},
		{"with an upper-case letter", func() { Credentials("jenkinsCi", "") }, []string{"io.jenkinsCi", "a"}, "io.***:a"},
		// A secret of another kind, whichever comes first.
		{"a password too", func() { Credentials("jenkins", ""); Credentials("u", "jenkins") }, []string{"io.jenkins"}, "io.***"},
		{"a password first", func() { Secret("jenkins"); Credentials("jenkins", "") }, []string{"io.jenkins"}, "io.***"},
		{"a longer password", func() { Credentials("jenkins", ""); Secret("io.jenkins.x") }, []string{"io.jenkins.x"}, "***"},
		{"a password over two parts", func() { Credentials("jenkins", ""); Secret("jenkins:s3") }, []string{"io.jenkins", "s3"}, "io.***"},
		// What only looks like a coordinate: a URL cut at its colons.
		{"a URL", func() { Credentials("jenkins", "") }, []string{"https", "//jenkins@repo.example/lib.jar"}, "https://***@repo.example/lib.jar"},
		{"a URL and a group", func() { Credentials("jenkins", "") }, []string{"jenkins", "x@repo.example"}, "***:x@repo.example"},
		{"a query", func() { Credentials("jenkins", "") }, []string{"1.0?user=jenkins"}, "1.0?user=***"},
	} {
		ForgetSecrets()
		tc.learn()
		s := mark(tc.parts...)
		const text = " é\U0001F600 for jenkins and https://jenkins@repo.example/"
		if got := Shown(Values(s)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		// Twice, as a Markdown cell and then the report, and in JSON.
		if got := Shown(Values(Values(s))); got != tc.want {
			t.Errorf("%s, twice: %q, want %q", tc.name, got, tc.want)
		}
		if got := Shown(string(JSON([]byte(`{"g":"` + s + `"}`)))); got != `{"g":"`+tc.want+`"}` {
			t.Errorf("%s, JSON: %s", tc.name, got)
		}
		if tc.name == "a user" {
			if got, want := Shown(Values(s+text)), tc.want+" é\U0001F600 for *** and https://***@repo.example/"; got != want {
				t.Errorf("%q, want %q", got, want)
			}
		}
	}
	ForgetSecrets()
	t.Cleanup(ForgetSecrets)
	if got := mark("io.jenkins"); got != "io.jenkins" {
		t.Errorf("nothing known: %q", got)
	}
}

// The words of a repository's ID, URL and content filter stay when they hold
// the user of a credential without a password; any other secret in them, the
// query and what may be user information are masked (#223).
func TestRepositoryText(t *testing.T) {
	ForgetSecrets()
	t.Cleanup(ForgetSecrets)
	Credentials("jenkins", "")
	Credentials("Tok3nUser", "")
	Credentials("deployer", "s3cretword")
	for s, want := range map[string]string{
		"jenkins-releases": "jenkins-releases",
		"jenkins releases": "jenkins releases",
		"https://repo.jenkins-ci.example:8443/jenkins/m2/": "https://repo.jenkins-ci.example:8443/jenkins/m2/",
		"https://repo.example/m2?as=jenkins#jenkins":       "https://repo.example/m2?as=***#***",
		"https://jenkins@repo.example/jenkins":             "https://***@repo.example/***",
		"https://repo.example/Tok3nUser/jenkins/":          "https://repo.example/***/jenkins/",
		"https://repo.example/s3cretword/jenkins/":         "https://repo.example/***/jenkins/",
		`io\.jenkins\..*`: `io\.jenkins\..*`,
		"plain":           "plain",
	} {
		got := s
		RepositoryText(&got)
		if got = Shown(Values(got)); got != want {
			t.Errorf("%s: %s, want %s", s, got, want)
		}
	}
}

// A path keeps a user name that is an ordinary word, also with an @ in it,
// but for the word right before the @ (#229).
func TestPath(t *testing.T) {
	ForgetSecrets()
	t.Cleanup(ForgetSecrets)
	Credentials("jenkins", "")
	Credentials("Tok3nUser", "")
	Credentials("deployer", "s3cretword")
	for s, want := range map[string]string{
		"/var/lib/jenkins/workspace/app@2":       "/var/lib/jenkins/workspace/app@2",
		"/home/jenkins@corp/jenkins":             "/home/***@corp/jenkins",
		`C:\Users\jenkins\app@2\@tmp`:            `C:\Users\jenkins\app@2\@tmp`,
		"/home/jenkins/s3cretword@2/x":           "/home/jenkins/***@2/x",
		"/home/Tok3nUser/jenkins":                "/home/***/jenkins",
		"https://jenkins@repo.example/a":         "https://***@repo.example/a",
		"https://repo.example/jenkins?q=jenkins": "https://repo.example/jenkins?q=***",
		"/srv/app@2":                             "/srv/app@2",
	} {
		got := s
		Path(&got)
		if got = Shown(Values(got)); got != want {
			t.Errorf("%s: %s, want %s", s, got, want)
		}
	}
}
