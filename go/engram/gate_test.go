package engram

import (
	"strings"
	"testing"
)

// Every refusal must happen before a subprocess exists: the latch is the first
// thing the tool path runs, so a refused call leaves spawnCount at zero.
func TestReadOnlyGateRefusesBeforeAnySubprocess(t *testing.T) {
	cases := []struct {
		name    string
		params  map[string]any
		wantMsg string
	}{
		{"record", map[string]any{"action": "record", "kind": "decision", "summary": "s"}, `action "record" is a write action`},
		{"link", map[string]any{"action": "link", "from_id": "a", "to_id": "b"}, `action "link" is a write action`},
		{"verify", map[string]any{"action": "verify", "id": "mem_1"}, `action "verify" is a write action`},
		{"supersede", map[string]any{"action": "supersede", "id": "mem_1", "new_id": "mem_2"}, `action "supersede" is a write action`},
		{"archive", map[string]any{"action": "archive", "id": "mem_1"}, `action "archive" is a write action`},
		{"sync_push", map[string]any{"action": "sync_push"}, `action "sync_push" is a write action`},
		{"sync_pull", map[string]any{"action": "sync_pull"}, `action "sync_pull" is a write action`},
		{"uppercase write action", map[string]any{"action": "  RECORD "}, `action "record" is a write action`},
		{"unknown action", map[string]any{"action": "nuke"}, `action "nuke" is not allowed in a read-only session`},
		{"missing action", map[string]any{"query": "x"}, `requires a string "action"`},
		{"non-string action", map[string]any{"action": 7}, `requires a string "action", got int`},
		{"blank action", map[string]any{"action": "   "}, `requires a non-empty "action"`},
		{"audit write switch true", map[string]any{"action": "audit", "archive_merged_dead_ends": true}, "refuses archive_merged_dead_ends=true"},
		{"audit write switch string", map[string]any{"action": "audit", "archive_merged_dead_ends": "true"}, `refuses archive_merged_dead_ends="true"`},
		{"consolidate apply true", map[string]any{"action": "consolidate", "apply": true}, "refuses apply=true"},
		{"consolidate apply number", map[string]any{"action": "consolidate", "apply": 1}, "refuses apply=1"},
		{"doctor fix true", map[string]any{"action": "doctor", "fix": true}, "refuses fix=true"},
		{"doctor fix string false", map[string]any{"action": "doctor", "fix": "false"}, `refuses fix="false"`},
		{"write switch with null value", map[string]any{"action": "doctor", "fix": nil}, "refuses fix=<nil>"},
		{"write switch on another action", map[string]any{"action": "recall", "apply": true}, "refuses apply=true"},
	}

	harness := newStubHarness(t, "echo")
	rt := harness.engine(roleSnapshot{DispatchRole: "verifier"})

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := rt.call(t.Context(), "/root/workspace/demo", tc.params)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			result, ok := res.(toolResult)
			if !ok {
				t.Fatalf("unexpected result type %T", res)
			}
			if !result.IsError {
				t.Fatalf("expected IsError=true, got %+v", result)
			}
			if len(result.Content) != 1 || !strings.Contains(result.Content[0].Text, tc.wantMsg) {
				t.Fatalf("result text %q does not contain %q", result.Content, tc.wantMsg)
			}
		})
	}

	if got := rt.client().spawnCount(); got != 0 {
		t.Fatalf("refused calls spawned %d subprocess(es); the latch must run first", got)
	}
	if got := len(harness.spawns()); got != 0 {
		t.Fatalf("command seam was called %d time(s) for refused calls", got)
	}
}

// The read-only allow-list must still reach the backend for every read action,
// including the dual-state ones with an explicit false switch.
func TestReadOnlyAllowsListedActions(t *testing.T) {
	allowed := []map[string]any{
		{"action": "prime"},
		{"action": "recall", "query": "q"},
		{"action": "timeline", "anchor_id": "mem_1"},
		{"action": "batch_get", "ids": []any{"mem_1"}},
		{"action": "graph", "id": "mem_1"},
		{"action": "check_diff", "staged": true},
		{"action": "list"},
		{"action": "get", "id": "mem_1"},
		{"action": "audit", "archive_merged_dead_ends": false},
		{"action": "consolidate", "apply": false},
		{"action": "doctor", "fix": false},
		{"action": "  Recall "},
	}

	harness := newStubHarness(t, "echo")
	rt := harness.engine(roleSnapshot{DispatchRole: "verifier"})

	for _, params := range allowed {
		res, err := rt.call(t.Context(), "/root/workspace/demo", params)
		if err != nil {
			t.Fatalf("%v: unexpected error: %v", params, err)
		}
		result, ok := res.(toolResult)
		if !ok || result.IsError {
			t.Fatalf("%v: expected a successful read, got %+v", params, res)
		}
		if !strings.HasPrefix(result.Content[0].Text, "echo:") {
			t.Fatalf("%v: unexpected text %q", params, result.Content[0].Text)
		}
	}

	// One process serves every call: the read path reuses the backend.
	if got := rt.client().spawnCount(); got != 1 {
		t.Fatalf("read calls spawned %d subprocess(es), want 1", got)
	}
	// The read-only flag is passed on the backend argv.
	spawns := harness.spawns()
	if len(spawns) != 1 {
		t.Fatalf("unexpected spawn count %d", len(spawns))
	}
	wantArgv := "mcp --read-only --allowed-roots /root/workspace --require-project-path"
	if got := strings.Join(spawns[0][1:], " "); got != wantArgv {
		t.Fatalf("read-only argv = %q, want %q", got, wantArgv)
	}
}

