package metadata

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/frikit/jvm-dependency-updates/internal/model"
)

// socksServer is a SOCKS4 and SOCKS5 proxy that records each request (the
// version, the target and the user id or user name with the password's
// length) and connects every one to upstream. With wantUser it asks a
// SOCKS5 client for user/password authentication and accepts only that
// user with an empty password.
func socksServer(t *testing.T, upstream, wantUser string) (string, func() []string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var mu sync.Mutex
	var seen []string
	record := func(s string) { mu.Lock(); seen = append(seen, s); mu.Unlock() }
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				v, _ := r.ReadByte()
				var target string
				switch v {
				case 4:
					head := make([]byte, 7)
					io.ReadFull(r, head)
					id, _ := r.ReadString(0)
					target = net.JoinHostPort(net.IP(head[3:7]).String(), strconv.Itoa(int(binary.BigEndian.Uint16(head[1:3]))))
					record("SOCKS4 " + target + " id=" + strings.TrimSuffix(id, "\x00"))
					c.Write([]byte{0, 90, 0, 0, 0, 0, 0, 0})
				case 5:
					n, _ := r.ReadByte()
					io.ReadFull(r, make([]byte, n))
					if wantUser == "" {
						c.Write([]byte{5, 0})
					} else {
						c.Write([]byte{5, 2})
						head := make([]byte, 2)
						io.ReadFull(r, head)
						name := make([]byte, head[1])
						io.ReadFull(r, name)
						pl, _ := r.ReadByte()
						io.ReadFull(r, make([]byte, pl))
						record(fmt.Sprintf("SOCKS5 auth user=%s password-length=%d", name, pl))
						if string(name) != wantUser || pl != 0 {
							c.Write([]byte{1, 1})
							return
						}
						c.Write([]byte{1, 0})
					}
					req := make([]byte, 4)
					io.ReadFull(r, req)
					host := ""
					switch req[3] {
					case 1:
						b := make([]byte, 4)
						io.ReadFull(r, b)
						host = net.IP(b).String()
					case 3:
						l, _ := r.ReadByte()
						b := make([]byte, l)
						io.ReadFull(r, b)
						host = string(b)
					}
					pb := make([]byte, 2)
					io.ReadFull(r, pb)
					target = net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(pb))))
					record("SOCKS5 " + target)
					c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				default:
					return
				}
				up, err := net.Dial("tcp", upstream)
				if err != nil {
					return
				}
				defer up.Close()
				go io.Copy(up, r)
				io.Copy(c, up)
			}()
		}
	}()
	return l.Addr().String(), func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), seen...) }
}

