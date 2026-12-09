package toolguard

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

// mockToolManager tracks invocations of SetActiveTools for testing setter semantics.
type mockToolManager struct {
	activeTools []string
	getErr      error
	allTools    []sdk.ToolInfo
	allErr      error
	allCalls    int
	setCalls    [][]string
}

func (m *mockToolManager) GetActiveTools() ([]string, error) {
	if m.getErr != nil {
		return nil, m.getErr
	}
	return m.activeTools, nil
}

func (m *mockToolManager) SetActiveTools(tools []string) {
	m.setCalls = append(m.setCalls, tools)
	m.activeTools = tools
}

func (m *mockToolManager) GetAllTools() ([]sdk.ToolInfo, error) {
	m.allCalls++
	if m.allErr != nil {
		return nil, m.allErr
	}
	return m.allTools, nil
}

// hcTerminalSocket starts a unix socket server that replies with reply for
// every connection and returns its path.
func hcTerminalSocket(t *testing.T, reply string) string {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "herdr-core.sock")
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("failed to create unix socket listener: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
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
	return sockPath
}

// hcTerminalSocketCapture 与 hcTerminalSocket 同型，但把收到的请求体（以 \n
// 结尾的第一行 JSON）经 capturedCh 送回调用方，供断言 terminal.get 的
// 报文字段。channel 传递在 accept goroutine 与测试 goroutine 之间建立
// happens-before，避免共享指针的 data race。
func hcTerminalSocketCapture(t *testing.T, reply string, capturedCh chan<- string) string {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "herdr-core.sock")
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("failed to create unix socket listener: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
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
	return sockPath
}

// 2a2. QueryHcTerminalInfo 对 terminal.get JSON-RPC 2.0 报文的解析边界回归：
// 只有 parent 键真实存在且为 JSON null（或非空父地址）才能证明顶层终端；
// 缺 parent 键、parent:""、非字符串 parent、state 非 "live" 一律 fail-closed。
func TestQueryHcTerminalInfo_HcSocket(t *testing.T) {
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
		{"missing_pid", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"live"}}`, false, ""},
		{"pid_string", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"live","pid":"4321"}}`, false, ""},
		{"pid_zero", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"live","pid":0}}`, false, ""},
		{"pid_negative", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"live","pid":-7}}`, false, ""},
		{"pid_float", `{"id":"pi-identity","result":{"address":"t12t","parent":null,"state":"live","pid":4321.5}}`, false, ""},
		{"invalid_json_reply", `not-json`, false, ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			sockPath := hcTerminalSocket(t, testCase.reply)
			info, gotOK := QueryHcTerminalInfo(sockPath, "t12t", 500*time.Millisecond)
			if gotOK != testCase.wantOK || info.Parent != testCase.wantParent {
				t.Fatalf("QueryHcTerminalInfo = %+v,%v want parent=%q ok=%v", info, gotOK, testCase.wantParent, testCase.wantOK)
			}
		})
	}

	t.Run("request_fields", func(t *testing.T) {
		capturedCh := make(chan string, 1)
		sockPath := hcTerminalSocketCapture(t, ok, capturedCh)
		info, gotOK := QueryHcTerminalInfo(sockPath, "t12t", 500*time.Millisecond)
		if !gotOK || info.Address != "t12t" || info.PID != 4321 {
			t.Fatalf("QueryHcTerminalInfo = %+v,%v", info, gotOK)
		}
		var captured string
		select {
		case captured = <-capturedCh:
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for captured terminal.get request")
		}
		for _, want := range []string{
			`"method":"terminal.get"`,
			`"terminal":"t12t"`,
			`"caller":"t12t"`,
			`"id":"pi-identity"`,
			`"jsonrpc":"2.0"`,
		} {
			if !strings.Contains(captured, want) {
				t.Fatalf("terminal.get request missing %s, got: %s", want, captured)
			}
		}
	})

	t.Run("socket_missing", func(t *testing.T) {
		if _, gotOK := QueryHcTerminalInfo(filepath.Join(t.TempDir(), "no.sock"), "t12t", 100*time.Millisecond); gotOK {
			t.Fatalf("missing socket must fail closed")
		}
	})

	t.Run("timeout", func(t *testing.T) {
		// 服务端 accept 后不回，读取必须撞 deadline 并 fail closed。
		sockPath := filepath.Join(t.TempDir(), "herdr-core.sock")
		listener, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatalf("failed to create unix socket listener: %v", err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		done := make(chan struct{})
		t.Cleanup(func() { close(done) })
		go func() {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			buf := make([]byte, 4096)
			_, _ = conn.Read(buf)
			<-done // hold without replying until the subtest ends
			_ = conn.Close()
		}()
		if _, gotOK := QueryHcTerminalInfo(sockPath, "t12t", 60*time.Millisecond); gotOK {
			t.Fatalf("silent server must time out and fail closed")
		}
	})

	t.Run("half_closed_eof", func(t *testing.T) {
		// 服务端半关闭（写 EOF、不回数据）：ReadBytes 拿到 0 字节 + EOF，
		// 与空 reply 等价，必须 fail closed 而非 panic。
		sockPath := filepath.Join(t.TempDir(), "herdr-core.sock")
		listener, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatalf("failed to create unix socket listener: %v", err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			buf := make([]byte, 4096)
			_, _ = conn.Read(buf)
			_ = conn.(*net.UnixConn).CloseWrite()
			_ = conn.Close()
		}()
		if _, gotOK := QueryHcTerminalInfo(sockPath, "t12t", 500*time.Millisecond); gotOK {
			t.Fatalf("half-closed EOF must fail closed")
		}
	})
}

// 2b-0. SubagentLaunchMarker 环境负向标记：PI_SUBAGENT=1 与 PI_ROLE 非空
// 必须立刻判子代理，不进入 S1-S4 进程拓扑。
func TestSubagentLaunchMarkerEnvMarkers(t *testing.T) {
	base := func(k string) string { return "" }
	if marker, hit := SubagentLaunchMarker(base, []string{"pig"}); hit {
		t.Fatalf("clean env must not hit a marker, got %q", marker)
	}
	withDISPATCH_ROLE := func(k string) string {
		if k == "DISPATCH_ROLE" {
			return "scout"
		}
		return ""
	}
	if marker, hit := SubagentLaunchMarker(withDISPATCH_ROLE, []string{"pig"}); !hit || marker != "DISPATCH_ROLE=scout" {
		t.Fatalf("DISPATCH_ROLE=scout must hit, got marker=%q hit=%v", marker, hit)
	}
	withPI_SUBAGENT := func(k string) string {
		if k == "PI_SUBAGENT" {
			return "1"
		}
		return ""
	}
	if marker, hit := SubagentLaunchMarker(withPI_SUBAGENT, []string{"pig"}); !hit || marker != "PI_SUBAGENT=1" {
		t.Fatalf("PI_SUBAGENT=1 must hit, got marker=%q hit=%v", marker, hit)
	}
	withPI_ROLE := func(k string) string {
		if k == "PI_ROLE" {
			return "verifier"
		}
		return ""
	}
	if marker, hit := SubagentLaunchMarker(withPI_ROLE, []string{"pig"}); !hit || marker != "PI_ROLE is set" {
		t.Fatalf("PI_ROLE must hit, got marker=%q hit=%v", marker, hit)
	}
}