// A writable session is not gated, and its argv has no --read-only flag.
func TestWritableSessionIsNotGated(t *testing.T) {
	harness := newStubHarness(t, "echo")
	rt := harness.engine(roleSnapshot{DispatchRole: "worker"})

	res, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{
		"action": "record", "kind": "decision", "summary": "s",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result, ok := res.(toolResult)
	if !ok || result.IsError {
		t.Fatalf("worker session must be able to record, got %+v", res)
	}
	spawns := harness.spawns()
	if len(spawns) != 1 {
		t.Fatalf("unexpected spawn count %d", len(spawns))
	}
	wantArgv := "mcp --allowed-roots /root/workspace --require-project-path"
	if got := strings.Join(spawns[0][1:], " "); got != wantArgv {
		t.Fatalf("writable argv = %q, want %q", got, wantArgv)
	}
}

func TestFillProjectPath(t *testing.T) {
	cases := []struct {
		name     string
		params   map[string]any
		cwd      string
		wantPath any
		present  bool
	}{
		{
			name:     "missing project_path is filled from cwd",
			params:   map[string]any{"action": "recall"},
			cwd:      "/root/workspace/demo/../demo",
			wantPath: "/root/workspace/demo",
			present:  true,
		},
		{
			name:     "blank project_path is filled from cwd",
			params:   map[string]any{"action": "recall", "project_path": "   "},
			cwd:      "/root/workspace/demo",
			wantPath: "/root/workspace/demo",
			present:  true,
		},
		{
			name:     "explicit project_path is passed through verbatim",
			params:   map[string]any{"action": "recall", "project_path": "/root/workspace/other/../repo"},
			cwd:      "/root/workspace/demo",
			wantPath: "/root/workspace/other/../repo",
			present:  true,
		},
		{
			name:     "non-string project_path is passed through for the backend to reject",
			params:   map[string]any{"action": "recall", "project_path": 42},
			cwd:      "/root/workspace/demo",
			wantPath: 42,
			present:  true,
		},
		{
			name:    "relative cwd is not used to fill",
			params:  map[string]any{"action": "recall"},
			cwd:     "relative/dir",
			present: false,
		},
		{
			name:    "empty cwd is not used to fill",
			params:  map[string]any{"action": "recall"},
			cwd:     "",
			present: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := make(map[string]any, len(tc.params))
			for k, v := range tc.params {
				original[k] = v
			}

			out := fillProjectPath(tc.params, tc.cwd)

			got, present := out["project_path"]
			if present != tc.present {
				t.Fatalf("project_path present = %v, want %v (value %v)", present, tc.present, got)
			}
			if tc.present && got != tc.wantPath {
				t.Fatalf("project_path = %v, want %v", got, tc.wantPath)
			}
			// The caller's map must be untouched.
			if len(tc.params) != len(original) {
				t.Fatalf("caller map size changed: %d -> %d", len(original), len(tc.params))
			}
			for k, v := range original {
				if tc.params[k] != v {
					t.Fatalf("caller map entry %q changed: %v -> %v", k, v, tc.params[k])
				}
			}
		})
	}
}

// The completed project_path is what actually reaches the backend.
func TestProjectPathReachesBackend(t *testing.T) {
	harness := newStubHarness(t, "echo")
	rt := harness.engine(roleSnapshot{DispatchRole: "worker"})

	res, err := rt.call(t.Context(), "/root/workspace/demo/", map[string]any{"action": "recall", "detail": "d"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	result, ok := res.(toolResult)
	if !ok || result.IsError {
		t.Fatalf("unexpected result %+v", res)
	}
	if want := "echo:recall|/root/workspace/demo|d"; result.Content[0].Text != want {
		t.Fatalf("backend saw %q, want %q", result.Content[0].Text, want)
	}
}
