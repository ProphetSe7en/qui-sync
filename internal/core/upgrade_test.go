package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKeepStateBeforeUpgrade(t *testing.T) {
	dir := t.TempDir()
	consumer := filepath.Join(dir, "consumer.state.json")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(consumer, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	keep := func() *UpgradeNotice {
		t.Helper()
		if err := KeepStateBeforeUpgrade(dir); err != nil {
			t.Fatal(err)
		}
		n, err := LoadUpgradeNotice(dir)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	bak := func() string {
		data, _ := os.ReadFile(consumer + ".v1.bak")
		return string(data)
	}

	if n := keep(); n != nil {
		t.Fatalf("a new install got a notice: %+v", n)
	}
	first := `{"version":1,"subscriptions":{}}`
	write(first)
	if n := keep(); n == nil || len(n.Files) != 1 || n.Files[0] != "consumer.state.json.v1.bak" {
		t.Fatalf("notice = %+v", n)
	}
	if bak() != first {
		t.Fatalf("copy = %q", bak())
	}

	// Read once, it stays away, also when nothing was saved since.
	if err := DismissUpgradeNotice(dir); err != nil {
		t.Fatal(err)
	}
	if n := keep(); n != nil {
		t.Fatalf("the notice came back: %+v", n)
	}

	// The first save in the new format leaves the copy alone.
	c, err := LoadConsumerState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Save(dir); err != nil {
		t.Fatal(err)
	}
	if n := keep(); n != nil || bak() != first {
		t.Fatalf("notice = %+v, copy = %q", n, bak())
	}

	// Went back, used the older version, and upgraded again.
	second := `{"version":1,"subscriptions":{"later":{}}}`
	write(second)
	if n := keep(); n == nil || bak() != second {
		t.Fatalf("notice = %+v, copy = %q", n, bak())
	}
}

func TestKeepStateBeforeUpgradeLeavesBrokenFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "maintainer.state.json")
	for _, s := range []string{"{", `{"version":99}`} {
		if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := KeepStateBeforeUpgrade(dir); err != nil {
			t.Fatal(err)
		}
		if n, _ := LoadUpgradeNotice(dir); n != nil {
			t.Errorf("%s: notice = %+v", s, n)
		}
	}
}

// One copy fails: the other is still told about, and the next start adds
// the missing one to the notice.
func TestKeepStateBeforeUpgradePartly(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"maintainer.state.json", "consumer.state.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"version":1}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	blocked := filepath.Join(dir, "consumer.state.json.v1.bak")
	if err := os.MkdirAll(filepath.Join(blocked, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := KeepStateBeforeUpgrade(dir); err == nil {
		t.Error("no error")
	}
	if n, _ := LoadUpgradeNotice(dir); n == nil || len(n.Files) != 1 {
		t.Fatalf("notice = %+v", n)
	}
	if err := os.RemoveAll(blocked); err != nil {
		t.Fatal(err)
	}
	if err := KeepStateBeforeUpgrade(dir); err != nil {
		t.Fatal(err)
	}
	if n, _ := LoadUpgradeNotice(dir); n == nil || len(n.Files) != 2 {
		t.Errorf("notice = %+v", n)
	}
}