// 2b. herdr-core (hc) 身份形状回归：导出 HC_TERMINAL_ID 时，
// terminal.get 的 parent=null 顶层记录证明主代理身份。
func TestResolveAgentIdentity_HcTerminal(t *testing.T) {
	// 拓扑：100 (扩展 subprocess) -> 200 (pi 宿主) -> 4242 (hc 终端 shell)
	hcEnv := func(info HcTerminalInfo, ok bool) IdentityEnv {
		return IdentityEnv{
			Getenv: func(k string) string {
				switch k {
				case "HC_TERMINAL_ID":
					return "t12t"
				case "PIG_EXT_SOCKET":
					return "/tmp/pig-ext-sock.sock"
				}
				return ""
			},
			Environ: func() []string {
				return []string{"HC_TERMINAL_ID=t12t", "PIG_EXT_SOCKET=/tmp/pig-ext-sock.sock"}
			},
			// Args/ArgvCache isolate this env from the process-wide
			// defaultArgvCache: a prior LoadEffectiveArgs call that read a
			// harness PIG_HARNESS_ARGV_FILE must never leak markers into the
			// mocked identity resolutions below.
			Args:      []string{"pig"},
			PID:       100,
			Timeout:   time.Second,
			ArgvCache: &ArgvCache{},
			QueryHcSocket: func(sock, termID string, to time.Duration) (HcTerminalInfo, bool) {
				if sock != HcSocketFile && !strings.HasPrefix(sock, "/tmp/") {
					t.Fatalf("hc socket path %q must be the hard-coded default or an injected test path", sock)
				}
				if termID != "t12t" {
					t.Fatalf("hc query went out for %q, want t12t", termID)
				}
				return info, ok
			},
			ReadStat: func(pid int) (int, bool) {
				switch pid {
				case 100:
					return 200, true
				case 200:
					return 4242, true
				case 4242:
					return 1, true
				}
				return 0, false
			},
			ReadCmdline: func(pid int) string {
				switch pid {
				case 100:
					return "/opt/ext/exclude-tools-guard"
				case 200:
					return "pi"
				case 4242:
					return "/bin/bash"
				}
				return ""
			},
		}
	}

	t.Run("HcTopLevelTerminal_ParentNull_Passes", func(t *testing.T) {
		env := hcEnv(HcTerminalInfo{Address: "t12t", PID: 4242}, true)
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if isSub {
			t.Fatalf("top-level hc terminal must resolve as main agent, got isSub=%v, reason=%s", isSub, reason)
		}
		if !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("unexpected reason: %s", reason)
		}
	})

	t.Run("HcSubagentTerminal_ParentSet_Denied", func(t *testing.T) {
		// `hc run --bg` 派生的终端 parent 为父终端地址，绝不是 null。
		env := hcEnv(HcTerminalInfo{Address: "t12t", Parent: "t9t", PID: 4242}, true)
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if !isSub || !strings.Contains(reason, "S1: HC_TERMINAL_ID=t12t has parent=t9t (subagent terminal)") {
			t.Fatalf("expected hc parent denial, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	t.Run("HcShellPid_NotInAncestry_Denied", func(t *testing.T) {
		// 顶层记录为真但 pid 不在本进程祖先链上，仍在 S3 失败。
		env := hcEnv(HcTerminalInfo{Address: "t12t", PID: 9999}, true)
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if !isSub || !strings.Contains(reason, "is not in this process ancestry") {
			t.Fatalf("expected S3 ancestry denial, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	t.Run("InvalidTerminalIDFormat_Denied", func(t *testing.T) {
		// HC_TERMINAL_ID 不匹配 ^t[0-9a-z]+$ 时 S1 拒于格式校验，hc 查询不应被调用。
		env := hcEnv(HcTerminalInfo{Address: "t12t", PID: 4242}, true)
		env.Getenv = func(k string) string {
			if k == "HC_TERMINAL_ID" {
				return "pane-0"
			}
			if k == "PIG_EXT_SOCKET" {
				return "/tmp/pig-ext-sock.sock"
			}
			return ""
		}
		queryCalled := false
		env.QueryHcSocket = func(sock, id string, to time.Duration) (HcTerminalInfo, bool) {
			queryCalled = true
			return HcTerminalInfo{Address: id, PID: 4242}, true
		}
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if !isSub || !strings.Contains(reason, "S1: HC_TERMINAL_ID=pane-0 is not a terminal address") {
			t.Fatalf("expected S1 format denial, got isSub=%v, reason=%s", isSub, reason)
		}
		if queryCalled {
			t.Fatalf("hc query must not run when HC_TERMINAL_ID fails the format check")
		}
	})

	t.Run("EmptyAncestryChain_Denied", func(t *testing.T) {
		// /proc 祖先链完全不可读时 len(chain)==0，S3 fail-closed。
		env := hcEnv(HcTerminalInfo{Address: "t12t", PID: 4242}, true)
		env.ReadStat = func(pid int) (int, bool) { return 0, false }
		env.ReadCmdline = func(pid int) string { return "" }
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if !isSub || !strings.Contains(reason, "S3: /proc ancestry for this process is unreadable") {
			t.Fatalf("expected S3 empty-chain denial, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	t.Run("PigHostTopology_MainAgent", func(t *testing.T) {
		// 宿主进程也可以是 pig（不仅是 pi）：subprocess 形态下 pig cmdline
		// 同样被 IsAgentRuntimeCmdline 识别为 agent runtime 宿主。
		env := hcEnv(HcTerminalInfo{Address: "t12t", PID: 4242}, true)
		env.ReadCmdline = func(pid int) string {
			switch pid {
			case 100:
				return "/opt/ext/exclude-tools-guard"
			case 200:
				return "pig"
			case 4242:
				return "/bin/bash"
			}
			return ""
		}
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if isSub || !strings.Contains(reason, "S1-S4 hold") {
			t.Fatalf("pig host must resolve as main agent, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	t.Run("DispatchRoleSelfAndAncestor_ParentEmpty_Denied", func(t *testing.T) {
		selfEnv := hcEnv(HcTerminalInfo{Address: "t12t", Parent: "", PID: 4242}, true)
		baseGetenv := selfEnv.Getenv
		selfEnv.Getenv = func(k string) string {
			if k == "DISPATCH_ROLE" {
				return "scout"
			}
			return baseGetenv(k)
		}
		if isSub, reason := ResolveAgentIdentityWithEnv(selfEnv); !isSub || !strings.Contains(reason, "launch marker: DISPATCH_ROLE=scout") {
			t.Fatalf("self DISPATCH_ROLE=scout must deny even with Parent=='', got isSub=%v reason=%q", isSub, reason)
		}

		ancEnv := hcEnv(HcTerminalInfo{Address: "t12t", Parent: "", PID: 4242}, true)
		ancEnv.ReadEnviron = func(pid int) map[string]string {
			if pid == 200 {
				return map[string]string{"DISPATCH_ROLE": "scout"}
			}
			return map[string]string{}
		}
		if isSub, reason := ResolveAgentIdentityWithEnv(ancEnv); !isSub || !strings.Contains(reason, "S4: ancestor pid=200") || !strings.Contains(reason, "DISPATCH_ROLE=scout") {
			t.Fatalf("ancestor DISPATCH_ROLE=scout must deny at S4 even with Parent=='', got isSub=%v reason=%q", isSub, reason)
		}
	})

	t.Run("S4_ActiveRuntimesBetweenPigAndShell_Denied", func(t *testing.T) {
		for _, intermediate := range []string{
			"/usr/local/bin/codex",
			"/root/.local/bin/agy",
			"/usr/local/bin/dispatch-agent",
			"env -a mask-name /usr/local/bin/grok",
			"node /opt/antigravity-cli/bin/agy",
		} {
			env := hcEnv(HcTerminalInfo{Address: "t12t", Parent: "", PID: 4242}, true)
			env.ReadStat = func(pid int) (int, bool) {
				switch pid {
				case 100:
					return 200, true
				case 200:
					return 300, true
				case 300:
					return 4242, true
				case 4242:
					return 1, true
				}
				return 0, false
			}
			env.ReadCmdline = func(pid int) string {
				switch pid {
				case 100:
					return "/opt/ext/exclude-tools-guard"
				case 200:
					return "pig"
				case 300:
					return intermediate
				case 4242:
					return "/bin/bash"
				}
				return ""
			}
			if isSub, reason := ResolveAgentIdentityWithEnv(env); !isSub || !strings.Contains(reason, "S4: agent runtime ancestor pid=300") {
				t.Fatalf("intermediate %q must be rejected at S4, got isSub=%v reason=%q", intermediate, isSub, reason)
			}
		}

		// Fused mode guard: codex/grok/agy must NEVER be accepted as hostIndex.
		fused := hcEnv(HcTerminalInfo{Address: "t12t", Parent: "", PID: 4242}, true)
		fused.Getenv = func(k string) string {
			if k == "HC_TERMINAL_ID" {
				return "t12t"
			}
			return ""
		}
		fused.Environ = func() []string { return []string{"HC_TERMINAL_ID=t12t"} }
		fused.ReadStat = func(pid int) (int, bool) {
			if pid == 100 {
				return 4242, true
			}
			if pid == 4242 {
				return 1, true
			}
			return 0, false
		}
		fused.ReadCmdline = func(pid int) string {
			if pid == 100 {
				return "/usr/local/bin/codex"
			}
			return "/bin/bash"
		}
		if isSub, reason := ResolveAgentIdentityWithEnv(fused); !isSub || !strings.Contains(reason, "S3: fused form") {
			t.Fatalf("fused codex must fail closed at S3, got isSub=%v reason=%q", isSub, reason)
		}
	})
}

// 2a. 身份判据重构回归（oracle2 反例 A/B + 三条已决落地）
//   - 终端命名不构成判据；PIG_EXT_SOCKET 为主判别式；hostIndex = 第一个 agent-runtime 祖先；
//   - 找不到祖先 / fused 自身无法识别 / hc 查询失败一律 fail-closed 判子代理。
func TestResolveAgentIdentity_IdentityCriteriaRefactor(t *testing.T) {
	writeArgvFile := func(name, content string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("failed to write argv file: %v", err)
		}
		return path
	}

	// subprocessEnv 构造 subprocess 形态（PIG_EXT_SOCKET 非空）的判定环境，
	// herdr-core (hc) 身份形状：HC_TERMINAL_ID + 顶层 terminal.get 记录。
	subprocessEnv := func(termID string) IdentityEnv {
		envMap := map[string]string{
			"HC_TERMINAL_ID": termID,
			"PIG_EXT_SOCKET": "/tmp/pig-ext-sock.sock",
		}
		return IdentityEnv{
			Getenv:  func(k string) string { return envMap[k] },
			Args:    []string{"/root/workspace/pi-extensions/go/bin/exclude-tools-guard"},
			PID:     100,
			Timeout: time.Second,
			QueryHcSocket: func(sock, id string, to time.Duration) (HcTerminalInfo, bool) {
				return HcTerminalInfo{Address: id, PID: 4242}, true
			},
			ArgvCache: &ArgvCache{},
		}
	}

	const extBin = "/root/workspace/pi-extensions/go/bin/exclude-tools-guard"

	// 用例 1：子代理宿主。subprocess 拓扑下宿主自身 cmdline 带 --name role-reviewer
	// （经 PIG_HARNESS_ARGV_FILE 桥接，因为 subprocess 的 os.Args 只有二进制路径）-> 判 subagent。
	// 取代原来依赖 ":p1" 终端命名的旧用例。
	t.Run("SubagentHost_ArgvMarker_Subagent", func(t *testing.T) {
		env := subprocessEnv("t12t")
		argvPath := writeArgvFile("role-reviewer.json", `["pi","--name","role-reviewer","-p","review"]`)
		origGet := env.Getenv
		env.Getenv = func(k string) string {
			if k == "PIG_HARNESS_ARGV_FILE" {
				return argvPath
			}
			return origGet(k)
		}
		// 拓扑：100 (扩展子进程) -> 200 (role-reviewer 宿主) -> 4242 (终端 shell)
		env.ReadStat = func(pid int) (int, bool) {
			switch pid {
			case 100:
				return 200, true
			case 200:
				return 4242, true
			case 4242:
				return 1, true
			}
			return 0, false
		}
		env.ReadCmdline = func(pid int) string {
			switch pid {
			case 100:
				return extBin
			case 200:
				return "pi --name role-reviewer -p review"
			case 4242:
				return "/bin/bash"
			}
			return ""
		}
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		t.Logf("isSubagent=%v reason=%s", isSub, reason)
		if !isSub || !strings.Contains(reason, "launch marker: argv has --name role-") {
			t.Errorf("expected subagent via argv role marker, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	// 用例 2：隔层 spawn（oracle2 反例 A 回归）。ext(100)->sh(200)->pi(300)->bash(4242)
	// hostIndex 取第一个 agent-runtime 祖先（pi@300），S4 扫描区间为空 -> 判 main。
	t.Run("GappedSpawn_IntermediateShell_MainAgent", func(t *testing.T) {
		env := subprocessEnv("t12t")
		env.ReadStat = func(pid int) (int, bool) {
			switch pid {
			case 100:
				return 200, true
			case 200:
				return 300, true
			case 300:
				return 4242, true
			case 4242:
				return 1, true
			}
			return 0, false
		}
		env.ReadCmdline = func(pid int) string {
			switch pid {
			case 100:
				return extBin
			case 200:
				return "/bin/sh -c pig-ext"
			case 300:
				return "pi -p hello"
			case 4242:
				return "/bin/bash"
			}
			return ""
		}
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		t.Logf("isSubagent=%v reason=%s", isSub, reason)
		if isSub {
			t.Errorf("expected main agent for gapped spawn topology, got subagent: %s", reason)
		}
		if !strings.Contains(reason, "S1-S4 hold: terminal=t12t shell_pid=4242 hop=3") {
			t.Errorf("unexpected reason format: %s", reason)
		}
	})

	// 用例 3：fused 形态但 self cmdline 无法识别（oracle2 反例 B 回归）。
	// PIG_EXT_SOCKET 未设 + self 为 "node /x/index.js" -> fail-closed 判 subagent。
	// 旧代码的 "|| len(chain) >= 2" 旁路会误把父进程当宿主从而放行。
	t.Run("FusedUnrecognizedSelfCmdline_Subagent", func(t *testing.T) {
		env := subprocessEnv("t12t")
		env.Getenv = func(k string) string {
			if k == "HC_TERMINAL_ID" {
				return "t12t"
			}
			return ""
		}
		env.ReadStat = func(pid int) (int, bool) {
			switch pid {
			case 100:
				return 4242, true
			case 4242:
				return 1, true
			}
			return 0, false
		}
		env.ReadCmdline = func(pid int) string {
			switch pid {
			case 100:
				return "node /x/index.js"
			case 4242:
				return "/bin/bash"
			}
			return ""
		}
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		t.Logf("isSubagent=%v reason=%s", isSub, reason)
		if !isSub || !strings.Contains(reason, "fused form but self pid=100 cmdline") {
			t.Errorf("expected fail-closed subagent for unrecognized fused self, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	// 用例 4：subprocess 拓扑但链上找不到 agent-runtime 祖先 -> fail-closed 判 subagent。
	t.Run("NoAgentRuntimeAncestor_Subagent", func(t *testing.T) {
		env := subprocessEnv("t12t")
		env.ReadStat = func(pid int) (int, bool) {
			switch pid {
			case 100:
				return 200, true
			case 200:
				return 4242, true
			case 4242:
				return 1, true
			}
			return 0, false
		}
		env.ReadCmdline = func(pid int) string {
			switch pid {
			case 100:
				return extBin
			case 200:
				return "/bin/sh -c pig-ext"
			case 4242:
				return "/bin/bash"
			}
			return ""
		}
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		t.Logf("isSubagent=%v reason=%s", isSub, reason)
		if !isSub || !strings.Contains(reason, "no agent-runtime ancestor") {
			t.Errorf("expected fail-closed subagent when no agent-runtime ancestor exists, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	// 用例 5：同进程第二次调用仍判 subagent（argv 进程内缓存；变量按打包单元共享而保留可读）。
	t.Run("ConsecutiveCalls_Subagent_ArgvCache", func(t *testing.T) {
		env := subprocessEnv("t12t")
		argvPath := writeArgvFile("consecutive-subprocess.json", `["pi","--name","role-reviewer-consecutive","-p","review"]`)
		origGet := env.Getenv
		// PIG_HARNESS_ARGV_FILE 保留在环境：packed cell 内的兄弟扩展也要读它，
		// 单个扩展不得私自删除（缓存仍在，兜底变量被 harness 清除的场景）。
		env.Getenv = func(k string) string {
			if k == "PIG_HARNESS_ARGV_FILE" {
				return argvPath
			}
			return origGet(k)
		}
		env.ReadStat = func(pid int) (int, bool) {
			switch pid {
			case 100:
				return 200, true
			case 200:
				return 4242, true
			case 4242:
				return 1, true
			}
			return 0, false
		}
		env.ReadCmdline = func(pid int) string {
			switch pid {
			case 100:
				return extBin
			case 200:
				return "pi --name role-reviewer-consecutive -p review"
			case 4242:
				return "/bin/bash"
			}
			return ""
		}

		isSub1, reason1 := ResolveAgentIdentityWithEnv(env)
		t.Logf("call#1: isSubagent=%v reason=%s", isSub1, reason1)
		if !isSub1 || !strings.Contains(reason1, "launch marker: argv has --name role-") {
			t.Fatalf("call#1 expected subagent, got isSub=%v, reason=%s", isSub1, reason1)
		}
		if v := env.Getenv("PIG_HARNESS_ARGV_FILE"); v != argvPath {
			t.Fatalf("expected PIG_HARNESS_ARGV_FILE to stay readable after call#1, got %q", v)
		}

		isSub2, reason2 := ResolveAgentIdentityWithEnv(env)
		t.Logf("call#2: isSubagent=%v reason=%s", isSub2, reason2)
		if !isSub2 || !strings.Contains(reason2, "launch marker: argv has --name role-") {
			t.Errorf("call#2 expected cached subagent, got isSub=%v, reason=%s", isSub2, reason2)
		}
	})

	// 用例 6：终端命名不再作判据。HC_TERMINAL_ID=t23t（任意合法终端地址）+ 其余条件都像主代理
	// （宿主是 pi、无负向标记、terminal.get 成功）-> 判 main。
	t.Run("TerminalNamingNotCriterion_MainAgent", func(t *testing.T) {
		env := subprocessEnv("t23t")
		env.ReadStat = func(pid int) (int, bool) {
			switch pid {
			case 100:
				return 200, true
			case 200:
				return 4242, true
			case 4242:
				return 1, true
			}
			return 0, false
		}
		env.ReadCmdline = func(pid int) string {
			switch pid {
			case 100:
				return extBin
			case 200:
				return "pi -p hello"
			case 4242:
				return "/bin/bash"
			}
			return ""
		}
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		t.Logf("isSubagent=%v reason=%s", isSub, reason)
		if isSub {
			t.Errorf("expected main agent (terminal naming is not a criterion), got subagent: %s", reason)
		}
		if !strings.Contains(reason, "terminal=t23t") {
			t.Errorf("expected terminal id in reason, got: %s", reason)
		}
	})
}

// 2e. packed-go cell 形态（真实 PiG 默认形态）回归：
// Go 扩展在真实 PiG 下默认作为 packed cell 成员运行——进程环境里没有 PIG_EXT_SOCKET，
// 只有每个成员一条 PIG_EXT_SOCKET_<NAME>（runtimecell.SocketEnvName）加上
// PIG_EXT_PACKED_CELL / PIG_EXT_ACTIVE_MEMBERS。旧实现只看 PIG_EXT_SOCKET，于是把 packed
// runner 误判成 fused 形态、认不出自身 cmdline，把真实主代理 fail-closed 成子代理
// （jev_check / ask_user_question 被摘、每个 turn 清 appendSystemPrompt）。
func TestResolveAgentIdentity_PackedCellForm(t *testing.T) {
	// packed-go cell 进程的真实 cmdline：<cells>/go/<hash>/runner。
	const packedRunner = "/root/.pig-test/state/cells/go/1a2b3c4d/runner"
	// 本组件的 packed 成员键（runtimecell.SocketEnvName("tool-guard")）。
	const memberSocketKey = "PIG_EXT_SOCKET_TOOL_GUARD"

	// packedCellEnv 只放真实迁移键名，不做伪造：没有 PIG_EXT_SOCKET，有成员 sock 键 +
	// PIG_EXT_PACKED_CELL + PIG_EXT_ACTIVE_MEMBERS。
	packedCellEnv := func(envMap map[string]string) IdentityEnv {
		envMap["HC_TERMINAL_ID"] = "t12t"
		return IdentityEnv{
			Getenv: func(k string) string { return envMap[k] },
			Args:   []string{packedRunner},
			PID:    100,
			// Environ 按真实进程环境枚举键名（packed 成员键名不可预知，只能前缀扫描）。
			Environ: func() []string {
				entries := make([]string, 0, len(envMap))
				for k, v := range envMap {
					entries = append(entries, k+"="+v)
				}
				return entries
			},
			Timeout: time.Second,
			QueryHcSocket: func(sock, id string, to time.Duration) (HcTerminalInfo, bool) {
				return HcTerminalInfo{Address: id, PID: 4242}, true
			},
			ArgvCache: &ArgvCache{},
		}
	}

	// topology 把 pids 依次绑成祖先链（pids[0]=self，最后一个是终端 shell）。
	setTopology := func(env *IdentityEnv, pids []int, cmdlines map[int]string) {
		env.ReadStat = func(pid int) (int, bool) {
			for i, p := range pids {
				if p != pid {
					continue
				}
				if i+1 < len(pids) {
					return pids[i+1], true
				}
				return 1, true
			}
			return 0, false
		}
		env.ReadCmdline = func(pid int) string { return cmdlines[pid] }
	}

	// 用例 1（阻断修复的主证据）：只注入真实成员键 PIG_EXT_SOCKET_TOOL_GUARD、
	// 不设 PIG_EXT_SOCKET；配「宿主是 pi、父进程是终端 shell」拓扑 -> 必须走 subprocess 分支并判 main。
	t.Run("PackedCell_RealMemberKey_MainAgent", func(t *testing.T) {
		env := packedCellEnv(map[string]string{
			memberSocketKey: "/run/x.sock",
		})
		setTopology(&env, []int{100, 200, 4242}, map[int]string{
			100:  packedRunner,
			200:  "pi -p hello",
			4242: "/bin/bash",
		})
		if form, proof := DetectSubprocessForm(env.Getenv, env.Environ); !form || proof != memberSocketKey {
			t.Fatalf("expected %s to prove the subprocess form, got form=%v proof=%q", memberSocketKey, form, proof)
		}
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		t.Logf("isSubagent=%v reason=%s", isSub, reason)
		if isSub {
			t.Errorf("packed-go cell member must be recognised as subprocess form -> main, got subagent: %s", reason)
		}
		if !strings.Contains(reason, "S1-S4 hold: terminal=t12t shell_pid=4242 hop=2") {
			t.Errorf("unexpected reason format: %s", reason)
		}
	})

	// 用例 2：完整的 packed-cell 形态（成员键 + PIG_EXT_PACKED_CELL + PIG_EXT_ACTIVE_MEMBERS），
	// 但宿主与终端 shell 之间夹了 agent runtime -> 必须仍判 subagent（形态识别放宽不削弱 S4）。
	t.Run("PackedCell_AgentRuntimeBetweenHostAndShell_Subagent", func(t *testing.T) {
		env := packedCellEnv(map[string]string{
			memberSocketKey:          "/run/x.sock",
			"PIG_EXT_PACKED_CELL":    "go-1a2b3c4d",
			"PIG_EXT_ACTIVE_MEMBERS": "exclude-tools-guard,no-tables",
		})
		form, proof := DetectSubprocessForm(env.Getenv, env.Environ)
		t.Logf("subprocessForm=%v proof=%s", form, proof)
		if !form {
			t.Fatalf("expected the packed cell env to prove the subprocess form, got proof=%q", proof)
		}
		setTopology(&env, []int{100, 200, 300, 4242}, map[int]string{
			100:  packedRunner,
			200:  "pi -p hello",
			300:  "pi-coding-agent subagent-worker",
			4242: "/bin/bash",
		})
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		t.Logf("isSubagent=%v reason=%s", isSub, reason)
		if !isSub || !strings.Contains(reason, "S4: agent runtime ancestor pid=300") {
			t.Errorf("expected S4 rejection for nested agent runtime in packed form, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	// 用例 3（对照，原行为不得回归）：isolated 形态只有 PIG_EXT_SOCKET
	// -> 仍走 subprocess 分支、仍判 main。
	t.Run("IsolatedForm_PIG_EXT_SOCKET_MainAgent", func(t *testing.T) {
		env := packedCellEnv(map[string]string{
			"PIG_EXT_SOCKET": "/run/isolated.sock",
		})
		setTopology(&env, []int{100, 200, 4242}, map[int]string{
			100:  "/root/workspace/pi-extensions/go/bin/exclude-tools-guard",
			200:  "pi -p hello",
			4242: "/bin/bash",
		})
		if form, proof := DetectSubprocessForm(env.Getenv, env.Environ); !form || proof != "PIG_EXT_SOCKET" {
			t.Fatalf("expected PIG_EXT_SOCKET to prove the subprocess form, got form=%v proof=%q", form, proof)
		}
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		t.Logf("isSubagent=%v reason=%s", isSub, reason)
		if isSub {
			t.Errorf("isolated form must stay main, got subagent: %s", reason)
		}
	})

	// 用例 4：成员键出现在环境里但值为空（"PIG_EXT_SOCKET_X="）——不得当作 subprocess 证明。
	// 此时退化为 fused 形态，packed runner 的 cmdline 认不出 -> fail-closed 判 subagent。
	t.Run("MemberKeyListedButEmpty_NotProof_FusedForm", func(t *testing.T) {
		env := packedCellEnv(map[string]string{
			memberSocketKey: "",
		})
		setTopology(&env, []int{100, 4242}, map[int]string{
			100:  packedRunner,
			4242: "/bin/bash",
		})
		if form, proof := DetectSubprocessForm(env.Getenv, env.Environ); form || proof != "" {
			t.Fatalf("an empty member key must not prove the subprocess form, got form=%v proof=%q", form, proof)
		}
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		t.Logf("isSubagent=%v reason=%s", isSub, reason)
		if !isSub || !strings.Contains(reason, "fused form but self pid=100 cmdline") {
			t.Errorf("expected fail-closed subagent for empty member key, got isSub=%v, reason=%s", isSub, reason)
		}
	})
}

// 2f. 身份降级可见性（应修 2）：S1/S3/S4 的 fail-closed 分支与 S2 共用同一条去重 warning，
// reason 里带分支名；debug 开关只加细节，不改判定逻辑。
func TestResolveAgentIdentity_FailClosedBranches_WarnOnce(t *testing.T) {
	baseEnv := func() IdentityEnv {
		return IdentityEnv{
			Getenv: func(k string) string {
				switch k {
				case "HC_TERMINAL_ID":
					return "t12t"
				case "PIG_EXT_SOCKET":
					return "/tmp/pig-ext-sock.sock"
				}
				return ""
			},
			Args:    []string{"pig"},
			PID:     100,
			Environ: func() []string { return nil },
			Timeout: time.Second,
			QueryHcSocket: func(sock, id string, to time.Duration) (HcTerminalInfo, bool) {
				return HcTerminalInfo{Address: id, PID: 4242}, true
			},
			ReadStat: func(pid int) (int, bool) {
				switch pid {
				case 100:
					return 200, true
				case 200:
					return 4242, true
				case 4242:
					return 1, true
				}
				return 0, false
			},
			ReadCmdline: func(pid int) string {
				switch pid {
				case 100:
					return "/root/workspace/pi-extensions/go/bin/exclude-tools-guard"
				case 200:
					return "pi -p hello"
				case 4242:
					return "/bin/bash"
				}
				return ""
			},
			ArgvCache: &ArgvCache{},
		}
	}

	captureStderr := func(run func()) string {
		orig := os.Stderr
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("failed to create pipe: %v", err)
		}
		os.Stderr = w
		defer func() { os.Stderr = orig }()
		run()
		_ = w.Close()
		out, _ := io.ReadAll(r)
		_ = r.Close()
		return string(out)
	}

	cases := []struct {
		name       string
		mutate     func(*IdentityEnv)
		wantBranch string
	}{
		{
			name: "S1_TerminalIdUnset",
			mutate: func(e *IdentityEnv) {
				e.Getenv = func(string) string { return "" }
			},
			wantBranch: "S1: HC_TERMINAL_ID unset or empty",
		},
		{
			name: "S3_NoAgentRuntimeAncestor",
			mutate: func(e *IdentityEnv) {
				e.ReadCmdline = func(pid int) string {
					switch pid {
					case 100:
						return "/root/workspace/pi-extensions/go/bin/exclude-tools-guard"
					case 200:
						return "/bin/sh -c pig-ext"
					case 4242:
						return "/bin/bash"
					}
					return ""
				}
			},
			wantBranch: "S3: no agent-runtime ancestor",
		},
		{
			name: "S4_AgentRuntimeBetweenHostAndShell",
			mutate: func(e *IdentityEnv) {
				e.ReadStat = func(pid int) (int, bool) {
					switch pid {
					case 100:
						return 200, true
					case 200:
						return 300, true
					case 300:
						return 4242, true
					case 4242:
						return 1, true
					}
					return 0, false
				}
				e.ReadCmdline = func(pid int) string {
					switch pid {
					case 100:
						return "/root/workspace/pi-extensions/go/bin/exclude-tools-guard"
					case 200:
						return "pi -p hello"
					case 300:
						return "pi-coding-agent subagent-worker"
					case 4242:
						return "/bin/bash"
					}
					return ""
				}
			},
			wantBranch: "S4: agent runtime ancestor",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ResetIdentityWarnOnce()
			env := baseEnv()
			tc.mutate(&env)
			var reasons []string
			var subagents []bool
			out := captureStderr(func() {
				for i := 0; i < 3; i++ {
					isSub, reason := ResolveAgentIdentityWithEnv(env)
					subagents = append(subagents, isSub)
					reasons = append(reasons, reason)
				}
			})
			for i, isSub := range subagents {
				if !isSub {
					t.Fatalf("call#%d expected fail-closed subagent, got main (reason: %s)", i+1, reasons[i])
				}
				if !strings.Contains(reasons[i], tc.wantBranch) {
					t.Fatalf("call#%d reason must name branch %q, got %q", i+1, tc.wantBranch, reasons[i])
				}
			}
			if count := strings.Count(out, "[subagent-identity] warning: identity not verified, fail-closed to subagent:"); count != 1 {
				t.Errorf("expected exactly 1 deduplicated warning line, got %d, stderr:\n%s", count, out)
			}
			if !strings.Contains(out, tc.wantBranch) {
				t.Errorf("expected the warning to name branch %q, stderr:\n%s", tc.wantBranch, out)
			}
		})
	}
}

// 2c-2. 包级 defaultArgvCache 隔离回归：宿主 pig 把 PIG_HARNESS_ARGV_FILE
// 指到带 --name role- 的 argv 文件时，一次真实的 LoadEffectiveArgs 会把该文件
// 写进进程级缓存；后面所有「模拟 env（ArgvCache=nil）」的判定都必须用自己的
// 独立 ArgvCache / 干净 Args，绝不能经由 defaultArgvCache 串入宿主 argv。
func TestResolveAgentIdentity_DefaultArgvCacheIsolation(t *testing.T) {
	argvPath := filepath.Join(t.TempDir(), "harness-argv.json")
	if err := os.WriteFile(argvPath, []byte(`["--name","role-verifier-sim"]`), 0o600); err != nil {
		t.Fatalf("failed to write harness argv file: %v", err)
	}

	// 预热并污染 defaultArgvCache，模拟「先跑了一条读真实宿主 argv 文件的判定」。
	ResetDefaultArgvCache()
	t.Cleanup(ResetDefaultArgvCache)
	warmGetenv := func(k string) string {
		if k == "PIG_HARNESS_ARGV_FILE" {
			return argvPath
		}
		return ""
	}
	warmArgs, err := LoadEffectiveArgs(warmGetenv, []string{"pig"})
	if err != nil {
		t.Fatalf("warm-up LoadEffectiveArgs failed: %v", err)
	}
	if marker, hit := SubagentLaunchMarker(warmGetenv, warmArgs); !hit || !strings.Contains(marker, "--name role-") {
		t.Fatalf("warm-up must prime defaultArgvCache with the role marker, got marker=%q hit=%v", marker, hit)
	}
	if cached, ok := defaultArgvCache.Get(); !ok || len(cached) == 0 {
		t.Fatalf("defaultArgvCache must be populated after warm-up, got %v,%v", cached, ok)
	}

	// 模拟 env：ArgvCache=nil（走 defaultArgvCache 回退）但 Args 显式为干净 argv。
	// 隔离修复后的语义：env.ArgvCache == nil 时不得复用 defaultArgvCache，
	// 只能 merge 该 env 自己的 argv 文件；本 env 未设 PIG_HARNESS_ARGV_FILE，
	// 因此不受宿主 role- marker 污染。
	env := IdentityEnv{
		Getenv: func(k string) string {
			switch k {
			case "HC_TERMINAL_ID":
				return "t12t"
			case "PIG_EXT_SOCKET":
				return "/tmp/pig-ext-sock.sock"
			}
			return ""
		},
		Args:    []string{"pig"},
		PID:     100,
		Timeout: time.Second,
		QueryHcSocket: func(sock, id string, to time.Duration) (HcTerminalInfo, bool) {
			return HcTerminalInfo{Address: id, PID: 4242}, true
		},
		ReadStat: func(pid int) (int, bool) {
			switch pid {
			case 100:
				return 200, true
			case 200:
				return 4242, true
			case 4242:
				return 1, true
			}
			return 0, false
		},
		ReadCmdline: func(pid int) string {
			switch pid {
			case 100:
				return "/opt/ext/exclude-tools-guard"
			case 200:
				return "pig"
			case 4242:
				return "/bin/bash"
			}
			return ""
		},
	}
	isSub, reason := ResolveAgentIdentityWithEnv(env)
	if isSub {
		t.Fatalf("mocked env must not inherit the host role marker via defaultArgvCache, got isSub=%v reason=%s", isSub, reason)
	}
	if !strings.Contains(reason, "S1-S4 hold") {
		t.Fatalf("unexpected reason: %s", reason)
	}
}

// 2d. hc 查询失败/超时：fail-closed 判子代理 + 只记一条日志（sync.Once 去重）。
func TestResolveAgentIdentity_HcQueryFailure_WarnsOnce(t *testing.T) {
	ResetIdentityWarnOnce()

	origStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create pipe: %v", err)
	}
	os.Stderr = w

	env := IdentityEnv{
		Getenv: func(k string) string {
			if k == "HC_TERMINAL_ID" {
				return "t12t"
			}
			return ""
		},
		Args:    []string{"pig"},
		PID:     100,
		Timeout: 1500 * time.Millisecond,
		QueryHcSocket: func(sock, id string, to time.Duration) (HcTerminalInfo, bool) {
			if to != 1500*time.Millisecond {
				t.Errorf("expected the 1500ms budget to be preserved, got %v", to)
			}
			return HcTerminalInfo{}, false
		},
		ReadStat: func(pid int) (int, bool) {
			if pid == 100 {
				return 4242, true
			}
			return 0, false
		},
		ReadCmdline: func(pid int) string {
			if pid == 100 {
				return "pi"
			}
			return ""
		},
		ArgvCache: &ArgvCache{},
	}

	for i := 0; i < 3; i++ {
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if !isSub || !strings.Contains(reason, "S2: hc terminal.get for t12t failed") {
			t.Fatalf("call#%d expected fail-closed subagent, got isSub=%v, reason=%s", i+1, isSub, reason)
		}
	}

	_ = w.Close()
	os.Stderr = origStderr
	out, _ := io.ReadAll(r)
	_ = r.Close()

	outputStr := string(out)
	if !strings.Contains(outputStr, "[subagent-identity] warning: identity not verified, fail-closed to subagent: S2: hc terminal.get for t12t failed") {
		t.Errorf("expected one warning line naming the S2 branch, got: %q", outputStr)
	}
	if count := strings.Count(outputStr, "warning: identity not verified"); count != 1 {
		t.Errorf("expected exactly 1 warning line, got %d, output:\n%s", count, outputStr)
	}
}

// 2b. PIG_HARNESS_ARGV_FILE Tests (Must Fix 1: argv bridge)
func TestHostArgvFile_PIG_HARNESS_ARGV_FILE(t *testing.T) {
	tmpDir := t.TempDir()

	writeArgvFile := func(filename string, content string) string {
		path := filepath.Join(tmpDir, filename)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("failed to write argv file: %v", err)
		}
		return path
	}

	makeEnvWithArgvFile := func(filePath string, baseArgs []string) IdentityEnv {
		envMap := map[string]string{
			"HC_TERMINAL_ID": "t12t",
		}
		if filePath != "" {
			envMap["PIG_HARNESS_ARGV_FILE"] = filePath
		}
		return IdentityEnv{
			Getenv: func(k string) string {
				return envMap[k]
			},
			Args:    baseArgs,
			PID:     100,
			Timeout: time.Second,
			QueryHcSocket: func(sock, id string, to time.Duration) (HcTerminalInfo, bool) {
				return HcTerminalInfo{Address: id, PID: 4242}, true
			},
			ReadStat: func(pid int) (int, bool) {
				if pid == 100 {
					return 4242, true
				}
				if pid == 4242 {
					return 1, true
				}
				return 0, false
			},
			ReadCmdline: func(pid int) string {
				if pid == 100 {
					return "pi"
				}
				if pid == 4242 {
					return "/bin/bash"
				}
				return ""
			},
			ArgvCache: &ArgvCache{},
		}
	}

	// ① file exists and contains --name role-reviewer-x -> subagent
	t.Run("FileExists_WithRoleReviewerFlag", func(t *testing.T) {
		path := writeArgvFile("role-reviewer.json", `["pi", "--name", "role-reviewer-x", "-p", "review"]`)
		env := makeEnvWithArgvFile(path, []string{"/root/bin/pi"})
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if !isSub || !strings.Contains(reason, "launch marker: argv has --name role-") {
			t.Errorf("expected subagent with --name role- marker, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	// ② file contains /tmp/herdr-role-sessions/... -> subagent
	t.Run("FileExists_WithHerdrRoleSessions", func(t *testing.T) {
		path := writeArgvFile("herdr-role.json", `["pi", "/tmp/herdr-role-sessions/sess-99", "--continue"]`)
		env := makeEnvWithArgvFile(path, []string{"/root/bin/pi"})
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if !isSub || !strings.Contains(reason, "launch marker: argv has /tmp/herdr-role-sessions") {
			t.Errorf("expected subagent with /tmp/herdr-role-sessions, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	// ③ file contains /tmp/dispatch-foo.md -> subagent
	t.Run("FileExists_WithDispatchTask", func(t *testing.T) {
		path := writeArgvFile("dispatch-task.json", `["pi", "-p", "run /tmp/dispatch-foo.md"]`)
		env := makeEnvWithArgvFile(path, []string{"/root/bin/pi"})
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if !isSub || !strings.Contains(reason, "launch marker: argv has /tmp/dispatch-") {
			t.Errorf("expected subagent with /tmp/dispatch-, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	// ④ missing file -> fails closed to subagent (M2)
	t.Run("MissingFile_FailClosed_Subagent", func(t *testing.T) {
		missingPath := filepath.Join(tmpDir, "non-existent-argv.json")
		env := makeEnvWithArgvFile(missingPath, []string{"/root/bin/pi"})
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if !isSub || !strings.Contains(reason, "argv bridge failed") {
			t.Errorf("expected fail-closed subagent on missing file, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	// ⑤ bad JSON -> fails closed to subagent (M2)
	t.Run("BadJSON_FailClosed_Subagent", func(t *testing.T) {
		badJSONPath := writeArgvFile("bad-argv.json", `{"this": "is not an array"}`)
		env := makeEnvWithArgvFile(badJSONPath, []string{"/root/bin/pi"})
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if !isSub || !strings.Contains(reason, "argv bridge failed") {
			t.Errorf("expected fail-closed subagent on bad JSON, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	// ⑥ env var completely unset -> safely falls back to os.Args without failing closed
	t.Run("UnsetEnv_FallsBackToArgs_MainAgent", func(t *testing.T) {
		env := makeEnvWithArgvFile("", []string{"/root/bin/pi"})
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if isSub {
			t.Errorf("expected main agent when PIG_HARNESS_ARGV_FILE is unset, got isSub=true, reason=%s", reason)
		}
	})

	// ⑦ only os.Args matches -> still effective
	t.Run("OnlyOsArgsMatches_StillEffective", func(t *testing.T) {
		cleanFilePath := writeArgvFile("clean-argv.json", `["pi", "-p", "hello"]`)
		env := makeEnvWithArgvFile(cleanFilePath, []string{"/root/bin/pi", "--name", "role-worker-1"})
		isSub, reason := ResolveAgentIdentityWithEnv(env)
		if !isSub || !strings.Contains(reason, "launch marker: argv has --name role-") {
			t.Errorf("expected subagent when only os.Args contains marker, got isSub=%v, reason=%s", isSub, reason)
		}
	})

	// ⑧ post-use: PIG_HARNESS_ARGV_FILE must stay readable — packed cell siblings
	// share the process environment and read the same file whenever they resolve
	// their identity (e.g. at EventSessionStart). Deleting it from one extension
	// would blind every sibling to the launch markers (MF-2 regression).
	t.Run("PostUse_VariableStaysReadable", func(t *testing.T) {
		cleanFilePath := writeArgvFile("cleanup-argv.json", `["pi", "-p", "hello"]`)
		mockGetenv := func(k string) string {
			if k == "PIG_HARNESS_ARGV_FILE" {
				return cleanFilePath
			}
			return ""
		}
		args, err := LoadEffectiveArgs(mockGetenv, []string{"base"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if mockGetenv("PIG_HARNESS_ARGV_FILE") != cleanFilePath {
			t.Errorf("PIG_HARNESS_ARGV_FILE must stay readable for packed cell siblings")
		}
		if len(args) != 4 || args[0] != "base" || args[1] != "pi" {
			t.Errorf("unexpected args: %v", args)
		}
	})

	// ⑨ consecutive calls in same process retain subagent identity across unsetenv
	t.Run("ArgvCache_ConsecutiveCalls_Subagent", func(t *testing.T) {
		path := writeArgvFile("consecutive-role.json", `["pi", "--name", "role-reviewer-consecutive", "-p", "review"]`)
		env := makeEnvWithArgvFile(path, []string{"/root/bin/pi"})

		// Call #1: initial call reads argv file, unsets env, and caches result
		isSub1, reason1 := ResolveAgentIdentityWithEnv(env)
		t.Logf("call#1: isSubagent=%v, reason=%s", isSub1, reason1)
		if !isSub1 || !strings.Contains(reason1, "launch marker: argv has --name role-") {
			t.Fatalf("call#1 expected subagent with role marker, got isSub=%v, reason=%s", isSub1, reason1)
		}

		// Verify PIG_HARNESS_ARGV_FILE stayed readable after call #1 (packed cell
		// sibling extensions must still see it).
		if postVal := env.Getenv("PIG_HARNESS_ARGV_FILE"); postVal != path {
			t.Fatalf("expected PIG_HARNESS_ARGV_FILE to stay readable after call#1, got %q", postVal)
		}

		// Call #2: env var is now unset, must reuse cache and remain subagent
		isSub2, reason2 := ResolveAgentIdentityWithEnv(env)
		t.Logf("call#2: isSubagent=%v, reason=%s", isSub2, reason2)
		if !isSub2 || !strings.Contains(reason2, "launch marker: argv has --name role-") {
			t.Fatalf("call#2 expected subagent with cached role marker, got isSub=%v, reason=%s", isSub2, reason2)
		}
	})

	// ⑩ consecutive calls when env was never set legally fall back to os.Args without false positives
	t.Run("ArgvCache_ConsecutiveCalls_UnsetEnv_MainAgent", func(t *testing.T) {
		env := makeEnvWithArgvFile("", []string{"/root/bin/pi"})

		// Call #1: env unset, falls back to os.Args -> main agent
		isSub1, reason1 := ResolveAgentIdentityWithEnv(env)
		t.Logf("call#1 (unset): isSubagent=%v, reason=%s", isSub1, reason1)
		if isSub1 || !strings.Contains(reason1, "S1-S4 hold") {
			t.Fatalf("call#1 expected main agent (isSub=false), got isSub=%v, reason=%s", isSub1, reason1)
		}

		// Call #2: env still unset, cache not poisoned, still main agent
		isSub2, reason2 := ResolveAgentIdentityWithEnv(env)
		t.Logf("call#2 (unset): isSubagent=%v, reason=%s", isSub2, reason2)
		if isSub2 || !strings.Contains(reason2, "S1-S4 hold") {
			t.Fatalf("call#2 expected main agent (isSub=false), got isSub=%v, reason=%s", isSub2, reason2)
		}
	})

	// ⑪ a failed read must NOT be cached as "always subagent": after the failing call, a
	// good argv file is still honoured, and the failure is re-evaluated every call.
	t.Run("ArgvCache_FailureNotCached_ReEvaluated", func(t *testing.T) {
		env := makeEnvWithArgvFile("", []string{"/root/bin/pi"})

		// Call #1: env points at a missing file -> fail-closed subagent, failure not cached.
		env.Getenv = func(k string) string {
			if k == "PIG_HARNESS_ARGV_FILE" {
				return filepath.Join(tmpDir, "missing-on-purpose.json")
			}
			return ""
		}
		isSub1, reason1 := ResolveAgentIdentityWithEnv(env)
		t.Logf("call#1 (bad path): isSubagent=%v, reason=%s", isSub1, reason1)
		if !isSub1 || !strings.Contains(reason1, "argv bridge failed") {
			t.Fatalf("call#1 expected fail-closed subagent, got isSub=%v, reason=%s", isSub1, reason1)
		}

		// Call #2: env now points at a valid argv file carrying --name role- -> still subagent,
		// but via the launch marker (proves the previous failure was not frozen into the cache).
		goodPath := writeArgvFile("after-failure.json", `["pi", "--name", "role-after-failure", "-p", "x"]`)
		env.Getenv = func(k string) string {
			if k == "PIG_HARNESS_ARGV_FILE" {
				return goodPath
			}
			return ""
		}
		isSub2, reason2 := ResolveAgentIdentityWithEnv(env)
		t.Logf("call#2 (good path): isSubagent=%v, reason=%s", isSub2, reason2)
		if !isSub2 || !strings.Contains(reason2, "launch marker: argv has --name role-") {
			t.Fatalf("call#2 expected subagent via launch marker, got isSub=%v, reason=%s", isSub2, reason2)
		}

		// Call #3: env unset again -> cache must hold the successful result from call #2, so the
		// negative markers still apply when the variable is gone.
		env.Getenv = func(k string) string { return "" }
		isSub3, reason3 := ResolveAgentIdentityWithEnv(env)
		t.Logf("call#3 (unset after success): isSubagent=%v, reason=%s", isSub3, reason3)
		if !isSub3 || !strings.Contains(reason3, "launch marker: argv has --name role-") {
			t.Fatalf("call#3 expected cached subagent, got isSub=%v, reason=%s", isSub3, reason3)
		}
	})
}

// 3. Tool Filtering Tests
func TestFilterActiveTools(t *testing.T) {
	input := []string{
		"read",
		"bash",
		"edit",
		"grep",
		"write",
		"find",
		"ls",
		"custom_tool",
		"jev_check",
		"ask_user_question",
	}

	t.Run("MainAgent_KeepsNativeTools", func(t *testing.T) {
		filtered, changed := FilterActiveTools(input, false)
		if changed {
			t.Errorf("expected changed=false for main agent, got %v", filtered)
		}
		if !reflect.DeepEqual(filtered, input) {
			t.Errorf("unexpected filtered tools.\nExpected: %v\nGot:      %v", input, filtered)
		}
	})

	t.Run("Subagent_Excludes2MainOnlyTools_PreservesOrder", func(t *testing.T) {
		filtered, changed := FilterActiveTools(input, true)
		if !changed {
			t.Errorf("expected changed=true")
		}
		expected := []string{"read", "bash", "edit", "grep", "write", "find", "ls", "custom_tool"}
		if !reflect.DeepEqual(filtered, expected) {
			t.Errorf("unexpected filtered tools for subagent.\nExpected: %v\nGot:      %v", expected, filtered)
		}
	})

	t.Run("NoChange_SetActiveToolsNotCalled", func(t *testing.T) {
		cleanList := []string{"read", "edit", "write", "custom_tool"}
		filteredMain, changedMain := FilterActiveTools(cleanList, false)
		if changedMain || !reflect.DeepEqual(filteredMain, cleanList) {
			t.Errorf("expected unchanged for main agent on clean list")
		}

		filteredSub, changedSub := FilterActiveTools(cleanList, true)
		if changedSub || !reflect.DeepEqual(filteredSub, cleanList) {
			t.Errorf("expected unchanged for subagent on clean list")
		}
	})

	t.Run("EmptyList", func(t *testing.T) {
		filtered, changed := FilterActiveTools([]string{}, false)
		if changed || len(filtered) != 0 {
			t.Errorf("expected empty unchanged result")
		}
	})
}

// 4. EnforceToolExclusions Setter Invocation Tests
func TestEnforceToolExclusions_SetterCalls(t *testing.T) {
	t.Run("InvokesSetterWhenChanged", func(t *testing.T) {
		mgr := &mockToolManager{
			activeTools: []string{"read", "bash", "edit", "jev_check"},
		}
		isSub, err := EnforceToolExclusions(mgr, true)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !isSub {
			t.Errorf("expected isSub=true")
		}
		if len(mgr.setCalls) != 1 {
			t.Fatalf("expected exactly 1 call to SetActiveTools, got %d", len(mgr.setCalls))
		}
		expected := []string{"read", "bash", "edit"}
		if !reflect.DeepEqual(mgr.setCalls[0], expected) {
			t.Errorf("expected set active tools %v, got %v", expected, mgr.setCalls[0])
		}
	})

	t.Run("NoChange_DoesNotInvokeSetter", func(t *testing.T) {
		mgr := &mockToolManager{
			activeTools: []string{"read", "edit", "write"},
		}
		_, err := EnforceToolExclusions(mgr, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(mgr.setCalls) != 0 {
			t.Errorf("expected 0 calls to SetActiveTools when no change, got %d", len(mgr.setCalls))
		}
	})

	t.Run("PropagatesGetError_DoesNotPretendSuccess_LogsDiagnostic", func(t *testing.T) {
		origDebug := os.Getenv("PI_IDENTITY_DEBUG")
		os.Setenv("PI_IDENTITY_DEBUG", "1")
		defer os.Setenv("PI_IDENTITY_DEBUG", origDebug)

		oldStderr := os.Stderr
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("failed to create pipe: %v", err)
		}
		os.Stderr = w

		expectedErr := errors.New("host disconnected")
		mgr := &mockToolManager{
			getErr: expectedErr,
		}
		_, callErr := EnforceToolExclusions(mgr, false)

		_ = w.Close()
		os.Stderr = oldStderr

		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		_ = r.Close()

		if callErr == nil || !errors.Is(callErr, expectedErr) {
			t.Errorf("expected error %v, got %v (must not silently succeed)", expectedErr, callErr)
		}
		if len(mgr.setCalls) != 0 {
			t.Errorf("expected 0 calls to SetActiveTools on error, got %d", len(mgr.setCalls))
		}
		stderrOut := buf.String()
		if !strings.Contains(stderrOut, "[subagent-identity] warning: GetActiveTools failed:") {
			t.Errorf("expected stderr diagnostic, got: %q", stderrOut)
		}
	})
}

// 4b. EnforceToolExclusions keeps codemode and native tools.
func TestEnforceToolExclusions_KeepsCodemode(t *testing.T) {
	mgr := &mockToolManager{
		activeTools: []string{"read", "codemode", "bash"},
	}
	if _, err := EnforceToolExclusions(mgr, false); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(mgr.setCalls) != 0 {
		t.Errorf("expected no SetActiveTools call for main agent, got %v", mgr.setCalls)
	}

	mgrSub := &mockToolManager{
		activeTools: []string{"read", "codemode", "bash", "jev_check"},
	}
	if _, err := EnforceToolExclusions(mgrSub, true); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"read", "codemode", "bash"}
	if len(mgrSub.setCalls) != 1 || !reflect.DeepEqual(mgrSub.setCalls[0], want) {
		t.Errorf("expected SetActiveTools(%v), got %v", want, mgrSub.setCalls)
	}
}

// 5. System Prompt Sanitization Tests
func TestCleanPromptOptions(t *testing.T) {
	t.Run("StripsWithLeadingDoubleNewline", func(t *testing.T) {
		leaked := "DISPATCH SHARED RULES\nDO NOT TOUCH TS"
		forcePrompt := fmt.Sprintf("Base prompt header\n\n<addendum>\n%s\n</addendum>\nBase prompt footer", leaked)
		options := map[string]any{
			"appendSystemPrompt": leaked,
			"forceSystemPrompt":  forcePrompt,
		}

		modified := CleanPromptOptions(options)
		if !modified {
			t.Errorf("expected modified=true")
		}
		if options["appendSystemPrompt"] != "" {
			t.Errorf("expected appendSystemPrompt cleared, got %q", options["appendSystemPrompt"])
		}
		expectedForce := "Base prompt header\nBase prompt footer"
		if options["forceSystemPrompt"] != expectedForce {
			t.Errorf("unexpected forceSystemPrompt.\nExpected: %q\nGot:      %q", expectedForce, options["forceSystemPrompt"])
		}
	})

	t.Run("StripsWithoutLeadingDoubleNewline", func(t *testing.T) {
		leaked := "DISPATCH SHARED RULES"
		forcePrompt := fmt.Sprintf("<addendum>\n%s\n</addendum>\nBase prompt footer", leaked)
		options := map[string]any{
			"appendSystemPrompt": leaked,
			"forceSystemPrompt":  forcePrompt,
		}

		CleanPromptOptions(options)
		if options["appendSystemPrompt"] != "" {
			t.Errorf("expected appendSystemPrompt cleared")
		}
		expectedForce := "\nBase prompt footer"
		if options["forceSystemPrompt"] != expectedForce {
			t.Errorf("unexpected forceSystemPrompt.\nExpected: %q\nGot:      %q", expectedForce, options["forceSystemPrompt"])
		}
	})

	t.Run("MultipleAddendumBlocks_ReplaceAllSemantics", func(t *testing.T) {
		leaked := "SECRET RULES"
		block := fmt.Sprintf("<addendum>\n%s\n</addendum>", leaked)
		// Both blocks preceded by \n\n
		forcePrompt := fmt.Sprintf("Intro\n\n%s\nMiddle\n\n%s\nEnd", block, block)
		options := map[string]any{
			"appendSystemPrompt": leaked,
			"forceSystemPrompt":  forcePrompt,
		}

		CleanPromptOptions(options)
		expectedForce := "Intro\nMiddle\nEnd"
		if options["forceSystemPrompt"] != expectedForce {
			t.Errorf("unexpected forceSystemPrompt.\nExpected: %q\nGot:      %q", expectedForce, options["forceSystemPrompt"])
		}
	})

	t.Run("EmptyOrMissingAppendSystemPrompt", func(t *testing.T) {
		forcePrompt := "Untouched force prompt"
		options := map[string]any{
			"appendSystemPrompt": "",
			"forceSystemPrompt":  forcePrompt,
		}

		modified := CleanPromptOptions(options)
		if modified {
			t.Errorf("expected modified=false when appendSystemPrompt is empty")
		}
		if options["forceSystemPrompt"] != forcePrompt {
			t.Errorf("forceSystemPrompt should remain untouched")
		}
	})

	t.Run("NilOptionsMap_SafeNoPanic", func(t *testing.T) {
		modified := CleanPromptOptions(nil)
		if modified {
			t.Errorf("expected false on nil map")
		}
	})

	// 应修 3：addendum 也会以自定义 section 形式存在。RenderSystemPrompt 先用
	// appendSystemPrompt 构建 base sections，再用 sections 叠加（ApplyCustomSystemPromptSections
	// 对非空同名 section 是覆盖/追加），所以只清 appendSystemPrompt 会把 addendum 重新叠回来。
	t.Run("DeletesAddendumSection_KeepsOtherSections", func(t *testing.T) {
		sections := sdk.SystemPromptSections{
			{Name: "plan_mode", Value: "keep me"},
			{Name: "addendum", Value: "LEAKED DISPATCH RULES"},
		}
		options := map[string]any{
			"appendSystemPrompt": "",
			"sections":           &sections,
		}
		modified := CleanPromptOptions(options)
		if !modified {
			t.Errorf("expected modified=true when only the addendum section is removed")
		}
		got := *options["sections"].(*sdk.SystemPromptSections)
		want := sdk.SystemPromptSections{{Name: "plan_mode", Value: "keep me"}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("unexpected sections.\nExpected: %#v\nGot:      %#v", want, got)
		}
	})

	t.Run("UnknownSectionsShape_LeftUntouched", func(t *testing.T) {
		sections := map[string]any{"addendum": "x"}
		options := map[string]any{"appendSystemPrompt": "", "sections": sections}
		if CleanPromptOptions(options) {
			t.Errorf("expected modified=false: no known section collection to edit")
		}
		if !reflect.DeepEqual(options["sections"], sections) {
			t.Errorf("unknown sections shape must not be mutated, got %#v", options["sections"])
		}
	})
}

// 6. Helpers & Ancillary Tests
func TestIsAgentRuntimeCmdline(t *testing.T) {
	cases := []struct {
		cmdline  string
		expected bool
	}{
		{"/usr/local/bin/pi -p hello", true},
		{"pi", true},
		{"pig", true},
		{"/root/.local/bin/pig --mode json", true},
		{"node /root/workspace/packages/pi-coding-agent/index.js", true},
		{"node /bundle/cli.js", true},
		{"claude", true},
		{"/usr/local/bin/claude-code", true},
		{"/root/.local/share/claude/versions/2.1.319", true},
		{"/bin/bash", false},
		{"/usr/bin/zsh -i", false},
		{"python3 test.py", false},
		{"", false},
	}

	for _, tc := range cases {
		t.Run(tc.cmdline, func(t *testing.T) {
			actual := IsAgentRuntimeCmdline(tc.cmdline)
			if actual != tc.expected {
				t.Errorf("IsAgentRuntimeCmdline(%q) = %v, expected %v", tc.cmdline, actual, tc.expected)
			}
		})
	}
}

// 7. Excluded Tools Accessor Tests
func TestExcludedToolsAccessors(t *testing.T) {
	tools := ExcludedTools()
	if len(tools) != 0 {
		t.Errorf("ExcludedTools expected empty, got: %v", tools)
	}
	// Verify copy semantics: mutating the returned map does not affect internal state
	tools["grep"] = true
	if ExcludedTools()["grep"] {
		t.Errorf("ExcludedTools returned map is not a copy")
	}

	subTools := SubagentExcludedTools()
	for _, expected := range []string{"jev_check", "ask_user_question"} {
		if !subTools[expected] {
			t.Errorf("SubagentExcludedTools missing %q: %v", expected, subTools)
		}
	}
	subTools["jev_check"] = false
	if !SubagentExcludedTools()["jev_check"] {
		t.Errorf("SubagentExcludedTools returned map is not a copy")
	}
}

// 8. Extension Wiring Tests (Extension() registers session_start and before_agent_start)
func TestExtensionWiring(t *testing.T) {
	ext := Extension()
	if ext == nil {
		t.Fatalf("Extension() returned nil")
	}

	val := reflect.ValueOf(ext).Elem()
	handlersVal := val.FieldByName("handlers")
	if !handlersVal.IsValid() {
		t.Fatalf("handlers field not found on sdk.Extension")
	}

	var registeredEvents []string
	handlerMap := make(map[string]int)
	for i := 0; i < handlersVal.Len(); i++ {
		entry := handlersVal.Index(i)
		evName := entry.FieldByName("Event").String()
		hID := int(entry.FieldByName("HandlerID").Int())
		registeredEvents = append(registeredEvents, evName)
		handlerMap[evName] = hID
	}

	// All four intended events must be registered, and user_bash must NOT be.
	expectedEvents := map[string]bool{
		sdk.EventSessionStart:     false,
		sdk.EventBeforeAgentStart: false,
		sdk.EventToolCall:         false,
		sdk.EventToolResult:       false,
	}
	for _, ev := range registeredEvents {
		if _, ok := expectedEvents[ev]; ok {
			expectedEvents[ev] = true
		}
	}
	for ev, found := range expectedEvents {
		if !found {
			t.Errorf("expected event %q to be registered, registered events: %v", ev, registeredEvents)
		}
	}
	for _, ev := range registeredEvents {
		if ev == sdk.EventUserBash {
			t.Errorf("user_bash must NOT be registered (manual ! commands are never intercepted)")
		}
	}

	// Assert before_agent_start mutates data["systemPromptOptions"] in-place for subagent sessions
	beforeAgentStartHandlerID, ok := handlerMap[sdk.EventBeforeAgentStart]
	if !ok {
		t.Fatalf("before_agent_start event not in handlerMap")
	}

	eventFuncsField := val.FieldByName("eventFuncs")
	eventFuncsPtr := (*map[int]sdk.EventFunc)(unsafe.Pointer(eventFuncsField.UnsafeAddr()))
	handler, ok := (*eventFuncsPtr)[beforeAgentStartHandlerID]
	if !ok || handler == nil {
		t.Fatalf("before_agent_start handler not found in eventFuncs")
	}

	// In test environment, S1-S4 fail closed as subagent
	leakedAppend := "LEAKED_DISPATCH_PROMPT"
	data := map[string]any{
		"systemPromptOptions": map[string]any{
			"appendSystemPrompt": leakedAppend,
			"forceSystemPrompt":  fmt.Sprintf("Base prompt\n\n<addendum>\n%s\n</addendum>", leakedAppend),
		},
	}

	// Prepare sdk.Context with ext pointer set (matching internal Context{ext: e})
	var ctx sdk.Context
	ctxVal := reflect.ValueOf(&ctx).Elem()
	*(*(*sdk.Extension))(unsafe.Pointer(ctxVal.FieldByName("ext").UnsafeAddr())) = ext

	// Invoke handler directly
	_, err := handler(ctx, data)
	if err != nil {
		t.Fatalf("handler returned unexpected error: %v", err)
	}

	options, ok := data["systemPromptOptions"].(map[string]any)
	if !ok {
		t.Fatalf("systemPromptOptions missing or not map[string]any")
	}
	if options["appendSystemPrompt"] != "" {
		t.Errorf("expected appendSystemPrompt to be cleared in-place, got %q", options["appendSystemPrompt"])
	}
	if options["forceSystemPrompt"] != "Base prompt" {
		t.Errorf("expected forceSystemPrompt addendum stripped in-place, got %q", options["forceSystemPrompt"])
	}
}

// 7. EnforceToolExclusions Error Reporting Test (SF-1: warn once on failure, no spam)
// handlerByEvent looks up the registered EventFunc for an event name via the
// SDK's exported handler tables (the same path ExtensionWiring inspects).
func handlerByEvent(t *testing.T, ext *sdk.Extension, event string) sdk.EventFunc {
	t.Helper()
	val := reflect.ValueOf(ext).Elem()
	handlers := val.FieldByName("handlers")
	funcs := (*map[int]sdk.EventFunc)(unsafe.Pointer(val.FieldByName("eventFuncs").UnsafeAddr()))
	for i := 0; i < handlers.Len(); i++ {
		entry := handlers.Index(i)
		if entry.FieldByName("Event").String() == event {
			id := int(entry.FieldByName("HandlerID").Int())
			return (*funcs)[id]
		}
	}
	t.Fatalf("event %q not registered", event)
	return nil
}

// ctxForExtension builds a Context bound to ext, exactly as the SDK binds one
// when dispatching an event to its handler.
func ctxForExtension(ext *sdk.Extension) sdk.Context {
	var ctx sdk.Context
	ctxVal := reflect.ValueOf(&ctx).Elem()
	*(*(*sdk.Extension))(unsafe.Pointer(ctxVal.FieldByName("ext").UnsafeAddr())) = ext
	return ctx
}

// setExtSessionID seeds the SDK's replicated session identity so GetSessionID
// is a pure local read (zero host RPC) returning id.
func setExtSessionID(t *testing.T, ext *sdk.Extension, id string) {
	t.Helper()
	identity := reflect.ValueOf(ext).Elem().FieldByName("identity")
	if !identity.IsValid() {
		t.Fatalf("identity field not found")
	}
	session := identity.FieldByName("session")
	known := reflect.NewAt(session.FieldByName("known").Type(), unsafe.Pointer(session.FieldByName("known").UnsafeAddr())).Elem()
	known.SetBool(true)
	idField := reflect.NewAt(session.FieldByName("id").Type(), unsafe.Pointer(session.FieldByName("id").UnsafeAddr())).Elem()
	idField.SetString(id)
}

// writeIdentityUnderMu rewrites the extension's replicated session id while
// holding Extension.mu — the very lock ctx.GetSessionID() takes for its read.
// This creates a genuine lock-protected write against the reader's lock-held
// read, so `go test -race` observes the concurrent access instead of two
// independent guard-only mutations.
func writeIdentityUnderMu(t *testing.T, ext *sdk.Extension, id string) {
	t.Helper()
	mu := reflect.ValueOf(ext).Elem().FieldByName("mu")
	if !mu.IsValid() {
		t.Fatalf("Extension.mu field not found")
	}
	lock := reflect.NewAt(mu.Type(), unsafe.Pointer(mu.UnsafeAddr())).Elem()
	rwmu, ok := lock.Addr().Interface().(*sync.RWMutex)
	if !ok {
		t.Fatalf("Extension.mu is not a *sync.RWMutex")
	}
	rwmu.Lock()
	defer rwmu.Unlock()
	setExtSessionID(t, ext, id)
}

// hostCallCount reads the SDK connection's monotonic call-id counter: every
// extension→host RPC increments it, so it is a precise host-RPC count. With no
// connection bound it returns 0. The counter lives at conn.callID.v (atomic.Int64).
func hostCallCount(t *testing.T, ext *sdk.Extension) int64 {
	t.Helper()
	connVal := reflect.ValueOf(ext).Elem().FieldByName("conn")
	if !connVal.IsValid() || connVal.IsNil() {
		return 0 // no host connection bound: zero RPCs possible
	}
	callID := connVal.Elem().FieldByName("callID")
	if !callID.IsValid() {
		t.Fatalf("conn.callID field not found")
	}
	vField := callID.FieldByName("v")
	if !vField.IsValid() || vField.Kind() != reflect.Int64 {
		t.Fatalf("conn.callID.v not readable")
	}
	return reflect.NewAt(vField.Type(), unsafe.Pointer(vField.UnsafeAddr())).Elem().Int()
}

// setTestHostConn injects a minimal SDK host connection whose done/stopped
// channels are closed. Any extension→host RPC increments the conn's callID then
// returns immediately (no hang), so hostCallCount becomes a real RPC counter.
func setTestHostConn(t *testing.T, ext *sdk.Extension) {
	t.Helper()
	extVal := reflect.ValueOf(ext).Elem()
	connField := extVal.FieldByName("conn")
	connType := connField.Type() // *conn
	connPtr := reflect.New(connType.Elem())
	conn := connPtr.Elem()
	set := func(name string, val any) {
		f := conn.FieldByName(name)
		if !f.IsValid() {
			t.Fatalf("conn field %q not found", name)
		}
		reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem().Set(reflect.ValueOf(val))
	}
	done := make(chan struct{})
	close(done)
	stopped := make(chan struct{})
	close(stopped)
	set("done", done)
	set("stopped", stopped)
	nc, _ := net.Pipe()
	t.Cleanup(func() { _ = nc.Close() })
	set("nc", nc)
	for _, name := range []string{"pending", "pendingParents", "pendingSlots"} {
		sf, ok := connType.Elem().FieldByName(name)
		if !ok {
			t.Fatalf("conn field %q not found", name)
		}
		set(name, reflect.MakeMap(sf.Type).Interface())
	}
	reflect.NewAt(connField.Type(), unsafe.Pointer(connField.UnsafeAddr())).Elem().Set(connPtr)
}

// Item 4: on the cold path (guard saw no refresh, context holds no local
// session snapshot) the tool_call handler must decide with the conservative
// default snapshot and issue ZERO host RPCs (no getSessionID call). A real
// counting conn is injected so an RPC would be observable via callID.
func TestToolCallColdPathZeroRPC(t *testing.T) {
	t.Setenv("DISPATCH_ROLE", "worker")
	t.Setenv("PIG_BASH_READ_GUARD", "enforce")
	guard := newGuardState() // no refresh -> hasAnySession == false
	ext := newExtension(guard)
	setTestHostConn(t, ext)
	ctx := ctxForExtension(ext) // no local session snapshot seeded
	handler := handlerByEvent(t, ext, sdk.EventToolCall)
	before := hostCallCount(t, ext)
	for _, cmd := range []string{"cat a.go", "rg foo a.go", "go test ./..."} {
		_, err := handler(ctx, map[string]any{
			"toolName": "bash", "input": map[string]any{"command": cmd},
		})
		if err != nil {
			t.Fatalf("handler(%q) error: %v", cmd, err)
		}
	}
	if got := hostCallCount(t, ext) - before; got != 0 {
		t.Fatalf("cold-path tool_call issued %d host RPCs, want 0", got)
	}
	if guard.hasAnySession() {
		t.Fatalf("cold path must not create a session record")
	}
}

// Real-handler-path integration: two sessions A/B refresh and degrade
// independently, then interleave real tool_call handler decisions. It proves
// (a) the tool_call hot path issues ZERO host RPCs and (b) A/B decisions and
// reasons are fully isolated (A degraded -> neutral hint; B healthy -> codemode
// hint), including a cold-path session with no guard refresh.
func TestExtensionHandlers_TwoSessionInterleavedZeroRPC(t *testing.T) {
	t.Setenv("DISPATCH_ROLE", "worker")
	t.Setenv("PIG_BASH_READ_GUARD", "enforce")
	guard := newGuardState()
	// Ext A and ext B carry their own replicated session identity but SHARE the
	// guard state, so interleaving their real tool_call handlers exercises true
	// per-session isolation on a single guard instance.
	extA := newExtension(guard)
	extB := newExtension(guard)
	setTestHostConn(t, extA)
	setTestHostConn(t, extB)
	setExtSessionID(t, extA, "session-A")
	setExtSessionID(t, extB, "session-B")
	ctxA := ctxForExtension(extA)
	ctxB := ctxForExtension(extB)
	handlerA := handlerByEvent(t, extA, sdk.EventToolCall)
	handlerB := handlerByEvent(t, extB, sdk.EventToolCall)

	// Session A: read+grep+codemode active, then degraded by a real tool_result.
	guard.refresh(toolFlags{read: true, grep: true, codemode: true}, "session-A")
	resultA := handlerByEvent(t, extA, sdk.EventToolResult)
	if _, err := resultA(ctxA, map[string]any{
		"toolName": "codemode", "isError": true,
		"content": []any{map[string]any{"text": "Script failed\nWall time: 1s\nOutput:\nno data\nScript error:\nScript sandbox failed: oom"}},
	}); err != nil {
		t.Fatalf("A tool_result error: %v", err)
	}
	// Session B: read+grep+codemode active, healthy.
	guard.refresh(toolFlags{read: true, grep: true, codemode: true}, "session-B")

	callSearch := func(handler sdk.EventFunc, ctx sdk.Context) string {
		t.Helper()
		out, err := handler(ctx, map[string]any{
			"toolName": "bash",
			"input":    map[string]any{"command": "rg foo a.go"},
		})
		if err != nil {
			t.Fatalf("tool_call handler error: %v", err)
		}
		m, ok := out.(map[string]any)
		if !ok || m["block"] != true {
			t.Fatalf("expected search block, got %#v", out)
		}
		reason, _ := m["reason"].(string)
		return reason
	}
	beforeA, beforeB := hostCallCount(t, extA), hostCallCount(t, extB)
	// Interleaved decisions: A (degraded), B (healthy), A, B.
	rA1 := callSearch(handlerA, ctxA)
	rB1 := callSearch(handlerB, ctxB)
	rA2 := callSearch(handlerA, ctxA)
	rB2 := callSearch(handlerB, ctxB)
	if got := hostCallCount(t, extA) - beforeA; got != 0 {
		t.Fatalf("A tool_call hot path issued %d host RPCs, want 0", got)
	}
	if got := hostCallCount(t, extB) - beforeB; got != 0 {
		t.Fatalf("B tool_call hot path issued %d host RPCs, want 0", got)
	}
	// A is degraded: single-search hint drops the codemode suggestion. B is
	// healthy: the hint mentions codemode. Both name grep and stay stable.
	for _, r := range []string{rA1, rA2} {
		if !strings.Contains(r, "grep") || strings.Contains(r, "codemode") {
			t.Fatalf("A (degraded) reason wrong: %q", r)
		}
	}
	if rA1 != rA2 {
		t.Fatalf("A decisions not stable: %q vs %q", rA1, rA2)
	}
	for _, r := range []string{rB1, rB2} {
		if !strings.Contains(r, "grep") || !strings.Contains(r, "codemode") {
			t.Fatalf("B (healthy) reason wrong: %q", r)
		}
	}
	if rB1 != rB2 {
		t.Fatalf("B decisions not stable: %q vs %q", rB1, rB2)
	}
	_, degA := guard.readForSession("session-A")
	_, degB := guard.readForSession("session-B")
	if !degA || degB {
		t.Fatalf("A/B degradation isolation broken: A=%v B=%v", degA, degB)
	}
}

// Real-handler-path integration with a concrete session id: drive
// tool_call (block) -> tool_result (degrade) -> tool_call (reason reflects
// degraded) -> tool_result (recover) through the actual registered handlers,
// verifying the per-session state really transitions.
func TestExtensionHandlers_SessionDegradeRecover(t *testing.T) {
	t.Setenv("DISPATCH_ROLE", "worker")
	t.Setenv("PIG_BASH_READ_GUARD", "enforce")
	guard := newGuardState()
	ext := newExtension(guard)
	setExtSessionID(t, ext, "session-A")
	ctx := ctxForExtension(ext)
	handlerToolCall := handlerByEvent(t, ext, sdk.EventToolCall)
	handlerToolResult := handlerByEvent(t, ext, sdk.EventToolResult)

	callSearch := func() string {
		t.Helper()
		data := map[string]any{
			"toolName": "bash",
			"input":    map[string]any{"command": "grep foo a.go"},
		}
		out, err := handlerToolCall(ctx, data)
		if err != nil {
			t.Fatalf("tool_call handler error: %v", err)
		}
		m, ok := out.(map[string]any)
		if !ok || m["block"] != true {
			t.Fatalf("expected search to block, got %#v", out)
		}
		reason, _ := m["reason"].(string)
		return reason
	}
	resultCodemode := func(isError bool, text string) {
		t.Helper()
		data := map[string]any{
			"toolName": "codemode",
			"isError":  isError,
			"content":  []any{map[string]any{"text": text}},
		}
		if _, err := handlerToolResult(ctx, data); err != nil {
			t.Fatalf("tool_result handler error: %v", err)
		}
	}

	// Seed a search-active + codemode-active snapshot directly into the guard
	// state (the normal refresh path needs a host RPC for GetActiveTools, which
	// a test context cannot serve). This isolates the degradation transition.
	guard.refresh(toolFlags{read: true, grep: true, codemode: true}, "session-A")

	// Baseline: single search with codemode active -> reason mentions both
	// grep and codemode, and blocks.
	r1 := callSearch()
	if !strings.Contains(r1, "grep") || !strings.Contains(r1, "codemode") {
		t.Fatalf("baseline reason wrong: %q", r1)
	}

	// A codemode sandbox failure degrades this session: the reason must still
	// block, name grep, and no longer suggest codemode.
	resultCodemode(true, "Script failed: Script sandbox failed: oom")
	r2 := callSearch()
	if !strings.Contains(r2, "grep") || strings.Contains(r2, "codemode") {
		t.Fatalf("degraded reason wrong: %q", r2)
	}
	_, degraded := guard.readForSession("session-A")
	if !degraded {
		t.Fatalf("session-A should be degraded after sandbox failure")
	}

	// Recovery on Script completed: reason matches baseline and degraded flips.
	resultCodemode(false, "Script completed")
	r3 := callSearch()
	if r3 != r1 {
		t.Fatalf("reason after recovery %q should match baseline %q", r3, r1)
	}
	_, degraded = guard.readForSession("session-A")
	if degraded {
		t.Fatalf("session-A should be recovered after Script completed")
	}
}

// Real-handler-path integration: register events via Extension(), then drive
// tool_call (block) -> tool_result (degrade) -> tool_call (reason reflects
// degraded) -> tool_result (recover) through the actual handlers.
func TestExtensionHandlers_BlockDegradeRecover(t *testing.T) {
	t.Setenv("DISPATCH_ROLE", "worker")
	t.Setenv("PIG_BASH_READ_GUARD", "enforce")
	ext := Extension()
	ctx := ctxForExtension(ext)
	handlerToolCall := handlerByEvent(t, ext, sdk.EventToolCall)
	handlerToolResult := handlerByEvent(t, ext, sdk.EventToolResult)

	callBash := func(reason *string) bool {
		data := map[string]any{
			"toolName": "bash",
			"input":    map[string]any{"command": "cat SECRET_MARKER_XYZ.go"},
		}
		out, err := handlerToolCall(ctx, data)
		if err != nil {
			t.Fatalf("tool_call handler error: %v", err)
		}
		if out == nil {
			return false
		}
		m, ok := out.(map[string]any)
		if !ok {
			t.Fatalf("unexpected tool_call result: %#v", out)
		}
		blocked, _ := m["block"].(bool)
		*reason, _ = m["reason"].(string)
		return blocked
	}
	resultCodemode := func(isError bool, text string) {
		data := map[string]any{
			"toolName": "codemode",
			"isError":  isError,
			"content":  []any{map[string]any{"text": text}},
		}
		if _, err := handlerToolResult(ctx, data); err != nil {
			t.Fatalf("tool_result handler error: %v", err)
		}
	}

	// No session id (ctx has no replicated session snapshot) -> conservative
	// defaults, still blocks cat but never writes a shared degraded slot.
	var reason string
	if !callBash(&reason) {
		t.Fatalf("expected block on first cat")
	}
	if strings.Contains(reason, "SECRET_MARKER_XYZ") {
		t.Fatalf("reason leaked the raw command: %q", reason)
	}

	// Degrade then recover with empty session id must be a no-op (no panic,
	// no shared slot); the next call still blocks identically.
	resultCodemode(true, "Script failed: Script sandbox failed: oom")
	if !callBash(&reason) {
		t.Fatalf("expected block after ignored degradation")
	}
	resultCodemode(false, "Script completed")
	if !callBash(&reason) {
		t.Fatalf("expected block after ignored recovery")
	}
}

func TestEnforceToolExclusions_WarningOnceOnFailure(t *testing.T) {
	ResetEnforceWarnOnce()

	// Capture stderr
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create pipe: %v", err)
	}
	os.Stderr = w

	mockErr := errors.New("simulated tool failure")
	reportEnforceError("session_start", mockErr)
	reportEnforceError("before_agent_start", mockErr)
	reportEnforceError("before_agent_start", mockErr)

	_ = w.Close()
	os.Stderr = origStderr

	out, _ := io.ReadAll(r)
	_ = r.Close()

	outputStr := string(out)
	// Must contain warning for the first call
	if !strings.Contains(outputStr, "[subagent-identity] warning: failed to enforce tool exclusions on session_start: simulated tool failure") {
		t.Errorf("expected warning on first error, got: %q", outputStr)
	}
	// Must not contain subsequent warnings (deduplicated)
	count := strings.Count(outputStr, "warning: failed to enforce tool exclusions")
	if count != 1 {
		t.Errorf("expected exactly 1 warning line, got %d, output:\n%s", count, outputStr)
	}
}

// R3 item 1: same-instance concurrency — while one goroutine keeps refreshing
// the session snapshot and degrading it via onCodemodeResult (the paths a real
// session_start/tool_result drive), another goroutine calls the REAL tool_call
// handler through the official ctx.GetSessionID() path. Under -race there must
// be zero DATA RACE: the guard state is fully lock-protected and the handler no
// longer reaches into SDK private fields via reflection.
func TestExtensionHandlers_ConcurrentGetSessionIDNoRace(t *testing.T) {
	t.Setenv("DISPATCH_ROLE", "worker")
	t.Setenv("PIG_BASH_READ_GUARD", "enforce")
	guard := newGuardState()
	ext := newExtension(guard)
	setExtSessionID(t, ext, "session-race")
	ctx := ctxForExtension(ext)
	toolCall := handlerByEvent(t, ext, sdk.EventToolCall)

	// Seed a snapshot so hasAnySession() is true and the handler takes the
	// official GetSessionID path (not the cold default).
	guard.refresh(toolFlags{read: true, grep: true, codemode: true}, "session-race")

	const iterations = 500
	var wg sync.WaitGroup
	stop := make(chan struct{})
	readerDone := make(chan struct{})
	firstWrite := make(chan struct{})
	var firstWriteOnce sync.Once
	writerRuns := atomic.Int64{}

	// Writer: interleaves guard refresh/degrade AND a real SDK-side write: it
	// updates the extension's replicated identity under Extension.mu, the same
	// lock ctx.GetSessionID() holds while reading it, so the race detector sees
	// a true read/write collision on the replicated session state. It runs
	// until the reader has finished ALL its iterations (see close(stop) below).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			guard.refresh(toolFlags{read: true, grep: i%2 == 0, codemode: true}, "session-race")
			if i%2 == 0 {
				guard.onCodemodeResult("session-race", true,
					"Script failed\nWall time: 1s\nOutput:\nScript error:\nScript sandbox failed: oom")
			} else {
				guard.onCodemodeResult("session-race", false, "Script completed")
			}
			writeIdentityUnderMu(t, ext, "session-race")
			writerRuns.Add(1)
			// Signal the reader only after the first real write completed, so
			// the reader can never win the scheduling race and observe zero
			// writes when it checks writerRuns at the end.
			firstWriteOnce.Do(func() { close(firstWrite) })
		}
	}()

	// Wait for the writer's first completed write before starting the reader,
	// guaranteeing at least one read/write overlap every run.
	<-firstWrite

	// Reader: real tool_call handler via ctx.GetSessionID() (official API).
	go func() {
		defer close(readerDone)
		for i := 0; i < iterations; i++ {
			_, err := toolCall(ctx, map[string]any{
				"toolName": "bash",
				"input":    map[string]any{"command": "rg foo a.go"},
			})
			if err != nil {
				t.Errorf("tool_call handler error: %v", err)
				return
			}
		}
	}()

	// Stop the writer ONLY after the reader completed every iteration, so the
	// two sides overlap for the whole reader run (no premature close(stop)).
	<-readerDone
	close(stop)
	wg.Wait()
	if got := writerRuns.Load(); got <= 0 {
		t.Fatalf("writer performed %d iterations, want > 0", got)
	}
}
