package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeQui is an in-memory Qui API for tests of the paths that write to
// Qui. It serves the endpoints QuiClient uses, keeps rules per instance
// as raw JSON objects, records every request, and can be told to fail
// writes for chosen rules.
//
// PUT replaces the stored rule with the payload, keeping only id,
// instanceId and createdAt (updatedAt is set anew on every save), so a field the payload leaves out is gone
// afterwards. That is how a field-by-field replace behaves, and it is
// what lets a test see a field being dropped on update.
type fakeQui struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	instances map[int]string                 // id -> name
	rules     map[int]map[int]map[string]any // instance -> rule id -> rule
	// global holds the Global rules. nil stands for a Qui older than
	// Global rules, which answers 404. globalStatus, when set, is
	// returned for every Global request instead.
	global       map[int]map[string]any
	globalStatus int
	// globalOnly limits a Global rule to one instance.
	globalOnly map[int]int
	// failGlobalPUT makes every update of a Global rule fail.
	failGlobalPUT bool
	nextID        int
	requests      []fakeRequest
	failPUT       map[int]bool // rule id -> PUT returns 500
	failList      bool         // every list returns 500
	listCalls     int          // automation list GETs served so far
	// failListFrom makes list calls fail from this call number on
	// (counted by listCalls, 1-based); 0 turns it off.
	failListFrom int
	// failListOnly makes exactly this list call fail; 0 turns it off.
	failListOnly int
	saves        int // POST and PUT served, drives updatedAt
	// normalize, when set, rewrites every rule Qui stores on POST and
	// PUT, the way a real Qui may fill in defaults.
	normalize func(rule map[string]any)
	// onRequest, when set, runs for every logged request before it is
	// served (with the fake's lock held).
	onRequest func(method, path string)
}

type fakeRequest struct {
	Method string
	Path   string
	Body   map[string]any
}

