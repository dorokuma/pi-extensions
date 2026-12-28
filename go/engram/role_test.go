package engram

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoleSnapshotMatrix(t *testing.T) {
	cases := []struct {
		name         string
		snapshot     roleSnapshot
		wantReadOnly bool
		wantBasis    string
	}{
		{
			name:         "worker writes",
			snapshot:     roleSnapshot{DispatchRole: "worker"},
			wantReadOnly: false,
			wantBasis:    "DISPATCH_ROLE=worker",
		},
		{
			name:         "worker writes even with dispatch env",
			snapshot:     roleSnapshot{DispatchRole: "worker", ReportPath: "/tmp/dispatch-x/r.md", ReportParent: "t1"},
			wantReadOnly: false,
			wantBasis:    "DISPATCH_ROLE=worker",
		},
		{
			name:         "clean interactive main session writes",
			snapshot:     roleSnapshot{Args: []string{"pig", "--mode", "json", "-p", "hi"}},
			wantReadOnly: false,
			wantBasis:    "interactive main session",
		},
		{
			name:         "non-role --name value is not a dispatch trace",
			snapshot:     roleSnapshot{Args: []string{"pig", "--name", "demo"}},
			wantReadOnly: false,
			wantBasis:    "interactive main session",
		},
		{
			name:         "scout is read-only",
			snapshot:     roleSnapshot{DispatchRole: "scout"},
			wantReadOnly: true,
			wantBasis:    "DISPATCH_ROLE=scout",
		},
		{
			name:         "planner is read-only",
			snapshot:     roleSnapshot{DispatchRole: "planner"},
			wantReadOnly: true,
			wantBasis:    "DISPATCH_ROLE=planner",
		},
		{
			name:         "researcher is read-only",
			snapshot:     roleSnapshot{DispatchRole: "researcher"},
			wantReadOnly: true,
			wantBasis:    "DISPATCH_ROLE=researcher",
		},
		{
			name:         "verifier is read-only",
			snapshot:     roleSnapshot{DispatchRole: "verifier"},
			wantReadOnly: true,
			wantBasis:    "DISPATCH_ROLE=verifier",
		},
		{
			name:         "reviewer is read-only",
			snapshot:     roleSnapshot{DispatchRole: "reviewer"},
			wantReadOnly: true,
			wantBasis:    "DISPATCH_ROLE=reviewer",
		},
		{
			name:         "oracle is read-only",
			snapshot:     roleSnapshot{DispatchRole: "oracle"},
			wantReadOnly: true,
			wantBasis:    "DISPATCH_ROLE=oracle",
		},
		{
			name:         "unknown non-empty role fails closed",
			snapshot:     roleSnapshot{DispatchRole: "admin"},
			wantReadOnly: true,
			wantBasis:    "DISPATCH_ROLE=admin",
		},
		{
			name:         "empty env with DISPATCH_REPORT_PATH fails closed",
			snapshot:     roleSnapshot{ReportPath: "/tmp/dispatch-t36n/report.md"},
			wantReadOnly: true,
			wantBasis:    "dispatch report env present",
		},
		{
			name:         "empty env with DISPATCH_REPORT_PARENT fails closed",
			snapshot:     roleSnapshot{ReportParent: "t36n"},
			wantReadOnly: true,
			wantBasis:    "dispatch report env present",
		},
		{
			name:         "empty env with --name role-reviewer fails closed",
			snapshot:     roleSnapshot{Args: []string{"pig", "--name", "role-reviewer", "-p", "task"}},
			wantReadOnly: true,
			wantBasis:    "dispatch argv trace: --name role-reviewer",
		},
		{
			name:         "empty env with --name=role-verifier fails closed",
			snapshot:     roleSnapshot{Args: []string{"pig", "--name=role-verifier", "-p", "task"}},
			wantReadOnly: true,
			wantBasis:    "dispatch argv trace: --name=role-verifier",
		},
		{
			name:         "empty env with /tmp/dispatch- argv fails closed",
			snapshot:     roleSnapshot{Args: []string{"pig", "-e", "/tmp/dispatch-t36n/ext"}},
			wantReadOnly: true,
			wantBasis:    "dispatch argv trace: /tmp/dispatch-t36n/ext",
		},
		{
			name:         "empty env with PI_SUBAGENT=1 fails closed",
			snapshot:     roleSnapshot{PISubagent: "1"},
			wantReadOnly: true,
			wantBasis:    "PI_SUBAGENT=1",
		},
		{
			name:         "empty env with PI_ROLE fails closed",
			snapshot:     roleSnapshot{PIRole: "worker"},
			wantReadOnly: true,
			wantBasis:    "PI_ROLE=worker",
		},
		{
			name:         "empty env with --agent fails closed",
			snapshot:     roleSnapshot{Args: []string{"pig", "--agent", "worker"}},
			wantReadOnly: true,
			wantBasis:    "dispatch argv trace: --agent worker",
		},
		{
			name:         "empty env with --agent= fails closed",
			snapshot:     roleSnapshot{Args: []string{"pig", "--agent=worker"}},
			wantReadOnly: true,
			wantBasis:    "dispatch argv trace: --agent=worker",
		},
		{
			name:         "empty env with /tmp/herdr-role-sessions argv fails closed",
			snapshot:     roleSnapshot{Args: []string{"pig", "/tmp/herdr-role-sessions/sess-1"}},
			wantReadOnly: true,
			wantBasis:    "dispatch argv trace: /tmp/herdr-role-sessions/sess-1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.snapshot.readOnly(); got != tc.wantReadOnly {
				t.Fatalf("readOnly() = %v, want %v", got, tc.wantReadOnly)
			}
			if got := tc.snapshot.writable(); got == tc.wantReadOnly {
				t.Fatalf("writable() = %v, must be the complement of readOnly", got)
			}
			if got := tc.snapshot.mode(); got != map[bool]string{true: "read-only", false: "writable"}[tc.wantReadOnly] {
				t.Fatalf("mode() = %q", got)
			}
			if got := tc.snapshot.basis(); !strings.Contains(got, tc.wantBasis) {
				t.Fatalf("basis() = %q, want it to contain %q", got, tc.wantBasis)
			}
		})
	}
}

