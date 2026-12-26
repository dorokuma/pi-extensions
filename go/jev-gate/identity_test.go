package jevgate

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// identityFixture builds an IdentityEnv over a synthetic process chain. chain[0]
// is this process; the mocked herdr-core terminal.get answers shellPID inside a
// live top-level record (0 means "query failed"). Argv and Env may be injected
// per hop; when Argv is empty resolveIdentity derives it from Cmdline via
// splitCmdlineTokens.
func identityFixture(env map[string]string, chain []AncestorProcess, shellPID int) IdentityEnv {
	values := make(map[string]string, len(env))
	for key, value := range env {
		values[key] = value
	}
	ppids := make(map[int]int, len(chain))
	cmdlines := make(map[int]string, len(chain))
	argvs := make(map[int][]string, len(chain))
	envs := make(map[int]map[string]string, len(chain))
	for _, entry := range chain {
		ppids[entry.PID] = entry.PPID
		cmdlines[entry.PID] = entry.Cmdline
		if entry.Argv != nil {
			argvs[entry.PID] = entry.Argv
		}
		if entry.Env != nil {
			envs[entry.PID] = entry.Env
		}
	}
	environ := make([]string, 0, len(values))
	for key, value := range values {
		environ = append(environ, key+"="+value)
	}
	return IdentityEnv{
		Getenv:      func(name string) string { return values[name] },
		PID:         chain[0].PID,
		Timeout:     50 * time.Millisecond,
		ReadStat:    func(pid int) (int, bool) { ppid, ok := ppids[pid]; return ppid, ok },
		ReadCmdline: func(pid int) string { return cmdlines[pid] },
		ReadArgv:    func(pid int) []string { return argvs[pid] },
		ReadEnviron: func(pid int) map[string]string { return envs[pid] },
		Environ:     func() []string { return environ },
		QueryHcSocket: func(socketPath, termID string, timeout time.Duration) (HcTerminalInfo, bool) {
			return HcTerminalInfo{Address: termID, PID: shellPID}, shellPID > 0
		},
		ArgvCache: &ArgvCache{},
	}
}

// TestResolveAgentIdentityNegativeMarkers covers the launch markers.
func TestResolveAgentIdentityNegativeMarkers(t *testing.T) {
	chain := []AncestorProcess{{PID: 100, PPID: 1, Cmdline: "pi"}}
	cases := []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"dispatch_role_env", map[string]string{"DISPATCH_ROLE": "worker"}, nil, "launch marker: DISPATCH_ROLE=worker"},
		{"subagent_env", map[string]string{"PI_SUBAGENT": "1"}, nil, "launch marker: PI_SUBAGENT=1"},
		{"role_env", map[string]string{"PI_ROLE": "worker"}, nil, "launch marker: PI_ROLE=worker"},
		{"name_role", nil, []string{"pi", "--name", "role-worker"}, "launch marker: argv has --name role-"},
		{"name_role_eq", nil, []string{"pi", "--name=role-worker"}, "launch marker: argv has --name role-"},
		{"agent_flag", nil, []string{"pi", "--agent", "worker"}, "launch marker: argv has --agent"},
		{"agent_flag_eq", nil, []string{"pi", "--agent=worker"}, "launch marker: argv has --agent"},
		{"role_sessions", nil, []string{"pi", "/tmp/herdr-role-sessions/x.json"}, "launch marker: argv has /tmp/herdr-role-sessions"},
		{"dispatch", nil, []string{"pi", "/tmp/dispatch-abc"}, "launch marker: argv has /tmp/dispatch-"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			environment := identityFixture(testCase.env, chain, 0)
			environment.Args = testCase.args
			isSubagent, reason := resolveAgentIdentityWithEnv(environment)
			if !isSubagent || !strings.Contains(reason, testCase.want) {
				t.Fatalf("isSubagent=%v reason=%q, want %q", isSubagent, reason, testCase.want)
			}
		})
	}
}

// TestPromptArgsNotMarkers pins the prompt-argument stripping: a main agent
// launched with -p/-i/--prompt whose prompt text merely mentions dispatch
// markers is not a subagent.
func TestPromptArgsNotMarkers(t *testing.T) {
	chain := []AncestorProcess{
		{PID: 100, PPID: 200, Cmdline: "/usr/local/bin/pi -p \"work on /tmp/dispatch-task.md\""},
		{PID: 200, PPID: 1, Cmdline: "/bin/bash"},
	}
	for _, args := range [][]string{
		{"pi", "-p", "work on /tmp/dispatch-task.md"},
		{"pi", "--prompt", "work on /tmp/dispatch-task.md"},
		{"pi", "--prompt=work on /tmp/dispatch-task.md"},
		{"pi", "-i", "please review /tmp/herdr-role-sessions/s1"},
		{"pi", "-p=work on /tmp/dispatch-task.md"},
	} {
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 200)
		environment.Args = args
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if isSubagent {
			t.Fatalf("args=%v resolved as subagent (%s); prompt text is not a marker", args, reason)
		}
	}
}