func newFakeQui(t *testing.T) *fakeQui {
	t.Helper()
	f := &fakeQui{
		t:         t,
		instances: map[int]string{1: "seedbox"},
		rules:     map[int]map[int]map[string]any{1: {}},
		nextID:    100,
		failPUT:   map[int]bool{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeQui) client() *QuiClient { return NewQuiClient(f.srv.URL, "test-key") }

func (f *fakeQui) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var body map[string]any
	if r.Body != nil {
		data, _ := io.ReadAll(r.Body)
		if len(data) > 0 {
			if err := json.Unmarshal(data, &body); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
		}
	}
	if r.URL.Path == "/health" {
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Header.Get("X-API-Key") != "test-key" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// Logged after the auth check, so a rejected request never counts
	// as a write.
	f.requests = append(f.requests, fakeRequest{Method: r.Method, Path: r.URL.Path, Body: body})
	if f.onRequest != nil {
		f.onRequest(r.Method, r.URL.Path)
	}
	if r.URL.Path == "/api/instances" && r.Method == http.MethodGet {
		var out []map[string]any
		for id, name := range f.instances {
			out = append(out, map[string]any{"id": id, "name": name})
		}
		writeFakeJSON(w, out)
		return
	}

	if rest, ok := strings.CutPrefix(r.URL.Path, "/api/automations/global"); ok {
		f.serveGlobal(w, r, strings.Trim(rest, "/"), body)
		return
	}

	// /api/instances/{id}/automations[/{rid}]
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 4 || parts[0] != "api" || parts[1] != "instances" || parts[3] != "automations" {
		http.NotFound(w, r)
		return
	}
	inst, err := strconv.Atoi(parts[2])
	if err != nil || f.rules[inst] == nil {
		http.NotFound(w, r)
		return
	}
	rules := f.rules[inst]

	if len(parts) == 4 {
		switch r.Method {
		case http.MethodGet:
			f.listCalls++
			if f.failList || (f.failListFrom > 0 && f.listCalls >= f.failListFrom) || f.listCalls == f.failListOnly {
				http.Error(w, "list failed", http.StatusInternalServerError)
				return
			}
			out := make([]map[string]any, 0, len(rules))
			for _, id := range sortedIDs(rules) {
				out = append(out, rules[id])
			}
			writeFakeJSON(w, out)
		case http.MethodPost:
			f.nextID++
			id := f.nextID
			rule := map[string]any{}
			for k, v := range body {
				rule[k] = v
			}
			rule["id"] = id
			rule["instanceId"] = inst
			rule["createdAt"] = "2026-01-01T00:00:00Z"
			rule["updatedAt"] = f.nextUpdatedAt()
			if f.normalize != nil {
				f.normalize(rule)
			}
			rules[id] = rule
			writeFakeJSON(w, rule)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}

	rid, err := strconv.Atoi(parts[4])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	existing, ok := rules[rid]
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodPut:
		if f.failPUT[rid] {
			http.Error(w, "update failed", http.StatusInternalServerError)
			return
		}
		rule := map[string]any{}
		for k, v := range body {
			rule[k] = v
		}
		rule["id"] = rid
		rule["instanceId"] = inst
		rule["createdAt"] = existing["createdAt"]
		rule["updatedAt"] = f.nextUpdatedAt()
		if f.normalize != nil {
			f.normalize(rule)
		}
		rules[rid] = rule
		writeFakeJSON(w, rule)
	case http.MethodDelete:
		delete(rules, rid)
		w.WriteHeader(http.StatusNoContent)
	default:
		// Qui has no single-rule GET; QuiClient must not need one.
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// serveGlobal is Qui's Global rules API. As in Qui, the list carries
// willNotRunOn, and a save that sends it back is refused.
func (f *fakeQui) serveGlobal(w http.ResponseWriter, r *http.Request, rid string, body map[string]any) {
	if f.globalStatus != 0 {
		http.Error(w, "no", f.globalStatus)
		return
	}
	if f.global == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPost && rid == "move" {
		inst, _ := body["instanceId"].(float64)
		id, _ := body["ruleId"].(float64)
		rule := f.rules[int(inst)][int(id)]
		if rule == nil {
			http.NotFound(w, r)
			return
		}
		name, _ := rule["name"].(string)
		for _, g := range f.global {
			if g["name"] == name {
				name += " (imported)"
				break
			}
		}
		f.moveToGlobalLocked(int(inst), int(id), name)
		writeFakeJSON(w, map[string]any{"sameNameRules": []any{}})
		return
	}
	for _, k := range []string{"willNotRunOn", "id", "instanceId", "createdAt", "updatedAt", "_slug"} {
		if _, ok := body[k]; ok {
			http.Error(w, k+": unknown key", http.StatusBadRequest)
			return
		}
	}
	save := func(id int) {
		rule := cloneMap(body)
		rule["id"] = id
		rule["createdAt"] = "2026-01-01T00:00:00Z"
		rule["updatedAt"] = f.nextUpdatedAt()
		f.global[id] = rule
		writeFakeJSON(w, rule)
	}
	id, _ := strconv.Atoi(rid)
	switch {
	case r.Method == http.MethodGet && rid == "":
		out := make([]map[string]any, 0, len(f.global))
		for _, id := range sortedIDs(f.global) {
			rule := cloneMap(f.global[id])
			skips := []any{map[string]any{"instanceId": 1, "instanceName": "one", "requires": "local access"}}
			if only, ok := f.globalOnly[id]; ok {
				for inst := range f.rules {
					if inst != only {
						skips = append(skips, map[string]any{"instanceId": inst, "instanceName": "other", "excluded": true})
					}
				}
			}
			rule["willNotRunOn"] = skips
			out = append(out, rule)
		}
		writeFakeJSON(w, out)
	case r.Method == http.MethodPost && rid == "":
		f.nextID++
		save(f.nextID)
	case r.Method == http.MethodPut && f.failGlobalPUT:
		http.Error(w, "update failed", http.StatusInternalServerError)
	case r.Method == http.MethodPut && f.global[id] != nil:
		save(id)
	default:
		http.NotFound(w, r)
	}
}

// addGlobal adds a Global rule and returns its id.
func (f *fakeQui) addGlobal(rule map[string]any) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.global == nil {
		f.global = map[int]map[string]any{}
	}
	f.nextID++
	rule = cloneMap(rule)
	rule["id"] = f.nextID
	rule["updatedAt"] = f.nextUpdatedAt()
	f.global[f.nextID] = rule
	return f.nextID
}

// moveToGlobal is Qui's "Move to Global": the rule keeps its id, leaves
// the instance and is turned off.
func (f *fakeQui) moveToGlobal(inst, id int, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moveToGlobalLocked(inst, id, name)
}

func (f *fakeQui) moveToGlobalLocked(inst, id int, name string) {
	if f.global == nil {
		f.global = map[int]map[string]any{}
	}
	rule := cloneMap(f.rules[inst][id])
	delete(rule, "instanceId")
	rule["enabled"] = false
	rule["name"] = name
	last := 0.0
	for _, g := range f.global {
		if n, ok := g["sortOrder"].(float64); ok && n > last {
			last = n
		}
	}
	rule["sortOrder"] = last + 1
	f.global[id] = rule
	delete(f.rules[inst], id)
}

// globalRule returns a copy of a Global rule, or nil when it is gone.
func (f *fakeQui) globalRule(id int) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.global[id] == nil {
		return nil
	}
	return cloneMap(f.global[id])
}

// globalRules returns copies of every Global rule.
func (f *fakeQui) globalRules() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, id := range sortedIDs(f.global) {
		out = append(out, cloneMap(f.global[id]))
	}
	return out
}

// editGlobal changes fields of a Global rule as a user would in Qui.
func (f *fakeQui) editGlobal(id int, fields map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, v := range fields {
		f.global[id][k] = v
	}
}

// withGlobal makes the fake a Qui that has Global rules, none set up.
func (f *fakeQui) withGlobal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.global == nil {
		f.global = map[int]map[string]any{}
	}
}