func TestRoleSnapshotPromptMarkers(t *testing.T) {
	cases := []struct {
		name         string
		args         []string
		wantReadOnly bool
	}{
		{name: "prompt mentions herdr path", args: []string{"pig", "-p", "inspect /tmp/herdr-role-sessions/sess-1"}, wantReadOnly: false},
		{name: "inline prompt mentions herdr path", args: []string{"pig", "--prompt=inspect /tmp/herdr-role-sessions/sess-1"}, wantReadOnly: false},
		{name: "prompt mentions dispatch and role name", args: []string{"pig", "-p", "inspect /tmp/dispatch-task.md and --name role-x"}, wantReadOnly: false},
		{name: "bare positional prompt mentions dispatch path", args: []string{"pig", "inspect /tmp/dispatch-task.md"}, wantReadOnly: false},
		{name: "name flag after prompt stays visible", args: []string{"pig", "-p", "--name", "role-x"}, wantReadOnly: true},
		{name: "agent flag after prompt stays visible", args: []string{"pig", "-p", "--agent", "worker"}, wantReadOnly: true},
		{name: "agent flag without prompt stays visible", args: []string{"pig", "--agent", "worker"}, wantReadOnly: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := (roleSnapshot{Args: tc.args}).readOnly(); got != tc.wantReadOnly {
				t.Fatalf("readOnly() = %v, want %v for argv %q", got, tc.wantReadOnly, tc.args)
			}
		})
	}
}

