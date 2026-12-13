package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Qui 1.38 added Global rules: automations that belong to no instance
// and run on all of them. They have their own endpoints and are not in
// any instance's list, so everything that should cover them has to ask
// for them by name.

// GlobalID stands for the Global rules where qui-sync otherwise uses an
// instance id: in backups, in state and in the Publish and Subscribe
// code. It is not a Qui id and is never sent to Qui. ListRules,
// CreateRule and UpdateRule turn it into the separate Global endpoints,
// so a missing or wrong instance id cannot reach rules that run on
// every instance.
const GlobalID = -1

// GlobalBackupName is the Global rules' directory under backups-full
// and their key in the API.
const GlobalBackupName = "global"

// GlobalCategory is the folder a share repository keeps Global rules in.
// No instance can use it as its folder while Global rules are shared.
const GlobalCategory = "global"

// GlobalMarkerFile marks a rule folder as holding Global rules. The
// folder name alone is not enough: "global" may be an ordinary folder in
// a repository from before Global rules. Older qui-sync versions only
// read .json files, so they ignore it.
const GlobalMarkerFile = ".qui-sync-global"

const globalMarkerText = `The rules in this folder are Global rules: in Qui they belong to no
instance and run on all of them. qui-sync reads this file to add them as
Global rules. Keep it here.
`

var (
	// ErrGlobalRulesUnsupported: this Qui is older than Global rules.
	ErrGlobalRulesUnsupported = errors.New("this Qui version has no Global rules (they need Qui 1.38 or newer)")
	// ErrGlobalRulesForbidden: Qui only gives Global rules to a key
	// that is not limited to certain instances.
	ErrGlobalRulesForbidden = errors.New("the Qui API key has no access to Global rules. Use a key that is not limited to certain instances")
	// ErrNoGlobalRules: Qui has Global rules, but none are set up.
	ErrNoGlobalRules = errors.New("there are no Global rules to back up")
)

func (c *QuiClient) globalURL() string { return c.baseURL + "/api/automations/global" }

// ListGlobalAutomations fetches the Global rules. An older Qui answers
// 404, returned as ErrGlobalRulesUnsupported; a 403 is returned as
// ErrGlobalRulesForbidden. Every other failure is a plain error, so a
// caller never mistakes "could not read" for "has none".
func (c *QuiClient) ListGlobalAutomations(ctx context.Context) ([]Automation, error) {
	body, err := c.do(ctx, "GET", c.globalURL(), nil)
	if err != nil {
		var status *quiStatusError
		if errors.As(err, &status) {
			switch status.code {
			case http.StatusNotFound:
				return nil, ErrGlobalRulesUnsupported
			case http.StatusForbidden:
				return nil, ErrGlobalRulesForbidden
			}
		}
		return nil, err
	}
	rules, err := decodeAutomations(body)
	if err != nil {
		return nil, err
	}
	for i := range rules {
		rules[i].ExcludedOn = excludedInstances(rules[i].Raw)
		if rules[i].Raw, err = withoutListOnlyFields(rules[i].Raw); err != nil {
			return nil, fmt.Errorf("decode Global rule %q: %w", rules[i].Name, err)
		}
	}
	return rules, nil
}

// excludedInstances reads which instances Qui says a Global rule is set
// not to run on. An instance that only lacks something the rule needs is
// not one of them.
func excludedInstances(raw json.RawMessage) []int {
	var rule struct {
		WillNotRunOn []struct {
			Excluded   bool `json:"excluded"`
			InstanceID int  `json:"instanceId"`
		} `json:"willNotRunOn"`
	}
	if err := json.Unmarshal(raw, &rule); err != nil {
		return nil
	}
	var out []int
	for _, skip := range rule.WillNotRunOn {
		if skip.Excluded {
			out = append(out, skip.InstanceID)
		}
	}
	return out
}

// withoutListOnlyFields drops willNotRunOn, which Qui works out for the
// list and does not store. Qui refuses a rule that is sent back with
// it, and it changes when an instance goes offline, which would make an
// unchanged rule look changed.
func withoutListOnlyFields(raw json.RawMessage) (json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	delete(obj, "willNotRunOn")
	return json.Marshal(obj)
}