func (f *fakeQui) setGlobalStatus(code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.globalStatus = code
}

// nextUpdatedAt returns a new updatedAt for each save, as Qui does, so
// two lists around a write never match byte for byte. Caller holds f.mu.
func (f *fakeQui) nextUpdatedAt() string {
	f.saves++
	return fmt.Sprintf("2026-01-02T00:00:00.%06dZ", f.saves)
}

func writeFakeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func sortedIDs(m map[int]map[string]any) []int {
	ids := make([]int, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	for i := 1; i < len(ids); i++ {
		for j := i; j > 0 && ids[j] < ids[j-1]; j-- {
			ids[j], ids[j-1] = ids[j-1], ids[j]
		}
	}
	return ids
}

// addRule stores a rule in an instance and returns its id. The map is
// copied, so the caller can keep editing its own.
func (f *fakeQui) addRule(inst int, rule map[string]any) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := f.nextID
	cp := cloneMap(rule)
	cp["id"] = id
	cp["instanceId"] = inst
	cp["createdAt"] = "2026-01-01T00:00:00Z"
	if f.rules[inst] == nil {
		f.rules[inst] = map[int]map[string]any{}
	}
	f.rules[inst][id] = cp
	return id
}

// rule returns a copy of a stored rule, or nil when it is gone.
func (f *fakeQui) rule(inst, id int) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rules[inst][id]
	if !ok {
		return nil
	}
	return cloneMap(r)
}

// ruleByName returns a copy of the first rule with that name.
func (f *fakeQui) ruleByName(inst int, name string) (int, map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range sortedIDs(f.rules[inst]) {
		if f.rules[inst][id]["name"] == name {
			return id, cloneMap(f.rules[inst][id])
		}
	}
	return 0, nil
}

// editRule changes fields of a stored rule the way a user editing it
// in Qui's UI would.
func (f *fakeQui) editRule(inst, id int, fields map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, v := range fields {
		f.rules[inst][id][k] = v
	}
}

