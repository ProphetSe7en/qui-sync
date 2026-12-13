package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Qui can import many rules from one file, a Rule file. RuleFileName is
// that file in the share repository, for people who use Qui without
// qui-sync. It is built from the rule files next to it, so it holds
// nothing that is not published already.
const (
	RuleFileName    = "qui-workflows.json"
	ruleFileVersion = 1
	// defaultInterval is the interval Qui leaves out of its own exports.
	defaultInterval = 900
)

// RuleFilePart is the rules one folder keeps for itself.
type RuleFilePart struct {
	Name  string   `json:"name"`
	Rules []string `json:"rules"`
	// Differs lists those of them that exist in another folder too, with
	// other content.
	Differs []string `json:"differs,omitempty"`
}

// RuleFile is a built Rule file and how the rules were divided.
type RuleFile struct {
	Data   []byte         `json:"-"`
	Global []string       `json:"global"`
	Parts  []RuleFilePart `json:"parts"`
	// Skipped lists rules that cannot be read as Qui rules.
	Skipped []string `json:"skipped,omitempty"`
}

var errNoSharedRules = errors.New("there are no shared rules yet. Commit an export first")

// ruleFileSkips lists the folders of instances the user excluded. Their
// files stay in the repository, but are not passed on in a new file.
func ruleFileSkips(cfg *Config, state *MaintainerState) map[string]bool {
	out := map[string]bool{}
	for _, inst := range cfg.PublishSources() {
		if state.IsInstanceExcluded(inst.QuiInstanceID) {
			out[inst.Category] = true
		}
	}
	return out
}

// RuleFileFor builds the Rule file for the configured repository. The
// caller holds the repository lock.
func RuleFileFor(cfg *Config) (*RuleFile, error) {
	state, err := LoadMaintainerState(cfg.Paths().State)
	if err != nil {
		return nil, err
	}
	return BuildRuleFile(cfg.Paths().Repo, ruleFileSkips(cfg, state))
}

type ruleFileRule struct {
	name  string
	key   string // Qui compares names without regard to case
	order int
	json  json.RawMessage
}

