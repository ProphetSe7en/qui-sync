package core

import (
	"encoding/json"
	"testing"
)

func decodePayload(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestBuildUpdatePayloadMerge(t *testing.T) {
	repo := repoRule{Raw: json.RawMessage(`{
		"_slug": "delete-nohl", "_description": "note",
		"name": "Delete noHL (v2)",
		"trackerPattern": "tracker_1", "trackerDomains": ["tracker.xyz"],
		"intervalSeconds": 300,
		"conditions": {"ratio": 2},
		"sortOrder": 4
	}`)}
	live := json.RawMessage(`{
		"id": 7, "instanceId": 1, "createdAt": "x", "updatedAt": "y",
		"name": "Delete noHL",
		"trackerPattern": "real", "trackerDomains": ["real.example"],
		"enabled": true, "notify": true,
		"conditions": {"ratio": 1, "liveOnlyInside": true},
		"sortOrder": 9,
		"newerQuiField": {"a": 1}
	}`)
	raw, err := buildUpdatePayload(repo, live, DefaultPreservedFields(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := decodePayload(t, raw)

	want := map[string]any{
		"name":           "Delete noHL (v2)",           // repo wins
		"trackerPattern": "real",                       // preserved
		"enabled":        true,                         // preserved
		"notify":         true,                         // preserved
		"sortOrder":      4.0,                          // repo wins
		"newerQuiField":  map[string]any{"a": 1.0},     // live-only, kept
		"conditions":     map[string]any{"ratio": 2.0}, // replaced whole
		"trackerDomains": []any{"real.example"},        // preserved
	}
	for k, v := range want {
		gb, _ := json.Marshal(got[k])
		wb, _ := json.Marshal(v)
		if string(gb) != string(wb) {
			t.Errorf("%s = %s, want %s", k, gb, wb)
		}
	}
	// Preserved and absent from live: stays absent, the repo value is
	// not sent. Server and qui-sync fields never go out.
	for _, k := range []string{"intervalSeconds", "id", "instanceId", "createdAt", "updatedAt", "_slug", "_description"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s present in payload: %v", k, got[k])
		}
	}
}

func TestBuildUpdatePayloadRepoOwnedFieldRemoved(t *testing.T) {
	repo := repoRule{Raw: json.RawMessage(`{"name": "R", "sortOrder": 1}`)}
	live := json.RawMessage(`{"id": 1, "name": "R", "conditions": {"ratio": 1}, "sortOrder": 1}`)
	raw, err := buildUpdatePayload(repo, live, DefaultPreservedFields(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := decodePayload(t, raw)["conditions"]; ok {
		t.Error("conditions kept from live although the repo rule has none")
	}
}

func TestBuildUpdatePayloadSortOverrideWins(t *testing.T) {
	repo := repoRule{Raw: json.RawMessage(`{"name": "R", "sortOrder": 1}`)}
	live := json.RawMessage(`{"id": 1, "name": "R", "sortOrder": 5}`)
	o := 12
	raw, err := buildUpdatePayload(repo, live, DefaultPreservedFields(), &o)
	if err != nil {
		t.Fatal(err)
	}
	if got := decodePayload(t, raw)["sortOrder"]; got != 12.0 {
		t.Errorf("sortOrder = %v, want the override 12", got)
	}
}

func TestBuildUpdatePayloadRejectsNonObjectLive(t *testing.T) {
	repo := repoRule{Raw: json.RawMessage(`{"name": "R"}`)}
	if _, err := buildUpdatePayload(repo, json.RawMessage(`null`), nil, nil); err == nil {
		t.Error("null live rule accepted")
	}
}
