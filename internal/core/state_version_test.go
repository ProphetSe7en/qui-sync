package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A state file from a newer qui-sync is refused and left as it is,
// instead of being read and saved back without the fields this version
// does not know.
func TestState_NewerVersionRefusedAndUntouched(t *testing.T) {
	dir := t.TempDir()
	files := map[string]func() error{
		"maintainer.state.json": func() error { _, err := LoadMaintainerState(dir); return err },
		"consumer.state.json":   func() error { _, err := LoadConsumerState(dir); return err },
	}
	for name, load := range files {
		body := []byte(`{"version": 99, "future_field": {"keep": true}}`)
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := load(); !errors.Is(err, ErrStateTooNew) {
			t.Errorf("%s: err = %v, want ErrStateTooNew", name, err)
		}
		if got, _ := os.ReadFile(path); string(got) != string(body) {
			t.Errorf("%s changed: %s", name, got)
		}
	}
}

func TestState_CurrentAndOldVersionsLoad(t *testing.T) {
	for _, v := range []string{`0`, `1`} {
		dir := t.TempDir()
		for _, name := range []string{"maintainer.state.json", "consumer.state.json"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(`{"version": `+v+`}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := LoadMaintainerState(dir); err != nil {
			t.Errorf("maintainer version %s: %v", v, err)
		}
		if _, err := LoadConsumerState(dir); err != nil {
			t.Errorf("consumer version %s: %v", v, err)
		}
	}
}

// A save writes this build's format, so an older build refuses the file
// later instead of reading it as its own.
func TestState_SaveStampsCurrentVersion(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"maintainer.state.json", "consumer.state.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m, err := LoadMaintainerState(dir)
	if err != nil {
		t.Fatal(err)
	}
	m.Version = 0 // as if read from an older format
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConsumerState(dir)
	if err != nil {
		t.Fatal(err)
	}
	c.Version = 0
	if err := c.Save(dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"maintainer.state.json", "consumer.state.json"} {
		var got struct{ Version int }
		data, _ := os.ReadFile(filepath.Join(dir, name))
		if err := json.Unmarshal(data, &got); err != nil || got.Version != StateVersion {
			t.Errorf("%s saved as version %d, want %d", name, got.Version, StateVersion)
		}
		// The older file was kept for a downgrade.
		if _, err := os.Stat(filepath.Join(dir, name+".v0.bak")); err != nil {
			t.Errorf("%s: no copy of the older file: %v", name, err)
		}
	}
}

// The copy is made once: a later save does not replace it.
func TestState_UpgradeCopyNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "maintainer.state.json")
	if err := os.WriteFile(path, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeStateFile(path, []byte("second"), StateVersion-1); err != nil {
		t.Fatal(err)
	}
	if err := writeStateFile(path, []byte("third"), StateVersion-1); err != nil {
		t.Fatal(err)
	}
	bak, _ := os.ReadFile(fmt.Sprintf("%s.v%d.bak", path, StateVersion-1))
	if string(bak) != "first" {
		t.Fatalf("copy = %q, want the file from before the upgrade", bak)
	}
}