// CreateGlobalAutomation adds a Global rule and returns its id.
func (c *QuiClient) CreateGlobalAutomation(ctx context.Context, payload json.RawMessage) (int, error) {
	body, err := c.do(ctx, "POST", c.globalURL(), bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	return decodeCreatedID(body)
}

// UpdateGlobalAutomation replaces the content of a Global rule.
func (c *QuiClient) UpdateGlobalAutomation(ctx context.Context, ruleID int, payload json.RawMessage) error {
	_, err := c.do(ctx, "PUT", fmt.Sprintf("%s/%d", c.globalURL(), ruleID), bytes.NewReader(payload))
	return err
}

// MoveRuleToGlobal makes an instance rule a Global rule. Qui keeps its
// id, turns it off and puts it last among the Global rules. A Qui that
// can limit Global rules to some instances limits it to this one.
func (c *QuiClient) MoveRuleToGlobal(ctx context.Context, instanceID, ruleID int) error {
	payload, err := json.Marshal(map[string]int{"instanceId": instanceID, "ruleId": ruleID})
	if err != nil {
		return err
	}
	_, err = c.do(ctx, "POST", c.globalURL()+"/move", bytes.NewReader(payload))
	return err
}

// ListRules lists an instance's rules, or the Global rules for GlobalID.
func (c *QuiClient) ListRules(ctx context.Context, id int) ([]Automation, error) {
	if id == GlobalID {
		return c.ListGlobalAutomations(ctx)
	}
	return c.ListAutomations(ctx, id)
}

// CreateRule adds a rule to an instance, or a Global rule for GlobalID.
func (c *QuiClient) CreateRule(ctx context.Context, id int, payload json.RawMessage) (int, error) {
	if id == GlobalID {
		return c.CreateGlobalAutomation(ctx, payload)
	}
	return c.CreateAutomation(ctx, id, payload)
}

// UpdateRule replaces a rule on an instance, or a Global rule for
// GlobalID.
func (c *QuiClient) UpdateRule(ctx context.Context, id, ruleID int, payload json.RawMessage) error {
	if id == GlobalID {
		return c.UpdateGlobalAutomation(ctx, ruleID, payload)
	}
	return c.UpdateAutomation(ctx, id, ruleID, payload)
}

// ValidTarget reports whether id names somewhere rules can live: a Qui
// instance or the Global rules.
func ValidTarget(id int) bool { return id > 0 || id == GlobalID }

// isGlobalFolder reports whether a rule folder is marked as holding
// Global rules. The marker must be a regular file, as for rule files: a
// subscribed repository is third-party content.
func isGlobalFolder(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, GlobalMarkerFile))
	return err == nil && info.Mode().IsRegular()
}

// globalRulesByID returns the Global rules by id, to tell a rule that
// was moved to Global from one that was deleted: Qui keeps the id when
// it moves a rule. A Qui without Global rules gives an empty map. Any
// failure to read them is an error, so a caller never takes a moved rule
// for a deleted one.
func globalRulesByID(ctx context.Context, client *QuiClient) (map[int]Automation, error) {
	rules, err := client.ListGlobalAutomations(ctx)
	if errors.Is(err, ErrGlobalRulesUnsupported) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make(map[int]Automation, len(rules))
	for _, r := range rules {
		out[r.ID] = r
	}
	return out, nil
}

// sameNameAfterMove reports whether a Global rule's name is the name the
// rule had on its instance. Qui adds " (imported)" or " (imported 2)"
// when a Global rule by that name already exists.
func sameNameAfterMove(global, before string) bool {
	global, before = strings.TrimSpace(global), strings.TrimSpace(before)
	if global == before {
		return true
	}
	rest, ok := strings.CutPrefix(global, before+" (imported")
	return ok && strings.HasSuffix(rest, ")")
}

// skipGlobalBackup reports whether a Global backup error only means
// there is nothing to back up. A scheduled run passes over it quietly;
// any other error counts as a failed backup.
func skipGlobalBackup(err error) bool {
	return errors.Is(err, ErrGlobalRulesUnsupported) || errors.Is(err, ErrNoGlobalRules)
}

// withInstanceSelection prepares a backed-up Global rule for writing over
// live. Qui can limit a Global rule to some instances. It leaves the
// choice out of a rule that runs on all of them, and keeps the stored
// choice when an update does not mention one, so a backup of a rule that
// ran everywhere has to say so.
func withInstanceSelection(payload []byte, live json.RawMessage) ([]byte, error) {
	var rule, current map[string]json.RawMessage
	if err := json.Unmarshal(payload, &rule); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(live, &current); err != nil {
		return nil, err
	}
	if _, ok := rule["instanceSelection"]; ok || current["instanceSelection"] == nil {
		return payload, nil
	}
	rule["instanceSelection"] = json.RawMessage(`{"mode":"all","instances":[]}`)
	return json.Marshal(rule)
}

// GlobalBackupResult is what a schedule run did with the Global rules.
// Both fields are zero when there was nothing to back up.
type GlobalBackupResult struct {
	Rules int
	Dir   string
}

// BackupGlobalForSchedule backs up the Global rules as part of a
// schedule run. Every schedule covers them, since they belong to no
// instance a schedule could pick.
func BackupGlobalForSchedule(ctx context.Context, cfg *Config, client *QuiClient) (GlobalBackupResult, error) {
	dir, n, err := CreateBackup(ctx, cfg, client, GlobalID)
	if skipGlobalBackup(err) {
		return GlobalBackupResult{}, nil
	}
	if err != nil {
		return GlobalBackupResult{}, err
	}
	return GlobalBackupResult{Rules: n, Dir: dir}, nil
}