// BuildRuleFile makes a Qui Rule file from the rules in a repository.
// Rules shared as Global go in "global", and so does a rule that is the
// same in every folder. A repository with a single folder has nothing to
// compare with, so its rules stay together. Folders in skip are left out.
func BuildRuleFile(repoDir string, skip map[string]bool) (*RuleFile, error) {
	repoRules, err := listRepoRules(repoDir)
	if err != nil {
		return nil, err
	}
	var global []ruleFileRule
	folders := map[string][]ruleFileRule{}
	var skipped []string
	for _, rr := range repoRules {
		if skip[rr.Category] || rr.Category == "backups" || rr.Category == "backup" || !hasConditions(rr.Raw) {
			continue
		}
		r := ruleFileRule{name: rr.Name, key: strings.ToLower(strings.TrimSpace(rr.Name)), order: rr.SortOrder}
		if r.json, err = quiImportRule(rr.Raw); err != nil {
			// One bad file must not keep the rest from being updated.
			skipped = append(skipped, rr.RepoPath)
			continue
		}
		if rr.Global {
			global = append(global, r)
		} else {
			folders[rr.Category] = append(folders[rr.Category], r)
		}
	}
	if len(global) == 0 && len(folders) == 0 {
		return nil, errNoSharedRules
	}
	names := make([]string, 0, len(folders))
	for name := range folders {
		names = append(names, name)
	}
	sort.Strings(names)

	// One rule per name and folder: with two, there is no telling which
	// belongs to which.
	byKey := map[string]map[string][]ruleFileRule{}
	for _, f := range names {
		for _, r := range folders[f] {
			if byKey[r.key] == nil {
				byKey[r.key] = map[string][]ruleFileRule{}
			}
			byKey[r.key][f] = append(byKey[r.key][f], r)
		}
	}
	taken := map[string]bool{}
	for _, r := range global {
		taken[r.key] = true
	}
	merged := map[string]bool{}
	if len(names) > 1 {
		for key, in := range byKey {
			if taken[key] || len(in) != len(names) {
				continue
			}
			first := in[names[0]]
			same, order := len(first) == 1 && canBeGlobal(first[0].json), 0
			for i, f := range names {
				if !same || len(in[f]) != 1 || !jsonEqual(first[0].json, in[f][0].json) {
					same = false
					break
				}
				if i == 0 || in[f][0].order < order {
					order = in[f][0].order
				}
			}
			if same {
				r := first[0]
				r.order = order
				global = append(global, r)
				merged[key] = true
			}
		}
	}

	type part struct {
		Name      string            `json:"name"`
		Workflows []json.RawMessage `json:"workflows"`
	}
	file := struct {
		Version   int               `json:"quiWorkflows"`
		Global    []json.RawMessage `json:"global"`
		Instances []part            `json:"instances"`
	}{Version: ruleFileVersion, Instances: []part{}}
	out := &RuleFile{Parts: []RuleFilePart{}, Skipped: skipped}
	file.Global, out.Global = inRunOrder(global)
	for _, f := range names {
		var keep []ruleFileRule
		for _, r := range folders[f] {
			if !merged[r.key] {
				keep = append(keep, r)
			}
		}
		if len(keep) == 0 {
			continue
		}
		p := RuleFilePart{Name: f}
		var rules []json.RawMessage
		rules, p.Rules = inRunOrder(keep)
		for _, name := range p.Rules {
			if len(byKey[strings.ToLower(strings.TrimSpace(name))]) > 1 {
				p.Differs = append(p.Differs, name)
			}
		}
		file.Instances = append(file.Instances, part{Name: f, Workflows: rules})
		out.Parts = append(out.Parts, p)
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(file); err != nil {
		return nil, err
	}
	out.Data = buf.Bytes()
	return out, nil
}

// hasConditions tells a rule from any other JSON file with a name, such
// as a package.json next to a script.
func hasConditions(raw json.RawMessage) bool {
	var r struct {
		Conditions map[string]json.RawMessage `json:"conditions"`
	}
	return json.Unmarshal(raw, &r) != nil || r.Conditions != nil
}

// inRunOrder sorts rules by priority. Qui ignores sortOrder on import and
// keeps the order of the file.
func inRunOrder(rules []ruleFileRule) ([]json.RawMessage, []string) {
	sort.Slice(rules, func(i, j int) bool {
		if rules[i].order != rules[j].order {
			return rules[i].order < rules[j].order
		}
		return rules[i].name < rules[j].name
	})
	out, names := make([]json.RawMessage, 0, len(rules)), make([]string, 0, len(rules))
	for _, r := range rules {
		out, names = append(out, r.json), append(names, r.name)
	}
	return out, names
}

// quiImportRule turns a published rule into what Qui exports itself. Qui
// refuses or drops keys it does not know, so only known ones are kept.
func quiImportRule(raw json.RawMessage) (json.RawMessage, error) {
	var in struct {
		Name            string          `json:"name"`
		TrackerPattern  string          `json:"trackerPattern"`
		TrackerDomains  []string        `json:"trackerDomains"`
		Conditions      json.RawMessage `json:"conditions"`
		FreeSpaceSource json.RawMessage `json:"freeSpaceSource"`
		SortingConfig   json.RawMessage `json:"sortingConfig"`
		IntervalSeconds int             `json:"intervalSeconds"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	if in.TrackerPattern == "" {
		in.TrackerPattern = strings.Join(in.TrackerDomains, ",")
	}
	if in.IntervalSeconds == defaultInterval {
		in.IntervalSeconds = 0
	}
	conditions, err := withoutOldTag(in.Conditions)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err = enc.Encode(struct {
		Name            string          `json:"name"`
		TrackerPattern  string          `json:"trackerPattern"`
		Conditions      json.RawMessage `json:"conditions,omitempty"`
		FreeSpaceSource json.RawMessage `json:"freeSpaceSource,omitempty"`
		SortingConfig   json.RawMessage `json:"sortingConfig,omitempty"`
		IntervalSeconds int             `json:"intervalSeconds,omitempty"`
	}{in.Name, in.TrackerPattern, conditions, notNull(in.FreeSpaceSource), notNull(in.SortingConfig), in.IntervalSeconds})
	return bytes.TrimSpace(buf.Bytes()), err
}

func notNull(raw json.RawMessage) json.RawMessage {
	if string(raw) == "null" {
		return nil
	}
	return raw
}

// withoutOldTag drops conditions.tag. Qui writes the first entry of
// conditions.tags there as well, for older versions. A rule that has only
// the old one gets it as a list. The order of the other keys is kept.
func withoutOldTag(raw json.RawMessage) (json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj["tag"] == nil {
		// Conditions that are not an object are for Qui to refuse.
		return raw, nil
	}
	var tags []json.RawMessage
	_ = json.Unmarshal(obj["tags"], &tags)

	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	write := func(key string, val []byte) {
		if buf.Len() == 0 {
			buf.WriteByte('{')
		} else {
			buf.WriteByte(',')
		}
		k, _ := json.Marshal(key)
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(val)
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := t.(string)
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		switch {
		case key == "tag" && len(tags) == 0 && string(val) != "null":
			write("tags", append(append([]byte{'['}, val...), ']'))
		case key == "tag", key == "tags" && len(tags) == 0:
		default:
			write(key, val)
		}
	}
	if buf.Len() == 0 {
		return json.RawMessage("{}"), nil
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// canBeGlobal reports whether Qui accepts the rule as a Global rule. One
// that names another instance, or groups by hardlinks, has to stay on an
// instance.
func canBeGlobal(rule json.RawMessage) bool {
	if bytes.Contains(rule, []byte(`"hardlink_signature"`)) {
		return false
	}
	type action struct {
		Enabled bool `json:"enabled"`
	}
	var r struct {
		Conditions struct {
			Export   action `json:"exportToInstance"`
			Transfer action `json:"transferToInstance"`
		} `json:"conditions"`
	}
	if err := json.Unmarshal(rule, &r); err != nil {
		return false
	}
	return !r.Conditions.Export.Enabled && !r.Conditions.Transfer.Enabled
}

// RuleFileState compares the Rule file in the repository with the rules.
// The caller holds the repository lock.
func RuleFileState(repoDir string, built *RuleFile) (exists, current bool) {
	data, err := os.ReadFile(filepath.Join(repoDir, RuleFileName))
	if err != nil {
		return false, false
	}
	return true, built != nil && bytes.Equal(data, built.Data)
}

// writeRuleFile updates the Rule file. The caller holds the repository
// lock and commits. When the file cannot be built it is removed: the old
// one may hold rules the user no longer shares.
func writeRuleFile(repoDir string, skip map[string]bool) error {
	path := filepath.Join(repoDir, RuleFileName)
	f, err := BuildRuleFile(repoDir, skip)
	if err == nil {
		err = replaceFile(path, f.Data)
	}
	if err == nil {
		return nil
	}
	if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		return errors.Join(err, rmErr)
	}
	if errors.Is(err, errNoSharedRules) {
		return nil
	}
	return err
}

// SetRuleFile adds the Rule file to the repository, or takes it out, and
// commits that alone. A file that is there already and was made some
// other way is copied to the backups first. If the commit fails, the repository
// is put back as it was, so the next export does not commit a file that
// nothing keeps up to date.
func SetRuleFile(ctx context.Context, cfg *Config, on bool) error {
	defer LockRepo(cfg)()
	repo := cfg.Paths().Repo
	path := filepath.Join(repo, RuleFileName)
	built, err := RuleFileFor(cfg)
	if on && err != nil {
		return err
	}
	exists, current := RuleFileState(repo, built)
	var before []byte
	if exists {
		if before, err = os.ReadFile(path); err != nil {
			return err
		}
	}
	if exists && !current {
		if err := backupFile(path, cfg.Paths().Backups); err != nil {
			return fmt.Errorf("back up %s: %w", RuleFileName, err)
		}
	}
	msg := "qui-sync: update " + RuleFileName
	switch {
	case on && !current:
		err = replaceFile(path, built.Data)
	case !on && exists:
		msg = "qui-sync: remove " + RuleFileName
		err = os.Remove(path)
	default:
		err = nil
	}
	if err != nil {
		return err
	}
	if err := commitRuleFile(ctx, repo, msg); err != nil {
		_ = runGitSilent(ctx, repo, nil, "reset", "-q", "--", RuleFileName)
		var undo error
		if exists {
			undo = replaceFile(path, before)
		} else {
			undo = os.Remove(path)
		}
		return errors.Join(fmt.Errorf("commit %s: %w", RuleFileName, err), undo)
	}
	return nil
}

func commitRuleFile(ctx context.Context, repo, msg string) error {
	if _, err := os.Stat(filepath.Join(repo, ".git")); err != nil {
		return nil // not under git: nothing to commit
	}
	out, err := runGit(ctx, repo, nil, "status", "--porcelain", "--", RuleFileName)
	if err != nil || strings.TrimSpace(out) == "" {
		return err
	}
	_ = runGitSilent(ctx, repo, nil, "config", "user.name", "qui-sync")
	_ = runGitSilent(ctx, repo, nil, "config", "user.email", "qui-sync@local")
	if _, err := runGit(ctx, repo, nil, "add", "-A", "--", RuleFileName); err != nil {
		return err
	}
	// Added and removed again before any commit: nothing left to commit.
	if out, err := runGit(ctx, repo, nil, "status", "--porcelain", "--", RuleFileName); err != nil || strings.TrimSpace(out) == "" {
		return err
	}
	_, err = runGit(ctx, repo, nil, "commit", "-m", msg, "--", RuleFileName)
	return err
}
