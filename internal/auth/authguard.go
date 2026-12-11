package auth

// CONTAINER-LOCAL: additions on top of the shared ratelimit.go, ported
// from vpn-gateway (same file there).
// ratelimit.go stays a copy of the fleet version; everything specific to
// this container lives here.

import (
	"errors"
	"log"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"
)

// ErrWrongCurrentPassword is returned by ChangePassword when the current
// password does not match, so the handler can log it as a failed attempt.
var ErrWrongCurrentPassword = errors.New("current password is incorrect")

// failureLimiter counts failed attempts only. HTTP Basic auth checks the
// password on every request, so counting successes the way the login
// limiter does would lock a logged-in browser out of its own dashboard.
// Reuses rateLimiter's map, lock and sweep; only the counting rule differs.
//
// Checks still running count against the cap as well, so a burst of
// parallel guesses cannot all reach bcrypt while the failure count is
// still low. A request that would go over the cap only because of checks
// in progress waits for one of them to finish instead of being refused:
// the dashboard opens several requests at once with the right password,
// and those must all get through.
type failureLimiter struct {
	rl       *rateLimiter
	inFlight map[string]int // checks started and not yet finished, per IP
	done     *sync.Cond     // signalled when a check finishes; uses rl.mu
}

func newFailureLimiter(cfg rateLimitConfig) *failureLimiter {
	rl := newRateLimiter(cfg)
	return &failureLimiter{
		rl:       rl,
		inFlight: make(map[string]int),
		done:     sync.NewCond(&rl.mu),
	}
}

// failuresLocked prunes ip's failures to the current window and returns
// them, oldest first. Caller holds rl.mu.
func (f *failureLimiter) failuresLocked(ip string, now time.Time) []time.Time {
	cutoff := now.Add(-f.rl.cfg.window)
	kept := f.rl.attempts[ip][:0]
	for _, t := range f.rl.attempts[ip] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(f.rl.attempts, ip)
		return nil
	}
	f.rl.attempts[ip] = kept
	return kept
}

// begin is called before a password check. It returns ok=false with the
// time to wait when ip has used up its failures for the window. Otherwise
// it registers the check, waiting first if the checks already running
// from ip would take it over the cap. Every ok=true must be followed by
// exactly one finish.
func (f *failureLimiter) begin(ip string) (ok bool, retryAfter time.Duration) {
	f.rl.mu.Lock()
	defer f.rl.mu.Unlock()
	for {
		now := time.Now()
		failures := f.failuresLocked(ip, now)
		if len(failures) >= f.rl.cfg.maxAttempts {
			if len(failures) == 0 {
				return false, f.rl.cfg.window
			}
			return false, failures[0].Add(f.rl.cfg.window).Sub(now)
		}
		if len(failures)+f.inFlight[ip] < f.rl.cfg.maxAttempts {
			f.inFlight[ip]++
			return true, 0
		}
		// Over the cap only because of checks in progress. One of them
		// finishes within a bcrypt run and signals; look again then.
		f.done.Wait()
	}
}

// finish ends a check registered by begin and records it as a failure
// when the password was wrong.
func (f *failureLimiter) finish(ip string, failed bool) {
	f.rl.mu.Lock()
	defer f.rl.mu.Unlock()
	if f.inFlight[ip] <= 1 {
		delete(f.inFlight, ip)
	} else {
		f.inFlight[ip]--
	}
	if failed {
		f.rl.attempts[ip] = append(f.rl.attempts[ip], time.Now())
	}
	f.done.Broadcast()
}

// basicAuthFailures guards the HTTP Basic path in Middleware.
var basicAuthFailures = newFailureLimiter(authRateLimit)

// AttemptLimiter is the login limiter for a password check that sits
// inside a larger handler, where wrapping the whole route would also limit
// ordinary settings saves. vpn-gateway uses it to confirm the password
// before authentication is turned off; qui-sync has no such check today.
type AttemptLimiter struct {
	store *Store
	rl    *rateLimiter
}

// NewAttemptLimiter returns a limiter with the same 5 per minute per IP
// rule as AuthRateLimitMiddleware.
func NewAttemptLimiter(store *Store) *AttemptLimiter {
	return &AttemptLimiter{store: store, rl: newRateLimiter(authRateLimit)}
}

// Allow records an attempt from r's client and reports whether it may
// go ahead. When it may not, the duration says how long to wait.
func (a *AttemptLimiter) Allow(r *http.Request) (bool, time.Duration) {
	return a.rl.allow(clientIPForRateLimit(r, a.store))
}

// WriteTooManyAttempts sends the same 429 response as
// AuthRateLimitMiddleware.
func WriteTooManyAttempts(w http.ResponseWriter, retryAfter time.Duration) {
	secs := int(retryAfter.Seconds())
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", itoa(secs))
	http.Error(w, "Too many attempts, try again later", http.StatusTooManyRequests)
}

const (
	maxLoggedUserAgent = 200
	maxLoggedUsername  = 64
)

// LogAuthFailed writes one line per failed credential check, in a fixed
// key=value shape that fail2ban and log searches can match:
//
//	auth: login_failed ip=203.0.113.7 username="admin" reason=bad_credentials user_agent="..."
//
// The client IP honours Trusted Proxies like the rate limiter does.
// Username and User-Agent are capped and quoted so a crafted value cannot
// forge extra log lines.
func LogAuthFailed(r *http.Request, store *Store, action, username, reason string) {
	log.Printf("auth: %s_failed ip=%s username=%q reason=%s user_agent=%q",
		action,
		clientIPForRateLimit(r, store),
		truncateRunes(username, maxLoggedUsername),
		reason,
		truncateRunes(r.UserAgent(), maxLoggedUserAgent))
}

// truncateRunes caps s at n runes, marking a cut with "...".
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	runes := []rune(s)
	return string(runes[:n]) + "..."
}
