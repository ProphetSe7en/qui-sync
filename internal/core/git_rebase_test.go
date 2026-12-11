package core

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const rebaseTestToken = "tok"

// rebaseFixture is a local "GitHub" (bare repo), the maintainer's working
// copy wired to it over a fake https URL, and a second clone standing in
// for an edit made on GitHub. Both sides change a.txt, so the pull in
// PushRepo stops on a conflict.
type rebaseFixture struct {
	remote, work, other string
	localHead           string
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRebaseFixture(t *testing.T) *rebaseFixture {
	t.Helper()
	root := t.TempDir()
	f := &rebaseFixture{
		remote: filepath.Join(root, "remote.git"),
		work:   filepath.Join(root, "work"),
		other:  filepath.Join(root, "other"),
	}
	gitOut(t, root, "init", "-q", "--bare", "-b", "main", f.remote)
	for _, d := range []string{f.work, f.other} {
		gitOut(t, root, "clone", "-q", f.remote, d)
		gitOut(t, d, "config", "user.name", "qui-sync")
		gitOut(t, d, "config", "user.email", "qui-sync@local")
		gitOut(t, d, "checkout", "-q", "-B", "main")
	}
	write := func(dir, body string) {
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(f.work, "base\n")
	gitOut(t, f.work, "add", "a.txt")
	gitOut(t, f.work, "commit", "-q", "-m", "base")
	gitOut(t, f.work, "push", "-q", "origin", "main")

	gitOut(t, f.other, "pull", "-q", "origin", "main")
	write(f.other, "edited on github\n")
	gitOut(t, f.other, "commit", "-q", "-am", "github edit")
	gitOut(t, f.other, "push", "-q", "origin", "main")

	write(f.work, "published from qui\n")
	gitOut(t, f.work, "commit", "-q", "-am", "local export")
	f.localHead = gitOut(t, f.work, "rev-parse", "HEAD")

	// PushRepo only takes https remotes. Point a fake one at the bare
	// repo, including the token it injects.
	fake := "https://example.invalid/owner/repo.git"
	gitOut(t, f.work, "remote", "set-url", "origin", fake)
	gitOut(t, f.work, "config", "url."+f.remote+".insteadOf",
		"https://x-access-token:"+rebaseTestToken+"@example.invalid/owner/repo.git")
	return f
}

// leaveStuckRebase starts the same conflicting rebase PushRepo would and
// leaves it there, as a crash or a killed git would.
func (f *rebaseFixture) leaveStuckRebase(t *testing.T) {
	t.Helper()
	gitOut(t, f.work, "fetch", "-q", f.remote, "main")
	cmd := exec.Command("git", "rebase", "FETCH_HEAD")
	cmd.Dir = f.work
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("expected the rebase to stop on a conflict:\n%s", out)
	}
	if !rebaseInProgress(f.work) {
		t.Fatal("fixture: no rebase in progress")
	}
}

func (f *rebaseFixture) assertBackOnBranch(t *testing.T, wantHead, wantBody string) {
	t.Helper()
	if rebaseInProgress(f.work) {
		t.Fatal("rebase still in progress")
	}
	if b := gitOut(t, f.work, "symbolic-ref", "--short", "HEAD"); b != "main" {
		t.Fatalf("HEAD on %q, want main", b)
	}
	if h := gitOut(t, f.work, "rev-parse", "HEAD"); h != wantHead {
		t.Fatalf("HEAD = %s, want %s", h, wantHead)
	}
	body, err := os.ReadFile(filepath.Join(f.work, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != wantBody {
		t.Fatalf("a.txt = %q, want %q", body, wantBody)
	}
}

func TestPushRepo_ConflictLeavesNoRebase(t *testing.T) {
	f := newRebaseFixture(t)
	err := PushRepo(context.Background(), f.work, rebaseTestToken)
	if err == nil {
		t.Fatal("push should fail on a conflicting GitHub edit")
	}
	if !strings.Contains(err.Error(), "Reset local to remote") {
		t.Fatalf("error should point at Reset local to remote: %v", err)
	}
	f.assertBackOnBranch(t, f.localHead, "published from qui\n")
}

func TestPushRepo_CancelledRequestStillCleansUp(t *testing.T) {
	f := newRebaseFixture(t)
	f.leaveStuckRebase(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := abortInterruptedRebase(ctx, f.work); err != nil {
		t.Fatal(err)
	}
	f.assertBackOnBranch(t, f.localHead, "published from qui\n")
}

func TestResetLocalToRemote_ClearsLeftoverRebase(t *testing.T) {
	f := newRebaseFixture(t)
	f.leaveStuckRebase(t)
	if err := ResetLocalToRemote(context.Background(), f.work, rebaseTestToken); err != nil {
		t.Fatal(err)
	}
	f.assertBackOnBranch(t, gitOut(t, f.other, "rev-parse", "HEAD"), "edited on github\n")
}

// A damaged rebase that `rebase --abort` refuses still ends with the
// branch checked out, so the reset after it works.
func TestAbortInterruptedRebase_DamagedState(t *testing.T) {
	f := newRebaseFixture(t)
	f.leaveStuckRebase(t)
	if err := os.Remove(filepath.Join(f.work, ".git", "rebase-merge", "orig-head")); err != nil {
		t.Fatal(err)
	}
	if err := ResetLocalToRemote(context.Background(), f.work, rebaseTestToken); err != nil {
		t.Fatal(err)
	}
	f.assertBackOnBranch(t, gitOut(t, f.other, "rev-parse", "HEAD"), "edited on github\n")
}

func TestPushRepo_LeftoverRebaseClearedBeforePush(t *testing.T) {
	f := newRebaseFixture(t)
	f.leaveStuckRebase(t)
	// Make GitHub accept the push: drop the conflicting edit there.
	gitOut(t, f.other, "reset", "-q", "--hard", "HEAD~1")
	gitOut(t, f.other, "push", "-q", "-f", "origin", "main")
	if err := PushRepo(context.Background(), f.work, rebaseTestToken); err != nil {
		t.Fatal(err)
	}
	f.assertBackOnBranch(t, f.localHead, "published from qui\n")
	if got := gitOut(t, f.other, "ls-remote", f.remote, "refs/heads/main"); !strings.HasPrefix(got, f.localHead) {
		t.Fatalf("remote main = %s, want %s", got, f.localHead)
	}
}

// Export reads the files and commits on top of them, so it must not run
// inside a rebase that stopped on a conflict.
func TestRunExport_ClearsLeftoverRebase(t *testing.T) {
	f := newRebaseFixture(t)
	f.leaveStuckRebase(t)
	q, cfg := newMaintainerFixture(t)
	cfg.RepoDir = f.work
	q.addRule(1, liveRule("Delete noHL", 1))
	if _, err := RunExport(context.Background(), cfg, q.client(), ExportOptions{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	f.assertBackOnBranch(t, f.localHead, "published from qui\n")
}

// A pull refused for uncommitted files is no conflict: the message must
// not send the user to Reset local to remote, which would throw those files away.
func TestPushRepo_DirtyTreeIsNotCalledAConflict(t *testing.T) {
	f := newRebaseFixture(t)
	if err := os.WriteFile(filepath.Join(f.work, "a.txt"), []byte("not committed yet\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := PushRepo(context.Background(), f.work, rebaseTestToken)
	if err == nil {
		t.Fatal("push should fail")
	}
	if strings.Contains(err.Error(), "Reset local to remote") {
		t.Fatalf("dirty tree reported as a conflict: %v", err)
	}
	f.assertBackOnBranch(t, f.localHead, "not committed yet\n")
}

func TestTakeIncoming_ClearsLeftoverRebase(t *testing.T) {
	f := newRebaseFixture(t)
	f.leaveStuckRebase(t)
	q, cfg := newMaintainerFixture(t)
	cfg.RepoDir = f.work
	if _, err := TakeIncoming(context.Background(), cfg, q.client(), nil); err != nil {
		t.Fatal(err)
	}
	f.assertBackOnBranch(t, f.localHead, "published from qui\n")
}
