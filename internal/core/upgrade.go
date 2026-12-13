package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// upgradeNoticeFile exists from an upgrade that changed the state format
// until the user has read the notice about it.
const upgradeNoticeFile = "upgrade-notice.json"

// UpgradeNotice tells the user that the state was kept as it was before
// an upgrade, and where.
type UpgradeNotice struct {
	At    time.Time `json:"at"`
	Files []string  `json:"files"`
}

// KeepStateBeforeUpgrade copies state files in an older format to
// <file>.v<version>.bak, the name an older build asks for when it finds a
// newer file. It runs at startup, before anything can write them, so the
// copies are there from the first moment. A copy left from an earlier
// upgrade is replaced: the file on disk is what the older build used
// last. The notice is written only when a copy was made, so restarting
// does not bring it back.
func KeepStateBeforeUpgrade(stateDir string) error {
	var kept []string
	var failed error
	for _, path := range []string{maintainerStatePath(stateDir), consumerStatePath(stateDir)} {
		name, err := keepStateFile(path)
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("keep %s from before the upgrade: %w", filepath.Base(path), err))
			continue
		}
		if name != "" {
			kept = append(kept, name)
		}
	}
	if len(kept) == 0 {
		return failed
	}
	// After a start where one copy failed, the notice names them all.
	if old, err := LoadUpgradeNotice(stateDir); err == nil && old != nil {
		for _, name := range old.Files {
			if !slices.Contains(kept, name) {
				kept = append(kept, name)
			}
		}
	}
	data, err := json.MarshalIndent(UpgradeNotice{At: time.Now().UTC(), Files: kept}, "", "  ")
	if err != nil {
		return err
	}
	return errors.Join(failed, replaceFile(filepath.Join(stateDir, upgradeNoticeFile), data))
}

// keepStateFile returns the name of the copy it made, or "" when there
// was nothing to copy.
func keepStateFile(path string) (string, error) {
	defer lockStateFile(path)()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var s struct {
		Version int `json:"version"`
	}
	// A file that cannot be parsed is reported when it is loaded.
	if json.Unmarshal(data, &s) != nil || s.Version >= StateVersion {
		return "", nil
	}
	// Loading reads version 0 as 1, and saves the copy under that name.
	if s.Version == 0 {
		s.Version = 1
	}
	bak := fmt.Sprintf("%s.v%d.bak", path, s.Version)
	if old, err := os.ReadFile(bak); err == nil && bytes.Equal(old, data) {
		return "", nil
	}
	return filepath.Base(bak), replaceFile(bak, data)
}

// replaceFile writes a file by renaming a finished one into place.
func replaceFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, 0o644)
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}

// LoadUpgradeNotice returns the notice, or nil when there is none to show.
func LoadUpgradeNotice(stateDir string) (*UpgradeNotice, error) {
	data, err := os.ReadFile(filepath.Join(stateDir, upgradeNoticeFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var n UpgradeNotice
	if err := json.Unmarshal(data, &n); err != nil {
		return nil, err
	}
	return &n, nil
}

// DismissUpgradeNotice removes the notice. The copies stay.
func DismissUpgradeNotice(stateDir string) error {
	err := os.Remove(filepath.Join(stateDir, upgradeNoticeFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
