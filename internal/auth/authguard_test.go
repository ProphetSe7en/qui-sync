package auth

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// basicRequest sends one request through the middleware in Basic mode.
func basicRequest(h http.Handler, ip, user, pass string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/api/containers", nil)
	req.RemoteAddr = ip + ":1234"
	if user != "" || pass != "" {
		req.SetBasicAuth(user, pass)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// freshBasicLimiter gives the test its own Basic-auth limiter, so tests
// (and repeated runs with -count) do not share failures.
func freshBasicLimiter(t *testing.T) {
	t.Helper()
	saved := basicAuthFailures
	basicAuthFailures = newFailureLimiter(authRateLimit)
	t.Cleanup(func() { basicAuthFailures = saved })
}

func basicStore(t *testing.T) *Store {
	t.Helper()
	freshBasicLimiter(t)
	cfg := testConfig(t)
	cfg.Mode = ModeBasic
	s := NewStore(cfg)
	if err := s.Setup("admin", "Password12"); err != nil {
		t.Fatal(err)
	}
	return s
}

// Five wrong passwords, then the sixth request is refused with 429
// before the password is even checked, including the right one.
func TestBasicAuth_FailuresAreLimited(t *testing.T) {
	h := basicStore(t).Middleware(okHandler())
	ip := "203.0.113.10"
	for i := 0; i < authRateLimit.maxAttempts; i++ {
		if w := basicRequest(h, ip, "admin", "wrong"); w.Code != 401 {
			t.Fatalf("attempt %d: code %d, want 401", i+1, w.Code)
		}
	}
	w := basicRequest(h, ip, "admin", "Password12")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures: code %d, want 429", authRateLimit.maxAttempts, w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
}

// A logged-in browser sends the password on every request. Successes
// must never count, or the dashboard's own polling would lock it out.
func TestBasicAuth_SuccessesDoNotCount(t *testing.T) {
	h := basicStore(t).Middleware(okHandler())
	ip := "203.0.113.11"
	for i := 0; i < 50; i++ {
		if w := basicRequest(h, ip, "admin", "Password12"); w.Code != 200 {
			t.Fatalf("request %d: code %d, want 200", i+1, w.Code)
		}
	}
}

// The browser's first request carries no credentials. That is a prompt,
// not a failed attempt.
func TestBasicAuth_NoCredentialsDoNotCount(t *testing.T) {
	h := basicStore(t).Middleware(okHandler())
	ip := "203.0.113.12"
	for i := 0; i < 20; i++ {
		w := basicRequest(h, ip, "", "")
		if w.Code != 401 || w.Header().Get("WWW-Authenticate") == "" {
			t.Fatalf("request %d: code %d, want 401 with a challenge", i+1, w.Code)
		}
	}
	if w := basicRequest(h, ip, "admin", "Password12"); w.Code != 200 {
		t.Fatalf("good password after prompts: code %d, want 200", w.Code)
	}
}

// One client using up its failures must not lock out another.
func TestBasicAuth_IndependentIPs(t *testing.T) {
	h := basicStore(t).Middleware(okHandler())
	for i := 0; i < authRateLimit.maxAttempts; i++ {
		basicRequest(h, "203.0.113.13", "admin", "wrong")
	}
	if w := basicRequest(h, "203.0.113.14", "admin", "Password12"); w.Code != 200 {
		t.Fatalf("other IP: code %d, want 200", w.Code)
	}
}

func TestFailureLimiter_WindowExpires(t *testing.T) {
	f := newFailureLimiter(rateLimitConfig{maxAttempts: 2, window: 50 * time.Millisecond})
	for i := 0; i < 2; i++ {
		if ok, _ := f.begin("ip"); !ok {
			t.Fatalf("begin %d refused", i+1)
		}
		f.finish("ip", true)
	}
	if ok, _ := f.begin("ip"); ok {
		t.Fatal("begin allowed after 2 failures")
	}
	time.Sleep(70 * time.Millisecond)
	if ok, _ := f.begin("ip"); !ok {
		t.Fatal("begin refused after the window passed")
	}
	f.finish("ip", false)
}

// Successful checks never count.
func TestFailureLimiter_SuccessesDoNotCount(t *testing.T) {
	f := newFailureLimiter(rateLimitConfig{maxAttempts: 1, window: time.Minute})
	for i := 0; i < 10; i++ {
		if ok, _ := f.begin("ip"); !ok {
			t.Fatalf("begin %d refused with no failures", i+1)
		}
		f.finish("ip", false)
	}
	if len(f.inFlight) != 0 || len(f.rl.attempts) != 0 {
		t.Fatalf("state left behind: inFlight=%v attempts=%v", f.inFlight, f.rl.attempts)
	}
}

// The dashboard opens several requests at once, all with the right
// password. None of them may be refused.
func TestBasicAuth_ParallelCorrectRequestsAllPass(t *testing.T) {
	h := basicStore(t).Middleware(okHandler())
	const n = 12
	codes := make(chan int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- basicRequest(h, "203.0.113.16", "admin", "Password12").Code
		}()
	}
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != 200 {
			t.Fatalf("a correct parallel request got %d, want 200", c)
		}
	}
}

