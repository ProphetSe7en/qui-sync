package core

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// hangingRemote accepts connections and never answers, like a git host
// that stopped responding mid-request.
func hangingRemote(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range conns {
			c.Close()
		}
		mu.Unlock()
	})
	return "http://" + ln.Addr().String() + "/owner/rules.git"
}

func shortPullTimeout(t *testing.T) {
	t.Helper()
	old := subscriptionPullTimeout
	subscriptionPullTimeout = time.Second
	t.Cleanup(func() { subscriptionPullTimeout = old })
}

// The limit is 1s and git's helper may hold the pipe for gitWaitDelay
// more; anything near that means the call did not hang.
const pullReturnBound = 15 * time.Second

func pullWithin(t *testing.T, fx *subFixture) error {
	t.Helper()
	start := time.Now()
	_, err := PullSubscription(context.Background(), fx.cfg, fx.state, fx.slug)
	if d := time.Since(start); d > pullReturnBound {
		t.Fatalf("pull took %s", d)
	}
	return err
}

func TestPullSubscription_FetchTimesOut(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/a": {"name": "A"}})
	fx.pull()
	shortPullTimeout(t)
	dir := SubscriptionCloneDir(fx.cfg.Paths().Sources, fx.slug)
	gitOut(t, dir, "remote", "set-url", "origin", hangingRemote(t))

	err := pullWithin(t, fx)
	if err == nil || !strings.Contains(err.Error(), "no answer from the repository") {
		t.Fatalf("want a timeout error, got %v", err)
	}
	// The existing clone is untouched and the next pull works again.
	gitOut(t, dir, "remote", "set-url", "origin", "file://"+fx.remote)
	fx.pull()
}

func TestPullSubscription_CloneTimesOutAndCleansUp(t *testing.T) {
	fx := newSubFixture(t)
	shortPullTimeout(t)
	slug := "stalled"
	if err := fx.state.AddSubscription(slug, hangingRemote(t), "main", SubscriptionAuth{Mode: GitAuthPublic}, "", fixtureInstance); err != nil {
		t.Fatal(err)
	}
	fx.slug = slug
	err := pullWithin(t, fx)
	if err == nil || !strings.Contains(err.Error(), "no answer from the repository") {
		t.Fatalf("want a timeout error, got %v", err)
	}
	dir := SubscriptionCloneDir(fx.cfg.Paths().Sources, slug)
	if _, err := os.Stat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
		t.Fatalf("half-finished clone left at %s (stat err %v)", dir, err)
	}
}

// One stalled subscription must not stop the others in the same tick.
func TestAutoSync_StalledSubscriptionDoesNotBlockOthers(t *testing.T) {
	fx := newSubFixture(t)
	fx.publish(map[string]map[string]any{"movies/a": {"name": "A"}})
	shortPullTimeout(t)
	// Sorts before fx.slug, so the tick reaches it first.
	if err := fx.state.AddSubscription("a-stalled", hangingRemote(t), "main", SubscriptionAuth{Mode: GitAuthPublic}, "", fixtureInstance); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fx.autoSyncTick()
	}()
	select {
	case <-done:
	case <-time.After(2 * pullReturnBound):
		t.Fatal("auto-sync tick stuck on the stalled subscription")
	}
	if sub := fx.state.SubscriptionSnapshot(fx.slug); sub == nil || sub.LastPullSHA == "" {
		t.Fatal("the working subscription was not pulled after the stalled one")
	}
	if _, rule := fx.qui.ruleByName(fixtureInstance, "A"); rule == nil {
		t.Fatal("the working subscription's rule was not created")
	}
}

// A timeout stops git's helpers too. Killing only git left
// git-remote-http running on the dead connection after every attempt.
func TestPullSubscription_NoHelperLeftRunning(t *testing.T) {
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skip("needs /proc")
	}
	fx := newSubFixture(t)
	shortPullTimeout(t)
	url := hangingRemote(t)
	if err := fx.state.AddSubscription("stalled", url, "main", SubscriptionAuth{Mode: GitAuthPublic}, "", fixtureInstance); err != nil {
		t.Fatal(err)
	}
	fx.slug = "stalled"
	if err := pullWithin(t, fx); err == nil {
		t.Fatal("want a timeout error")
	}
	// SIGKILL is delivered at once, but give the kernel a moment.
	deadline := time.Now().Add(3 * time.Second)
	for {
		left := processesMentioning(t, url)
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("git processes still running after the timeout: %v", left)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// processesMentioning lists live (not zombie) processes whose command
// line contains s.
func processesMentioning(t *testing.T, s string) []string {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if e.Name()[0] < '0' || e.Name()[0] > '9' {
			continue
		}
		cmd, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || !strings.Contains(string(cmd), s) {
			continue
		}
		stat, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if i := strings.LastIndexByte(string(stat), ')'); i > 0 && i+2 < len(stat) && stat[i+2] == 'Z' {
			continue
		}
		out = append(out, e.Name()+": "+strings.ReplaceAll(string(cmd), "\x00", " "))
	}
	return out
}

// A failed clone removes only a directory it created itself.
func TestCloneSubscription_KeepsDirectoryThatWasThere(t *testing.T) {
	shortPullTimeout(t)
	dir := filepath.Join(t.TempDir(), "existing")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), subscriptionPullTimeout)
	defer cancel()
	if err := CloneSubscription(ctx, hangingRemote(t), "main", dir, GitAuth{Mode: GitAuthPublic}); err == nil {
		t.Fatal("clone into a non-empty directory should fail")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("existing file removed: %v", err)
	}
}