// snapshotFromOS must capture the subagent env markers tool-guard and jev-gate
// use, so a session launched with them fails closed even with an empty
// DISPATCH_ROLE.
func TestRoleSnapshotCapturesSubagentEnvMarkers(t *testing.T) {
	t.Setenv("DISPATCH_ROLE", "")
	t.Setenv("DISPATCH_REPORT_PATH", "")
	t.Setenv("DISPATCH_REPORT_PARENT", "")
	t.Setenv("PI_SUBAGENT", "1")
	t.Setenv("PI_ROLE", "")
	if snap := snapshotFromOS(); !snap.readOnly() || !strings.Contains(snap.basis(), "PI_SUBAGENT=1") {
		t.Fatalf("snapshot from PI_SUBAGENT=1 must be read-only, basis=%q", snap.basis())
	}

	t.Setenv("PI_SUBAGENT", "")
	t.Setenv("PI_ROLE", "worker")
	if snap := snapshotFromOS(); !snap.readOnly() || !strings.Contains(snap.basis(), "PI_ROLE=worker") {
		t.Fatalf("snapshot from PI_ROLE=worker must be read-only, basis=%q", snap.basis())
	}
}

// A snapshot is taken once: rewriting the process environment afterwards must
// not promote a read-only session, which is exactly the same-process privilege
// escalation this design rules out.
func TestRoleSnapshotCannotBePromotedByEnvRewrite(t *testing.T) {
	t.Setenv("DISPATCH_ROLE", "verifier")
	t.Setenv("DISPATCH_REPORT_PATH", "")
	t.Setenv("DISPATCH_REPORT_PARENT", "")

	snapshot := snapshotFromOS()
	if !snapshot.readOnly() {
		t.Fatalf("snapshot from DISPATCH_ROLE=verifier must be read-only, basis=%q", snapshot.basis())
	}

	if err := os.Unsetenv("DISPATCH_ROLE"); err != nil {
		t.Fatal(err)
	}
	if fresh := snapshotFromOS(); fresh.DispatchRole != "" {
		t.Fatalf("fixture: DISPATCH_ROLE still %q after Unsetenv", fresh.DispatchRole)
	}
	if !snapshot.readOnly() {
		t.Fatalf("os.Unsetenv promoted the captured snapshot to writable (basis=%q)", snapshot.basis())
	}
}

// clearRoleEnv blanks every dispatch/subagent marker env var for a snapshot
// fixture; t.Setenv restores the process environment afterwards.
func clearRoleEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"DISPATCH_ROLE", "DISPATCH_REPORT_PATH", "DISPATCH_REPORT_PARENT",
		"PI_SUBAGENT", "PI_ROLE",
	} {
		t.Setenv(name, "")
	}
}

// withProcessArgv pins os.Args for the duration of one test.
func withProcessArgv(t *testing.T, args ...string) {
	t.Helper()
	previous := os.Args
	os.Args = append([]string(nil), args...)
	t.Cleanup(func() { os.Args = previous })
}

// writeArgvBridge writes a PIG_HARNESS_ARGV_FILE payload and returns its path.
func writeArgvBridge(t *testing.T, payload string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "harness-argv.json")
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatalf("write harness argv bridge: %v", err)
	}
	return path
}

// snapshotFromOS must read the PIG_HARNESS_ARGV_FILE bridge PiG hands to
// extension subprocesses: production launches carry the dispatch argv there,
// not in os.Args, so an empty env with a bridged dispatch argv must fail closed.
// A bridged bare positional prompt that merely mentions a dispatch path stays
// writable, while a single path token fails closed.
func TestRoleSnapshotReadsHarnessArgvBridge(t *testing.T) {
	cases := []struct {
		name         string
		payload      string
		wantReadOnly bool
	}{
		{
			name:         "bridge dispatch markers fail closed",
			payload:      `["--name","role-reviewer-abc","--session-dir","/root/.pi/agent/sessions/dispatch-1"]`,
			wantReadOnly: true,
		},
		{
			name:         "bridge bare positional prompt stays writable",
			payload:      `["--model","foo","inspect /tmp/dispatch-task.md and /tmp/herdr-role-sessions/s1"]`,
			wantReadOnly: false,
		},
		{
			name:         "bridge herdr session dir token fails closed",
			payload:      `["--session-dir","/tmp/herdr-role-sessions/s1"]`,
			wantReadOnly: true,
		},
		{
			name:         "bridge dispatch path token fails closed",
			payload:      `["/tmp/dispatch-task.md"]`,
			wantReadOnly: true,
		},
		{
			name:         "bridge at-file dispatch path fails closed",
			payload:      `["@/tmp/dispatch-task.md"]`,
			wantReadOnly: true,
		},
		{
			name:         "bridge inline session dir flag fails closed",
			payload:      `["--session-dir=/tmp/herdr-role-sessions/s1"]`,
			wantReadOnly: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearRoleEnv(t)
			withProcessArgv(t, "pig")
			path := writeArgvBridge(t, tc.payload)
			t.Setenv("PIG_HARNESS_ARGV_FILE", path)

			snapshot := snapshotFromOS()
			if got := snapshot.readOnly(); got != tc.wantReadOnly {
				t.Fatalf("readOnly() = %v, want %v (basis=%q)", got, tc.wantReadOnly, snapshot.basis())
			}
			if got := os.Getenv("PIG_HARNESS_ARGV_FILE"); got != path {
				t.Fatalf("PIG_HARNESS_ARGV_FILE must stay readable for packed cell siblings, got %q", got)
			}
		})
	}
}