// Lookups through SOCKS proxies, end to end: the JVM properties come from
// the build tool's JVM, as the Gradle and sbt exporters report them.
func TestClientUsesSOCKS(t *testing.T) {
	clearProxyEnv(t)
	savedUser, savedLookup := socksUserName, lookupIP
	t.Cleanup(func() { socksUserName, lookupIP = savedUser, savedLookup })
	socksUserName = func() string { return "tester" }
	resolvable := true
	lookupIP = func(_ context.Context, _, host string) ([]net.IP, error) {
		if host == "repo.example.invalid" && resolvable {
			return []net.IP{net.ParseIP("2001:db8::1"), net.ParseIP("10.9.8.7")}, nil
		}
		return nil, fmt.Errorf("no such host %s", host)
	}
	repo := model.Repository{ID: "corp", URL: "http://repo.example.invalid/maven"}
	for _, tc := range []struct {
		name     string
		tool     string
		props    func(httpProxy, socks string) model.JVMProperties
		wantUser string // the SOCKS5 proxy asks for this user
		// unresolved makes the repository's host unknown to the resolver.
		unresolved bool
		socks      []string // what the SOCKS proxy saw
		http       []string // what the HTTP proxy saw
		err        string   // the lookup fails with this text
	}{
		{name: "SOCKS5 sends the IPv4 address", tool: "sbt",
			props: func(_, socks string) model.JVMProperties {
				return model.JVMProperties{"socksProxyHost": host(socks), "socksProxyPort": port(socks)}
			},
			socks: []string{"SOCKS5 10.9.8.7:80"}, http: []string{"GET /maven/g/a/maven-metadata.xml"}},
		{name: "SOCKS5 sends a host it cannot resolve by name", tool: "sbt",
			props: func(_, socks string) model.JVMProperties {
				return model.JVMProperties{"socksProxyHost": host(socks), "socksProxyPort": port(socks)}
			},
			unresolved: true,
			socks:      []string{"SOCKS5 repo.example.invalid:80"}, http: []string{"GET /maven/g/a/maven-metadata.xml"}},
		{name: "SOCKS4 resolves to IPv4 and sends the user id", tool: "gradle",
			props: func(_, socks string) model.JVMProperties {
				return model.JVMProperties{"socksProxyHost": host(socks), "socksProxyPort": port(socks), "socksProxyVersion": "4"}
			},
			socks: []string{"SOCKS4 10.9.8.7:80 id=tester"}, http: []string{"GET /maven/g/a/maven-metadata.xml"}},
		{name: "SOCKS4 sends -Duser.name as the user id", tool: "sbt",
			props: func(_, socks string) model.JVMProperties {
				return model.JVMProperties{"socksProxyHost": host(socks), "socksProxyPort": port(socks), "socksProxyVersion": "4", "user.name": "bob"}
			},
			socks: []string{"SOCKS4 10.9.8.7:80 id=bob"}, http: []string{"GET /maven/g/a/maven-metadata.xml"}},
		{name: "SOCKS5 authentication with -Duser.name", tool: "gradle",
			props: func(_, socks string) model.JVMProperties {
				return model.JVMProperties{"socksProxyHost": host(socks), "socksProxyPort": port(socks), "user.name": "bob"}
			},
			wantUser: "bob",
			socks:    []string{"SOCKS5 auth user=bob password-length=0", "SOCKS5 10.9.8.7:80"}, http: []string{"GET /maven/g/a/maven-metadata.xml"}},
		{name: "SOCKS5 authentication: the user name, never java.net.socks.password", tool: "sbt",
			props: func(_, socks string) model.JVMProperties {
				return model.JVMProperties{"socksProxyHost": host(socks), "socksProxyPort": port(socks), "java.net.socks.username": "alice", "java.net.socks.password": "pw-secret"}
			},
			wantUser: "tester",
			socks:    []string{"SOCKS5 auth user=tester password-length=0", "SOCKS5 10.9.8.7:80"}, http: []string{"GET /maven/g/a/maven-metadata.xml"}},
		{name: "SOCKS5 authentication refused", tool: "sbt",
			props: func(_, socks string) model.JVMProperties {
				return model.JVMProperties{"socksProxyHost": host(socks), "socksProxyPort": port(socks), "java.net.socks.password": "pw-secret"}
			},
			wantUser: "alice",
			socks:    []string{"SOCKS5 auth user=tester password-length=0"},
			err:      "SOCKS5 authentication failed"},
		{name: "Gradle reaches the HTTP proxy through SOCKS", tool: "gradle",
			props: func(httpProxy, socks string) model.JVMProperties {
				return model.JVMProperties{"http.proxyHost": host(httpProxy), "http.proxyPort": port(httpProxy), "http.nonProxyHosts": "", "socksProxyHost": host(socks), "socksProxyPort": port(socks), "socksNonProxyHosts": ""}
			},
			socks: []string{"SOCKS5 HTTP"},
			http:  []string{"GET http://repo.example.invalid/maven/g/a/maven-metadata.xml"}},
		{name: "coursier reaches the HTTP proxy directly", tool: "sbt",
			props: func(httpProxy, socks string) model.JVMProperties {
				return model.JVMProperties{"http.proxyHost": host(httpProxy), "http.proxyPort": port(httpProxy), "http.nonProxyHosts": "", "socksProxyHost": host(socks), "socksProxyPort": port(socks), "socksNonProxyHosts": ""}
			},
			http: []string{"GET http://repo.example.invalid/maven/g/a/maven-metadata.xml"}},
		{name: "a host the HTTP proxy skips goes through SOCKS", tool: "sbt",
			props: func(httpProxy, socks string) model.JVMProperties {
				return model.JVMProperties{"http.proxyHost": host(httpProxy), "http.proxyPort": port(httpProxy), "http.nonProxyHosts": "*.invalid", "socksProxyHost": host(socks), "socksProxyPort": port(socks)}
			},
			socks: []string{"SOCKS5 10.9.8.7:80"}, http: []string{"GET /maven/g/a/maven-metadata.xml"}},
		{name: "a port out of range fails, naming it", tool: "sbt",
			props: func(httpProxy, _ string) model.JVMProperties {
				return model.JVMProperties{"http.proxyHost": host(httpProxy), "http.proxyPort": "99999"}
			},
			err: "-Dhttp.proxyPort=99999 (sbt's JVM) is out of range, so the JVM fails every request through that proxy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolvable = !tc.unresolved
			p, seenHTTP := proxyServer(t, http.StatusOK)
			hp := strings.TrimPrefix(p.URL, "http://")
			s, seenSOCKS := socksServer(t, hp, tc.wantUser)
			props := tc.props(hp, s)
			c := NewClient(Options{HomeDir: t.TempDir(), Tool: tc.tool, ProjectDir: t.TempDir(), Build: &model.BuildConfig{ProxyProperties: props}})
			vs, err := c.Versions(context.Background(), repo, "g", "a")
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Errorf("error %v, want %q", err, tc.err)
				}
			} else if err != nil || len(vs) != 2 {
				t.Fatalf("versions %v, %v", vs, err)
			}
			if err != nil && strings.Contains(err.Error(), "pw-secret") {
				t.Errorf("secret in %v", err)
			}
			socks := seenSOCKS()
			// The HTTP proxy's address is random; SOCKS5 HTTP stands for it.
			for i, v := range socks {
				socks[i] = strings.Replace(v, hp, "HTTP", 1)
			}
			if strings.Join(socks, "|") != strings.Join(tc.socks, "|") {
				t.Errorf("SOCKS proxy saw %q, want %q", socks, tc.socks)
			}
			if strings.Join(*seenHTTP, "|") != strings.Join(tc.http, "|") {
				t.Errorf("HTTP proxy saw %q, want %q", *seenHTTP, tc.http)
			}
		})
	}
}