// allRules returns copies of every rule in an instance.
func (f *fakeQui) allRules(inst int) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, id := range sortedIDs(f.rules[inst]) {
		out = append(out, cloneMap(f.rules[inst][id]))
	}
	return out
}

func (f *fakeQui) deleteRule(inst, id int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rules[inst], id)
}

func (f *fakeQui) setFailPUT(id int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failPUT[id] = true
}

// failListAfter makes the n-th automation list from now on, and every
// one after it, fail.
func (f *fakeQui) failListAfter(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failListFrom = f.listCalls + n
}

// failListCall makes only the n-th list call from now fail.
func (f *fakeQui) failListCall(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failListOnly = f.listCalls + n
}

func (f *fakeQui) listCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}

// writes returns the POST, PUT and DELETE requests seen so far.
func (f *fakeQui) writes() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeRequest
	for _, r := range f.requests {
		if r.Method != http.MethodGet {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeQui) resetRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}

func cloneMap(m map[string]any) map[string]any {
	data, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	return out
}

// ---- subscription fixture ----

// subFixture is a subscriber setup: a maintainer repository on disk
// (a plain git repo used as the remote), a config whose sources dir
// holds the subscription clone, consumer state, and a fake Qui.
type subFixture struct {
	t      *testing.T
	cfg    *Config
	state  *ConsumerState
	qui    *fakeQui
	slug   string
	remote string // maintainer repo, served to the clone over file://
}

const fixtureInstance = 1

func newSubFixture(t *testing.T) *subFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	// qui-sync's git calls inherit the environment. Without this, a
	// fetch can start a background gc or maintenance run that is still
	// writing when the test ends, and TempDir cleanup fails.
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "gc.auto")
	t.Setenv("GIT_CONFIG_VALUE_0", "0")
	t.Setenv("GIT_CONFIG_KEY_1", "maintenance.auto")
	t.Setenv("GIT_CONFIG_VALUE_1", "false")
	root := t.TempDir()
	fx := &subFixture{
		t:      t,
		cfg:    &Config{Mode: "consumer", RepoDir: filepath.Join(root, "data", "repo")},
		qui:    newFakeQui(t),
		slug:   "maintainer-rules",
		remote: filepath.Join(root, "remote"),
	}
	if err := os.MkdirAll(fx.remote, 0o755); err != nil {
		t.Fatal(err)
	}
	fx.git("init", "-q", "-b", "main")
	st, err := LoadConsumerState(fx.cfg.Paths().State)
	if err != nil {
		t.Fatal(err)
	}
	fx.state = st
	if err := st.AddSubscription(fx.slug, "file://"+fx.remote, "main", SubscriptionAuth{Mode: GitAuthPublic}, "", fixtureInstance); err != nil {
		t.Fatal(err)
	}
	return fx
}

