package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Qui 1.38 added Global rules: automations that belong to no instance
// and run on all of them. They have their own endpoints and are not in
// any instance's list, so everything that should cover them has to ask
// for them by name.

// GlobalBackupID stands for the Global rules where the backup code
// takes an instance id. It is not a Qui id and is never sent to Qui:
// the functions that accept it call the separate Global methods below,
// so a missing or wrong instance id cannot reach rules that run on
// every instance.
const GlobalBackupID = -1

// GlobalBackupName is the Global rules' directory under backups-full
// and their key in the API.
const GlobalBackupName = "global"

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
		if rules[i].Raw, err = withoutListOnlyFields(rules[i].Raw); err != nil {
			return nil, fmt.Errorf("decode Global rule %q: %w", rules[i].Name, err)
		}
	}
	return rules, nil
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
	dir, n, err := CreateBackup(ctx, cfg, client, GlobalBackupID)
	if skipGlobalBackup(err) {
		return GlobalBackupResult{}, nil
	}
	if err != nil {
		return GlobalBackupResult{}, err
	}
	return GlobalBackupResult{Rules: n, Dir: dir}, nil
}
