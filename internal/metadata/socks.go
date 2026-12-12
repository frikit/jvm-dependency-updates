package metadata

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"
)

// dialSOCKS connects to target (host:port) through the SOCKS proxy p
// (socks4://[user@]host:port or socks5://[user@]host:port), as the JDK's
// SocksSocketImpl does for the build tool. The user is the JVM's user.name
// when the build tool's JVM options set it (-Duser.name), else the login
// name, as in the JVM:
//
//   - SOCKS4 resolves the host itself, needs an IPv4 address, and sends the
//     user name as the user id; there is no SOCKS4a.
//   - SOCKS5 offers no authentication and user/password; for the latter it
//     sends the user name with an empty password, as the JDK does when no
//     Authenticator answers (java.net.socks.username and
//     java.net.socks.password are not read, despite the JDK's
//     documentation; checked with JDK 21, Gradle 9.9 and sbt 1.13). The
//     JDK resolves the host first and sends its address; only a host it
//     cannot resolve goes to the proxy by name.
//   - A proxy that answers the SOCKS5 greeting with anything but version 5
//     gets a SOCKS4 request on the same connection, as in the JDK 17 and
//     21 sources (checked with JDK 21 against a SOCKS4-only proxy).
func dialSOCKS(ctx context.Context, d *net.Dialer, p *url.URL, target string) (net.Conn, error) {
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("bad port in %s", target)
	}
	conn, err := d.DialContext(ctx, "tcp", p.Host)
	if err != nil {
		return nil, err
	}
	// The handshake stops when the request is canceled or times out.
	if deadline, ok := ctx.Deadline(); ok {
		conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Unix(1, 0)) })
	user := socksUserName()
	if p.User != nil {
		user = p.User.Username()
	}
	if p.Scheme == "socks4" {
		err = socks4Connect(ctx, conn, host, uint16(port), user)
	} else {
		err = socks5Connect(ctx, conn, host, uint16(port), user)
	}
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("SOCKS proxy %s: %w", p.Host, err)
	}
	conn.SetDeadline(time.Time{})
	return conn, nil
}

// lookupIP resolves a host name for SOCKS; tests replace it.
var lookupIP = net.DefaultResolver.LookupIP

// resolve returns the address the JDK connects host to: the first IPv4
// address, else the first one (java.net.preferIPv6Addresses is false by
// default).
func resolve(ctx context.Context, host string) (net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return ip, nil
	}
	ips, err := lookupIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	for _, a := range ips {
		if a.To4() != nil {
			return a, nil
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no address for %s", host)
	}
	return ips[0], nil
}

func socks4Connect(ctx context.Context, conn net.Conn, host string, port uint16, user string) error {
	ip, err := resolve(ctx, host)
	if err != nil {
		return err
	}
	if ip = ip.To4(); ip == nil {
		return fmt.Errorf("SOCKS4 needs an IPv4 address for %s", host)
	}
	req := []byte{4, 1, byte(port >> 8), byte(port)}
	req = append(req, ip...)
	req = append(append(req, latin1(user)...), 0)
	if _, err := conn.Write(req); err != nil {
		return err
	}
	reply := make([]byte, 8)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return err
	}
	if reply[0] != 0 && reply[0] != 4 {
		return errors.New("not a SOCKS4 reply")
	}
	switch reply[1] {
	case 90:
		return nil
	case 91:
		return errors.New("SOCKS4 request rejected")
	case 92, 93:
		return errors.New("SOCKS4 proxy refused the user id")
	}
	return fmt.Errorf("SOCKS4 reply %d", reply[1])
}

func socks5Connect(ctx context.Context, conn net.Conn, host string, port uint16, user string) error {
	if _, err := conn.Write([]byte{5, 2, 0, 2}); err != nil {
		return err
	}
	b := make([]byte, 2)
	if _, err := io.ReadFull(conn, b); err != nil {
		return err
	}
	if b[0] != 5 {
		// The JDK tries SOCKS4 on the same connection before giving up.
		if err := socks4Connect(ctx, conn, host, port, user); err != nil {
			return fmt.Errorf("not a SOCKS5 proxy, and SOCKS4 failed: %w", err)
		}
		return nil
	}
	switch b[1] {
	case 0:
	case 2:
		name := latin1(user)
		if len(name) > 255 {
			return errors.New("user name too long for SOCKS5")
		}
		if _, err := conn.Write(append(append([]byte{1, byte(len(name))}, name...), 0)); err != nil {
			return err
		}
		if _, err := io.ReadFull(conn, b); err != nil {
			return err
		}
		if b[1] != 0 {
			return errors.New("SOCKS5 authentication failed: the JVM, and jvmup, send only the user name, with no password")
		}
	default:
		return errors.New("SOCKS5 proxy accepts no method the JVM offers")
	}
	req := []byte{5, 1, 0}
	if ip, err := resolve(ctx, host); err == nil {
		host = ip.String()
	}
	if ip := net.ParseIP(host); ip == nil {
		if len(host) > 255 {
			return errors.New("host name too long for SOCKS5")
		}
		req = append(append(req, 3, byte(len(host))), host...)
	} else if ip4 := ip.To4(); ip4 != nil {
		req = append(append(req, 1), ip4...)
	} else {
		req = append(append(req, 4), ip.To16()...)
	}
	req = binary.BigEndian.AppendUint16(req, port)
	if _, err := conn.Write(req); err != nil {
		return err
	}
	head := make([]byte, 4)
	if _, err := io.ReadFull(conn, head); err != nil {
		return err
	}
	if head[1] != 0 {
		return fmt.Errorf("SOCKS5 connect failed: %s", socks5Reply(head[1]))
	}
	var n int
	switch head[3] {
	case 1:
		n = 4
	case 4:
		n = 16
	case 3:
		l := make([]byte, 1)
		if _, err := io.ReadFull(conn, l); err != nil {
			return err
		}
		n = int(l[0])
	default:
		return errors.New("bad SOCKS5 reply")
	}
	_, err := io.ReadFull(conn, make([]byte, n+2))
	return err
}

func socks5Reply(code byte) string {
	switch code {
	case 1:
		return "general failure"
	case 2:
		return "not allowed by the proxy's rules"
	case 3:
		return "network unreachable"
	case 4:
		return "host unreachable"
	case 5:
		return "connection refused"
	case 6:
		return "TTL expired"
	}
	return "reply " + strconv.Itoa(int(code))
}

// latin1 encodes s as ISO-8859-1, as the JDK does for SOCKS user names;
// other characters become '?'.
func latin1(s string) []byte {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		if r > 0xff {
			r = '?'
		}
		b = append(b, byte(r))
	}
	return b
}

// socksUserName is the JVM's default user.name, the login name (on Windows
// without the domain). Tests replace it.
var socksUserName = func() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		name := u.Username
		if i := strings.LastIndexByte(name, '\\'); i >= 0 {
			name = name[i+1:]
		}
		return name
	}
	for _, k := range []string{"USER", "USERNAME"} {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}