func (fx *subFixture) git(args ...string) {
	fx.t.Helper()
	full := append([]string{"-c", "user.name=test", "-c", "user.email=test@example.invalid",
		"-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Dir = fx.remote
	// Tests run from inside a git hook inherit these; they would point
	// git at the enclosing repository instead of the fixture.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_DIR=") && !strings.HasPrefix(kv, "GIT_WORK_TREE=") && !strings.HasPrefix(kv, "GIT_INDEX_FILE=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		fx.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// publish writes rule files into the maintainer repo and commits them.
// files maps "<category>/<file name>" to the rule object; a nil value
// removes the file.
func (fx *subFixture) publish(files map[string]map[string]any) {
	fx.t.Helper()
	for rel, rule := range files {
		path := filepath.Join(fx.remote, filepath.FromSlash(rel)+".json")
		if rule == nil {
			if err := os.Remove(path); err != nil {
				fx.t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			fx.t.Fatal(err)
		}
		data, err := json.MarshalIndent(rule, "", "  ")
		if err != nil {
			fx.t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			fx.t.Fatal(err)
		}
	}
	fx.git("add", "-A")
	fx.git("commit", "-q", "--allow-empty", "-m", "publish")
}

func (fx *subFixture) pull() {
	fx.t.Helper()
	if _, err := PullSubscription(context.Background(), fx.cfg, fx.state, fx.slug); err != nil {
		fx.t.Fatalf("pull: %v", err)
	}
}

func (fx *subFixture) plan() *SyncPlan {
	fx.t.Helper()
	p, err := PlanSync(context.Background(), fx.cfg, fx.qui.client(), fx.state, fx.slug, fixtureInstance)
	if err != nil {
		fx.t.Fatalf("plan: %v", err)
	}
	return p
}

func (fx *subFixture) apply(decisions []SyncApplyDecision, deactivate ...string) *SyncApplyResult {
	fx.t.Helper()
	res, err := ApplySync(context.Background(), fx.cfg, fx.qui.client(), fx.state, fx.slug, SyncApplyRequest{
		QuiInstanceID:     fixtureInstance,
		Decisions:         decisions,
		DeactivateRemoved: deactivate,
	})
	if err != nil {
		fx.t.Fatalf("apply: %v", err)
	}
	return res
}

// applyPlan applies every rule in the plan with the action the plan
// suggests, the way clicking Apply without changing anything does.
func (fx *subFixture) applyPlan(p *SyncPlan, autoSync bool) *SyncApplyResult {
	fx.t.Helper()
	var ds []SyncApplyDecision
	for _, r := range p.Rules {
		ds = append(ds, SyncApplyDecision{RepoPath: r.RepoPath, Action: r.Action, QuiRuleID: r.QuiRuleID, AutoSync: autoSync})
	}
	return fx.apply(ds)
}

// autoSyncTick runs one auto-sync pass against the fixture. runOnce
// logs errors and carries on, so a tick that failed to pull would look
// like a tick that chose to do nothing. The tick must therefore reach
// Plan, which lists the target instance's rules.
func (fx *subFixture) autoSyncTick() {
	fx.t.Helper()
	before := fx.qui.listCount()
	w := NewAutoSyncWorker(
		func() *Config { return fx.cfg },
		func() *ConsumerState { return fx.state },
		func() (*QuiClient, error) { return fx.qui.client(), nil },
	)
	w.runOnce(context.Background())
	if fx.qui.listCount() == before {
		fx.t.Fatal("auto-sync tick never reached Plan (pull failed?)")
	}
}

func (fx *subFixture) entry(repoPath string) *SubRuleStateData {
	fx.t.Helper()
	sub := fx.state.SubscriptionSnapshot(fx.slug)
	if sub == nil {
		fx.t.Fatal("subscription gone from state")
	}
	return sub.Rules[repoPath]
}

// repoRuleFile is a rule as a maintainer's export writes it: placeholder
// trackers, no id or enabled flag.
func repoRuleFile(slug, name string, ratio float64) map[string]any {
	return map[string]any{
		"_slug":           slug,
		"name":            name,
		"trackerPattern":  "tracker_1",
		"trackerDomains":  []any{"tracker.xyz"},
		"intervalSeconds": 3600,
		"sortOrder":       5,
		"conditions": map[string]any{
			"schemaVersion": "1",
			"delete":        map[string]any{"enabled": true, "mode": "delete"},
			"ratio":         ratio,
		},
	}
}

func mustFind(t *testing.T, p *SyncPlan, repoPath string) SyncPlanRule {
	t.Helper()
	for _, r := range p.Rules {
		if r.RepoPath == repoPath {
			return r
		}
	}
	t.Fatalf("plan has no rule %s; rules: %+v", repoPath, p.Rules)
	return SyncPlanRule{}
}

func conditionRatio(rule map[string]any) any {
	c, _ := rule["conditions"].(map[string]any)
	return c["ratio"]
}

func describeWrites(ws []fakeRequest) string {
	var b strings.Builder
	for _, w := range ws {
		fmt.Fprintf(&b, "%s %s; ", w.Method, w.Path)
	}
	return b.String()
}
