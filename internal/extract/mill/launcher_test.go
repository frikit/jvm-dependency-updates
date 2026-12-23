package mill

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/extract"
)

// launcherVersion is the version of Mill's launcher script that
// versionedMill runs, as CI installs it.
const launcherVersion = "1.4.1"

// launcherSums are the SHA-256 sums of that script on Maven Central, by its
// extension: a mill on PATH with the same sum is that script, whatever it
// calls itself. Change them with launcherVersion.
var launcherSums = map[string]string{
	"sh":  "a6d3202729b62f8ecaafa5757ee58a8053d0120502d947003fa2c540c45de724",
	"bat": "b4bd0236d10bf8ebb5987ba026b80d1bb04501bbd2e0a93b44cfe9c566b1a298",
}

// versionedMill runs the Mill of version in its tests: it sets MILL_VERSION
// and returns Mill's own launcher script (mill.bat on Windows), which runs
// that version, downloaded here when it is not there yet (installMill). The mill on PATH may run its own version whatever
// MILL_VERSION or the build pins (Homebrew's does), and the tests that need
// another version would then not test it (#99).
func versionedMill(t *testing.T, version string) string {
	t.Helper()
	t.Setenv("MILL_VERSION", version)
	data, err := millLauncher()
	if err != nil {
		t.Fatalf("Mill's launcher script: %v", err)
	}
	launcher := filepath.Join(t.TempDir(), "mill."+launcherExt())
	if err := os.WriteFile(launcher, data, 0o755); err != nil {
		t.Fatal(err)
	}
	installed, ok := installedMills[version]
	if !ok {
		installed = installMill(t, launcher)
		installedMills[version] = installed
	}
	if installed != nil {
		t.Fatalf("Mill %s: %v", version, installed)
	}
	return launcher
}

// installedMills are the results of installMill by version, one for all
// tests of this process.
var installedMills = map[string]error{}

// installMill puts the Mill that launcher would download where it looks for
// it: the script downloads it with a single try, which a rate limit fails
// (#199). The script itself says what it would download, and to where; when
// that cannot be told, it is left to download.
func installMill(t *testing.T, launcher string) error {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := extract.Command(ctx, t.TempDir(), launcher)
	cmd.Env = append(cmd.Environ(), "MILL_TEST_DRY_RUN_LAUNCHER_SCRIPT=1")
	out, err := cmd.Output()
	if err != nil {
		t.Logf("the launcher script does not say what it downloads: %v", err)
		return nil
	}
	url, path, ok := strings.Cut(strings.ReplaceAll(strings.TrimSpace(string(out)), "\r\n", "\n"), "\n")
	if path = strings.TrimSpace(path); !ok || !strings.HasPrefix(url, "https://") || !filepath.IsAbs(path) {
		t.Logf("the launcher script says %q, want what it downloads and to where", out)
		return nil
	}
	return install(strings.TrimSpace(url), path, time.Sleep)
}

// install downloads the program at url to path, unless one is there.
func install(url, path string, sleep func(time.Duration)) error {
	there := func() bool {
		fi, err := os.Stat(path)
		return err == nil && fi.Size() > 0
	}
	if there() {
		return nil
	}
	data, err := fetchRetrying(url, sleep)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Whole at once: the tests of another package may run Mill meanwhile.
	f, err := os.CreateTemp(filepath.Dir(path), "jvmup-test-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Chmod(f.Name(), 0o755)
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil && there() {
		// Windows does not replace the Mill that is there and runs.
		return nil
	}
	return err
}

func launcherExt() string {
	if runtime.GOOS == "windows" {
		return "bat"
	}
	return "sh"
}

// millLauncher is Mill's launcher script, one for all tests of this process:
// the mill on PATH when it is that script, as on CI, else fetched from Maven
// Central, once also when that fails. Fetched by each test, a rate limit
// failed them all (#199).
var millLauncher = sync.OnceValues(func() ([]byte, error) {
	ext := launcherExt()
	name := "mill"
	if ext == "bat" {
		name = "mill.bat"
	}
	if data := installedLauncher(name, launcherSums[ext]); data != nil {
		return data, nil
	}
	url := "https://repo1.maven.org/maven2/com/lihaoyi/mill-dist/" + launcherVersion + "/mill-dist-" + launcherVersion + "-mill." + ext
	data, err := fetchRetrying(url, time.Sleep)
	if err == nil && sha256Hex(data) != launcherSums[ext] {
		err = fmt.Errorf("%s: SHA-256 %s, want %s", url, sha256Hex(data), launcherSums[ext])
	}
	return data, err
})

// installedLauncher is the file name on PATH when its SHA-256 is sum, else
// nil.
func installedLauncher(name, sum string) []byte {
	path, err := exec.LookPath(name)
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil || sha256Hex(data) != sum {
		return nil
	}
	return data
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// fetchWaits are the waits before each new try of fetchRetrying, and
// fetchMaxWait is how long it waits in all, also when the server asks for
// longer waits.
var fetchWaits = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 60 * time.Second}

const fetchMaxWait = 5 * time.Minute

// fetchRetrying gets url, again after a failed connection, a 429 or a 5xx:
// after the next of fetchWaits, or what the answer's Retry-After asks for
// when that is longer. It gives up at once when that would take it past
// fetchMaxWait: a try before then would be refused too.
func fetchRetrying(url string, sleep func(time.Duration)) ([]byte, error) {
	var waited time.Duration
	for try := 0; ; try++ {
		data, retry, after, err := fetch(url)
		if err == nil || !retry {
			return data, err
		}
		if try == len(fetchWaits) {
			return nil, fmt.Errorf("%w (%d tries)", err, try+1)
		}
		wait := max(fetchWaits[try], after)
		if waited+wait > fetchMaxWait {
			return nil, fmt.Errorf("%w (%d tries, and the server asks to wait %v)", err, try+1, after)
		}
		sleep(wait)
		waited += wait
	}
}

// fetchClient gives up on a server that does not begin to answer; a Mill is
// some 60 MB, which may take a while.
var fetchClient = func() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = time.Minute
	return &http.Client{Transport: tr}
}()