// A PIG_HARNESS_ARGV_FILE that cannot be read or does not hold a JSON string
// array is untrusted evidence: with an empty DISPATCH_ROLE the snapshot must
// fail closed instead of falling back to the marker-free os.Args.
func TestRoleSnapshotHarnessArgvBridgeFailClosed(t *testing.T) {
	cases := []struct {
		name    string
		payload string
	}{
		{name: "missing file"},
		{name: "invalid JSON", payload: `{"not":"an array"}`},
		{name: "JSON null", payload: `null`},
		{name: "non-string element", payload: `["--name", 1]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearRoleEnv(t)
			withProcessArgv(t, "pig")
			path := filepath.Join(t.TempDir(), "absent.json")
			if tc.payload != "" {
				path = writeArgvBridge(t, tc.payload)
			}
			t.Setenv("PIG_HARNESS_ARGV_FILE", path)

			snapshot := snapshotFromOS()
			if !snapshot.readOnly() {
				t.Fatalf("unreadable PIG_HARNESS_ARGV_FILE must fail closed, basis=%q", snapshot.basis())
			}
			basis := snapshot.basis()
			if !strings.Contains(basis, "PIG_HARNESS_ARGV_FILE") || !strings.Contains(basis, "fail-closed") {
				t.Fatalf("basis() = %q, want it to name the PIG_HARNESS_ARGV_FILE failure and fail-closed", basis)
			}
		})
	}
}

// os.Args and the bridged harness argv are stripped separately: a dangling
// prompt flag at the end of os.Args must not swallow the first bridged token.
func TestRoleSnapshotHarnessArgvBridgeSeparateSlices(t *testing.T) {
	clearRoleEnv(t)
	withProcessArgv(t, "pig", "-p")
	t.Setenv("PIG_HARNESS_ARGV_FILE", writeArgvBridge(t, `["--name","role-reviewer-abc"]`))

	snapshot := snapshotFromOS()
	if !snapshot.readOnly() {
		t.Fatalf("bridged --name role-* must survive a dangling -p in os.Args, basis=%q", snapshot.basis())
	}
}

// An exact DISPATCH_ROLE=worker stays writable no matter what the bridge holds
// or how broken it is.
func TestRoleSnapshotWorkerWinsOverHarnessArgvBridge(t *testing.T) {
	cases := []struct {
		name    string
		payload string
	}{
		{name: "dispatch markers", payload: `["--name","role-reviewer-abc","--session-dir","/tmp/herdr-role-sessions/s1"]`},
		{name: "missing file"},
		{name: "invalid JSON", payload: `not json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearRoleEnv(t)
			withProcessArgv(t, "pig")
			t.Setenv("DISPATCH_ROLE", "worker")
			path := filepath.Join(t.TempDir(), "absent.json")
			if tc.payload != "" {
				path = writeArgvBridge(t, tc.payload)
			}
			t.Setenv("PIG_HARNESS_ARGV_FILE", path)

			snapshot := snapshotFromOS()
			if !snapshot.writable() || snapshot.basis() != "DISPATCH_ROLE=worker" {
				t.Fatalf("DISPATCH_ROLE=worker must stay writable, writable=%v basis=%q", snapshot.writable(), snapshot.basis())
			}
		})
	}
}