// Many wrong-password requests in parallel from one address: no more than
// the cap may reach the password check. Before checks in progress were
// counted, all of them did.
func TestBasicAuth_ParallelGuessesAreCapped(t *testing.T) {
	h := basicStore(t).Middleware(okHandler())
	const n = 40
	codes := make(chan int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- basicRequest(h, "203.0.113.15", "admin", "wrong").Code
		}()
	}
	wg.Wait()
	close(codes)
	checked := 0
	for c := range codes {
		if c == 401 {
			checked++
		} else if c != http.StatusTooManyRequests {
			t.Errorf("unexpected code %d", c)
		}
	}
	if checked > authRateLimit.maxAttempts {
		t.Fatalf("%d parallel guesses reached the password check, cap is %d", checked, authRateLimit.maxAttempts)
	}
}

func TestAttemptLimiter(t *testing.T) {
	a := NewAttemptLimiter(&Store{cfg: Config{}})
	req := httptest.NewRequest("PUT", "/api/config", nil)
	req.RemoteAddr = "203.0.113.20:1234"
	for i := 0; i < authRateLimit.maxAttempts; i++ {
		if ok, _ := a.Allow(req); !ok {
			t.Fatalf("attempt %d refused, want allowed", i+1)
		}
	}
	ok, retryAfter := a.Allow(req)
	if ok || retryAfter <= 0 {
		t.Fatalf("attempt %d: ok=%v retryAfter=%v, want refused with a wait", authRateLimit.maxAttempts+1, ok, retryAfter)
	}
	w := httptest.NewRecorder()
	WriteTooManyAttempts(w, retryAfter)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("WriteTooManyAttempts: code %d Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
}

func captureLog(t *testing.T, fn func()) string {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	fn()
	return buf.String()
}

func TestLogAuthFailed_Format(t *testing.T) {
	req := httptest.NewRequest("POST", "/login", nil)
	req.RemoteAddr = "203.0.113.30:1234"
	req.Header.Set("User-Agent", strings.Repeat("x", 500))
	out := captureLog(t, func() {
		LogAuthFailed(req, &Store{cfg: Config{}}, "login", "admin", "bad_credentials")
	})
	for _, want := range []string{
		"auth: login_failed ",
		"ip=203.0.113.30 ",
		`username="admin" `,
		"reason=bad_credentials ",
		`user_agent="` + strings.Repeat("x", maxLoggedUserAgent) + `..."`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log line missing %q:\n%s", want, out)
		}
	}
}

// A username with a newline must not be able to start a fake log line.
func TestLogAuthFailed_NoLineInjection(t *testing.T) {
	req := httptest.NewRequest("POST", "/login", nil)
	req.RemoteAddr = "203.0.113.31:1234"
	out := captureLog(t, func() {
		LogAuthFailed(req, &Store{cfg: Config{}}, "login", "x\nauth: login_ok ip=1.2.3.4", "bad_credentials")
	})
	if strings.Count(strings.TrimRight(out, "\n"), "\n") != 0 {
		t.Fatalf("log output spans more than one line:\n%s", out)
	}
}

func TestBasicAuth_FailureIsLogged(t *testing.T) {
	h := basicStore(t).Middleware(okHandler())
	out := captureLog(t, func() {
		basicRequest(h, "203.0.113.32", "admin", "wrong")
	})
	if !strings.Contains(out, "auth: basic_auth_failed ip=203.0.113.32") {
		t.Fatalf("no basic_auth_failed line:\n%s", out)
	}
}

func TestValidatePassword_Passphrase(t *testing.T) {
	// 16+ characters, one class only: allowed as a passphrase.
	if err := validatePassword("correct horse battery"); err != nil {
		t.Errorf("passphrase rejected: %v", err)
	}
	if err := validatePassword(strings.Repeat("a", 16)); err != nil {
		t.Errorf("16-char single-class passphrase rejected: %v", err)
	}
	// Under 16 the class rule still applies.
	if err := validatePassword(strings.Repeat("a", 15)); err == nil {
		t.Error("15 lowercase letters accepted, want the class rule")
	}
}

func TestValidatePassword_72ByteCap(t *testing.T) {
	if err := validatePassword(strings.Repeat("a", 72)); err != nil {
		t.Errorf("72 bytes rejected: %v", err)
	}
	if err := validatePassword(strings.Repeat("a", 73)); err == nil {
		t.Error("73 bytes accepted, want rejection")
	}
}

// bcrypt only looks at the first 72 bytes. A longer password that starts
// with the real one must not log in.
func TestVerifyPassword_RejectsOver72Bytes(t *testing.T) {
	s := NewStore(testConfig(t))
	pw := strings.Repeat("Ab1", 24) // exactly 72 bytes
	if err := s.Setup("admin", pw); err != nil {
		t.Fatal(err)
	}
	if !s.VerifyPassword("admin", pw) {
		t.Fatal("exact 72-byte password rejected")
	}
	if s.VerifyPassword("admin", pw+"extra") {
		t.Fatal("password with extra bytes past 72 accepted")
	}
}

func TestChangePassword_WrongCurrentIsSentinel(t *testing.T) {
	s := NewStore(testConfig(t))
	if err := s.Setup("admin", "Password12"); err != nil {
		t.Fatal(err)
	}
	if err := s.ChangePassword("Wrong12345", "NewPassword12"); err != ErrWrongCurrentPassword {
		t.Fatalf("err = %v, want ErrWrongCurrentPassword", err)
	}
}
