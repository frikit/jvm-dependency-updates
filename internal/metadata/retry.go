package metadata

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/frikit/jvm-dependency-updates/internal/version"
)

// retryKind is how the build tool's coursier treats an HTTP status.
type retryKind int

const (
	final     retryKind = iota // the answer
	failed                     // retried after a backoff, for a number of attempts
	throttled                  // a 429 that holds the host off (coursier 2.1.26 and later)
)

// retryPolicy is how the coursier of a build tool's version repeats a
// request that a repository answered with an error worth trying again
// (coursier's Downloader and Retry; checked with Mill 1.0.6, 1.1.0,
// 1.1.10, 1.3.1 and 1.4.1 against a server that logs each request):
//
//   - Mill before 1.1 (coursier 2.1.25-M18 and older): never.
//   - Mill 1.1.0 to 1.1.6 (2.1.25-M23 and M24): a 5xx, after 10 ms, then
//     twice as long each time, without end; jvmup stops after 5 attempts.
//   - Mill 1.1.7 to 1.1.10 (2.1.25-M26): a 429 or 5xx, 5 attempts, after
//     10, 20, 40 and 80 ms or the Retry-After the answer names, up to its
//     maximum (5 s; 1 min with CI set; COURSIER_MAX_HTTP_RETRY_AFTER).
//   - Mill 1.3.0 and later (2.1.26 and later): a 408, 500, 502, 503, 504,
//     522 or 524, 5 attempts, after 1, 2, 4 and 8 s or a Retry-After up to
//     that maximum; a 429 holds the whole host off for its Retry-After or
//     coursier's own pause (1 s, doubled by each 429 that starts a pause, up
//     to 1 min, reset by an answer), whichever is longer, without counting
//     as an attempt, for up to 1 min in all (5 min with CI set;
//     COURSIER_MAX_THROTTLE_WAIT); a Retry-After over the maximum is given
//     up on at once. coursier adds up to a second at random to such a
//     pause; jvmup does not.
//
// An unknown Mill version is taken as a current one. jvmup waits at most
// maxRetryWait per request, and once a host's answers used up a request's
// retries, later requests to that host are sent once, so that a repository
// that is down does not hold every lookup up.
type retryPolicy struct {
	kind          func(status int) retryKind
	attempts      int
	delay         time.Duration // before the second attempt; doubled after
	retryAfter    bool          // a Retry-After sets the delay of a failed attempt
	maxRetryAfter time.Duration
	maxThrottle   time.Duration
	endless       bool   // the tool tries again without end
	tool          string // "Mill 1.4.1", for messages
}

// maxRetryWait bounds how long jvmup waits between the attempts of one
// request: the 1 + 2 + 4 + 8 s of Mill's retries.
const maxRetryWait = 15 * time.Second

// retryPolicyFor returns the policy of the tool's version; nil for none.
func retryPolicyFor(tool, toolVersion string, getenv func(string) string) *retryPolicy {
	if tool != "mill" {
		return nil
	}
	v := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(toolVersion), "-native"), "-jvm")
	before := func(than string) bool { return v != "" && version.Compare(v, than) < 0 }
	name := "Mill"
	if v != "" {
		name += " " + v
	}
	p := &retryPolicy{attempts: 5, delay: 10 * time.Millisecond, tool: name,
		maxRetryAfter: coursierDuration(getenv, "COURSIER_MAX_HTTP_RETRY_AFTER", 5*time.Second, time.Minute),
		maxThrottle:   coursierDuration(getenv, "COURSIER_MAX_THROTTLE_WAIT", time.Minute, 5*time.Minute)}
	serverError := func(status int) retryKind {
		if status/100 == 5 {
			return failed
		}
		return final
	}
	switch {
	case before("1.1.0"):
		return nil
	case before("1.1.7"):
		p.kind, p.endless = serverError, true
	case before("1.3.0"):
		p.retryAfter = true
		p.kind = func(status int) retryKind {
			if status == http.StatusTooManyRequests {
				return failed
			}
			return serverError(status)
		}
	default:
		p.retryAfter, p.delay = true, time.Second
		p.kind = func(status int) retryKind {
			switch status {
			case http.StatusTooManyRequests:
				return throttled
			case http.StatusRequestTimeout, 500, 502, 503, 504, 522, 524:
				return failed
			}
			return final
		}
	}
	return p
}

// coursierDuration is a duration coursier reads from the environment
// variable name, else its default, longer with CI set (CacheEnv). Only
// values Go's time.ParseDuration reads ("90s", "2m") are understood.
func coursierDuration(getenv func(string) string, name string, local, ci time.Duration) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(getenv(name))); err == nil && d >= 0 {
		return d
	}
	if getenv("CI") != "" {
		return ci
	}
	return local
}

// retrier repeats requests as a retryPolicy says, keeping coursier's pause
// for each rate-limited host.
type retrier struct {
	policy *retryPolicy
	sleep  func(ctx context.Context, d time.Duration) error
	now    func() time.Time
	mu     sync.Mutex
	hosts  map[string]*hostState
}