// fetch gets url. retry reports whether a failure may pass, and after how
// long the server asks to wait.
func fetch(url string) (data []byte, retry bool, after time.Duration, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, 0, err
	}
	resp, err := fetchClient.Do(req)
	if err != nil {
		return nil, true, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		retry = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
		return nil, retry, retryAfter(resp.Header.Get("Retry-After"), time.Now()), fmt.Errorf("%s: %s", url, resp.Status)
	}
	data, err = io.ReadAll(resp.Body)
	return data, err != nil, 0, err
}

// retryAfter is the wait a Retry-After header asks for at now, in seconds
// or as a date, 0 for none.
func retryAfter(header string, now time.Time) time.Duration {
	if s, err := strconv.ParseInt(header, 10, 32); err == nil {
		return max(0, time.Duration(s)*time.Second)
	}
	if at, err := http.ParseTime(header); err == nil {
		return max(0, at.Sub(now))
	}
	return 0
}

func TestFetchRetrying(t *testing.T) {
	type answer struct {
		status int
		after  string
	}
	const s = time.Second
	always := slices.Repeat([]answer{{503, ""}}, 10)
	for _, tc := range []struct {
		name    string
		answers []answer // then 200
		waits   []time.Duration
		err     string
	}{
		{"at once", nil, nil, ""},
		{"a rate limit, then a server error", []answer{{429, ""}, {502, ""}}, []time.Duration{5 * s, 10 * s}, ""},
		{"longer than its own wait", []answer{{429, "90"}, {503, "1"}}, []time.Duration{90 * s, 10 * s}, ""},
		{"longer than it may wait", []answer{{429, ""}, {429, "3600"}}, []time.Duration{5 * s}, "429 Too Many Requests (2 tries, and the server asks to wait 1h0m0s)"},
		{"longer than it may wait in all", []answer{{429, "200"}, {429, "200"}}, []time.Duration{200 * s}, "429 Too Many Requests (2 tries, and the server asks to wait 3m20s)"},
		{"bounded", always, fetchWaits, "503 Service Unavailable (6 tries)"},
		{"no other status", []answer{{404, "1"}}, nil, "404 Not Found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asked++
				if asked <= len(tc.answers) {
					a := tc.answers[asked-1]
					if a.after != "" {
						w.Header().Set("Retry-After", a.after)
					}
					w.WriteHeader(a.status)
					return
				}
				io.WriteString(w, "launcher")
			}))
			defer srv.Close()
			var waits []time.Duration
			data, err := fetchRetrying(srv.URL, func(d time.Duration) { waits = append(waits, d) })
			if tc.err == "" && (err != nil || string(data) != "launcher") || tc.err != "" && (err == nil || !strings.HasSuffix(err.Error(), tc.err)) {
				t.Errorf("got %q, %v, want error %q", data, err, tc.err)
			}
			if !slices.Equal(waits, tc.waits) || asked != len(waits)+1 {
				t.Errorf("asked %d times, waits %v, want %v", asked, waits, tc.waits)
			}
		})
	}
	// A server that is gone is asked again.
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	tries := 0
	if _, err := fetchRetrying(srv.URL, func(time.Duration) { tries++ }); err == nil || tries != len(fetchWaits) {
		t.Errorf("%d waits, error %v", tries, err)
	}
}

// A Mill is downloaded to where the launcher script looks for it, whole and
// once, also after a rate limit.
func TestInstall(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if asked++; asked == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		io.WriteString(w, "a mill")
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "download", "1.0.6")
	for range 2 {
		if err := install(srv.URL, path, func(time.Duration) {}); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	fi, _ := os.Stat(path)
	if err != nil || string(data) != "a mill" || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o755 || asked != 2 {
		t.Errorf("installed %q, %v (%v), after %d requests, want 2", data, err, fi, asked)
	}
	if des, _ := os.ReadDir(filepath.Dir(path)); len(des) != 1 {
		t.Errorf("left %v", des)
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for header, want := range map[string]time.Duration{
		"": 0, "120": 2 * time.Minute, "-1": 0, "soon": 0,
		"Fri, 02 Jan 2026 03:05:05 GMT": time.Minute,
		"Fri, 02 Jan 2026 03:00:00 GMT": 0,
	} {
		if got := retryAfter(header, now); got != want {
			t.Errorf("%q: %v, want %v", header, got, want)
		}
	}
}

// A mill on PATH stands in for the download only when it is Mill's own
// launcher script, not another one, such as Homebrew's.
func TestInstalledLauncher(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	const script = "the launcher\n"
	sum := sha256Hex([]byte(script))
	name := "mill"
	if runtime.GOOS == "windows" {
		name = "mill.bat"
	}
	if got := installedLauncher(name, sum); got != nil {
		t.Errorf("none installed: %q", got)
	}
	for content, want := range map[string]string{script: script, "exec another mill\n": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := installedLauncher(name, sum); string(got) != want {
			t.Errorf("installed %q: got %q", content, got)
		}
	}
}