// The engine keeps the snapshot it was built with even when the live
// environment changes later, and the extension's decision follows it.
func TestEngineDecisionFollowsConstructionSnapshot(t *testing.T) {
	t.Setenv("DISPATCH_ROLE", "reviewer")
	t.Setenv("DISPATCH_REPORT_PATH", "")
	t.Setenv("DISPATCH_REPORT_PARENT", "")

	harness := newStubHarness(t, "echo")
	rt := newEngine(snapshotFromOS(), []string{harness.bin})
	rt.command = harness.command
	t.Cleanup(rt.shutdown)

	if err := os.Unsetenv("DISPATCH_ROLE"); err != nil {
		t.Fatal(err)
	}

	res, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{
		"action": "record", "kind": "decision", "summary": "s",
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	result, ok := res.(toolResult)
	if !ok || !result.IsError {
		t.Fatalf("expected a read-only refusal after the env rewrite, got %+v", res)
	}
	if got := rt.client().spawnCount(); got != 0 {
		t.Fatalf("refused call spawned %d subprocess(es)", got)
	}
}

// A valueless pig boolean flag must not open a value slot that turns the
// following whitespace-bearing positional prompt into a dispatch path trace.
func TestRoleSnapshotValuelessFlagsKeepPromptExempt(t *testing.T) {
	const prompt = "inspect /tmp/dispatch-task.md and /tmp/herdr-role-sessions/s1"
	for _, flag := range []string{"--offline", "-c", "--no-session", "--verbose", "--approve"} {
		for _, viaHarness := range []bool{false, true} {
			name, snapshot := flag+" via os.Args", roleSnapshot{Args: []string{"pig", flag, prompt}}
			if viaHarness {
				name, snapshot = flag+" via HarnessArgs", roleSnapshot{HarnessArgs: []string{"pig", flag, prompt}}
			}
			t.Run(name, func(t *testing.T) {
				if snapshot.readOnly() {
					t.Fatalf("readOnly() = true, want false (basis=%q)", snapshot.basis())
				}
				if basis := snapshot.basis(); !strings.Contains(basis, "interactive main session") {
					t.Fatalf("basis() = %q, want interactive main session", basis)
				}
			})
		}
	}
}

// "---" prompts and prompt text after the POSIX "--" terminator are bare
// positional prompts; flag-shaped inline values, flag value slots, and
// whitespace-free path tokens remain dispatch evidence.
func TestRoleSnapshotDoubleDashAndFlagBoundaries(t *testing.T) {
	cases := []struct {
		name         string
		args         []string
		harnessArgs  []string
		wantReadOnly bool
		wantBasis    string
	}{
		{name: "R7 agent dir pre-scan preserves spaced value after model", args: []string{"pig", "--model", "--agent-dir", "/tmp/herdr-role-sessions/s 1"}, wantReadOnly: true, wantBasis: "/tmp/herdr-role-sessions/s 1"},
		{name: "R7 agent dir pre-scan preserves spaced value in harness args", harnessArgs: []string{"--model", "--agent-dir", "/tmp/herdr-role-sessions/s 1"}, wantReadOnly: true, wantBasis: "/tmp/herdr-role-sessions/s 1"},
		{name: "R7 agent dir pre-scan removes name from model value slot", args: []string{"pig", "--model", "--agent-dir", "/tmp/custom", "--name", "role-reviewer"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R7 top-level agent dir keeps following session dir positional", args: []string{"pig", "--agent-dir", "--session-dir", "/tmp/herdr-role-sessions/s 1"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R7 agent dir after double dash is not pre-scanned", args: []string{"pig", "--", "--agent-dir", "/tmp/herdr-role-sessions/s 1"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R7 repeated agent dir keeps first path evidence", args: []string{"pig", "--agent-dir", "/tmp/herdr-role-sessions/s 1", "--agent-dir", "/tmp/safe"}, wantReadOnly: true, wantBasis: "/tmp/herdr-role-sessions/s 1"},
		{name: "R7 inline agent dir keeps spaced path evidence", args: []string{"pig", "--agent-dir=/tmp/herdr-role-sessions/s 1"}, wantReadOnly: true, wantBasis: "--agent-dir=/tmp/herdr-role-sessions/s 1"},
		{name: "R6B probe 1 unknown long flag preserves session dir", args: []string{"pig", "--plan", "--session-dir", "/tmp/herdr-role-sessions/s 1"}, wantReadOnly: true, wantBasis: "/tmp/herdr-role-sessions/s 1"},
		{name: "R6B probe 1 harness unknown long flag preserves session dir", harnessArgs: []string{"--plan", "--session-dir", "/tmp/herdr-role-sessions/s 1"}, wantReadOnly: true, wantBasis: "/tmp/herdr-role-sessions/s 1"},
		{name: "R6B probe 2 unknown long flag preserves extension value", args: []string{"pig", "--plan", "-e", "/tmp/dispatch-task.md notes"}, wantReadOnly: true, wantBasis: "/tmp/dispatch-task.md notes"},
		{name: "R6B false positive unknown long flag preserves print prompt", args: []string{"pig", "--plan", "-p", "/tmp/dispatch-task.md"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R6B probe 3 name inside model value is not a marker", args: []string{"pig", "--model", "--name", "role-reviewer"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R6B probe 4 agent after double dash is not a marker", args: []string{"pig", "-p", "--", "--agent", "worker"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R6B coupled guard unknown long flag preserves role name", args: []string{"pig", "--plan", "--name", "role-reviewer"}, wantReadOnly: true, wantBasis: "--name role-reviewer"},
		{name: "R6B short name flag is a dispatch marker", args: []string{"pig", "-n", "role-reviewer"}, wantReadOnly: true, wantBasis: "-n role-reviewer"},
		{name: "R6B unknown short flag preserves session dir", args: []string{"pig", "-x", "--session-dir", "/tmp/herdr-role-sessions/s 1"}, wantReadOnly: true, wantBasis: "/tmp/herdr-role-sessions/s 1"},
		{name: "R6B dash guarded mode preserves session dir", args: []string{"pig", "--mode", "--session-dir", "/tmp/herdr-role-sessions/s 1"}, wantReadOnly: true, wantBasis: "/tmp/herdr-role-sessions/s 1"},
		{name: "R6B optional list models preserves session dir", args: []string{"pig", "--list-models", "--session-dir", "/tmp/herdr-role-sessions/s 1"}, wantReadOnly: true, wantBasis: "/tmp/herdr-role-sessions/s 1"},
		{name: "R6B short name inside model value is not a marker", args: []string{"pig", "--model", "-n", "role-reviewer"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R6B unknown long flag consumes plain value not prose", args: []string{"pig", "--plan", "foo", "inspect /tmp/dispatch-task.md"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R6B inline name inside model value is not a marker", args: []string{"pig", "--model", "--name=role-reviewer"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R6B inline agent after double dash is not a marker", args: []string{"pig", "--", "--agent=worker"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R5 A double dash value preserves prompt stripping", args: []string{"pig", "--append-system-prompt", "--", "-p", "inspect /tmp/dispatch-task.md and /tmp/herdr-role-sessions/s1"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R5 A harness double dash value preserves prompt stripping", harnessArgs: []string{"--append-system-prompt", "--", "-p", "inspect /tmp/dispatch-task.md and /tmp/herdr-role-sessions/s1"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R5 B double dash value preserves path prompt stripping", args: []string{"pig", "--model", "--", "-p", "/tmp/dispatch-task.md"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R5 B plain path prompt stays writable", args: []string{"pig", "-p", "/tmp/dispatch-task.md"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R5 C spaced at-file after print stays read-only", args: []string{"pig", "-p", "@/tmp/dispatch-task.md notes"}, wantReadOnly: true, wantBasis: "@/tmp/dispatch-task.md notes"},
		{name: "R5 D spaced at-file stays read-only", args: []string{"pig", "@/tmp/herdr-role-sessions/s 1"}, wantReadOnly: true, wantBasis: "@/tmp/herdr-role-sessions/s 1"},
		{name: "R5 D spaced at-file after double dash stays read-only", args: []string{"pig", "--", "@/tmp/herdr-role-sessions/s 1"}, wantReadOnly: true, wantBasis: "@/tmp/herdr-role-sessions/s 1"},
		{name: "R5 flag-shaped value does not chain value slots", args: []string{"pig", "--model", "-x", "inspect /tmp/dispatch-task.md"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{name: "R5 print flag in value slot does not consume path", args: []string{"pig", "--model", "-p", "/tmp/dispatch-task.md"}, wantReadOnly: true, wantBasis: "/tmp/dispatch-task.md"},
		{name: "R5 prose mentioning at-file stays writable", args: []string{"pig", "inspect @/tmp/dispatch-task.md"}, wantReadOnly: false, wantBasis: "interactive main session"},
		{
			name:         "triple-dash prompt is exempt",
			args:         []string{"pig", "--- inspect /tmp/dispatch-task.md"},
			wantReadOnly: false,
			wantBasis:    "interactive main session",
		},
		{
			name:         "prompt after double dash is exempt",
			args:         []string{"pig", "-p", "--", "- look at /tmp/dispatch-task.md"},
			wantReadOnly: false,
			wantBasis:    "interactive main session",
		},
		{
			name:         "spaced session dir value stays read-only",
			args:         []string{"pig", "--session-dir", "/tmp/herdr-role-sessions/s 1"},
			wantReadOnly: true,
			wantBasis:    "/tmp/herdr-role-sessions/s 1",
		},
		{
			name:         "spaced inline session dir flag stays read-only",
			args:         []string{"pig", "--session-dir=/tmp/herdr-role-sessions/s 1"},
			wantReadOnly: true,
			wantBasis:    "--session-dir=/tmp/herdr-role-sessions/s 1",
		},
		{
			name:         "offline flag followed by path token stays read-only",
			args:         []string{"pig", "--offline", "/tmp/dispatch-task.md"},
			wantReadOnly: true,
			wantBasis:    "/tmp/dispatch-task.md",
		},
		{
			name:         "offline flag followed by at-file path stays read-only",
			args:         []string{"pig", "--offline", "@/tmp/dispatch-task.md"},
			wantReadOnly: true,
			wantBasis:    "@/tmp/dispatch-task.md",
		},
		{
			name:         "double dash stops prompt flag from consuming path",
			args:         []string{"pig", "--", "-p", "/tmp/dispatch-task.md"},
			wantReadOnly: true,
			wantBasis:    "/tmp/dispatch-task.md",
		},
		{
			name:         "double dash inside value slot stays a value",
			args:         []string{"pig", "--model", "--", "--session-dir", "/tmp/herdr-role-sessions/s 1"},
			wantReadOnly: true,
			wantBasis:    "/tmp/herdr-role-sessions/s 1",
		},
		{
			name:         "whitespace-free triple-dash path stays read-only",
			args:         []string{"pig", "---/tmp/dispatch-task.md"},
			wantReadOnly: true,
			wantBasis:    "---/tmp/dispatch-task.md",
		},
		{
			name:         "model value keeps positional prompt writable",
			args:         []string{"pig", "--model", "foo", "inspect /tmp/dispatch-task.md and /tmp/herdr-role-sessions/s1"},
			wantReadOnly: false,
			wantBasis:    "interactive main session",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := roleSnapshot{Args: tc.args, HarnessArgs: tc.harnessArgs}
			if got := snapshot.readOnly(); got != tc.wantReadOnly {
				t.Fatalf("readOnly() = %v, want %v (basis=%q)", got, tc.wantReadOnly, snapshot.basis())
			}
			if basis := snapshot.basis(); !strings.Contains(basis, tc.wantBasis) {
				t.Fatalf("basis() = %q, want it to contain %q", basis, tc.wantBasis)
			}
		})
	}
}