// hostState is coursier's HostThrottle state of a host, and whether a
// request to it used up its retries.
type hostState struct {
	notBefore time.Time
	pause     time.Duration
	tooLong   bool
	gaveUp    bool
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (r *retrier) host(u *url.URL) *hostState {
	key := strings.ToLower(u.Scheme + "://" + u.Host)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hosts == nil {
		r.hosts = map[string]*hostState{}
	}
	h := r.hosts[key]
	if h == nil {
		h = &hostState{pause: time.Second}
		r.hosts[key] = h
	}
	return h
}

// do runs send until its answer is not one to try again, the policy's
// attempts or waits run out, or ctx ends. The note explains a last answer
// that was retried, for the error message.
func (r *retrier) do(ctx context.Context, u *url.URL, send func() (*http.Response, string, error)) (*http.Response, string, error) {
	if r == nil || r.policy == nil {
		return send()
	}
	p, h := r.policy, r.host(u)
	r.mu.Lock()
	gaveUp := h.gaveUp
	r.mu.Unlock()
	attempt, delay := 1, p.delay
	var waited time.Duration
	var deadline time.Time
	for {
		// A host that is holding coursier off gets no request until its
		// pause is over (one it asked too long a pause for gets one, which
		// is given up on).
		r.mu.Lock()
		left, tooLong := h.notBefore.Sub(r.now()), h.tooLong
		r.mu.Unlock()
		if left > 0 && !tooLong && !gaveUp && waited+left <= maxRetryWait {
			if err := r.sleep(ctx, left); err != nil {
				return nil, "", err
			}
			waited += left
		}
		resp, hint, err := send()
		if err != nil {
			return resp, hint, err
		}
		kind := p.kind(resp.StatusCode)
		now := r.now()
		if kind != throttled {
			// The host answers again: coursier's pause starts over, and
			// jvmup retries it again.
			r.mu.Lock()
			h.pause, h.tooLong = time.Second, false
			if kind == final {
				h.gaveUp = false
			}
			r.mu.Unlock()
		}
		if kind == final {
			return resp, hint, nil
		}
		if gaveUp {
			return resp, hint + " (not retried: an earlier request to this host was, without success)", nil
		}
		var wait time.Duration
		note := ""
		switch kind {
		case failed:
			if attempt >= p.attempts {
				note = fmt.Sprintf(" (after %d attempts, as %s makes)", attempt, p.tool)
				if p.endless {
					note = fmt.Sprintf(" (after %d attempts; %s keeps trying)", attempt, p.tool)
				}
				break
			}
			wait = delay
			if ra, ok := retryAfter(resp, now); ok && p.retryAfter {
				wait = min(ra, p.maxRetryAfter)
			}
			delay *= 2
			attempt++
		case throttled:
			ra, hasRA := retryAfter(resp, now)
			r.mu.Lock()
			tooLong := hasRA && ra > p.maxRetryAfter
			if !h.notBefore.After(now) {
				ours := h.pause
				h.pause = min(2*ours, time.Minute)
				h.tooLong = tooLong
				h.notBefore = now.Add(max(ra, ours))
			} else {
				h.tooLong = h.tooLong || tooLong
				if hasRA && now.Add(ra).After(h.notBefore) {
					h.notBefore = now.Add(ra)
				}
			}
			wait, tooLong = h.notBefore.Sub(now), h.tooLong
			r.mu.Unlock()
			if deadline.IsZero() {
				deadline = now.Add(p.maxThrottle)
			}
			switch {
			case tooLong:
				note = fmt.Sprintf(" (the repository asked to wait %v, longer than the %v %s waits)", ra, p.maxRetryAfter, p.tool)
			case now.Add(wait).After(deadline):
				note = fmt.Sprintf(" (rate limited for longer than the %v %s waits)", p.maxThrottle, p.tool)
			}
		}
		if note == "" && waited+wait > maxRetryWait {
			note = fmt.Sprintf(" (jvmup stops retrying after %v; %s would wait longer)", maxRetryWait, p.tool)
		}
		if note != "" {
			r.mu.Lock()
			h.gaveUp = true
			r.mu.Unlock()
			return resp, hint + note, nil
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if err := r.sleep(ctx, wait); err != nil {
			return nil, "", err
		}
		waited += wait
	}
}

// retryAfter reads a Retry-After header: seconds, or an HTTP date.
func retryAfter(resp *http.Response, now time.Time) (time.Duration, bool) {
	v := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n < 0 {
			return 0, false
		}
		return time.Duration(min(n, 1<<30)) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil && !t.Before(now) {
		return t.Sub(now), true
	}
	return 0, false
}

// retrySleep and retryNow are the clock of retries; tests replace them.
var (
	retrySleep = sleepCtx
	retryNow   = time.Now
)

// defaultRetrier is the retrier of a client for opts.
func defaultRetrier(opts Options) *retrier {
	p := retryPolicyFor(opts.Tool, opts.ToolVersion, os.Getenv)
	if p == nil {
		return nil
	}
	return &retrier{policy: p, sleep: retrySleep, now: retryNow}
}