func host(addr string) string { h, _, _ := net.SplitHostPort(addr); return h }
func port(addr string) string { _, p, _ := net.SplitHostPort(addr); return p }

// A SOCKS4 proxy needs an IPv4 address, as in the JDK; a dead SOCKS proxy
// is named in the error.
func TestSOCKSErrors(t *testing.T) {
	clearProxyEnv(t)
	saved := lookupIP
	t.Cleanup(func() { lookupIP = saved })
	lookupIP = func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("2001:db8::1")}, nil
	}
	s, _ := socksServer(t, "127.0.0.1:1", "")
	repo := model.Repository{ID: "corp", URL: "http://repo.example.invalid/maven"}
	c := NewClient(Options{HomeDir: t.TempDir(), Tool: "sbt", Build: &model.BuildConfig{ProxyProperties: model.JVMProperties{"socksProxyHost": host(s), "socksProxyPort": port(s), "socksProxyVersion": "4"}}})
	if _, err := c.Versions(context.Background(), repo, "g", "a"); err == nil || !strings.Contains(err.Error(), "SOCKS4 needs an IPv4 address for repo.example.invalid") || !strings.Contains(err.Error(), "through SOCKS4 proxy "+s+" from -DsocksProxyHost (sbt's JVM)") {
		t.Errorf("error %v", err)
	}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := l.Addr().String()
	l.Close()
	c = NewClient(Options{HomeDir: t.TempDir(), Tool: "sbt", Build: &model.BuildConfig{ProxyProperties: model.JVMProperties{"socksProxyHost": host(dead), "socksProxyPort": port(dead)}}})
	if _, err := c.Versions(context.Background(), repo, "g", "a"); err == nil || !strings.Contains(err.Error(), "through SOCKS proxy "+dead) {
		t.Errorf("error %v", err)
	}
}

// The SOCKS5 handshake as the JDK does it, against canned replies.
func TestSOCKS5Replies(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply []byte
		err   string
	}{
		{"no acceptable method", []byte{5, 0xff}, "accepts no method"},
		{"not SOCKS5, closed", []byte{4, 0}, "not a SOCKS5 proxy, and SOCKS4 failed: EOF"},
		{"connect refused", []byte{5, 0, 5, 5, 0, 1}, "connection refused"},
		{"bound to a name", []byte{5, 0, 5, 0, 0, 3, 4, 'h', 'o', 's', 't', 0, 80}, ""},
		{"bound to IPv6", append([]byte{5, 0, 5, 0, 0, 4}, make([]byte, 18)...), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			go func() {
				io.Copy(io.Discard, server)
			}()
			// Replies are read from a separate pipe direction.
			c := &scripted{Conn: client, r: strings.NewReader(string(tc.reply))}
			err := socks5Connect(context.Background(), c, "10.1.2.3", 443, "tester")
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
			client.Close()
			server.Close()
		})
	}
}