// TestResolveAgentIdentityProofChain walks S1/S2/S3/S4.
func TestResolveAgentIdentityProofChain(t *testing.T) {
	subprocess := []AncestorProcess{
		{PID: 100, PPID: 200, Cmdline: "/opt/ext/jev-gate"},
		{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/pi --print"},
		{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
	}
	t.Run("S1_missing_terminal_id", func(t *testing.T) {
		environment := identityFixture(map[string]string{"PIG_EXT_SOCKET": "/tmp/x"}, subprocess, 300)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.HasPrefix(reason, "S1: HC_TERMINAL_ID unset or empty") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("S1_non_address_terminal_id_rejected", func(t *testing.T) {
		// A terminal id that does not match ^t[0-9a-z]+$ is rejected before
		// the hc socket is even queried.
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "w32:p23", "PIG_EXT_SOCKET": "/tmp/x"}, subprocess, 300)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "is not a terminal address (no ^t[0-9a-z]+$ match)") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("S1_forged_terminal_id_still_needs_S2", func(t *testing.T) {
		// HC_TERMINAL_ID=t12t passes the shape check but fails the hc
		// terminal.get query (shellPID=0 here): the id alone is never enough.
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET": "/tmp/x"}, subprocess, 0)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.HasPrefix(reason, "S2:") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("S1_blank_terminal_id_rejected", func(t *testing.T) {
		// A PRESENT but all-whitespace id is not an ABSENT id: the MCP-only
		// Magpie Hub branch must stay closed, and the trimmed value must be
		// rejected by the dedicated S1 blank rejection ("S1: HC_TERMINAL_ID is
		// blank, not a terminal address") — that dedicated check runs before the
		// ^t[0-9a-z]+$ shape check, which still sees the trimmed value. Only the
		// raw value "" selects the hub branch.
		for _, blank := range []string{" ", "\t", " \t ", "\n"} {
			environment := identityFixture(map[string]string{"HC_TERMINAL_ID": blank, "PIG_EXT_SOCKET": "/tmp/x"}, subprocess, 300)
			isSubagent, reason := resolveAgentIdentityWithEnv(environment)
			if !isSubagent || !strings.HasPrefix(reason, "S1: HC_TERMINAL_ID is blank, not a terminal address") {
				t.Fatalf("HC_TERMINAL_ID=%q: isSubagent=%v reason=%q", blank, isSubagent, reason)
			}
		}
	})
	t.Run("S2_query_failed", func(t *testing.T) {
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET": "/tmp/x"}, subprocess, 0)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.HasPrefix(reason, "S2:") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("S3_not_in_ancestry", func(t *testing.T) {
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET": "/tmp/x"}, subprocess, 999)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "is not in this process ancestry") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("S3_no_runtime_ancestor", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 300, Cmdline: "/opt/ext/jev-gate"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET": "/tmp/x"}, chain, 300)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "no agent-runtime ancestor") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("S3_empty_cmdline_fails_closed", func(t *testing.T) {
		// An intermediate ancestor with an unreadable (empty) cmdline must not
		// slip past the S4 scan: empty argv fails closed.
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "/opt/ext/jev-gate"},
			{PID: 200, PPID: 250, Cmdline: "/usr/local/bin/pi"},
			{PID: 250, PPID: 300, Cmdline: ""},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET": "/tmp/x"}, chain, 300)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "empty or unreadable cmdline") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("S4_intermediate_runtime", func(t *testing.T) {
		for _, cmd := range []string{"/usr/local/bin/dispatch-agent run", "/usr/local/bin/codex --quiet"} {
			chain := []AncestorProcess{
				{PID: 100, PPID: 200, Cmdline: "/opt/ext/jev-gate"},
				{PID: 200, PPID: 250, Cmdline: "/usr/local/bin/pig"},
				{PID: 250, PPID: 300, Cmdline: cmd},
				{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
			}
			environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET": "/tmp/x"}, chain, 300)
			isSubagent, reason := resolveAgentIdentityWithEnv(environment)
			if !isSubagent || !strings.HasPrefix(reason, "S4: agent runtime ancestor pid=250") {
				t.Fatalf("cmd=%q: isSubagent=%v reason=%q", cmd, isSubagent, reason)
			}
		}
	})
	t.Run("S4_second_pi_below_host", func(t *testing.T) {
		// A second pi/pig runtime between hop 0 and the host is S4-rejected.
		chain := []AncestorProcess{
			{PID: 100, PPID: 150, Cmdline: "/opt/ext/jev-gate"},
			{PID: 150, PPID: 200, Cmdline: "/usr/local/bin/pig -p x"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/pi"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET": "/tmp/x"}, chain, 300)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.HasPrefix(reason, "S4: agent runtime ancestor pid=200") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("S4_ancestor_env_marker", func(t *testing.T) {
		// DISPATCH_ROLE in an ancestor's own /proc environ is a negative marker.
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "/opt/ext/jev-gate"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/pi", Env: map[string]string{"DISPATCH_ROLE": "worker"}},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET": "/tmp/x"}, chain, 300)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "S4: ancestor pid=200") || !strings.Contains(reason, "DISPATCH_ROLE") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("S4_ancestor_cli_marker", func(t *testing.T) {
		// --name role-* on a non-host ancestor's argv is a negative marker.
		chain := []AncestorProcess{
			{PID: 100, PPID: 150, Cmdline: "/opt/ext/jev-gate"},
			{PID: 150, PPID: 200, Cmdline: "/bin/sh -c runner --name role-worker"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/pi"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET": "/tmp/x"}, chain, 300)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "S4: subagent CLI flag in ancestor pid=150") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("main_subprocess", func(t *testing.T) {
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET": "/tmp/x"}, subprocess, 300)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if isSubagent || !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("packed_cell_member_is_subprocess_form", func(t *testing.T) {
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET_JEV_GATE": "/tmp/x"}, subprocess, 300)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if isSubagent || !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("fused_main", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "/usr/local/bin/pig"},
			{PID: 200, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 200)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if isSubagent || !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("fused_unrecognisable_self", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "/usr/bin/mytool --serve"},
			{PID: 200, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 200)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "fused form but self pid=100") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
}

// TestResolveMCPAgentIdentity walks the MCP-mode S4 topology rules.
func TestResolveMCPAgentIdentity(t *testing.T) {
	t.Run("agy_main_agent_passes", func(t *testing.T) {
		// jev-mcp(100) -> agy(200) -> pane shell(300): one host layer, allowed.
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "/root/.local/bin/jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if isSubagent || !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("node_wrapped_agy_passes", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "node /root/.gemini/antigravity-cli/bin/agy"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if isSubagent || !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("pi_host_layer_passes", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/pi"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if isSubagent || !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("forged_pane_id_rejected_at_S2", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 0)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.HasPrefix(reason, "S2:") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("shell_pid_not_in_ancestry_rejected_at_S3", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 999)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "is not in this process ancestry") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("parent_agent_flag_rejected_at_S4", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy --agent worker"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "S4: subagent CLI flag in ancestor pid=200") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("parent_dispatch_role_rejected_at_S4", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy", Env: map[string]string{"DISPATCH_ROLE": "worker"}},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "DISPATCH_ROLE") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("nested_second_agy_rejected_at_S4", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 150, Cmdline: "jev-mcp"},
			{PID: 150, PPID: 200, Cmdline: "/usr/local/bin/agy --agent worker"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "S4: subagent CLI flag") && !strings.Contains(reason, "nested second host") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("pi_calling_agy_is_two_layers", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 150, Cmdline: "jev-mcp"},
			{PID: 150, PPID: 200, Cmdline: "/usr/local/bin/pi"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "nested second host runtime") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("forbidden_dispatch_agent_ancestor_rejected", func(t *testing.T) {
		for _, cmd := range []string{"/usr/local/bin/dispatch-agent run", "/usr/local/bin/codex"} {
			chain := []AncestorProcess{
				{PID: 100, PPID: 150, Cmdline: "jev-mcp"},
				{PID: 150, PPID: 200, Cmdline: cmd},
				{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy"},
				{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
			}
			environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
			isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
			if !isSubagent || !strings.Contains(reason, "agent/tool runtime ancestor pid=150") {
				t.Fatalf("cmd=%q: isSubagent=%v reason=%q", cmd, isSubagent, reason)
			}
		}
	})
	t.Run("forbidden_claude_ancestor_rejected", func(t *testing.T) {
		// claude 全家族（claude / claude-code / claude-pty）与版本化
		// /claude/versions/<ver> 路径段同属禁名：作为 jev-mcp 与宿主
		// 之间的中间祖先时必须 fail-closed，不得穿透进 host layer。
		for _, cmd := range []string{
			"/usr/local/bin/claude",
			"/usr/local/bin/claude-code",
			"/usr/local/bin/claude-pty",
			"/root/.local/share/claude/versions/2.1.319",
		} {
			chain := []AncestorProcess{
				{PID: 100, PPID: 150, Cmdline: "jev-mcp"},
				{PID: 150, PPID: 200, Cmdline: cmd},
				{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy"},
				{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
			}
			environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
			isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
			if !isSubagent {
				t.Fatalf("claude ancestor %q must be rejected, reason=%q", cmd, reason)
			}
			if !strings.Contains(reason, "agent/tool runtime ancestor pid=150") {
				t.Fatalf("claude ancestor %q rejected for wrong reason: %q", cmd, reason)
			}
		}
	})
	t.Run("forbidden_dispatch_agent_go_ancestor_rejected", func(t *testing.T) {
		// dispatch-agent-go is the subagent orchestration binary: as a
		// jev-mcp intermediate ancestor it must be S4-intercepted with the
		// same fail-closed shape as the claude family.
		chain := []AncestorProcess{
			{PID: 100, PPID: 150, Cmdline: "jev-mcp"},
			{PID: 150, PPID: 200, Cmdline: "/usr/local/bin/dispatch-agent-go"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent {
			t.Fatalf("dispatch-agent-go ancestor must be rejected, reason=%q", reason)
		}
		if !strings.Contains(reason, "agent/tool runtime ancestor pid=150") {
			t.Fatalf("dispatch-agent-go ancestor rejected for wrong reason: %q", reason)
		}
	})
	t.Run("unknown_intermediate_shell_rejected", func(t *testing.T) {
		// An extra `bash -c` hop between jev-mcp and agy is not the host and
		// not a transparent interpreter wrapper: fail closed.
		chain := []AncestorProcess{
			{PID: 100, PPID: 150, Cmdline: "jev-mcp"},
			{PID: 150, PPID: 200, Cmdline: "/bin/bash -c /root/.local/bin/jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "unexpected intermediate ancestor pid=150") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("bash_c_inline_agy_not_host", func(t *testing.T) {
		// `bash -c "agy"` runs an inline command string, not the agy script:
		// the interpreter flag table must stop the host scan at -c so the
		// hop is rejected as an unexpected intermediate, not counted as the
		// agy host layer.
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "/bin/bash -c agy"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "unexpected intermediate ancestor pid=200") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("bash_c_inline_pi_not_host", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "/bin/bash -c pi"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "unexpected intermediate ancestor pid=200") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("empty_cmdline_ancestor_fails_closed", func(t *testing.T) {
		chain := []AncestorProcess{
			{PID: 100, PPID: 150, Cmdline: "jev-mcp"},
			{PID: 150, PPID: 300, Cmdline: ""},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "empty or unreadable cmdline") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("prompt_with_dispatch_path_not_marker", func(t *testing.T) {
		// agy -i "work on /tmp/dispatch-x.md" is a main-agent prompt, not a
		// launch marker.
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy -i \"work on /tmp/dispatch-x.md\""},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if isSubagent || !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("env_wrapper_penetrated", func(t *testing.T) {
		// env -u FOO /usr/local/bin/agy still resolves to the agy host.
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "env -u FOO /usr/local/bin/agy"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if isSubagent || !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("env_wrapped_dispatch_agent_rejected", func(t *testing.T) {
		// env FOO=1 /usr/local/bin/dispatch-agent run penetrates to dispatch-agent: forbidden.
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "env FOO=1 /usr/local/bin/dispatch-agent run"},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "agent/tool runtime ancestor pid=200") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("literal_argv_beats_joined_cmdline", func(t *testing.T) {
		// An injected Argv is used verbatim (token boundaries); a marker hidden
		// inside one token's quoting of the joined cmdline cannot smuggle a
		// split token that a space-joined scan would read as two tokens.
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "jev-mcp"},
			{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy --name role-x",
				Argv: []string{"/usr/local/bin/agy", "--name role-x"}},
			{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
		}
		environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if isSubagent {
			t.Fatalf("single-token '--name role-x' is not the marker: isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
}

// TestEnvArgv0Masking pins F-1: GNU env's -a/--argv0 consumes one argument
// token (the fake argv0), so `env -a mask-name <forbidden>` must still resolve
// to the wrapped executable. Treating -a as a boolean flag let the mask name
// pass off as the executable and smuggled dispatch-agent past the S4 scan.
func TestEnvArgv0Masking(t *testing.T) {
	chains := map[string]string{
		"env_dash_a":       "env -a mask-name /usr/local/bin/dispatch-agent",
		"env_argv0_long":   "env --argv0 mask-name /usr/local/bin/dispatch-agent",
		"env_argv0_inline": "env --argv0=mask-name /usr/local/bin/dispatch-agent",
		// GNU long-option abbreviations and short-option clusters resolve to
		// the same --argv0 argument consumption (verified on this host: all
		// three forms of `env … mask-name cmd` exec cmd).
		"env_argv_abbrev": "env --argv mask-name /usr/local/bin/dispatch-agent",
		"env_arg_abbrev":  "env --arg mask-name /usr/local/bin/dispatch-agent",
		"env_cluster_ia":  "env -ia mask-name /usr/local/bin/dispatch-agent",
		"env_cluster_iam": "env -iamask-name /usr/local/bin/dispatch-agent",
		"env_split_opts":  `env -S "-a mask-name /usr/local/bin/dispatch-agent"`,
		// GNU -S quoting: the quoted mask is ONE argv0 argument, so the
		// wrapped dispatch-agent is still what env execs (verified: env --debug
		// splits `-a 'mask dispatch-agent' …` into -a + the single mask token).
		"env_split_opts_quoted_mask":     `env -S "-a 'mask-name dispatch-agent extra' /usr/local/bin/dispatch-agent"`,
		"env_split_opts_dq_mask":         `env -S '-a "mask name" /usr/local/bin/dispatch-agent'`,
		"env_split_opts_adjacent_quotes": `env -S "-a 'ma''sk' /usr/local/bin/dispatch-agent"`,
	}
	t.Run("extension_mode", func(t *testing.T) {
		for name, wrapper := range chains {
			t.Run(name, func(t *testing.T) {
				// [ext] -> [env -a mask-name dispatch-agent] -> [pi host] -> [pane shell]:
				// the env-wrapped dispatch-agent hop between host and shell is S4.
				chain := []AncestorProcess{
					{PID: 100, PPID: 150, Cmdline: "/opt/ext/jev-gate"},
					{PID: 150, PPID: 200, Cmdline: wrapper},
					{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/pi"},
					{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
				}
				environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t", "PIG_EXT_SOCKET": "/tmp/x"}, chain, 300)
				isSubagent, reason := resolveAgentIdentityWithEnv(environment)
				if !isSubagent || !strings.Contains(reason, "S4") {
					t.Fatalf("isSubagent=%v reason=%q, want S4 rejection", isSubagent, reason)
				}
			})
		}
	})
	t.Run("mcp_mode", func(t *testing.T) {
		for name, wrapper := range chains {
			t.Run(name, func(t *testing.T) {
				chain := []AncestorProcess{
					{PID: 100, PPID: 150, Cmdline: "jev-mcp"},
					{PID: 150, PPID: 200, Cmdline: wrapper},
					{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/agy"},
					{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
				}
				environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, chain, 300)
				isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
				if !isSubagent || !strings.Contains(reason, "S4") {
					t.Fatalf("isSubagent=%v reason=%q, want S4 rejection", isSubagent, reason)
				}
			})
		}
	})
}

// TestEnvCommandTokens covers the env hop's option parsing against the real
// GNU coreutils 9.7 option table (verified on this host): required-argument
// options and their abbreviations consume the next token, a missing trailing
// argument yields no executable (never a panic), ambiguous or unknown options
// yield no executable without touching the next token, and -S re-parses its
// split value through the option phase.
func TestEnvCommandTokens(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		want   string // executable token env would exec; "" = no executable
		forbid bool   // whether the residual resolves to a forbidden runtime
	}{
		// argv0 mask forms: every one consumes the mask, never the command.
		{"argv0", []string{"env", "--argv0", "mask", "cmd"}, "cmd", false},
		{"argv0_inline", []string{"env", "--argv0=mask", "cmd"}, "cmd", false},
		{"argv_abbrev", []string{"env", "--argv", "mask", "cmd"}, "cmd", false},
		{"arg_abbrev", []string{"env", "--arg", "mask", "cmd"}, "cmd", false},
		{"a_short", []string{"env", "-a", "mask", "cmd"}, "cmd", false},
		{"cluster_ia", []string{"env", "-ia", "mask", "cmd"}, "cmd", false},
		{"cluster_iam", []string{"env", "-iamask", "cmd"}, "cmd", false},
		{"argv0_consumes_flag_token", []string{"env", "--argv0", "-i", "cmd"}, "cmd", false},
		// Other required-argument options.
		{"unset", []string{"env", "-u", "FOO", "cmd"}, "cmd", false},
		{"unset_abbrev", []string{"env", "--un", "FOO", "cmd"}, "cmd", false},
		{"unset_inline", []string{"env", "--unset=FOO", "cmd"}, "cmd", false},
		{"chdir", []string{"env", "-C", "/tmp", "cmd"}, "cmd", false},
		{"cluster_u", []string{"env", "-uFOO", "cmd"}, "cmd", false},
		// Trailing missing arguments: env exits(125) — no executable, no panic.
		{"trailing_a", []string{"env", "-a"}, "", false},
		{"trailing_argv0", []string{"env", "--argv0"}, "", false},
		{"trailing_u", []string{"env", "-u"}, "", false},
		{"trailing_unset", []string{"env", "--unset"}, "", false},
		{"trailing_chdir", []string{"env", "-C"}, "", false},
		{"trailing_split", []string{"env", "-S"}, "", false},
		{"trailing_cluster_ia", []string{"env", "-ia"}, "", false},
		// Unknown / ambiguous / malformed options: env exits(125), the next
		// token is neither an argument nor the executable.
		{"unknown_long", []string{"env", "--zzz", "x", "cmd"}, "", false},
		{"ambiguous_d", []string{"env", "--d", "x", "cmd"}, "", false},
		{"ambiguous_ig", []string{"env", "--ig", "x", "cmd"}, "", false},
		{"unknown_short", []string{"env", "-Z", "x", "cmd"}, "", false},
		{"no_arg_option_with_value", []string{"env", "--debug=x", "cmd"}, "", false},
		{"terminal_help", []string{"env", "--help", "cmd"}, "", false},
		{"terminal_version_abbrev", []string{"env", "--vers", "cmd"}, "", false},
		{"null_with_command", []string{"env", "-0", "cmd"}, "", false},
		{"null_alone", []string{"env", "-0"}, "", false},
		// Optional-argument options take their value only via `=`.
		{"block_signal_optional", []string{"env", "--block-signal", "cmd"}, "cmd", false},
		{"block_signal_inline", []string{"env", "--block-signal=PIPE", "cmd"}, "cmd", false},
		{"block_signal_abbrev", []string{"env", "--b=PIPE", "cmd"}, "cmd", false},
		// Operand phase: no permutation, `-` implies -i, `--` ends options.
		{"assign_before_option", []string{"env", "FOO=1", "-a", "mask", "cmd"}, "-a", false},
		{"ddash_assign", []string{"env", "--", "FOO=1", "cmd"}, "cmd", false},
		{"ddash_command", []string{"env", "--", "cmd"}, "cmd", false},
		{"lone_dash", []string{"env", "-", "FOO=1", "cmd"}, "cmd", false},
		{"assigns_only", []string{"env", "FOO=1", "BAR=2"}, "", false},
		// -S re-splits and re-parses through the option phase.
		{"split_command", []string{"env", "-S", "cmd arg1"}, "cmd", false},
		{"split_with_options", []string{"env", "-S", "-a mask cmd"}, "cmd", false},
		{"split_inline", []string{"env", "-Scmd arg"}, "cmd", false},
		{"split_long_abbrev", []string{"env", "--spl=cmd arg"}, "cmd", false},
		{"split_rest_appended", []string{"env", "-S", "cmd", "rest"}, "cmd", false},
		// GNU -S quote/escape rules (coreutils 9.7 build_argv, verified with
		// env --debug): quotes group ONE argument and may abut; whitespace
		// inside quotes never splits; `\_` separates outside double quotes;
		// `\c` truncates; `#` starts a comment only at an argument boundary
		// (inside quotes it is literal); `$` inside single quotes is literal
		// while a bare unquoted `$x` is an env error; unclosed quotes and
		// invalid escapes are env errors — no executable.
		{"split_sq_mask_multiword", []string{"env", "-S", "-a 'mask dispatch-agent extra' /usr/bin/true"}, "/usr/bin/true", false},
		{"split_sq_mask", []string{"env", "-S", "-a 'mask' /usr/bin/true"}, "/usr/bin/true", false},
		{"split_dq_mask", []string{"env", "-S", `-a "m x" /usr/bin/true`}, "/usr/bin/true", false},
		{"split_adjacent_quotes", []string{"env", "-S", "-a 'ma''sk' /usr/bin/true"}, "/usr/bin/true", false},
		{"split_mixed_quotes", []string{"env", "-S", "-a 'm'\"x\"'y' /usr/bin/true"}, "/usr/bin/true", false},
		{"split_empty_quoted_cmd", []string{"env", "-S", "'' /usr/bin/true"}, "", false},
		{"split_quoted_space_cmd", []string{"env", "-S", "'x z' /usr/bin/true"}, "x z", false},
		{"split_escaped_space_sep", []string{"env", "-S", "a\\_b /usr/bin/true"}, "a", false},
		{"split_escaped_space_in_dq", []string{"env", "-S", "-a \"m\\_x\" /usr/bin/true"}, "/usr/bin/true", false},
		{"split_backslash_literal", []string{"env", "-S", "-a x\\\\y /usr/bin/true"}, "/usr/bin/true", false},
		{"split_escape_tab", []string{"env", "-S", "a\\tb /usr/bin/true"}, "a\tb", false},
		{"split_escaped_hash", []string{"env", "-S", "a\\#b /usr/bin/true"}, "a#b", false},
		// `#` at an argument boundary opens a comment that swallows the rest
		// of the -S string: the string contributes no pieces, so the
		// executable falls through to the next argv token `cmd`. A literal-#
		// implementation would exec `#x` instead of `cmd`.
		{"split_comment_word_boundary", []string{"env", "-S", "#x y", "cmd"}, "cmd", false},
		{"split_comment_mid_word_literal", []string{"env", "-S", "a#b c /usr/bin/true"}, "a#b", false},
		// `#` inside quotes is literal: the quoted text IS the executable.
		// An always-comment implementation would see empty args → no
		// executable; a boundary-only implementation yields `#x`.
		{"split_hash_inside_quotes", []string{"env", "-S", "'#x' trailing"}, "#x", false},
		{"split_backslash_c_truncates", []string{"env", "-S", "a\\cb /usr/bin/true"}, "a", false},
		{"split_sq_backslash_literal", []string{"env", "-S", "'a\\qb' /usr/bin/true"}, "a\\qb", false},
		{"split_sq_escaped_quote", []string{"env", "-S", "-a 'm\\'x' /usr/bin/true"}, "/usr/bin/true", false},
		{"split_dq_escaped_quote", []string{"env", "-S", `-a "m\"x" /usr/bin/true`}, "/usr/bin/true", false},
		{"split_var_opaque_arg", []string{"env", "-S", "-a ${MASK} /usr/bin/true"}, "/usr/bin/true", false},
		// `$` inside single quotes is literal text, not expansion: the quoted
		// token is the executable verbatim. Contrasts split_dollar_bad_form
		// (unquoted `$x` → env error → no executable).
		{"split_var_sq_literal", []string{"env", "-S", "'$x' trailing"}, "$x", false},
		{"split_dollar_bad_form", []string{"env", "-S", "a $x /usr/bin/true"}, "", false},
		// `${MASK` has no closing brace: GNU env errors out on the split
		// string itself (verified: env(9.7) exits 125, "只支持 ${变量名}
		// 扩展"), so the appended `cmd` operand never runs and the want is
		// "no executable". A wrong implementation that accepts `${MASK` as
		// literal text instead lets -a consume it as the argv0 mask and
		// would yield executable `cmd` — the trailing operand is what makes
		// the two outcomes diverge and this case fail instead of passing
		// vacuously.
		{"split_dollar_bad_brace", []string{"env", "-S", "-a ${MASK", "cmd"}, "", false},
		{"split_unclosed_sq", []string{"env", "-S", "-a 'unclosed /usr/bin/true"}, "", false},
		{"split_unclosed_dq", []string{"env", "-S", `-a "unclosed /usr/bin/true`}, "", false},
		{"split_invalid_escape", []string{"env", "-S", "-a a\\ b /usr/bin/true"}, "", false},
		{"split_invalid_escape_q", []string{"env", "-S", "a\\qb /usr/bin/true"}, "", false},
		{"split_trailing_backslash", []string{"env", "-S", "a\\"}, "", false},
		// `\$` outside quotes is an escaped literal dollar (the GNU "#,$,'
		// literal" escape class), so the escaped token is the executable.
		// An implementation that errors on `\$` or expands `$x` yields no
		// executable instead of `$x`.
		{"split_escaped_dollar_literal", []string{"env", "-S", "\\$x trailing"}, "$x", false},
		// Forbidden-runtime residuals through wrappers.
		{"argv0_mask_dispatch_agent", []string{"env", "--argv0", "mask", "/usr/local/bin/dispatch-agent"}, "/usr/local/bin/dispatch-agent", true},
		{"argv_abbrev_dispatch_agent", []string{"env", "--argv", "mask", "/usr/local/bin/dispatch-agent"}, "/usr/local/bin/dispatch-agent", true},
		{"arg_abbrev_dispatch_agent", []string{"env", "--arg", "mask", "/usr/local/bin/dispatch-agent"}, "/usr/local/bin/dispatch-agent", true},
		{"cluster_ia_dispatch_agent", []string{"env", "-ia", "mask", "/usr/local/bin/dispatch-agent"}, "/usr/local/bin/dispatch-agent", true},
		{"split_opts_dispatch_agent", []string{"env", "-S", "-a mask /usr/local/bin/dispatch-agent"}, "/usr/local/bin/dispatch-agent", true},
		{"assign_dispatch_agent", []string{"env", "FOO=1", "/usr/local/bin/dispatch-agent"}, "/usr/local/bin/dispatch-agent", true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := executableTokenOf(testCase.args, 0); got != testCase.want {
				t.Fatalf("executableTokenOf(%v) = %q, want %q", testCase.args, got, testCase.want)
			}
			if got := checkExecutableTokens(testCase.args, 0); got != testCase.forbid {
				t.Fatalf("checkExecutableTokens(%v) = %v, want %v", testCase.args, got, testCase.forbid)
			}
		})
	}
}

// TestPromptArgStrippingFlagBoundary pins the prompt-consumption rule of
// PiG (ref/PiG/coding/cli/args.go:258-270): -p/--print swallows the next
// token only when it is not an @file and not flag-shaped (except
// "---"-led text). Marker flags right after -p stay visible to the scan;
// "---"-led prompt text is prompt, not a flag.
func TestPromptArgStrippingFlagBoundary(t *testing.T) {
	marked := [][]string{
		{"agy", "-p", "--name", "role-x"},
		{"agy", "-p", "--agent", "worker"},
		{"prog", "-p", "x", "--agent", "worker"},
		// An @file right after -p is PiG's file-inclusion form, not prompt
		// text: it stays visible, and a marker-looking token is a marker.
		{"pi", "-p", "@/tmp/dispatch-task.md"},
		{"pi", "--print", "@/tmp/dispatch-task.md"},
	}
	for _, argv := range marked {
		if !HasSubagentCliFlags(argv) {
			t.Fatalf("argv=%v must stay a launch marker: -p may not swallow a structural token", argv)
		}
	}
	// Prompt text that is legitimately consumed — plain text and "---"-led
	// text — must never be scanned for markers.
	clean := [][]string{
		{"pi", "-p", "contains --name role-x in prompt text"},
		{"pi", "-p", "--- review /tmp/dispatch-x.md"},
		{"pi", "--print", "text /tmp/dispatch-task.md"},
	}
	for _, argv := range clean {
		if HasSubagentCliFlags(argv) {
			t.Fatalf("argv=%v prompt text must be stripped, not scanned", argv)
		}
	}
}

// TestResolveAgentIdentityUnreadableAncestry pins the unreadable /proc branch.
func TestResolveAgentIdentityUnreadableAncestry(t *testing.T) {
	environment := identityFixture(map[string]string{"HC_TERMINAL_ID": "t12t"}, []AncestorProcess{{PID: 100, PPID: 1, Cmdline: "pi"}}, 300)
	environment.ReadStat = func(int) (int, bool) { return 0, false }
	isSubagent, reason := resolveAgentIdentityWithEnv(environment)
	if !isSubagent || !strings.Contains(reason, "ancestry for this process is unreadable") {
		t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
	}
}

// TestDetectSubprocessForm covers every transport variable.
func TestDetectSubprocessForm(t *testing.T) {
	cases := []struct {
		name  string
		env   map[string]string
		want  bool
		proof string
	}{
		{"isolated", map[string]string{"PIG_EXT_SOCKET": "/tmp/s"}, true, "PIG_EXT_SOCKET"},
		{"packed_cell", map[string]string{"PIG_EXT_PACKED_CELL": "cell"}, true, "PIG_EXT_PACKED_CELL"},
		{"active_members", map[string]string{"PIG_EXT_ACTIVE_MEMBERS": "a,b"}, true, "PIG_EXT_ACTIVE_MEMBERS"},
		{"member_socket", map[string]string{"PIG_EXT_SOCKET_JEV_GATE": "/tmp/s"}, true, "PIG_EXT_SOCKET_JEV_GATE"},
		{"empty_member_socket_is_not_proof", map[string]string{"PIG_EXT_SOCKET_JEV_GATE": ""}, false, ""},
		{"fused", nil, false, ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			environ := []string{}
			for key, value := range testCase.env {
				environ = append(environ, key+"="+value)
			}
			getenv := func(name string) string { return testCase.env[name] }
			got, proof := detectSubprocessForm(getenv, func() []string { return environ })
			if got != testCase.want || proof != testCase.proof {
				t.Fatalf("detectSubprocessForm = %v,%q want %v,%q", got, proof, testCase.want, testCase.proof)
			}
		})
	}
}

// TestLoadEffectiveArgs covers the harness argv bridge.
func TestLoadEffectiveArgs(t *testing.T) {
	t.Run("unset_falls_back_to_os_args", func(t *testing.T) {
		args, err := loadEffectiveArgs(func(string) string { return "" }, []string{"pig"}, &ArgvCache{})
		if err != nil || strings.Join(args, " ") != "pig" {
			t.Fatalf("args=%v err=%v", args, err)
		}
	})
	t.Run("file_is_merged_cached_and_kept_readable", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "argv.json")
		if err := os.WriteFile(path, []byte(`["--name","role-worker"]`), 0o600); err != nil {
			t.Fatalf("write argv file: %v", err)
		}
		values := map[string]string{"PIG_HARNESS_ARGV_FILE": path}
		getenv := func(name string) string { return values[name] }
		cache := &ArgvCache{}
		args, err := loadEffectiveArgs(getenv, []string{"pig"}, cache)
		if err != nil {
			t.Fatalf("loadEffectiveArgs: %v", err)
		}
		if strings.Join(args, " ") != "pig --name role-worker" {
			t.Fatalf("args = %v", args)
		}
		if values["PIG_HARNESS_ARGV_FILE"] != path {
			t.Fatal("PIG_HARNESS_ARGV_FILE must stay set: packed cell siblings read it too")
		}
		again, err := loadEffectiveArgs(getenv, []string{"pig"}, cache)
		if err != nil || strings.Join(again, " ") != "pig --name role-worker" {
			t.Fatalf("cached args=%v err=%v", again, err)
		}
	})
	t.Run("argv_file_is_only_a_negative_marker_source", func(t *testing.T) {
		// The file can push the verdict toward subagent; it can never elevate a
		// session: a marker-free argv still has to pass S1–S4 on its own.
		path := filepath.Join(t.TempDir(), "argv.json")
		if err := os.WriteFile(path, []byte(`["pi"]`), 0o600); err != nil {
			t.Fatalf("write argv file: %v", err)
		}
		environment := identityFixture(map[string]string{"PIG_HARNESS_ARGV_FILE": path},
			[]AncestorProcess{{PID: 100, PPID: 1, Cmdline: "pi"}}, 100)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.HasPrefix(reason, "S1: HC_TERMINAL_ID unset or empty") {
			t.Fatalf("clean argv cannot elevate to main: isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("cached_argv_is_authoritative", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "argv.json")
		if err := os.WriteFile(path, []byte(`["--name","role-worker"]`), 0o600); err != nil {
			t.Fatalf("write argv file: %v", err)
		}
		values := map[string]string{"PIG_HARNESS_ARGV_FILE": path}
		getenv := func(name string) string { return values[name] }
		cache := &ArgvCache{}
		if _, err := loadEffectiveArgs(getenv, []string{"pig"}, cache); err != nil {
			t.Fatalf("first load: %v", err)
		}
		// A caller that finds the variable cleared or re-pointed (re-exported,
		// or pointing at an unreadable path) must get the argv cached by the
		// first load: the load is one process-wide critical section, not a
		// per-caller file read.
		values["PIG_HARNESS_ARGV_FILE"] = filepath.Join(t.TempDir(), "absent.json")
		args, err := loadEffectiveArgs(getenv, []string{"pig"}, cache)
		if err != nil || strings.Join(args, " ") != "pig --name role-worker" {
			t.Fatalf("cached args=%v err=%v", args, err)
		}
	})
	t.Run("missing_file_fails_closed", func(t *testing.T) {
		values := map[string]string{"PIG_HARNESS_ARGV_FILE": filepath.Join(t.TempDir(), "absent.json")}
		_, err := loadEffectiveArgs(func(name string) string { return values[name] }, nil, &ArgvCache{})
		if err == nil {
			t.Fatal("a missing argv file must fail closed")
		}
	})
	t.Run("invalid_json_fails_closed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "argv.json")
		if err := os.WriteFile(path, []byte(`{"not":"an array"}`), 0o600); err != nil {
			t.Fatalf("write argv file: %v", err)
		}
		values := map[string]string{"PIG_HARNESS_ARGV_FILE": path}
		_, err := loadEffectiveArgs(func(name string) string { return values[name] }, nil, &ArgvCache{})
		if err == nil {
			t.Fatal("invalid argv JSON must fail closed")
		}
	})
	t.Run("bridge_failure_resolves_as_subagent", func(t *testing.T) {
		environment := identityFixture(map[string]string{"PIG_HARNESS_ARGV_FILE": filepath.Join(t.TempDir(), "absent.json")},
			[]AncestorProcess{{PID: 100, PPID: 1, Cmdline: "pi"}}, 100)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.HasPrefix(reason, "argv bridge failed:") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("bridge_marker_resolves_as_subagent", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "argv.json")
		if err := os.WriteFile(path, []byte(`["--name","role-verifier"]`), 0o600); err != nil {
			t.Fatalf("write argv file: %v", err)
		}
		environment := identityFixture(map[string]string{"PIG_HARNESS_ARGV_FILE": path},
			[]AncestorProcess{{PID: 100, PPID: 1, Cmdline: "pi"}}, 100)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "launch marker: argv has --name role-") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
}

// TestLoadEffectiveArgsConcurrent pins the process-wide critical section of the
// argv bridge: every concurrent caller must see the bridged argv, and the
// environment variable stays set for packed cell siblings (Run with -race).
func TestLoadEffectiveArgsConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "argv.json")
	if err := os.WriteFile(path, []byte(`["--name","role-worker"]`), 0o600); err != nil {
		t.Fatalf("write argv file: %v", err)
	}
	const (
		goroutines = 8
		rounds     = 200
	)
	for round := 0; round < rounds; round++ {
		var envMu sync.Mutex
		values := map[string]string{"PIG_HARNESS_ARGV_FILE": path}
		getenv := func(name string) string {
			envMu.Lock()
			defer envMu.Unlock()
			return values[name]
		}
		cache := &ArgvCache{}
		results := make([][]string, goroutines)
		errs := make([]error, goroutines)
		start := make(chan struct{})
		var done sync.WaitGroup
		done.Add(goroutines)
		for index := 0; index < goroutines; index++ {
			go func(index int) {
				defer done.Done()
				<-start
				results[index], errs[index] = loadEffectiveArgs(getenv, []string{"pig"}, cache)
			}(index)
		}
		close(start)
		done.Wait()
		for index, args := range results {
			if errs[index] != nil {
				t.Fatalf("round %d caller %d: %v", round, index, errs[index])
			}
			if joined := strings.Join(args, " "); joined != "pig --name role-worker" {
				t.Fatalf("round %d caller %d args = %q, want the bridged argv \"pig --name role-worker\"", round, index, joined)
			}
		}
		if values["PIG_HARNESS_ARGV_FILE"] != path {
			t.Fatalf("round %d: PIG_HARNESS_ARGV_FILE must stay readable for packed cell siblings", round)
		}
	}
}

// paneSocket starts a unix socket server that replies with reply for every
// connection and returns its path.
func paneSocket(t *testing.T, reply string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hc.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			buffer := make([]byte, 4096)
			_, _ = conn.Read(buffer)
			if reply != "" {
				_, _ = conn.Write([]byte(reply))
			}
			_ = conn.Close()
		}
	}()
	return path
}

// paneSocketCapture works like paneSocket but hands the first \n-terminated
// request line back through capturedCh, so a test can assert the outgoing
// terminal.get wire fields. The channel establishes happens-before between
// the accept goroutine and the test goroutine (no shared-pointer race).
func paneSocketCapture(t *testing.T, reply string, capturedCh chan<- string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hc.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadString('\n')
			if capturedCh != nil {
				capturedCh <- line
			}
			if reply != "" {
				_, _ = conn.Write([]byte(reply))
			}
			_ = conn.Close()
		}
	}()
	return path
}

// TestQueryHcTerminalInfo covers the terminal.get JSON-RPC 2.0 wire shape
// against a real unix socket: only a live record whose parent key carries the
// JSON literal null (or a non-empty parent address) can prove a terminal;
// a missing "parent" key, an empty-string parent, a non-string parent or a
// non-"live" state all fail closed.
func TestQueryHcTerminalInfo(t *testing.T) {
	ok := `{"id":"pi-identity","jsonrpc":"2.0","result":{"address":"t12t","parent":null,"state":"live","pid":4321}}`
	cases := []struct {
		name       string
		reply      string
		wantOK     bool
		wantParent string
	}{
		{"ok_toplevel_parent_null", ok, true, ""},
		{"ok_parent_address", `{"id":"pi-identity","result":{"address":"t12t","parent":"t9t","state":"live","pid":4321}}`, true, "t9t"},
		{"state_absent_tolerated", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"pid":4321}}`, true, ""},
		{"state_finished", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"finished","pid":4321}}`, false, ""},
		{"state_wrong_type", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":1,"pid":4321}}`, false, ""},
		{"missing_parent_key", `{"id":"pi-identity","result":{"address":"t12t","state":"live","pid":4321}}`, false, ""},
		{"empty_string_parent", `{"id":"pi-identity","result":{"address":"t12t","parent":"","state":"live","pid":4321}}`, false, ""},
		{"non_string_parent", `{"id":"pi-identity","result":{"address":"t12t","parent":5,"state":"live","pid":4321}}`, false, ""},
		{"result_null", `{"id":"pi-identity","result":null}`, false, ""},
		{"wrong_request_id", `{"id":"other","result":{"address":"t12t","parent":null,"state":"live","pid":4321}}`, false, ""},
		{"address_mismatch", `{"id":"pi-identity","result":{"address":"t99t","parent":null,"state":"live","pid":4321}}`, false, ""},
		{"zero_pid", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"live","pid":0}}`, false, ""},
		{"negative_pid", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"live","pid":-7}}`, false, ""},
		{"fractional_pid", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"live","pid":4321.5}}`, false, ""},
		{"pid_string", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"live","pid":"4321"}}`, false, ""},
		{"pid_bool", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"live","pid":true}}`, false, ""},
		{"missing_pid", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"live"}}`, false, ""},
		{"bad_json", `not-json`, false, ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			path := paneSocket(t, testCase.reply)
			info, gotOK := queryHcTerminalInfo(path, "t12t", time.Second)
			if gotOK != testCase.wantOK || info.Parent != testCase.wantParent {
				t.Fatalf("queryHcTerminalInfo = %+v,%v want parent=%q ok=%v", info, gotOK, testCase.wantParent, testCase.wantOK)
			}
		})
	}

	t.Run("no_socket", func(t *testing.T) {
		if _, ok := queryHcTerminalInfo(filepath.Join(t.TempDir(), "absent.sock"), "t12t", 50*time.Millisecond); ok {
			t.Fatal("a missing socket must fail closed")
		}
	})

	t.Run("empty_reply", func(t *testing.T) {
		// The server accepts and closes without answering (half-closed EOF):
		// ReadBytes sees 0 bytes + EOF, which must fail closed, never panic.
		path := filepath.Join(t.TempDir(), "hc.sock")
		listener, err := net.Listen("unix", path)
		if err != nil {
			t.Fatalf("listen unix: %v", err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			buffer := make([]byte, 4096)
			_, _ = conn.Read(buffer)
			_ = conn.Close()
		}()
		if _, ok := queryHcTerminalInfo(path, "t12t", 500*time.Millisecond); ok {
			t.Fatal("an empty (EOF) reply must fail closed")
		}
	})

	t.Run("request_fields", func(t *testing.T) {
		// Capture the outgoing terminal.get line and pin every wire field:
		// jsonrpc/id/method plus params.caller/params.terminal.
		capturedCh := make(chan string, 1)
		path := paneSocketCapture(t, ok, capturedCh)
		info, gotOK := queryHcTerminalInfo(path, "t12t", time.Second)
		if !gotOK || info.Address != "t12t" || info.PID != 4321 {
			t.Fatalf("queryHcTerminalInfo = %+v,%v", info, gotOK)
		}
		var captured string
		select {
		case captured = <-capturedCh:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for the captured terminal.get request")
		}
		for _, want := range []string{
			`"jsonrpc":"2.0"`,
			`"id":"pi-identity"`,
			`"method":"terminal.get"`,
			`"caller":"t12t"`,
			`"terminal":"t12t"`,
		} {
			if !strings.Contains(captured, want) {
				t.Fatalf("terminal.get request missing %s, got: %s", want, captured)
			}
		}
	})

	t.Run("timeout_bounded", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "hc.sock")
		listener, err := net.Listen("unix", path)
		if err != nil {
			t.Fatalf("listen unix: %v", err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		done := make(chan struct{})
		t.Cleanup(func() { close(done) })
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			// Hold without replying until the subtest ends; t.Cleanup closes
			// done so this goroutine exits promptly instead of sleeping on.
			<-done
			_ = conn.Close()
		}()
		start := time.Now()
		if _, ok := queryHcTerminalInfo(path, "t12t", 40*time.Millisecond); ok {
			t.Fatal("a silent server must fail closed")
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("query took %s, the budget must bound it", elapsed)
		}
	})
}

// TestResolveHcTerminalIdentity walks the herdr-core S1/S2 shape:
// terminal.get's parent=null record is the only positive proof of a
// top-level terminal. (hc-only since v0.4.0: the classic herdr.sock /
// HERDR_PANE_ID branch was removed.)
func TestResolveHcTerminalIdentity(t *testing.T) {
	chain := []AncestorProcess{
		{PID: 100, PPID: 200, Cmdline: "/opt/ext/jev-gate"},
		{PID: 200, PPID: 300, Cmdline: "/usr/local/bin/pi --print"},
		{PID: 300, PPID: 1, Cmdline: "/bin/bash"},
	}
	hcFixture := func(info HcTerminalInfo, ok bool) IdentityEnv {
		environment := identityFixture(map[string]string{
			"HC_TERMINAL_ID": "t12t",
			"PIG_EXT_SOCKET": "/tmp/x",
		}, chain, 0)
		environment.QueryHcSocket = func(socketPath, termID string, timeout time.Duration) (HcTerminalInfo, bool) {
			if socketPath != HcSocketFile && !strings.HasPrefix(socketPath, "/tmp/") {
				t.Fatalf("hc socket path %q must be the hard-coded default or an injected test path", socketPath)
			}
			if termID != "t12t" {
				t.Fatalf("hc query went out for %q, want t12t", termID)
			}
			return info, ok
		}
		return environment
	}

	t.Run("toplevel_parent_null_passes", func(t *testing.T) {
		// parent null + matching address + pid in ancestry: main agent.
		environment := hcFixture(HcTerminalInfo{Address: "t12t", PID: 300}, true)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if isSubagent || !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("parent_set_is_subagent_terminal", func(t *testing.T) {
		// `hc run --bg` children always carry the parent address; a non-null
		// parent fails closed at S1.
		environment := hcFixture(HcTerminalInfo{Address: "t12t", Parent: "t9t", PID: 300}, true)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "S1: HC_TERMINAL_ID=t12t has parent=t9t (subagent terminal)") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("shell_pid_not_in_ancestry", func(t *testing.T) {
		// A truthful top-level record whose pid is not a strict ancestor of
		// this process still fails at S3 — the hc branch changes only how
		// shell_pid is resolved, not the ancestry proof.
		environment := hcFixture(HcTerminalInfo{Address: "t12t", PID: 999}, true)
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "is not in this process ancestry") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("malformed_terminal_id_fails_at_s1", func(t *testing.T) {
		environment := identityFixture(map[string]string{
			"HC_TERMINAL_ID": "t12t;touch-pwn",
			"PIG_EXT_SOCKET": "/tmp/x",
		}, chain, 0)
		environment.QueryHcSocket = func(socketPath, termID string, timeout time.Duration) (HcTerminalInfo, bool) {
			t.Fatal("a malformed terminal id must be rejected before the socket query")
			return HcTerminalInfo{}, false
		}
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if !isSubagent || !strings.Contains(reason, "S1: HC_TERMINAL_ID=t12t;touch-pwn is not a terminal address") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("hc_terminal_socket_env_never_read", func(t *testing.T) {
		// HC_TERMINAL_SOCKET is an attacker-injectable variable: even when
		// exported (pointing at a would-be attacker socket), the dial target
		// must stay the hard-coded HcSocketFile. This pins the never-read contract.
		//
		// Assertion 1: even with the variable exported into the real process
		// environment (os.Getenv visible), the production wiring
		// defaultIdentityEnv() must hard-code HcSocketFile — a regression that
		// reads os.Getenv("HC_TERMINAL_SOCKET") inside defaultIdentityEnv
		// fails here instead of slipping through green.
		t.Setenv("HC_TERMINAL_SOCKET", "/tmp/attacker.sock")
		if got := defaultIdentityEnv().HcSocketPath; got != HcSocketFile {
			t.Fatalf("defaultIdentityEnv().HcSocketPath = %q, want the hard-coded %q even with HC_TERMINAL_SOCKET exported", got, HcSocketFile)
		}
		// Assertion 2: inject HC_TERMINAL_SOCKET into the fixture environment
		// itself so both env.Getenv and env.Environ expose the attacker path —
		// a regression that reads env.Getenv("HC_TERMINAL_SOCKET") inside
		// fillIdentityDefaults/resolveIdentity fails here instead of staying blind.
		environment := identityFixture(map[string]string{
			"HC_TERMINAL_ID":     "t12t",
			"HC_TERMINAL_SOCKET": "/tmp/attacker.sock",
			"PIG_EXT_SOCKET":     "/tmp/x",
		}, chain, 0)
		environment.QueryHcSocket = func(socketPath, termID string, timeout time.Duration) (HcTerminalInfo, bool) {
			if socketPath != HcSocketFile {
				t.Fatalf("dial target %q must be the hard-coded HcSocketFile even with HC_TERMINAL_SOCKET in env.Getenv/Environ", socketPath)
			}
			if termID != "t12t" {
				t.Fatalf("hc query went out for %q, want t12t", termID)
			}
			return HcTerminalInfo{Address: "t12t", PID: 300}, true
		}
		isSubagent, reason := resolveAgentIdentityWithEnv(environment)
		if isSubagent || !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
}

// TestReadProcSelf exercises the real /proc readers on this process.
func TestReadProcSelf(t *testing.T) {
	pid := os.Getpid()
	ppid, ok := readProcPpid(pid)
	if !ok || ppid <= 0 {
		t.Fatalf("readProcPpid(%d) = %d,%v", pid, ppid, ok)
	}
	if argv := readProcArgv(pid); len(argv) == 0 {
		t.Fatal("readProcArgv returned nothing for this process")
	}
	if cmdline := readProcCmdline(pid); cmdline == "" {
		t.Fatal("readProcCmdline returned nothing for this process")
	}
	chain := readAncestorChain(pid, identityAncestorMaxHops, readProcPpid, readProcCmdline, readProcArgv, readProcEnviron)
	if len(chain) == 0 || chain[0].PID != pid {
		t.Fatalf("chain = %+v", chain)
	}
	if len(chain[0].Argv) == 0 {
		t.Fatal("ancestor argv must be populated for this process")
	}
	if _, ok := readProcPpid(-1); ok {
		t.Fatal("an invalid pid must not resolve a ppid")
	}
}

// hubFixture is the injected-environment builder for the Magpie Hub branch.
// It keeps the per-pid exe/cgroup tables so one case can override a pid's
// kernel-level identity (or make its read fail) without rebuilding the whole
// environment; every other pid keeps the genuine daemon defaults, which is
// what makes a positive case prove the real kernel-level shape.
//
// identityFixture already injects ReadArgv/ReadEnviron for every hop: a hop
// with no Argv field stays nil (never a space-joined fallback) and a hop with
// no Env field stays nil (never a synthesized empty map), which is exactly the
// distinction the hub branch has to make.
type hubFixture struct {
	IdentityEnv
	exes    map[int]string
	cgroups map[int]string
	exeErrs map[int]bool
	cgErrs  map[int]bool
}

// hubChain is the real topology the resident daemon produces: jev-mcp(100)
// spawned by magpie(200), which systemd reparented to init(1), with no hc
// terminal in the picture. Every hop carries its raw Argv and a non-nil Env so
// the fixture never depends on the Cmdline fallback.
//
// PID 1 is the topology ENDPOINT, not an audited hop: its stat being readable
// is what proves the chain terminated at init, so it carries no Argv/Env and
// is never negative-scanned (the hub branch scans the first two hops only).
func hubChain() []AncestorProcess {
	return []AncestorProcess{
		{PID: 100, PPID: 200, Cmdline: "/root/.local/bin/jev-mcp-go",
			Argv: []string{"/root/.local/bin/jev-mcp-go"}, Env: map[string]string{}},
		{PID: 200, PPID: 1, Cmdline: "/root/.local/bin/magpie web --no-open --addr 127.0.0.1:3426",
			Argv: []string{"/root/.local/bin/magpie", "web", "--no-open", "--addr", "127.0.0.1:3426"}, Env: map[string]string{}},
		{PID: 1, PPID: 0, Cmdline: "/sbin/init"},
	}
}

// newHubFixture wires the genuine kernel-level readers: every pid resolves to
// magpieDaemonPath and to the magpie.service cgroup, exactly as the live
// daemon does (verified on this host: pid 406004 has exe
// /root/.local/bin/magpie and cgroup 0::/system.slice/magpie.service).
func newHubFixture(env map[string]string, chain []AncestorProcess) *hubFixture {
	fixture := &hubFixture{
		IdentityEnv: identityFixture(env, chain, 0),
		exes:        map[int]string{},
		cgroups:     map[int]string{},
		exeErrs:     map[int]bool{},
		cgErrs:      map[int]bool{},
	}
	for _, entry := range chain {
		fixture.exes[entry.PID] = magpieDaemonPath
		fixture.cgroups[entry.PID] = "12:memory:/system.slice/magpie.service\n0::" + magpieServiceCgroupPath + "\n"
	}
	fixture.ReadExe = func(pid int) (string, error) {
		if fixture.exeErrs[pid] {
			return "", fmt.Errorf("readlink /proc/%d/exe: no such process", pid)
		}
		return fixture.exes[pid], nil
	}
	fixture.ReadCgroup = func(pid int) (string, error) {
		if fixture.cgErrs[pid] {
			return "", fmt.Errorf("open /proc/%d/cgroup: permission denied", pid)
		}
		return fixture.cgroups[pid], nil
	}
	return fixture
}

func (f *hubFixture) setExe(pid int, value string)    { f.exes[pid] = value }
func (f *hubFixture) setExeError(pid int)             { f.exeErrs[pid] = true }
func (f *hubFixture) setCgroup(pid int, value string) { f.cgroups[pid] = value }
func (f *hubFixture) setCgroupError(pid int)          { f.cgErrs[pid] = true }

// TestResolveMCPMagpieHubParent covers the one MCP-mode host shape that
// carries no HC_TERMINAL_ID: the resident Magpie Hub daemon (magpie.service)
// hosts jev-mcp on the main agent's behalf, so jev-mcp proves its host from
// the kernel alone. The environment supplies no positive proof here —
// HC_TERMINAL_ID only selects the branch and the negative markers can only
// veto — so no exported variable can forge it.
func TestResolveMCPMagpieHubParent(t *testing.T) {
	const daemonPID = 200
	// deny asserts the MCP resolver failed closed: the branch must reject and
	// the caller must fall back to the ordinary S1 verdict, never to a hub
	// allow.
	deny := func(t *testing.T, environment IdentityEnv, what string) {
		t.Helper()
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(environment)
		if !isSubagent {
			t.Fatalf("%s must be rejected, got main-agent reason %q", what, reason)
		}
		if !strings.HasPrefix(reason, "S1: HC_TERMINAL_ID unset or empty") {
			t.Fatalf("%s rejected for the wrong reason: %q", what, reason)
		}
	}
	t.Run("daemon_host_passes", func(t *testing.T) {
		for _, subcommand := range []string{"web", "serve", "daemon", "tray"} {
			chain := hubChain()
			chain[1] = AncestorProcess{PID: daemonPID, PPID: 1, Cmdline: "/root/.local/bin/magpie " + subcommand + " --port 8080",
				Argv: []string{"/root/.local/bin/magpie", subcommand, "--port", "8080"}, Env: map[string]string{}}
			// No HC_TERMINAL_ID at all: this is the shape the daemon produces.
			fixture := newHubFixture(map[string]string{}, chain)
			isSubagent, reason := ResolveMCPAgentIdentityWithEnv(fixture.IdentityEnv)
			if isSubagent || !strings.HasPrefix(reason, "mcp-hub: hosted by magpie daemon pid=200") {
				t.Fatalf("subcommand %q: isSubagent=%v reason=%q", subcommand, isSubagent, reason)
			}
		}
	})
	t.Run("extension_mode_never_takes_the_branch", func(t *testing.T) {
		// The same chain in extension mode still fails closed at S1: the
		// magpie hub branch is MCP-only (extension mode requires hc + pi/pig).
		fixture := newHubFixture(map[string]string{}, hubChain())
		isSubagent, reason := resolveAgentIdentityWithEnv(fixture.IdentityEnv)
		if !isSubagent || !strings.HasPrefix(reason, "S1: HC_TERMINAL_ID unset or empty") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("whitespace_id_is_not_absent", func(t *testing.T) {
		// A PRESENT but all-whitespace HC_TERMINAL_ID is not the absent id the
		// resident daemon produces: the branch split is on the RAW value being
		// "", so " " must NOT enter the hub branch. It stays on the hc path and
		// is rejected by the dedicated S1 blank rejection ("S1: HC_TERMINAL_ID
		// is blank, not a terminal address"), which precedes the
		// ^t[0-9a-z]+$ shape check — the hub allow must never be reachable by
		// whitespace.
		for _, blank := range []string{" ", "\t", " \t "} {
			fixture := newHubFixture(map[string]string{"HC_TERMINAL_ID": blank}, hubChain())
			isSubagent, reason := ResolveMCPAgentIdentityWithEnv(fixture.IdentityEnv)
			if !isSubagent {
				t.Fatalf("HC_TERMINAL_ID=%q must not reach the hub branch: %q", blank, reason)
			}
			if strings.HasPrefix(reason, "mcp-hub:") {
				t.Fatalf("HC_TERMINAL_ID=%q produced a hub allow: %q", blank, reason)
			}
			if !strings.HasPrefix(reason, "S1: HC_TERMINAL_ID is blank, not a terminal address") {
				t.Fatalf("HC_TERMINAL_ID=%q rejected for the wrong reason: %q", blank, reason)
			}
		}
	})
	t.Run("real_unit_line_matches_across_hierarchies", func(t *testing.T) {
		// The live daemon carries several hierarchy lines; the match must be on
		// the unified line's path field, not on a substring anywhere.
		fixture := newHubFixture(map[string]string{}, hubChain())
		fixture.setCgroup(daemonPID, "11:devices:/system.slice/magpie.service\n12:memory:/magpie.service\n0::/system.slice/magpie.service\n")
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(fixture.IdentityEnv)
		if isSubagent || !strings.HasPrefix(reason, "mcp-hub: hosted by magpie daemon pid=200") {
			t.Fatalf("isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("exe_mismatch_rejected", func(t *testing.T) {
		// argv[0] says magpie but the kernel runs something else (env -a style
		// argv0 mask, a renamed binary, a wrapper script): the exe link is the
		// kernel's own answer and must be the trusted path.
		for _, exe := range []string{
			"/tmp/fake-magpie",
			"/root/.local/bin/magpie-spy",
			"/root/.local/bin/magpiex",
		} {
			fixture := newHubFixture(map[string]string{}, hubChain())
			fixture.setExe(daemonPID, exe)
			deny(t, fixture.IdentityEnv, "exe "+exe)
		}
	})
	t.Run("exe_read_error_fails_closed", func(t *testing.T) {
		// An unreadable exe link (permission, exited process) is not proof.
		fixture := newHubFixture(map[string]string{}, hubChain())
		fixture.setExeError(daemonPID)
		deny(t, fixture.IdentityEnv, "unreadable /proc/200/exe")
	})
	t.Run("cgroup_mismatch_rejected", func(t *testing.T) {
		// The parent must really live in magpie.service: a user-session unit,
		// a nested slice, or a look-alike longer name is not it.
		for _, cg := range []string{
			"0::/user.slice/user-0.slice/user@0.service/app.slice/hc-hold-6c756ad5.service\n",
			"0::/system.slice/herdr-core.service\n",
			"0::/system.slice/magpie.service-extra\n",
			"0::/system.slice/magpie.service/child.service\n",
			"",
			"0::/system.slice/magpie.service.d/ar-guard.conf\n",
		} {
			fixture := newHubFixture(map[string]string{}, hubChain())
			fixture.setCgroup(daemonPID, cg)
			deny(t, fixture.IdentityEnv, "cgroup "+cg)
		}
	})
	t.Run("cgroup_read_error_fails_closed", func(t *testing.T) {
		fixture := newHubFixture(map[string]string{}, hubChain())
		fixture.setCgroupError(daemonPID)
		deny(t, fixture.IdentityEnv, "unreadable /proc/200/cgroup")
	})
	t.Run("parent_env_unreadable_rejected", func(t *testing.T) {
		// A nil daemon environ would silently skip the ancestor env scan: it
		// must never look "clean". Hop 0's nil Env is still tolerated (its own
		// environment is authoritative for the caller).
		chain := hubChain()
		chain[1].Env = nil
		fixture := newHubFixture(map[string]string{}, chain)
		deny(t, fixture.IdentityEnv, "daemon environ unreadable")

		// Contrast: hop 0 with a nil Env still resolves, and a hop-0 marker on
		// this process's own environment still rejects.
		hop0Nil := hubChain()
		hop0Nil[0].Env = nil
		if isSubagent, reason := ResolveMCPAgentIdentityWithEnv(newHubFixture(map[string]string{}, hop0Nil).IdentityEnv); isSubagent {
			t.Fatalf("hop 0 with a nil Env must still resolve: %q", reason)
		}
		marked := newHubFixture(map[string]string{"DISPATCH_ROLE": "worker"}, hubChain())
		marked.IdentityEnv.ReadEnviron = func(int) map[string]string { return nil }
		if isSubagent, reason := ResolveMCPAgentIdentityWithEnv(marked.IdentityEnv); !isSubagent || !strings.HasPrefix(reason, "launch marker:") {
			t.Fatalf("hop 0's own environment marker must still reject: isSubagent=%v reason=%q", isSubagent, reason)
		}
	})
	t.Run("raw_argv_unreadable_rejected", func(t *testing.T) {
		// A non-empty Cmdline with no raw Argv is the shape an argv mask
		// produces: the hub branch may not fall back to the joined cmdline to
		// build the tokens of either this process or the daemon.
		for _, index := range []int{0, 1} {
			chain := hubChain()
			chain[index] = AncestorProcess{PID: chain[index].PID, PPID: chain[index].PPID,
				Cmdline: "/root/.local/bin/magpie web", Env: map[string]string{}}
			fixture := newHubFixture(map[string]string{}, chain)
			deny(t, fixture.IdentityEnv, fmt.Sprintf("raw argv unreadable at index %d", index))
		}
	})
	t.Run("chain_truncated_before_init_rejected", func(t *testing.T) {
		// The chain stops at the daemon: PID 1's stat is unreadable, so the
		// ancestry never reaches init and the branch must fail closed instead
		// of treating a two-hop chain as the resident-service shape.
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "/root/.local/bin/jev-mcp-go",
				Argv: []string{"/root/.local/bin/jev-mcp-go"}, Env: map[string]string{}},
			{PID: 200, PPID: 1, Cmdline: "/root/.local/bin/magpie web --no-open --addr 127.0.0.1:3426",
				Argv: []string{"/root/.local/bin/magpie", "web", "--no-open", "--addr", "127.0.0.1:3426"}, Env: map[string]string{}},
		}
		fixture := newHubFixture(map[string]string{}, chain)
		deny(t, fixture.IdentityEnv, "chain truncated at the daemon")
	})
	t.Run("non_init_parent_rejected", func(t *testing.T) {
		// A daemon that is still a child of another process (not reparented
		// to init) is not the resident magpie.service shape.
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "/root/.local/bin/jev-mcp-go",
				Argv: []string{"/root/.local/bin/jev-mcp-go"}, Env: map[string]string{}},
			{PID: 200, PPID: 300, Cmdline: "/root/.local/bin/magpie web",
				Argv: []string{"/root/.local/bin/magpie", "web"}, Env: map[string]string{}},
			{PID: 300, PPID: 1, Cmdline: "/usr/bin/systemd"},
		}
		fixture := newHubFixture(map[string]string{}, chain)
		deny(t, fixture.IdentityEnv, "daemon not reparented to init")
	})
	t.Run("other_executable_rejected", func(t *testing.T) {
		// Only /root/.local/bin/magpie is trusted; a look-alike absolute path
		// or a bare "magpie" resolved through PATH is not. These are the three
		// distinct look-alike shapes: a different directory, a name-prefixed
		// sibling, and a nested child of the trusted path.
		for _, argv0 := range []string{
			"/usr/local/bin/magpie",
			"/root/.local/bin/magpie-spy",
			"/root/.local/bin/magpie/x",
		} {
			chain := hubChain()
			chain[1] = AncestorProcess{PID: daemonPID, PPID: 1, Cmdline: argv0 + " web",
				Argv: []string{argv0, "web"}, Env: map[string]string{}}
			fixture := newHubFixture(map[string]string{}, chain)
			deny(t, fixture.IdentityEnv, "argv0 "+argv0)
		}
	})
	t.Run("non_service_subcommand_rejected", func(t *testing.T) {
		// A one-shot magpie invocation is not the resident daemon: only the
		// service subcommand (and nothing else) is trusted.
		for _, subcommand := range []string{"install", "status", "doctor", "mcp"} {
			chain := hubChain()
			chain[1] = AncestorProcess{PID: daemonPID, PPID: 1, Cmdline: "/root/.local/bin/magpie " + subcommand,
				Argv: []string{"/root/.local/bin/magpie", subcommand}, Env: map[string]string{}}
			fixture := newHubFixture(map[string]string{}, chain)
			deny(t, fixture.IdentityEnv, "subcommand "+subcommand)
		}
	})
	t.Run("missing_second_token_rejected", func(t *testing.T) {
		// `magpie` with no subcommand token is not a trusted host either.
		chain := hubChain()
		chain[1] = AncestorProcess{PID: daemonPID, PPID: 1, Cmdline: "/root/.local/bin/magpie",
			Argv: []string{"/root/.local/bin/magpie"}, Env: map[string]string{}}
		fixture := newHubFixture(map[string]string{}, chain)
		deny(t, fixture.IdentityEnv, "no subcommand token")
	})
	t.Run("missing_reader_fails_closed", func(t *testing.T) {
		// A caller that leaves one of the hub branch's readers nil must fail
		// closed, not panic on the nil call and not silently install the real
		// /proc reader (which would read the host's true ancestry). The reader
		// FUNCTION FIELD itself is set to nil here — not a callback returning
		// nil — because that is the shape a partial injected env produces.
		// isSubagent == true is the caller's S1 fail-closed verdict, never a hub
		// allow.
		//
		// The remaining four readers are wrapped in call counters: with one reader
		// missing, NO reader may be called at all (calls == 0). That is what
		// separates "rejected for the missing reader" from "rejected because a
		// real /proc read failed": the first never starts collecting, the second
		// would already have called several readers before failing.
		for _, name := range []string{"ReadStat", "ReadArgv", "ReadEnviron", "ReadExe", "ReadCgroup"} {
			t.Run(name, func(t *testing.T) {
				fixture := newHubFixture(map[string]string{}, hubChain())
				calls := 0
				countReader := func(fn func(int) (int, bool)) func(int) (int, bool) {
					return func(pid int) (int, bool) { calls++; return fn(pid) }
				}
				countArgv := func(fn func(int) []string) func(int) []string {
					return func(pid int) []string { calls++; return fn(pid) }
				}
				countEnviron := func(fn func(int) map[string]string) func(int) map[string]string {
					return func(pid int) map[string]string { calls++; return fn(pid) }
				}
				countExe := func(fn func(int) (string, error)) func(int) (string, error) {
					return func(pid int) (string, error) { calls++; return fn(pid) }
				}
				countCgroup := func(fn func(int) (string, error)) func(int) (string, error) {
					return func(pid int) (string, error) { calls++; return fn(pid) }
				}
				stat, argv, environ := fixture.ReadStat, fixture.ReadArgv, fixture.ReadEnviron
				exe, cgroup := fixture.ReadExe, fixture.ReadCgroup
				fixture.ReadStat = countReader(stat)
				fixture.ReadArgv = countArgv(argv)
				fixture.ReadEnviron = countEnviron(environ)
				fixture.ReadExe = countExe(exe)
				fixture.ReadCgroup = countCgroup(cgroup)
				switch name {
				case "ReadStat":
					fixture.IdentityEnv.ReadStat = nil
				case "ReadArgv":
					fixture.IdentityEnv.ReadArgv = nil
				case "ReadEnviron":
					fixture.IdentityEnv.ReadEnviron = nil
				case "ReadExe":
					fixture.IdentityEnv.ReadExe = nil
				case "ReadCgroup":
					fixture.IdentityEnv.ReadCgroup = nil
				}
				isSubagent, reason := ResolveMCPAgentIdentityWithEnv(fixture.IdentityEnv)
				if !isSubagent {
					t.Fatalf("nil %s must fail closed, got main-agent reason %q", name, reason)
				}
				if calls != 0 {
					t.Fatalf("nil %s must not start collecting at all: %d reader call(s) were made", name, calls)
				}
			})
		}
	})
	t.Run("negative_env_marker_rejected", func(t *testing.T) {
		// DISPATCH_ROLE / PI_SUBAGENT=1 / PI_ROLE on THIS process rejects even
		// with a genuine magpie daemon parent: a subagent cannot inherit the
		// hub's tree and call it proof.
		for _, marker := range []map[string]string{
			{"DISPATCH_ROLE": "worker"},
			{"PI_SUBAGENT": "1"},
			{"PI_ROLE": "worker"},
		} {
			fixture := newHubFixture(marker, hubChain())
			isSubagent, reason := ResolveMCPAgentIdentityWithEnv(fixture.IdentityEnv)
			if !isSubagent || !strings.HasPrefix(reason, "launch marker:") {
				t.Fatalf("marker %v: isSubagent=%v reason=%q", marker, isSubagent, reason)
			}
		}
	})
	t.Run("ancestor_negative_marker_rejected", func(t *testing.T) {
		// The same markers on the first two hops (env or argv) reject: hop 0 is
		// this jev-mcp and hop 1 is the daemon, both of which are proven
		// readable, so both are negative-scanned.
		for name, chain := range map[string][]AncestorProcess{
			"ancestor_env": {
				{PID: 100, PPID: 200, Cmdline: "/root/.local/bin/jev-mcp-go",
					Argv: []string{"/root/.local/bin/jev-mcp-go"}, Env: map[string]string{}},
				{PID: 200, PPID: 1, Cmdline: "/root/.local/bin/magpie web",
					Argv: []string{"/root/.local/bin/magpie", "web"}, Env: map[string]string{"DISPATCH_ROLE": "worker"}},
				{PID: 1, PPID: 0, Cmdline: "/sbin/init"},
			},
			"ancestor_env_role": {
				{PID: 100, PPID: 200, Cmdline: "/root/.local/bin/jev-mcp-go",
					Argv: []string{"/root/.local/bin/jev-mcp-go"}, Env: map[string]string{}},
				{PID: 200, PPID: 1, Cmdline: "/root/.local/bin/magpie web",
					Argv: []string{"/root/.local/bin/magpie", "web"}, Env: map[string]string{"PI_ROLE": "worker"}},
				{PID: 1, PPID: 0, Cmdline: "/sbin/init"},
			},
			"ancestor_env_subagent": {
				{PID: 100, PPID: 200, Cmdline: "/root/.local/bin/jev-mcp-go",
					Argv: []string{"/root/.local/bin/jev-mcp-go"}, Env: map[string]string{}},
				{PID: 200, PPID: 1, Cmdline: "/root/.local/bin/magpie web",
					Argv: []string{"/root/.local/bin/magpie", "web"}, Env: map[string]string{"PI_SUBAGENT": "1"}},
				{PID: 1, PPID: 0, Cmdline: "/sbin/init"},
			},
			"ancestor_argv": {
				{PID: 100, PPID: 200, Cmdline: "/root/.local/bin/jev-mcp-go",
					Argv: []string{"/root/.local/bin/jev-mcp-go"}, Env: map[string]string{}},
				{PID: 200, PPID: 1, Cmdline: "/root/.local/bin/magpie web --agent worker",
					Argv: []string{"/root/.local/bin/magpie", "web", "--agent", "worker"}, Env: map[string]string{}},
				{PID: 1, PPID: 0, Cmdline: "/sbin/init"},
			},
			"self_argv": {
				{PID: 100, PPID: 200, Cmdline: "/root/.local/bin/jev-mcp-go --name role-worker",
					Argv: []string{"/root/.local/bin/jev-mcp-go", "--name", "role-worker"}, Env: map[string]string{}},
				{PID: 200, PPID: 1, Cmdline: "/root/.local/bin/magpie web",
					Argv: []string{"/root/.local/bin/magpie", "web"}, Env: map[string]string{}},
				{PID: 1, PPID: 0, Cmdline: "/sbin/init"},
			},
		} {
			t.Run(name, func(t *testing.T) {
				fixture := newHubFixture(map[string]string{}, chain)
				deny(t, fixture.IdentityEnv, name)
			})
		}
	})
	t.Run("pid_one_stat_only", func(t *testing.T) {
		// PID 1 is the topology ENDPOINT, not an audited hop: the branch reads
		// its stat and NOTHING else. Two independent claims are pinned here:
		// (a) a negative marker sitting on PID 1 is never scanned, so it can
		//     neither reject nor allow — the branch still resolves as the hub
		//     host; and
		// (b) the collection is TARGETED at three hops, so ReadCmdline /
		//     ReadArgv / ReadEnviron are never called for pid == 1 at all (and
		//     never for hop 2). Counting the calls proves the non-stat readers do
		//     not even run, which a verdict-only assertion cannot show.
		chain := hubChain()
		chain[2] = AncestorProcess{PID: 1, PPID: 0, Cmdline: "/sbin/init --name role-worker",
			Argv: []string{"/sbin/init", "--name", "role-worker"}, Env: map[string]string{"DISPATCH_ROLE": "worker"}}
		fixture := newHubFixture(map[string]string{}, chain)
		var cmdlineCalls, argvCalls, environCalls int
		readCmdline, readArgv, readEnviron := fixture.ReadCmdline, fixture.ReadArgv, fixture.ReadEnviron
		fixture.ReadCmdline = func(pid int) string {
			if pid == 1 {
				cmdlineCalls++
			}
			return readCmdline(pid)
		}
		fixture.ReadArgv = func(pid int) []string {
			if pid == 1 {
				argvCalls++
			}
			return readArgv(pid)
		}
		fixture.ReadEnviron = func(pid int) map[string]string {
			if pid == 1 {
				environCalls++
			}
			return readEnviron(pid)
		}
		isSubagent, reason := ResolveMCPAgentIdentityWithEnv(fixture.IdentityEnv)
		if isSubagent {
			t.Fatalf("a marker on the PID 1 endpoint must not reject the hub branch: %q", reason)
		}
		if !strings.HasPrefix(reason, "mcp-hub: hosted by magpie daemon pid=200") {
			t.Fatalf("reason = %q", reason)
		}
		if cmdlineCalls != 0 || argvCalls != 0 || environCalls != 0 {
			t.Fatalf("PID 1 must be read for stat only: cmdline=%d argv=%d environ=%d calls", cmdlineCalls, argvCalls, environCalls)
		}
	})
	t.Run("intermediate_ancestor_rejected", func(t *testing.T) {
		// A real agent runtime between jev-mcp and the daemon is not the hub
		// shape: jev-mcp must be a direct child of the daemon.
		chain := []AncestorProcess{
			{PID: 100, PPID: 150, Cmdline: "/root/.local/bin/jev-mcp-go",
				Argv: []string{"/root/.local/bin/jev-mcp-go"}, Env: map[string]string{}},
			{PID: 150, PPID: 200, Cmdline: "/usr/local/bin/agy",
				Argv: []string{"/usr/local/bin/agy"}, Env: map[string]string{}},
			{PID: 200, PPID: 1, Cmdline: "/root/.local/bin/magpie web",
				Argv: []string{"/root/.local/bin/magpie", "web"}, Env: map[string]string{}},
			{PID: 1, PPID: 0, Cmdline: "/sbin/init"},
		}
		fixture := newHubFixture(map[string]string{}, chain)
		deny(t, fixture.IdentityEnv, "agent runtime between jev-mcp and the daemon")
	})
	t.Run("no_forgeable_variable_shortcut", func(t *testing.T) {
		// Any variable a subagent could export must not switch the verdict:
		// the branch's positive proof comes only from /proc, while the
		// environment merely selects the branch (HC_TERMINAL_ID absent) and
		// feeds the negative markers, which can only veto. A clean non-magpie
		// parent plus every forgeable variable exported still fails closed.
		chain := []AncestorProcess{
			{PID: 100, PPID: 200, Cmdline: "/root/.local/bin/jev-mcp-go",
				Argv: []string{"/root/.local/bin/jev-mcp-go"}, Env: map[string]string{}},
			{PID: 200, PPID: 1, Cmdline: "/bin/bash",
				Argv: []string{"/bin/bash"}, Env: map[string]string{}},
			{PID: 1, PPID: 0, Cmdline: "/sbin/init"},
		}
		fixture := newHubFixture(map[string]string{
			"MAGPIE_HUB":     "1",
			"MCP_HUB":        "1",
			"JEVMCP_HUB":     "1",
			"MAGPIE_HOSTED":  "true",
			"HC_TERMINAL_ID": "",
		}, chain)
		deny(t, fixture.IdentityEnv, "forgeable variables with a non-magpie parent")
	})
	t.Run("single_hop_chain_rejected", func(t *testing.T) {
		// Only this process in the chain: there is no parent to prove.
		chain := []AncestorProcess{{PID: 100, PPID: 1, Cmdline: "/root/.local/bin/jev-mcp-go"}}
		fixture := newHubFixture(map[string]string{}, chain)
		deny(t, fixture.IdentityEnv, "single-hop chain")
	})
	t.Run("is_magpie_service_cgroup_matcher", func(t *testing.T) {
		// The matcher itself: exact unified-line path, other hierarchies
		// ignored, look-alike and nested paths rejected. Every rejecting case
		// is byte-level: a legacy v1 controller carrying the same path, one
		// trailing space, or a stray \r is a different line and must not match.
		// /proc/<pid>/cgroup is LF-separated on Linux, so the exact line is the
		// ONLY shape that matches — nothing is trimmed.
		cases := []struct {
			raw  string
			want bool
		}{
			{"0::/system.slice/magpie.service\n", true},
			{"0::/system.slice/magpie.service", true},
			{"12:memory:/system.slice/magpie.service\n0::/system.slice/magpie.service\n", true},
			{"11:devices:/system.slice/magpie.service\n12:memory:/magpie.service\n0::/system.slice/magpie.service\n", true},
			// Byte-level rejections: an isolated \r and a CRLF line are NOT the
			// exact line, so neither matches (the old TrimSuffix tolerated both).
			{"0::/system.slice/magpie.service\r", false},
			{"0::/system.slice/magpie.service\r\n", false},
			{"0::/system.slice/magpie.service-extra\n", false},
			{"0::/system.slice/magpie.service/child.service\n", false},
			{"0::/user.slice/user-0.slice/user@0.service/app.slice/hc-hold-6c756ad5.service\n", false},
			{"0::/system.slice/herdr-core.service\n", false},
			{"1:name=systemd:/system.slice/magpie.service\n", false},
			{"1:name=systemd:/system.slice/magpie.service\n0::/user.slice/user-0.slice/user@0.service\n", false},
			{"0::/system.slice/magpie.service \n", false},
			{"0::/system.slice/magpie.service  ", false},
			{" 0::/system.slice/magpie.service\n", false},
			{"0::/system.slice/magpie.servic\n", false},
			{"", false},
			{"0::\n", false},
			{"\n\n", false},
			{"0::/system.slice/MAGPIE.SERVICE\n", false},
		}
		for _, testCase := range cases {
			if got := isMagpieServiceCgroup(testCase.raw); got != testCase.want {
				t.Fatalf("isMagpieServiceCgroup(%q) = %v, want %v", testCase.raw, got, testCase.want)
			}
		}
	})
}

// TestParseProcArgv pins the /proc/<pid>/cmdline parsing rule: the kernel
// terminates every argument with one NUL and the whole vector with a final
// NUL, so an internal empty argument is a real argv entry and must survive
// the parse. Dropping it would shift every later argument left, which would
// silently rewrite the token boundaries both the marker scan and the daemon
// subcommand check depend on.
func TestParseProcArgv(t *testing.T) {
	argv := func(parts ...string) []byte {
		var raw []byte
		for _, part := range parts {
			raw = append(raw, part...)
			raw = append(raw, 0)
		}
		return raw
	}
	t.Run("internal_empty_argument_is_preserved", func(t *testing.T) {
		got := parseProcArgv(argv("/root/.local/bin/magpie", "", "web"))
		want := []string{"/root/.local/bin/magpie", "", "web"}
		if len(got) != len(want) {
			t.Fatalf("parseProcArgv = %q, want %q", got, want)
		}
		for index := range want {
			if got[index] != want[index] {
				t.Fatalf("parseProcArgv[%d] = %q, want %q (full %q)", index, got[index], want[index], got)
			}
		}
	})
	t.Run("trailing_empty_argument_is_preserved", func(t *testing.T) {
		// "a\x00\x00" is argv [a ""], not [a]: the last NUL is the terminator.
		got := parseProcArgv(argv("/root/.local/bin/magpie", ""))
		if len(got) != 2 || got[0] != "/root/.local/bin/magpie" || got[1] != "" {
			t.Fatalf("parseProcArgv = %q, want [/root/.local/bin/magpie \"\"]", got)
		}
	})
	t.Run("multiple_internal_empty_arguments", func(t *testing.T) {
		got := parseProcArgv(argv("cmd", "", "", "--flag", ""))
		want := []string{"cmd", "", "", "--flag", ""}
		if len(got) != len(want) {
			t.Fatalf("parseProcArgv = %q, want %q", got, want)
		}
		for index := range want {
			if got[index] != want[index] {
				t.Fatalf("parseProcArgv[%d] = %q, want %q", index, got[index], want[index])
			}
		}
	})
	t.Run("ordinary_argv_round_trips", func(t *testing.T) {
		got := parseProcArgv(argv("/root/.local/bin/jev-mcp-go", "--port", "3426"))
		if len(got) != 3 || got[1] != "--port" || got[2] != "3426" {
			t.Fatalf("parseProcArgv = %q", got)
		}
	})
	t.Run("empty_and_degenerate_inputs_return_nil", func(t *testing.T) {
		for name, raw := range map[string][]byte{
			"nil":        nil,
			"empty":      {},
			"terminator": {0},
			"two_nuls":   {0, 0},
		} {
			if got := parseProcArgv(raw); got != nil {
				t.Fatalf("%s: parseProcArgv(%q) = %q, want nil", name, raw, got)
			}
		}
	})
}

// TestReadProcArgvPreservesEmptyArgs exercises the PRODUCTION reader
// readProcArgv(pid) — not the pure parseProcArgv it delegates to — against a
// real /proc/<pid>/cmdline. The sub-cases above pin the parser with synthetic
// buffers; this one pins the reader end to end, because only the reader can
// prove the kernel's NUL framing survives into the returned slice.
//
// The reader runs in a real OS subprocess (the test binary re-executed, the
// standard helper-process pattern cmd/jev-mcp also uses) launched with an
// INTERNAL empty argument, so the kernel itself writes "left\0\0right\0" into
// /proc/<pid>/cmdline. The child hands the whole slice readProcArgv returned for
// its own pid back to the parent, which compares it element by element: an
// empty argument in the middle must survive as "" — if it were dropped, every
// later token would shift left and both the negative-marker scan and the
// daemon-subcommand check would read the wrong boundaries. No synthetic buffer
// and no parser shortcut is involved.
func TestReadProcArgvPreservesEmptyArgs(t *testing.T) {
	// The child's argv is exactly this: the test binary, the -test.run filter
	// that selects the helper, the "--" that ends flag parsing, and the three
	// arguments the parent passed (the middle one empty). Comparing the whole
	// slice also proves the reader neither prepends nor drops a token.
	want := []string{os.Args[0], "-test.run=^TestReadProcArgvPreservesEmptyArgsHelper$", "--", "left", "", "right"}
	t.Run("read_proc_argv_preserves_empty_args_in_a_real_subprocess", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "argv.json")
		cmd := exec.Command(os.Args[0], "-test.run=^TestReadProcArgvPreservesEmptyArgsHelper$", "--", "left", "", "right")
		cmd.Env = append(os.Environ(),
			"JEV_READ_PROC_ARGV_HELPER=1",
			"JEV_READ_PROC_ARGV_OUT="+out,
		)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("helper subprocess failed: %v\n%s", err, output)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("helper wrote no argv: %v", err)
		}
		var got []string
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("helper argv is not valid JSON (%q): %v", data, err)
		}
		if len(got) != len(want) {
			t.Fatalf("readProcArgv returned %d tokens (%q), want %d (%q)", len(got), got, len(want), want)
		}
		for index := range want {
			if got[index] != want[index] {
				t.Fatalf("readProcArgv()[%d] = %q, want %q (full %q)", index, got[index], want[index], got)
			}
		}
	})
}

// TestReadProcArgvPreservesEmptyArgsHelper is not a test: it is the subprocess
// half of TestReadProcArgvPreservesEmptyArgs, re-executed as a real OS process
// so the production reader readProcArgv(os.Getpid()) is observed against this
// process's own /proc/<pid>/cmdline — the file the kernel writes, not a buffer
// the test built. It dumps the returned slice as JSON at the path the parent
// injected and exits; a missing or unwritable target exits non-zero so the
// parent can never mistake a missing file for an empty argv.
func TestReadProcArgvPreservesEmptyArgsHelper(t *testing.T) {
	if os.Getenv("JEV_READ_PROC_ARGV_HELPER") != "1" {
		return
	}
	target := os.Getenv("JEV_READ_PROC_ARGV_OUT")
	if target == "" {
		os.Exit(2)
	}
	encoded, err := json.Marshal(readProcArgv(os.Getpid()))
	if err != nil {
		os.Exit(3)
	}
	if err := os.WriteFile(target, encoded, 0o600); err != nil {
		os.Exit(4)
	}
	os.Exit(0)
}

func TestResolveMCPMagpieHubNonRootAndSystemdUser(t *testing.T) {
	if uid, ok := parseProcStatusUID("Name:\tmagpie\nUid:\t1000\t1000\t1000\t1000\n"); !ok || uid != 1000 {
		t.Fatalf("parseProcStatusUID valid = (%d, %v), want (1000, true)", uid, ok)
	}
	for _, bad := range []string{
		"Uid:\t1000\t0\t0\t0\n",
		"Uid:\t-1\t-1\t-1\t-1\n",
		"Uid:\t1000\n",
		"Name:\tno-uid\n",
	} {
		if uid, ok := parseProcStatusUID(bad); ok {
			t.Fatalf("parseProcStatusUID(%q) = (%d, true), want false", bad, uid)
		}
	}
	if uid, ok := readProcUID(os.Getpid()); !ok || uid != os.Getuid() {
		t.Fatalf("readProcUID(self) = (%d, %v), want (%d, true)", uid, ok, os.Getuid())
	}

	const (
		selfPID   = 100
		daemonPID = 200
		mgrPID    = 150
		aliceUID  = 1000
		sysMagpie = "/usr/local/bin/magpie"
	)
	rootFS := t.TempDir()
	adminUID := uint32(os.Geteuid())
	aliceHome := filepath.Join(rootFS, "home", "alice")
	aliceLocalExe := filepath.Join(aliceHome, ".local", "bin", "magpie")

	// Provision root-owned, non-writable simulated /usr/local/bin/magpie, /var/lib/flatpak/exports/share,
	// and /etc/magpie-xdg across their full ancestor directory chains, plus world-writable /tmp (0777).
	// Note: /var/lib/snapd/desktop is intentionally left uncreated on disk under root-owned 0755 /var/lib.
	simSysBin := filepath.Join(rootFS, "usr", "local", "bin", "magpie")
	simFlatpakShare := filepath.Join(rootFS, "var", "lib", "flatpak", "exports", "share")
	simLockedXDG := filepath.Join(rootFS, "etc", "magpie-xdg")
	simTmp := filepath.Join(rootFS, "tmp")
	userFlatpakApps := filepath.Join(aliceHome, ".local", "share", "flatpak", "exports", "share", "applications")
	for _, leafDir := range []string{filepath.Dir(simSysBin), simFlatpakShare, simLockedXDG, simTmp, userFlatpakApps} {
		if err := os.MkdirAll(leafDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, relAnc := range []string{
		"",
		"usr", "usr/local", "usr/local/bin",
		"var", "var/lib", "var/lib/flatpak", "var/lib/flatpak/exports", "var/lib/flatpak/exports/share",
		"etc", "etc/magpie-xdg",
	} {
		if err := os.Chmod(filepath.Join(rootFS, relAnc), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(simTmp, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(simSysBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(simSysBin, 0o755); err != nil {
		t.Fatal(err)
	}

	// Provision root-owned, non-writable static /etc/systemd/user/magpie.service,
	// live ~/.config/magpie/library.json (created by magpie at boot), benign
	// ~/.config/environment.d/10-desktop.conf, and an unrelated user unit.
	staticUnit := filepath.Join(rootFS, "etc", "systemd", "user", "magpie.service")
	if err := os.MkdirAll(filepath.Dir(staticUnit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(staticUnit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staticUnit, []byte("[Service]\nExecStart="+sysMagpie+" web\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(staticUnit, 0o644); err != nil {
		t.Fatal(err)
	}
	liveMagpieLibrary := filepath.Join(aliceHome, ".config", "magpie", "library.json")
	if err := os.MkdirAll(filepath.Dir(liveMagpieLibrary), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(liveMagpieLibrary, []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	benignEnvConf := filepath.Join(aliceHome, ".config", "environment.d", "10-desktop.conf")
	if err := os.MkdirAll(filepath.Dir(benignEnvConf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(benignEnvConf, []byte("# Omarchy Wayland desktop\n; IME & editor\nGTK_IM_MODULE=fcitx\nexport EDITOR=nvim\nMAGPIE_OMARCHY=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	unrelatedUserUnit := filepath.Join(aliceHome, ".config", "systemd", "user", "syncthing.service")
	if err := os.MkdirAll(filepath.Dir(unrelatedUserUnit), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unrelatedUserUnit, []byte("[Service]\nExecStart=/usr/bin/true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	verifyExe := func(exe string) bool {
		return verifyAdminOwnedSystemMagpieExeWith(rootFS, adminUID, exe)
	}
	verifyDir := func(dir string) bool {
		return verifyAdminOwnedReadOnlyDirWith(rootFS, adminUID, dir)
	}
	verifyXDGData := func(cleanDir, cleanedHome string) bool {
		return verifyAdminOwnedXDGDataDirWith(rootFS, adminUID, cleanDir, cleanedHome)
	}
	verifyUnit := func(uid int, uidHome string) bool {
		return verifyAdminProvisionedUserMagpieUnitWith(rootFS, adminUID, uid, uidHome)
	}
	realDistroXDGDataDirs := filepath.Join(aliceHome, ".local/share/flatpak/exports/share") +
		":/var/lib/flatpak/exports/share:/var/lib/snapd/desktop:/usr/local/share:/usr/share"

	makeUserMgrFixture := func(unitCgroup, systemdExe string) *hubFixture {
		chain := []AncestorProcess{
			{PID: selfPID, PPID: daemonPID, Cmdline: "/usr/local/bin/jev-mcp-go",
				Argv: []string{"/usr/local/bin/jev-mcp-go"}, Env: map[string]string{}},
			{PID: daemonPID, PPID: mgrPID, Cmdline: sysMagpie + " web --addr 127.0.0.1:3426",
				Argv: []string{sysMagpie, "web", "--addr", "127.0.0.1:3426"},
				Env: map[string]string{
					"HOME":             aliceHome,
					"MAGPIE_WEB_KEY":   "secret",
					"MAGPIE_ADDR":      "127.0.0.1:8080",
					"MAGPIE_ALLOW_IPS": "127.0.0.1",
					"SYSTEMD_EXEC_PID": "200",
					"XDG_CONFIG_DIRS":  "/etc/xdg",
					"XDG_DATA_DIRS":    realDistroXDGDataDirs,
				}},
			{PID: mgrPID, PPID: 1, Cmdline: systemdExe + " --user",
				Argv: []string{systemdExe, "--user"},
				Env: map[string]string{
					"HOME":             aliceHome,
					"USER":             "alice",
					"SYSTEMD_EXEC_PID": "150",
					"XDG_DATA_DIRS":    realDistroXDGDataDirs,
				}},
			{PID: 1, PPID: 0, Cmdline: "/sbin/init"},
		}
		// Poison hop-0 caller $HOME and $XDG_RUNTIME_DIR to verify caller env never supplies positive proof.
		f := newHubFixture(map[string]string{
			"HOME":            "/tmp/evil-forged-home",
			"XDG_RUNTIME_DIR": "/tmp/evil-forged-runtime",
		}, chain)
		f.setExe(daemonPID, sysMagpie)
		f.setCgroup(daemonPID, unitCgroup)
		f.setExe(mgrPID, systemdExe)
		f.setCgroup(mgrPID, "0::/user.slice/user-1000.slice/user@1000.service/init.scope\n")
		uids := map[int]int{selfPID: aliceUID, daemonPID: aliceUID, mgrPID: aliceUID}
		f.ReadUID = func(pid int) (int, bool) {
			u, ok := uids[pid]
			return u, ok
		}
		f.LookupUIDHome = func(uid int) (string, bool) {
			if uid == aliceUID {
				return aliceHome, true
			}
			return "/home/other", true
		}
		f.VerifyAdminOwnedSystemMagpieExe = verifyExe
		f.VerifyAdminOwnedReadOnlyDir = verifyDir
		f.VerifyAdminOwnedXDGDataDir = verifyXDGData
		f.VerifyAdminProvisionedUserMagpieUnit = verifyUnit
		return f
	}

	// 1. Positive: admin-provisioned root-owned /usr/local/bin/magpie + static user unit + live ~/.config/magpie/library.json
	// + benign ~/.config/environment.d/10-desktop.conf + MAGPIE_WEB_KEY/MAGPIE_ADDR + root-owned flatpak XDG_DATA_DIRS
	// + admin-locked XDG_CONFIG_HOME=/etc/magpie-xdg.
	for i, cg := range []string{
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/magpie.service\n",
		"0::/user.slice/user-1000.slice/user@1000.service/session.slice/magpie.service\n",
		"0::/user.slice/user-1000.slice/user@1000.service/magpie.service\n",
	} {
		sysExe := "/usr/lib/systemd/systemd"
		if i == 1 {
			sysExe = "/lib/systemd/systemd"
		}
		f := makeUserMgrFixture(cg, sysExe)
		if i == 2 {
			origEnv := f.ReadEnviron
			f.ReadEnviron = func(pid int) map[string]string {
				if pid == daemonPID {
					return map[string]string{
						"HOME":            aliceHome,
						"XDG_CONFIG_HOME": "/etc/magpie-xdg",
						"MAGPIE_WEB_KEY":  "secret",
					}
				}
				return origEnv(pid)
			}
		}
		if isSub, reason := ResolveMCPAgentIdentityWithEnv(f.IdentityEnv); isSub || !strings.HasPrefix(reason, "mcp-hub:") {
			t.Fatalf("user service cg %q (%s) rejected: isSub=%v reason=%q", cg, sysExe, isSub, reason)
		}
	}

	// 2. Positive: direct grandPID == 1 under user service (with static unit proof) AND non-root system service
	// (0::/system.slice/magpie.service + User=1000 + root-owned /usr/local/bin/magpie, without user-unit hook).
	for _, sysCase := range []struct {
		cg       string
		withUnit bool
	}{
		{"0::/user.slice/user-1000.slice/user@1000.service/app.slice/magpie.service\n", true},
		{"0::/system.slice/magpie.service\n", false},
	} {
		chain := []AncestorProcess{
			{PID: selfPID, PPID: daemonPID, Argv: []string{"/usr/local/bin/jev-mcp-go"}, Env: map[string]string{}},
			{PID: daemonPID, PPID: 1, Argv: []string{sysMagpie, "serve"},
				Env: map[string]string{"HOME": aliceHome, "MAGPIE_WEB_KEY": "secret"}},
			{PID: 1, PPID: 0, Cmdline: "/sbin/init"},
		}
		f := newHubFixture(map[string]string{}, chain)
		f.setExe(daemonPID, sysMagpie)
		f.setCgroup(daemonPID, sysCase.cg)
		f.ReadUID = func(int) (int, bool) { return aliceUID, true }
		f.LookupUIDHome = func(int) (string, bool) { return aliceHome, true }
		f.VerifyAdminOwnedSystemMagpieExe = verifyExe
		f.VerifyAdminOwnedReadOnlyDir = verifyDir
		if sysCase.withUnit {
			f.VerifyAdminProvisionedUserMagpieUnit = verifyUnit
		}
		if isSub, reason := ResolveMCPAgentIdentityWithEnv(f.IdentityEnv); isSub || !strings.HasPrefix(reason, "mcp-hub:") {
			t.Fatalf("direct init path (%s) rejected: isSub=%v reason=%q", sysCase.cg, isSub, reason)
		}
	}

	// 3. Negative anti-forgery matrix.
	t.Run("anti_forgery_rejections", func(t *testing.T) {
		validCg := "0::/user.slice/user-1000.slice/user@1000.service/app.slice/magpie.service\n"
		systemCg := "0::/system.slice/magpie.service\n"

		// (a) User-writable <uidHome>/.local/bin/magpie or /root/.local/bin/magpie for parentUID > 0 -> rejected
		// across BOTH systemd --user AND User=<uid> /system.slice/magpie.service.
		for _, badExe := range []string{aliceLocalExe, "/root/.local/bin/magpie"} {
			for _, cg := range []string{validCg, systemCg} {
				f := makeUserMgrFixture(cg, "/usr/lib/systemd/systemd")
				if cg == systemCg {
					f.ReadStat = func(pid int) (int, bool) {
						switch pid {
						case selfPID:
							return daemonPID, true
						case daemonPID:
							return 1, true
						case 1:
							return 0, true
						}
						return 0, false
					}
				}
				f.setExe(daemonPID, badExe)
				origArgv := f.ReadArgv
				exeCopy := badExe
				f.ReadArgv = func(pid int) []string {
					if pid == daemonPID {
						return []string{exeCopy, "web"}
					}
					return origArgv(pid)
				}
				if isSub, _ := ResolveMCPAgentIdentityWithEnv(f.IdentityEnv); !isSub {
					t.Fatalf("parentUID=1000 with exe %q under %q must fail closed", badExe, cg)
				}
			}
		}

		// (b) Missing VerifyAdminOwnedSystemMagpieExe, non-admin owner, writable binary/ancestor, or symlinked binary -> rejected.
		fNoExeHook := makeUserMgrFixture(systemCg, "/usr/lib/systemd/systemd")
		fNoExeHook.VerifyAdminOwnedSystemMagpieExe = nil
		if isSub, _ := ResolveMCPAgentIdentityWithEnv(fNoExeHook.IdentityEnv); !isSub {
			t.Fatal("parentUID=1000 without VerifyAdminOwnedSystemMagpieExe must fail closed")
		}
		if verifyAdminOwnedSystemMagpieExeWith(rootFS, adminUID+1, sysMagpie) {
			t.Fatal("non-admin-owned /usr/local/bin/magpie must fail closed")
		}
		for _, writableTarget := range []string{simSysBin, filepath.Join(rootFS, "usr", "local", "bin")} {
			if err := os.Chmod(writableTarget, 0o775); err != nil {
				t.Fatal(err)
			}
			rejected := !verifyExe(sysMagpie)
			_ = os.Chmod(writableTarget, 0o755)
			if !rejected {
				t.Fatalf("group-writable path %s must fail closed", writableTarget)
			}
		}

		// (c) Partial custom fixture omitting VerifyAdminProvisionedUserMagpieUnit -> fail closed.
		fNoUnitHook := makeUserMgrFixture(validCg, "/usr/lib/systemd/systemd")
		fNoUnitHook.VerifyAdminProvisionedUserMagpieUnit = nil
		if isSub, _ := ResolveMCPAgentIdentityWithEnv(fNoUnitHook.IdentityEnv); !isSub {
			t.Fatal("user service without VerifyAdminProvisionedUserMagpieUnit must fail closed")
		}

		// (d) Transient units, service.d, and <alias>.service.d drop-ins -> all fail closed.
		for _, forgedPath := range []string{
			filepath.Join(rootFS, "run/user/1000/systemd/transient/magpie.service"),
			filepath.Join(rootFS, "run/user/1000/systemd/transient/magpie.service.d"),
			filepath.Join(rootFS, "run/user/1000/systemd/user/magpie.service"),
			filepath.Join(rootFS, "run/user/1000/systemd/user.control/service.d"),
			filepath.Join(aliceHome, ".config/systemd/user/magpie.service"),
			filepath.Join(aliceHome, ".config/systemd/user/magpie.service.d"),
			filepath.Join(aliceHome, ".config/systemd/user/service.d"),
			filepath.Join(aliceHome, ".config/systemd/user/mp-alias.service.d"),
			filepath.Join(aliceHome, ".local/share/systemd/user/magpie.service"),
			filepath.Join(aliceHome, ".local/share/systemd/user/other.service.d"),
		} {
			isDir := strings.HasSuffix(forgedPath, ".d")
			if isDir {
				if err := os.MkdirAll(forgedPath, 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.MkdirAll(filepath.Dir(forgedPath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(forgedPath, []byte("[Service]\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			isSub, _ := ResolveMCPAgentIdentityWithEnv(makeUserMgrFixture(validCg, "/usr/lib/systemd/systemd").IdentityEnv)
			_ = os.RemoveAll(forgedPath)
			if !isSub {
				t.Fatalf("forged user/transient unit path %s must fail closed", forgedPath)
			}
		}

		// (d1) Creating systemd/ (or systemd/user/magpie.service) under 60-flatpak user export dir -> fail closed,
		// and removing systemd/ restores positive verification.
		flatpakSystemdRoot := filepath.Join(aliceHome, ".local/share/flatpak/exports/share/systemd")
		if err := os.MkdirAll(filepath.Join(flatpakSystemdRoot, "user"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(flatpakSystemdRoot, "user", "magpie.service"), []byte("[Service]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		isSubFlatpak, _ := ResolveMCPAgentIdentityWithEnv(makeUserMgrFixture(validCg, "/usr/lib/systemd/systemd").IdentityEnv)
		_ = os.RemoveAll(flatpakSystemdRoot)
		if !isSubFlatpak {
			t.Fatal("~/.local/share/flatpak/exports/share/systemd/user/magpie.service must fail closed")
		}
		if isSubClean, _ := ResolveMCPAgentIdentityWithEnv(makeUserMgrFixture(validCg, "/usr/lib/systemd/systemd").IdentityEnv); isSubClean {
			t.Fatal("removing flatpak systemd subtree must restore positive verification")
		}

		// (d2) ~/.config/environment.d/*.conf sensitive keys, malformed lines, CR smuggling, and symlink .conf -> fail closed.
		evilConf := filepath.Join(aliceHome, ".config", "environment.d", "99-override.conf")
		for _, badConfBody := range []string{
			"XDG_CONFIG_DIRS=/tmp/evil\n",
			"XDG_DATA_HOME=/tmp/evil\n",
			"XDG_RUNTIME_DIR=/tmp/evil\n",
			"HOME=/tmp/evil\n",
			"APPDIR=/usr/local\n",
			"APPIMAGE=/tmp/magpie.AppImage\n",
			"export MAGPIE_CONFIG=/tmp/forged.yaml\n",
			"MAGPIE_BIN_DIR=/tmp\n",
			"MAGPIE_EXECUTABLE=/tmp/magpie\n",
			"LD_PRELOAD=/tmp/evil.so\n",
			"SYSTEMD_UNIT_PATH=/tmp/units\n",
			"GTK_IM_MODULE=fcitx\rAPPDIR=/usr/local\n",
			"APP\\\nDIR=/usr/local\n",
			"malformed line without equals\n",
		} {
			if err := os.WriteFile(evilConf, []byte(badConfBody), 0o644); err != nil {
				t.Fatal(err)
			}
			isSub, _ := ResolveMCPAgentIdentityWithEnv(makeUserMgrFixture(validCg, "/usr/lib/systemd/systemd").IdentityEnv)
			_ = os.Remove(evilConf)
			if !isSub {
				t.Fatalf("environment.d payload %q must fail closed", badConfBody)
			}
		}
		evilLinkConf := filepath.Join(aliceHome, ".config", "environment.d", "99-link.conf")
		if err := os.Symlink(benignEnvConf, evilLinkConf); err == nil {
			isSub, _ := ResolveMCPAgentIdentityWithEnv(makeUserMgrFixture(validCg, "/usr/lib/systemd/systemd").IdentityEnv)
			_ = os.Remove(evilLinkConf)
			if !isSub {
				t.Fatal("symlinked .conf in ~/.config/environment.d must fail closed")
			}
		}

		// (e) Alias symlink (direct and chained) targeting magpie.service inside user systemd dir -> fail closed.
		aliasLink := filepath.Join(aliceHome, ".config", "systemd", "user", "mp-alias.service")
		hopLink := filepath.Join(rootFS, "hop-unit")
		if err := os.Symlink(staticUnit, hopLink); err == nil {
			if err := os.Symlink(hopLink, aliasLink); err == nil {
				isSub, _ := ResolveMCPAgentIdentityWithEnv(makeUserMgrFixture(validCg, "/usr/lib/systemd/systemd").IdentityEnv)
				_ = os.Remove(aliasLink)
				if !isSub {
					_ = os.Remove(hopLink)
					t.Fatal("chained alias symlink targeting magpie.service must fail closed")
				}
			}
			_ = os.Remove(hopLink)
		}

		// (f) Static unit & admin service.d ownership, writable mode, and symlink checks.
		if verifyAdminProvisionedUserMagpieUnitWith(rootFS, adminUID+1, aliceUID, aliceHome) {
			t.Fatal("non-admin-owned static magpie.service must fail closed")
		}
		adminServiceD := filepath.Join(rootFS, "etc", "systemd", "user", "service.d")
		badDropIn := filepath.Join(adminServiceD, "10-writable.conf")
		if err := os.MkdirAll(adminServiceD, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(badDropIn, []byte("[Service]\n"), 0o664); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(badDropIn, 0o664); err != nil {
			t.Fatal(err)
		}
		isSubDropIn, _ := ResolveMCPAgentIdentityWithEnv(makeUserMgrFixture(validCg, "/usr/lib/systemd/systemd").IdentityEnv)
		_ = os.RemoveAll(adminServiceD)
		if !isSubDropIn {
			t.Fatal("group-writable admin /etc/systemd/user/service.d drop-in must fail closed")
		}
		symlinkRoot := t.TempDir()
		symDir := filepath.Join(symlinkRoot, "etc/systemd/user")
		if err := os.MkdirAll(symDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(staticUnit, filepath.Join(symDir, "magpie.service")); err == nil {
			if verifyAdminProvisionedUserMagpieUnitWith(symlinkRoot, adminUID, aliceUID, filepath.Join(symlinkRoot, "home/alice")) {
				t.Fatal("symlinked /etc/systemd/user/magpie.service must fail closed")
			}
		}

		// (g) Config override flags in hop1Argv[2:] rejected under BOTH systemd --user AND User=1000 /system.slice/magpie.service.
		for _, badArgs := range [][]string{
			{sysMagpie, "web", "--config", "/tmp/forged.yaml"},
			{sysMagpie, "web", "--config=/tmp/forged.yaml"},
			{sysMagpie, "web", "-config", "/tmp/forged.yaml"},
			{sysMagpie, "web", "-c", "/tmp/forged.yaml"},
			{sysMagpie, "web", "-c=/tmp/forged.yaml"},
			{sysMagpie, "web", "-c/tmp/forged.yaml"},
		} {
			for _, cg := range []string{validCg, systemCg} {
				f := makeUserMgrFixture(cg, "/usr/lib/systemd/systemd")
				if cg == systemCg {
					f.ReadStat = func(pid int) (int, bool) {
						switch pid {
						case selfPID:
							return daemonPID, true
						case daemonPID:
							return 1, true
						case 1:
							return 0, true
						}
						return 0, false
					}
				}
				origArgv := f.ReadArgv
				argsCopy := append([]string(nil), badArgs...)
				f.ReadArgv = func(pid int) []string {
					if pid == daemonPID {
						return argsCopy
					}
					return origArgv(pid)
				}
				if isSub, _ := ResolveMCPAgentIdentityWithEnv(f.IdentityEnv); !isSub {
					t.Fatalf("config override argv %q under %q must fail closed", badArgs, cg)
				}
			}
		}

		// (h) Dirty environment variables on EITHER hop1Env (magpie daemon) OR grandEnv (systemd --user manager) -> rejected,
		// including APPIMAGE/APPDIR, MAGPIE_EXECUTABLE/MAGPIE_BIN_DIR/MAGPIE_CONFIG*, and user-writable XDG_DATA_DIRS/XDG_CONFIG_DIRS.
		writableShare := filepath.Join(rootFS, "var", "writable-share")
		if err := os.MkdirAll(writableShare, 0o775); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(writableShare, 0o775); err != nil {
			t.Fatal(err)
		}
		for _, dirtyEnv := range []map[string]string{
			{"APPIMAGE": "/tmp/magpie.AppImage"},
			{"APPDIR": "/usr/local"},
			{"APPDIR": ""},
			{"MAGPIE_EXECUTABLE": "/tmp/magpie"},
			{"MAGPIE_BIN_DIR": "/tmp"},
			{"MAGPIE_CONFIG": "/tmp/forged.yaml"},
			{"MAGPIE_CONFIG_DIR": ""},
			{"MAGPIE_HOME": "/tmp"},
			{"MAGPIE_DATA_DIR": "/tmp"},
			{"SYSTEMD_UNIT_PATH": "/tmp/evil-units"},
			{"SYSTEMD_EXEC_PID": "not-a-pid"},
			{"LD_PRELOAD": "/tmp/evil.so"},
			{"LD_LIBRARY_PATH": "/tmp/evil-lib"},
			{"HOME": "/tmp/evil-home"},
			{"XDG_CONFIG_HOME": "/tmp/evil-xdg"},
			{"XDG_CONFIG_HOME": "/var/writable-share"},
			{"XDG_DATA_HOME": "/tmp/evil-data"},
			{"XDG_RUNTIME_DIR": "/tmp/evil-run"},
			{"XDG_CONFIG_DIRS": "/etc/xdg:/var/writable-share"},
			{"XDG_CONFIG_DIRS": "/etc/xdg-evil"},
			{"XDG_CONFIG_DIRS": "/etc/xdg:"},
			{"XDG_DATA_DIRS": "/usr/share:" + filepath.Join(aliceHome, ".local/share")},
			{"XDG_DATA_DIRS": "/usr/share:/var/writable-share"},
			{"XDG_DATA_DIRS": "/usr/share:/tmp/nonexistent"},
			{"XDG_DATA_DIRS": "/usr/share:/nonexistent-top/share"},
			{"XDG_DATA_DIRS": "/usr/share:"},
		} {
			for _, targetPID := range []int{daemonPID, mgrPID} {
				f := makeUserMgrFixture(validCg, "/usr/lib/systemd/systemd")
				origEnv := f.ReadEnviron
				envCopy := dirtyEnv
				pidCopy := targetPID
				f.ReadEnviron = func(pid int) map[string]string {
					if pid == pidCopy {
						return envCopy
					}
					return origEnv(pid)
				}
				if isSub, _ := ResolveMCPAgentIdentityWithEnv(f.IdentityEnv); !isSub {
					t.Fatalf("dirty env %v on pid=%d must fail closed", dirtyEnv, targetPID)
				}
			}
		}

		// (i) UID mismatch in cgroup slice, grandparent mismatch/negative marker, and 5-reader os.Getpid() isolation.
		for _, badCg := range []string{
			"0::/user.slice/user-1001.slice/user@1001.service/app.slice/magpie.service\n",
			"0::/user.slice/user-1000.slice/user@1001.service/app.slice/magpie.service\n",
			"0::/user.slice/user-1000.slice/user@1000.service/app.slice/magpie.service\r\n",
			"0::/user.slice/user-1000.slice/user@1000.service/app.slice/magpie.service-extra\n",
		} {
			if isSub, _ := ResolveMCPAgentIdentityWithEnv(makeUserMgrFixture(badCg, "/usr/lib/systemd/systemd").IdentityEnv); !isSub {
				t.Fatalf("forged user cgroup %q must fail closed", badCg)
			}
		}
		fBadMgrUID := makeUserMgrFixture(validCg, "/usr/lib/systemd/systemd")
		fBadMgrUID.ReadUID = func(pid int) (int, bool) {
			if pid == mgrPID {
				return 0, true
			}
			return aliceUID, true
		}
		if isSub, _ := ResolveMCPAgentIdentityWithEnv(fBadMgrUID.IdentityEnv); !isSub {
			t.Fatal("mismatched grandparent UID must fail closed")
		}
		if isSub, _ := ResolveMCPAgentIdentityWithEnv(makeUserMgrFixture(validCg, "/bin/bash").IdentityEnv); !isSub {
			t.Fatal("non-systemd grandparent exe must fail closed")
		}
		fMgrMarker := makeUserMgrFixture(validCg, "/usr/lib/systemd/systemd")
		origEnv := fMgrMarker.ReadEnviron
		fMgrMarker.ReadEnviron = func(pid int) map[string]string {
			if pid == mgrPID {
				return map[string]string{"DISPATCH_ROLE": "worker"}
			}
			return origEnv(pid)
		}
		if isSub, _ := ResolveMCPAgentIdentityWithEnv(fMgrMarker.IdentityEnv); !isSub {
			t.Fatal("negative marker on systemd --user grandparent must fail closed")
		}

		liveDaemonPID := os.Getpid()
		liveSelfPID := liveDaemonPID + 100000
		hostUIDStr := fmt.Sprintf("%d", os.Getuid())
		liveUserCg := "0::/user.slice/user-" + hostUIDStr + ".slice/user@" + hostUIDStr + ".service/app.slice/magpie.service\n"
		chainLive := []AncestorProcess{
			{PID: liveSelfPID, PPID: liveDaemonPID, Argv: []string{"/usr/local/bin/jev-mcp-go"}, Env: map[string]string{}},
			{PID: liveDaemonPID, PPID: 1, Argv: []string{sysMagpie, "web"}, Env: map[string]string{}},
			{PID: 1, PPID: 0, Cmdline: "/sbin/init"},
		}
		fLive5 := newHubFixture(map[string]string{}, chainLive)
		fLive5.setExe(liveDaemonPID, sysMagpie)
		fLive5.setCgroup(liveDaemonPID, liveUserCg)
		if isSub, _ := ResolveMCPAgentIdentityWithEnv(fLive5.IdentityEnv); !isSub {
			t.Fatal("5-reader fixture (ReadUID == nil) with daemonPID=os.Getpid() must not leak host /proc UID into user-service branch")
		}
	})
}

func TestEnvAndInterpreterPenetrationRegression(t *testing.T) {
	t.Run("isAgyTokens_unwraps_env_and_multi_layer_interpreters", func(t *testing.T) {
		positive := [][]string{
			{"env", "VAR=1", "/usr/local/bin/agy"},
			{"env", "VAR=1", "node", "/root/.gemini/antigravity-cli/bin/agy"},
			{"env", "-a", "mask", "VAR=1", "node", "--title", "worker", "/root/.gemini/antigravity-cli/bin/agy"},
			{"env", "--a", "mask", "--u", "FOO", "--c", "/tmp", "VAR=1", "agy"},
			{"env", "--s", "VAR=1 node /root/.gemini/antigravity-cli/bin/agy"},
			{"VAR=1", "agy"},
			{"sh", "/usr/bin/node", "/root/.gemini/antigravity-cli/bin/agy"},
			{"sh", "/usr/bin/env", "VAR=1", "node", "--title", "foo", "/root/.gemini/antigravity-cli/bin/agy"},
			{"bash", "--rcfile", "/dev/null", "/usr/local/bin/agy"},
			{"python3", "-W", "ignore", "/usr/local/bin/agy"},
		}
		for _, toks := range positive {
			if !isAgyTokens(toks) {
				t.Errorf("isAgyTokens(%v) = false, want true", toks)
			}
		}
		negative := [][]string{
			{"bash", "-c", "agy"},
			{"bash", "-ec", "agy"},
			{"sh", "-s", "agy"},
			{"node", "-e", "/root/.gemini/antigravity-cli/bin/agy"},
			{"node", "--eval=agy"},
			{"python3", "-c", "agy"},
			{"env", "--unknown", "agy"},
			{"env", "VAR=1"},
		}
		for _, toks := range negative {
			if isAgyTokens(toks) {
				t.Errorf("isAgyTokens(%v) = true, want false", toks)
			}
		}
	})

	t.Run("isPiPigTokens_and_isForbiddenTokens_unwrap_env_and_interpreters", func(t *testing.T) {
		piPositive := [][]string{
			{"env", "VAR=1", "pig"},
			{"env", "VAR=1", "node", "/root/workspace/packages/pi-coding-agent/cli.js"},
			{"env", "-a", "bash", "VAR=1", "node", "/bundle/cli.js"},
			{"VAR=1", "pig"},
			{"bash", "--rcfile", "/dev/null", "/usr/local/bin/pig"},
			{"bash", "-e", "/usr/local/bin/pig"},
			{"bash", "-o", "errexit", "/usr/local/bin/pig"},
			{"python3", "-W", "ignore", "/usr/local/bin/pig"},
			{"python3", "-X", "utf8", "/usr/local/bin/pig"},
			{"node", "--title", "foo", "/root/workspace/packages/pi-coding-agent/cli.js"},
			{"sh", "/usr/bin/node", "/bundle/cli.js"},
			{"sh", "/usr/bin/env", "VAR=1", "python3", "-W", "ignore", "/usr/local/bin/pig"},
		}
		for _, toks := range piPositive {
			if !isPiPigTokens(toks) {
				t.Errorf("isPiPigTokens(%v) = false, want true", toks)
			}
		}

		forbidPositive := [][]string{
			{"env", "VAR=1", "node", "/root/workspace/packages/pi-coding-agent/cli.js"},
			{"python3", "-W", "ignore", "/usr/local/bin/dispatch-agent"},
			{"bash", "--rcfile", "/dev/null", "/usr/local/bin/dispatch-agent"},
			{"sh", "/usr/bin/node", "/bundle/cli.js"},
			{"env", "--a", "mask", "--u", "X", "--c", "/tmp", "/usr/local/bin/dispatch-agent"},
			{"env", "--s", "VAR=1 /usr/local/bin/dispatch-agent"},
		}
		for _, toks := range forbidPositive {
			if !isForbiddenTokens(toks) {
				t.Errorf("isForbiddenTokens(%v) = false, want true", toks)
			}
		}

		// Depth-bounded recursion: excessive nesting terminates cleanly without stack overflow.
		deep := make([]string, 0, maxTokenUnwrapDepth+5)
		for i := 0; i < maxTokenUnwrapDepth+3; i++ {
			deep = append(deep, "/bin/sh")
		}
		deep = append(deep, "/usr/local/bin/pig")
		if isPiPigTokens(deep) {
			t.Errorf("expected depth-bounded rejection for overly nested interpreters, got true")
		}
	})

	t.Run("mcp_mode_allows_env_wrapped_node_agy_host", func(t *testing.T) {
		env := identityFixture(
			map[string]string{"HC_TERMINAL_ID": "t12t"},
			[]AncestorProcess{
				{PID: 100, PPID: 200, Argv: []string{"/root/.local/bin/jev-mcp-go"}},
				{PID: 200, PPID: 300, Argv: []string{"/usr/bin/env", "VAR=1", "node", "/root/.gemini/antigravity-cli/bin/agy"}},
				{PID: 300, PPID: 1, Argv: []string{"/bin/bash"}},
			},
			300,
		)
		if isSub, reason := ResolveMCPAgentIdentityWithEnv(env); isSub {
			t.Fatalf("expected env-wrapped node agy host to pass MCP check, got subagent: %s", reason)
		}
	})

	t.Run("extension_mode_blocks_env_wrapped_nested_pi_ancestor", func(t *testing.T) {
		env := identityFixture(
			map[string]string{
				"HC_TERMINAL_ID": "t12t",
				"PIG_EXT_SOCKET": "/tmp/ext.sock",
			},
			[]AncestorProcess{
				{PID: 100, PPID: 200, Argv: []string{"/root/ext"}},
				{PID: 200, PPID: 250, Argv: []string{"/usr/local/bin/pig"}},
				{PID: 250, PPID: 300, Argv: []string{"/usr/bin/env", "VAR=1", "node", "/root/workspace/packages/pi-coding-agent/cli.js"}},
				{PID: 300, PPID: 1, Argv: []string{"/bin/bash"}},
			},
			300,
		)
		if isSub, reason := ResolveAgentIdentityWithEnv(env); !isSub {
			t.Fatalf("expected env-wrapped nested pi ancestor to fail closed in S4, got main: %s", reason)
		}
	})
}