// A proxy that answers the SOCKS5 greeting with another version gets a
// SOCKS4 request on the same connection, as the JDK sends it (JDK 17 and 21
// SocksSocketImpl; checked with JDK 21 against a SOCKS4-only proxy, which
// saw the SOCKS4 request after its 2-byte answer).
func TestSOCKS5FallsBackToSOCKS4(t *testing.T) {
	greeting := []byte{5, 2, 0, 2}
	request := []byte{4, 1, 0, 80, 10, 1, 2, 3, 'b', 'o', 'b', 0}
	for _, tc := range []struct {
		name  string
		reply []byte
		sent  []byte
		err   string
	}{
		{"SOCKS4 proxy accepts", []byte{0, 90, 0, 90, 0, 0, 0, 0, 0, 0}, append(slices.Clone(greeting), request...), ""},
		{"SOCKS4 proxy rejects", []byte{0, 91, 0, 91, 0, 0, 0, 0, 0, 0}, append(slices.Clone(greeting), request...), "not a SOCKS5 proxy, and SOCKS4 failed: SOCKS4 request rejected"},
		{"no answer to the greeting: no fallback", []byte{0}, greeting, "unexpected EOF"},
		{"SOCKS5 answer: no fallback", []byte{5, 0xff}, greeting, "accepts no method"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &recorder{r: bytes.NewReader(tc.reply)}
			err := socks5Connect(context.Background(), c, "10.1.2.3", 80, "bob")
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
			if !bytes.Equal(c.w.Bytes(), tc.sent) {
				t.Errorf("sent %v, want %v", c.w.Bytes(), tc.sent)
			}
		})
	}
}

// recorder is a connection that reads from r and records what is written.
type recorder struct {
	net.Conn
	r io.Reader
	w bytes.Buffer
}

func (c *recorder) Read(b []byte) (int, error)  { return c.r.Read(b) }
func (c *recorder) Write(b []byte) (int, error) { return c.w.Write(b) }

// scripted is a connection whose reads come from r.
type scripted struct {
	net.Conn
	r io.Reader
}

func (s *scripted) Read(b []byte) (int, error) { return s.r.Read(b) }

func TestLatin1(t *testing.T) {
	if got := string(latin1("aé€")); got != "a\xe9?" {
		t.Errorf("latin1 %q", got)
	}
	if socksUserName() == "" {
		t.Log("no user name on this machine")
	}
	u, _ := url.Parse("socks5://127.0.0.1:1")
	if _, err := dialSOCKS(context.Background(), &net.Dialer{}, u, "no-port"); err == nil {
		t.Error("target without port accepted")
	}
}

// SOCKS4 replies, and SOCKS5 failure codes.
func TestSOCKS4Replies(t *testing.T) {
	for _, tc := range []struct {
		reply []byte
		err   string
	}{
		{[]byte{0, 90, 0, 0, 0, 0, 0, 0}, ""},
		{[]byte{4, 90, 0, 0, 0, 0, 0, 0}, ""},
		{[]byte{0, 91, 0, 0, 0, 0, 0, 0}, "SOCKS4 request rejected"},
		{[]byte{0, 93, 0, 0, 0, 0, 0, 0}, "refused the user id"},
		{[]byte{0, 99, 0, 0, 0, 0, 0, 0}, "SOCKS4 reply 99"},
		{[]byte{5, 90, 0, 0, 0, 0, 0, 0}, "not a SOCKS4 reply"},
		{[]byte{0, 90}, "EOF"},
	} {
		client, server := net.Pipe()
		go io.Copy(io.Discard, server)
		err := socks4Connect(context.Background(), &scripted{Conn: client, r: strings.NewReader(string(tc.reply))}, "10.1.2.3", 80, "tester")
		if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("reply %v: error %v, want %q", tc.reply, err, tc.err)
		}
		client.Close()
		server.Close()
	}
	if err := socks4Connect(context.Background(), nil, "::1", 80, "tester"); err == nil || !strings.Contains(err.Error(), "IPv4") {
		t.Errorf("IPv6 literal: %v", err)
	}
	for code, want := range map[byte]string{1: "general failure", 2: "not allowed", 3: "network unreachable", 4: "host unreachable", 6: "TTL expired", 9: "reply 9"} {
		if got := socks5Reply(code); !strings.Contains(got, want) {
			t.Errorf("socks5Reply(%d) = %q", code, got)
		}
	}
}
