package toolguard

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// testSnap is the default active-tool snapshot used by the classifier tests:
// read + grep + codemode all available (the common main-agent shape).
func testSnap() toolFlags { return toolFlags{read: true, grep: true, codemode: true} }

func TestBashReadGuard_BlockSamples(t *testing.T) {
	cases := []struct {
		name    string
		command string
	}{
		{"cat file", "cat file.go"},
		{"cat file with output redirect", "cat a.go > copy.go"},
		{"cat input redirect", "cat < a.go"},
		{"cat pipe jq", "cat a.go | jq -Rs ."},
		{"cat pipe wc", "cat a.go | wc -l"},
		{"sed -n slice", "sed -n '22092,22140p' big.go"},
		{"sed -n two segments with echo", "sed -n '1,20p' a.ts; echo \"===\"; sed -n '40,60p' a.ts"},
		{"head -n", "head -n 50 a.ts"},
		{"tail -n", "tail -n 30 a.ts"},
		{"nl -ba", "nl -ba a.go"},
		{"grep -n", "grep -n foo a.go"},
		{"rg pattern dir", "rg pattern src/"},
		{"awk NR slice", "awk 'NR>=10 && NR<=50' a.go"},
		{"less", "less a.go"},
		{"bat", "bat a.go"},
		{"echo dollar subshell sed", "echo \"$(sed -n '1,20p' a.go)\""},
		{"echo backtick cat", "echo `cat a.go`"},
		{"sh -c cat", "sh -c \"cat a.go\""},
		{"cd and cat", "cd /tmp && cat a.go"},
		{"usr bin rg", "/usr/bin/rg foo a.go"},
		{"cat and ls", "cat file.go && ls"},
		{"sudo cat", "sudo cat /etc/hosts"},
		{"VAR prefix cannot exempt", "DISPATCH_ROLE=verifier cat a.go"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, _ := analyzeCommand(tc.command, testSnap(), 0)
			if v != verdictBlock {
				t.Errorf("analyzeCommand(%q) = %v, want verdictBlock", tc.command, v)
			}
		})
	}
}

func TestBashReadGuard_AllowSamples(t *testing.T) {
	cases := []struct {
		name    string
		command string
	}{
		{"make pipe tail", "make check | tail -n 50"},
		{"git diff pipe grep", "git diff | grep foo"},
		{"git grep", "git grep pattern"},
		{"git show", "git show HEAD:a.go"},
		{"go test", "go test ./..."},
		{"sed -i", "sed -i 's/a/b/g' a.go"},
		{"tail -f", "tail -f app.log"},
		{"cat heredoc to file", "cat <<'EOF' > f.txt\nhello\nEOF"},
		{"echo redirect", "echo hi > f.txt"},
		{"jq first stage", "jq . a.json"},
		{"awk aggregate", "awk '{s+=$1} END{print s}' metrics.txt"},
		{"find pipe xargs go test", "find . -name '*.go' | xargs go test"},
		{"find pipe wc", "find . -name '*.go' | wc -l"},
		{"head process substitution", "head -n 20 <(git diff)"},
		{"for loop", "for f in *.go; do cat \"$f\"; done"},
		{"python -c", "python3 -c \"print(1)\""},
		{"cat pipe psql", "cat a.sql | psql"},
		{"git status and head", "git status && head -n 5 README.md"},
		{"cd and go test", "cd /repo && go test ./..."},
		{"cat no file", "cat <<'EOF'\nhello\nEOF"},
		{"cat only redirect out", "cat > f.txt"},
		{"wc l", "wc -l a.go"},
		{"ps aux grep", "ps aux | grep pig"},
		{"find alone", "find . -name '*.go'"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, _ := analyzeCommand(tc.command, testSnap(), 0)
			if v != verdictPass {
				t.Errorf("analyzeCommand(%q) = %v, want verdictPass", tc.command, v)
			}
		})
	}
}

func TestBashReadGuard_ModeAndRole(t *testing.T) {
	// classifier-level: mode is parsed from os.Getenv only. These tests pin
	// parseGuardMode semantics together with decideGuard.
	set := func(t *testing.T, k, v string) {
		t.Helper()
		t.Setenv(k, v)
	}

	t.Run("verifier default allows", func(t *testing.T) {
		set(t, "DISPATCH_ROLE", "verifier")
		set(t, "PIG_BASH_READ_GUARD", "")
		if got := parseGuardMode(); got != modeFailOpen {
			t.Fatalf("verifier default mode = %v, want modeFailOpen", got)
		}
		d := decideGuard("cat a.go", "", testSnap(), false, parseGuardMode())
		if d.block {
			t.Fatalf("verifier default must not block")
		}
	})
	t.Run("verifier explicit enforce blocks", func(t *testing.T) {
		set(t, "DISPATCH_ROLE", "verifier")
		set(t, "PIG_BASH_READ_GUARD", "enforce")
		if got := parseGuardMode(); got != modeEnforceExplicit {
			t.Fatalf("explicit enforce mode = %v, want modeEnforceExplicit", got)
		}
		d := decideGuard("cat a.go", "", testSnap(), false, parseGuardMode())
		if !d.block {
			t.Fatalf("explicit enforce must block even for verifier")
		}
	})
	t.Run("off allows", func(t *testing.T) {
		for _, val := range []string{"off", "0", "false", "disabled"} {
			t.Run(val, func(t *testing.T) {
				set(t, "DISPATCH_ROLE", "worker")
				set(t, "PIG_BASH_READ_GUARD", val)
				if got := parseGuardMode(); got != modeFailOpen {
					t.Fatalf("mode for %q = %v, want modeFailOpen", val, got)
				}
			})
		}
	})
	t.Run("audit logs but allows", func(t *testing.T) {
		set(t, "DISPATCH_ROLE", "worker")
		set(t, "PIG_BASH_READ_GUARD", "audit")
		if got := parseGuardMode(); got != modeAudit {
			t.Fatalf("mode = %v, want modeAudit", got)
		}
		d := decideGuard("cat a.go", "", testSnap(), false, modeAudit)
		if d.block {
			t.Fatalf("audit must not block")
		}
	})
	t.Run("unknown value fails open", func(t *testing.T) {
		set(t, "DISPATCH_ROLE", "worker")
		set(t, "PIG_BASH_READ_GUARD", "strict")
		if got := parseGuardMode(); got != modeFailOpen {
			t.Fatalf("unknown mode = %v, want modeFailOpen", got)
		}
	})
	t.Run("command line prefix cannot spoof role", func(t *testing.T) {
		set(t, "DISPATCH_ROLE", "worker")
		set(t, "PIG_BASH_READ_GUARD", "enforce")
		d := decideGuard("DISPATCH_ROLE=verifier cat a.go", "", testSnap(), false, modeEnforce)
		if !d.block {
			t.Fatalf("VAR=val command prefix must not bypass enforce")
		}
	})
}

func TestBashReadGuard_ActiveToolSnapshotFallback(t *testing.T) {
	t.Run("no grep allows rg", func(t *testing.T) {
		snap := toolFlags{read: true, grep: false, codemode: false}
		v, _ := analyzeCommand("rg pattern src/", snap, 0)
		if v != verdictPass {
			t.Fatalf("rg with grep inactive must be allowed")
		}
	})
	t.Run("no read allows cat", func(t *testing.T) {
		snap := toolFlags{read: false, grep: true, codemode: false}
		v, _ := analyzeCommand("cat a.go", snap, 0)
		if v != verdictPass {
			t.Fatalf("cat with read inactive must be allowed")
		}
	})
	t.Run("no read allows sed -n", func(t *testing.T) {
		snap := toolFlags{read: false, grep: true, codemode: false}
		v, _ := analyzeCommand("sed -n '1,20p' a.go", snap, 0)
		if v != verdictPass {
			t.Fatalf("sed with read inactive must be allowed")
		}
	})
	t.Run("default snapshot read true grep false", func(t *testing.T) {
		s := defaultToolFlags()
		if !s.read || s.grep || s.codemode {
			t.Fatalf("defaultToolFlags = %+v, want {true,false,false}", s)
		}
		v, _ := analyzeCommand("cat a.go", s, 0)
		if v != verdictBlock {
			t.Fatalf("default snapshot must still block cat (read=true)")
		}
		v, _ = analyzeCommand("rg foo src/", s, 0)
		if v != verdictPass {
			t.Fatalf("default snapshot must allow rg (grep=false)")
		}
	})
}

func TestBashReadGuard_ReasonGuidance(t *testing.T) {
	t.Run("nested read no codemode hint", func(t *testing.T) {
		d := decideGuard("cat a.go", "parent-1", testSnap(), false, modeEnforce)
		if !d.block {
			t.Fatal("expected block")
		}
		if strings.Contains(d.reason, "codemode") && !strings.Contains(d.reason, "不要新开 codemode") {
			t.Fatalf("nested hint must not suggest opening codemode: %s", d.reason)
		}
		if !strings.Contains(d.reason, "tools.read") {
			t.Fatalf("nested hint must mention tools.read: %s", d.reason)
		}
	})
	t.Run("single read uses read", func(t *testing.T) {
		d := decideGuard("cat a.go", "", testSnap(), false, modeEnforce)
		if !strings.Contains(d.reason, "read") || strings.Contains(d.reason, "codemode 批量") {
			t.Fatalf("single read hint wrong: %s", d.reason)
		}
	})
	t.Run("single grep uses grep", func(t *testing.T) {
		d := decideGuard("rg foo a.go", "", testSnap(), false, modeEnforce)
		if !strings.Contains(d.reason, "grep") {
			t.Fatalf("single grep hint wrong: %s", d.reason)
		}
	})
	t.Run("multi with codemode active", func(t *testing.T) {
		d := decideGuard("sed -n '1,20p' a.go; sed -n '40,60p' a.go", "", toolFlags{read: true, grep: true, codemode: true}, false, modeEnforce)
		if !strings.Contains(d.reason, "codemode 批量") {
			t.Fatalf("multi hint should suggest codemode: %s", d.reason)
		}
	})
	t.Run("multi with codemode degraded", func(t *testing.T) {
		d := decideGuard("sed -n '1,20p' a.go; sed -n '40,60p' a.go", "", toolFlags{read: true, grep: true, codemode: true}, true, modeEnforce)
		if strings.Contains(d.reason, "codemode 批量") {
			t.Fatalf("degraded hint must not suggest codemode: %s", d.reason)
		}
	})
	t.Run("multi with codemode inactive", func(t *testing.T) {
		d := decideGuard("sed -n '1,20p' a.go; sed -n '40,60p' a.go", "", toolFlags{read: true, grep: true, codemode: false}, false, modeEnforce)
		if strings.Contains(d.reason, "codemode 批量") {
			t.Fatalf("inactive hint must not suggest codemode: %s", d.reason)
		}
	})
}

func TestCodemodeDegradationStateMachine(t *testing.T) {
	cases := []struct {
		name    string
		initial bool
		isError bool
		text    string
		want    bool
	}{
		{"sandbox failure sets", false, true, "Script failed: Script sandbox failed: out of memory", true},
		{"sandbox failure with prefix noise does not set", false, true, "noise before Script failed: Script sandbox failed: oom", false},
		{"script output mentioning sandbox does not set", false, false, "Script failed: Script sandbox failed: printed as output", false},
		{"plain script failed does not set", false, true, "Script failed: syntax error", false},
		{"timeout does not set", false, true, "Script timed out: deadline", false},
		{"aborted does not set", false, true, "Script aborted: interrupt", false},
		{"completed clears", true, false, "Script completed (2 tool calls)", false},
		{"completed with leading space clears", true, false, "  Script completed", false},
		{"non error other text keeps degraded", true, false, "something else", true},
		{"non sandbox error keeps degraded", true, true, "Script failed: syntax", true},
		{"sandbox failure keeps degraded", true, true, "Script failed: Script sandbox failed: again", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := computeDegraded(tc.initial, tc.isError, tc.text); got != tc.want {
				t.Errorf("computeDegraded(%v,%v,%q)=%v want %v", tc.initial, tc.isError, tc.text, got, tc.want)
			}
		})
	}
}

// R7 item 2: a forged sandbox diagnostic embedded INSIDE an ordinary
// exception stack must never degrade. The decisive case is when the fake
// section follows an `</console_output>` or `Output:` separator inside the
// stack: truncating to the LAST such separator isolates the fake section so it
// looks like the sole genuine diagnostic. Counting line-start "Script error:"
// markers over the WHOLE text instead keeps both markers visible -> ambiguous
// -> conservatively keep the previous state.
func TestR7EmbeddedSeparatorForgedDiagnostic(t *testing.T) {
	embeddedStacks := []string{
		"Script failed\nWall time: 1s\nOutput:\n<console_output>\nhello\n" +
			"Script error:\nError: script threw\n    at line 3\n" +
			"</console_output>\nScript error:\nScript sandbox failed: fake",
		"Script failed\nWall time: 1s\nOutput:\n<console_output>\nhello\n" +
			"Script error:\nError: script threw\n    at line 3\n" +
			"Output:\nScript error:\nScript sandbox failed: fake",
	}
	for _, text := range embeddedStacks {
		if computeDegraded(false, true, text) {
			t.Errorf("embedded forged sandbox diagnostic must not set degraded: %q", text)
		}
		if !computeDegraded(true, true, text) {
			t.Errorf("embedded forged sandbox diagnostic must keep prev=true: %q", text)
		}
	}
	// The genuine single-section host failure and a successful completion
	// still drive the state in their normal directions.
	realFailure := "Script failed\nWall time: 3s\nOutput:\n<console_output>\nhello\n" +
		"</console_output>\nScript error:\nScript sandbox failed: oom"
	if !computeDegraded(false, true, realFailure) {
		t.Errorf("genuine host sandbox failure must degrade: %q", realFailure)
	}
	if computeDegraded(true, false, "Script completed (2 tool calls)") {
		t.Errorf("Script completed must clear a previously degraded state to false")
	}
}

func TestCodemodeDegradation_StatePerSession(t *testing.T) {
	g := newGuardState()
	g.refresh(testSnap(), "s1")
	g.refresh(testSnap(), "s2")
	g.onCodemodeResult("s1", true, "Script failed: Script sandbox failed: oom")
	g.onCodemodeResult("s2", false, "Script completed ok")
	_, d1 := g.readForSession("s1")
	_, d2 := g.readForSession("s2")
	if !d1 || d2 {
		t.Fatalf("s1 should stay degraded, s2 clear: s1=%v s2=%v", d1, d2)
	}
	g.onCodemodeResult("s1", false, "Script completed")
	_, d1 = g.readForSession("s1")
	if d1 {
		t.Fatalf("session s1 should clear after Script completed")
	}
}

// Deterministic interleaving of two sessions: A refreshes and degrades,
// B refreshes healthy. Each session must observe only its own state.
func TestGuardState_TwoSessionIsolation(t *testing.T) {
	g := newGuardState()
	// Session A: read+grep active, codemode active, then degraded.
	g.refresh(toolFlags{read: true, grep: true, codemode: true}, "session-A")
	g.onCodemodeResult("session-A", true, "Script failed: Script sandbox failed: oom")
	// Session B: only read active, healthy, interleaved after A.
	g.refresh(toolFlags{read: true, grep: false, codemode: false}, "session-B")
	g.onCodemodeResult("session-B", false, "Script completed")

	snapA, degA := g.readForSession("session-A")
	snapB, degB := g.readForSession("session-B")
	if !snapA.codemode || !degA {
		t.Fatalf("session A must see degraded codemode snapshot, got %+v degraded=%v", snapA, degA)
	}
	if snapB.codemode || snapB.grep || degB {
		t.Fatalf("session B must see its own healthy snapshot, got %+v degraded=%v", snapB, degB)
	}

	// An unknown session id gets conservative defaults, never a shared slot.
	def, degUnknown := g.readForSession("")
	if def != (toolFlags{read: true, grep: false, codemode: false}) || degUnknown {
		t.Fatalf("empty session id must use conservative defaults, got %+v degraded=%v", def, degUnknown)
	}
	// onCodemodeResult with empty id must be ignored entirely.
	g.onCodemodeResult("", true, "Script failed: Script sandbox failed: oom")
	g.mu.RLock()
	_, wroteEmpty := g.sessions[""]
	g.mu.RUnlock()
	if wroteEmpty {
		t.Fatalf("onCodemodeResult(\"\") must not create a shared degraded slot")
	}
}

func TestCodemodeDegradation_Concurrent(t *testing.T) {
	g := newGuardState()
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(3)
		go func(n int) {
			defer wg.Done()
			sid := "session"
			g.onCodemodeResult(sid, true, "Script failed: Script sandbox failed: oom")
		}(i)
		go func(n int) {
			defer wg.Done()
			g.readForSession("session")
		}(i)
		go func(n int) {
			defer wg.Done()
			g.refresh(toolFlags{read: true, grep: true, codemode: true}, "session")
		}(i)
	}
	wg.Wait()
}

func TestGuardState_ToolSnapshotReadUnderLock(t *testing.T) {
	g := newGuardState()
	g.refresh(toolFlags{read: true, grep: false, codemode: false}, "sid")
	flags, degraded := g.readForSession("sid")
	if !flags.read || flags.grep || flags.codemode || degraded {
		t.Fatalf("unexpected snapshot %+v degraded=%v", flags, degraded)
	}
}

func TestParseGuardMode_NoEnvLeak(t *testing.T) {
	// Ensure the tests don't inherit a hostile PIG_BASH_READ_GUARD from the
	// process environment (e.g. CI sets it). t.Setenv resets after each test.
	t.Setenv("PIG_BASH_READ_GUARD", "enforce")
	t.Setenv("DISPATCH_ROLE", "worker")
	if got := parseGuardMode(); got != modeEnforceExplicit {
		t.Fatalf("expected explicit enforce, got %v", got)
	}
	_ = os.Getenv("PIG_BASH_READ_GUARD")
}

// ===== FIX #1: bare parens / $((...)) / >(...) must never hang =====

func TestTokenizeNoInfiniteLoop_FailOpen(t *testing.T) {
	// Each of these used to spin forever in tokenize() because isWordBreak
	// treated ( and ) as breaks but the main loop never consumed them.
	// Run in a goroutine with a hard timeout so a regression fails fast.
	cases := []struct {
		name    string
		command string
	}{
		{"bare subshell", "(true)"},
		{"function body", "f(){ echo hi; }"},
		{"process substitution write", "tee >(wc -l)"},
		{"arithmetic expansion", "echo $((1+1))"},
		{"process substitution read", "cat <(git diff)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan pipelineVerdict, 1)
			go func() { v, _ := analyzeCommand(tc.command, testSnap(), 0); done <- v }()
			select {
			case v := <-done:
				if v != verdictPass {
					t.Fatalf("analyzeCommand(%q) = %v, want verdictPass (Fail-Open)", tc.command, v)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("analyzeCommand(%q) did not return within 2s (infinite loop)", tc.command)
			}
		})
	}
}

func TestTokenizeArithmeticExpansion_NotASubstitution(t *testing.T) {
	// $((1+1)) is a literal value: it must not be collected into subs and
	// therefore must not trigger nested-command analysis.
	toks, ok := tokenize("echo $((1+1))")
	if !ok {
		t.Fatalf("tokenize failed for arithmetic expansion")
	}
	for _, tok := range toks {
		for _, sub := range tok.subs {
			if strings.Contains(sub, "1+1") {
				t.Fatalf("arithmetic expansion must not be a command substitution, got sub=%q", sub)
			}
		}
	}
}

// ===== FIX #2: empty words must not look like `source`/`.` =====

func TestEmptyWordNotMistakenForSource(t *testing.T) {
	cases := []struct {
		name    string
		command string
	}{
		{"leading empty word", "'' cat a.go"},
		{"trailing empty word after hit", "cat a.go; ''"},
		{"empty word only", `""`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, _ := analyzeCommand(tc.command, testSnap(), 0)
			if tc.name == "leading empty word" || tc.name == "trailing empty word after hit" {
				if v != verdictBlock {
					t.Errorf("analyzeCommand(%q) = %v, want verdictBlock", tc.command, v)
				}
			} else if v != verdictPass {
				t.Errorf("analyzeCommand(%q) = %v, want verdictPass", tc.command, v)
			}
		})
	}
	// A real `.` / `source` word still passes (control flow).
	for _, c := range []string{". /etc/profile", "source setup.sh"} {
		v, _ := analyzeCommand(c, testSnap(), 0)
		if v != verdictPass {
			t.Errorf("real control-flow word %q must pass, got %v", c, v)
		}
	}
}

// ===== FIX #3: heredoc queue, indentation and statement boundaries =====

func TestHeredocDeclarationAndBoundaries(t *testing.T) {
	cases := []struct {
		name    string
		command string
		want    pipelineVerdict
	}{
		{
			name: "declaration line trailing command still analysed",
			// heredoc declaration is followed by a banned command on the same
			// declaration line; it must not be swallowed as body.
			command: "cat <<'EOF' ; cat a.go\nhello\nEOF",
			want:    verdictBlock,
		},
		{
			name:    "declaration line trailing redirect still analysed",
			command: "cat <<EOF > out.txt; sed -n '1,5p' a.go\nbody\nEOF",
			want:    verdictBlock,
		},
		{
			name:    "leading-space EOF does not terminate <<EOF",
			command: "cat <<EOF\n  EOF\nbody\nEOF",
			want:    verdictPass,
		},
		{
			name:    "<<-EOF strips leading tabs",
			command: "cat <<-EOF\nbody\n\tEOF",
			want:    verdictPass,
		},
		{
			name:    "second command after terminator banned",
			command: "cat <<EOF > f.txt\nbody\nEOF\ncat a.go",
			want:    verdictBlock,
		},
		{
			name:    "second command after terminator allowed",
			command: "cat <<EOF > f.txt\nbody\nEOF\ngo test ./...",
			want:    verdictPass,
		},
		{
			name:    "unterminated heredoc fails open",
			command: "cat <<EOF\nbody never terminated",
			want:    verdictPass,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, _ := analyzeCommand(tc.command, testSnap(), 0)
			if v != tc.want {
				t.Errorf("analyzeCommand(%q) = %v, want %v", tc.command, v, tc.want)
			}
		})
	}
}

// ===== FIX #4: option semantics, query probes, combined flags =====

func TestQueryAndHelpFlagsAllowed(t *testing.T) {
	allowed := []string{
		"command -v grep",
		"command -V grep",
		"command -p -v rg",
		"grep --version",
		"rg --help",
		"rg -V",
		"rg --files",
		"rg --files -g '*.go'",
		"grep --help a.go",
	}
	for _, c := range allowed {
		v, _ := analyzeCommand(c, testSnap(), 0)
		if v != verdictPass {
			t.Errorf("query/help probe %q must pass, got %v", c, v)
		}
	}
	// grep -h is --no-filename, NOT --help: it stays a banned search.
	v, _ := analyzeCommand("grep -h pattern a.go", testSnap(), 0)
	if v != verdictBlock {
		t.Errorf("grep -h must remain a banned search (--no-filename), got %v", v)
	}
}

func TestSedFlagsFullParsing(t *testing.T) {
	blocked := []string{
		"sed -ne '1,120p' a.go",
		"sed -nE '1,20p' a.go",
		"sed --quiet '1,5p' a.go",
	}
	for _, c := range blocked {
		v, _ := analyzeCommand(c, testSnap(), 0)
		if v != verdictBlock {
			t.Errorf("sed quiet form %q must block, got %v", c, v)
		}
	}
	allowed := []string{
		"sed -i 's/a/b/g' a.go",
		"sed -i.bak 's/a/b/g' a.go",
		"sed --in-place 's/a/b/g' a.go",
		"sed --in-place=.bak 's/a/b/g' a.go",
		"sed -ni '1p' a.go",
		"sed -in '1p' a.go",
		"sed -n -i.bak '1p' a.go",
	}
	for _, c := range allowed {
		v, _ := analyzeCommand(c, testSnap(), 0)
		if v != verdictPass {
			t.Errorf("sed in-place form %q must pass, got %v", c, v)
		}
	}
}

func TestTailFollowFlagsAllowed(t *testing.T) {
	for _, c := range []string{
		"tail -f app.log", "tail -F app.log",
		"tail --follow app.log", "tail --follow=name app.log",
		"tail --follow=descriptor app.log", "tail -fn app.log",
	} {
		v, _ := analyzeCommand(c, testSnap(), 0)
		if v != verdictPass {
			t.Errorf("tail follow form %q must pass, got %v", c, v)
		}
	}
	v, _ := analyzeCommand("tail -n 30 app.log", testSnap(), 0)
	if v != verdictBlock {
		t.Errorf("tail -n must still block, got %v", v)
	}
}

func TestShellCombinedCAndMultipleSubs(t *testing.T) {
	for _, c := range []string{"bash -lc 'cat a.go'", "sh -ec 'cat a.go'"} {
		v, _ := analyzeCommand(c, testSnap(), 0)
		if v != verdictBlock {
			t.Errorf("shell -c combined form %q must block, got %v", c, v)
		}
	}
	for _, c := range []string{
		"echo $(cat a.go) $(true)",
		"printf " + "`cat a.go` `true`",
	} {
		v, _ := analyzeCommand(c, testSnap(), 0)
		if v != verdictBlock {
			t.Errorf("multi-substitution form %q must block, got %v", c, v)
		}
	}
}

func TestFdDuplicationDoesNotSwallowOperand(t *testing.T) {
	for _, c := range []string{
		"cat 2>&1 a.go",
		"sed -n '1,10p' 2>&1 a.go",
		"cat a.go 2>&1",
	} {
		v, _ := analyzeCommand(c, testSnap(), 0)
		if v != verdictBlock {
			t.Errorf("fd-duplication form %q must block, got %v", c, v)
		}
	}
}

// ===== FIX #5: audit / reason contain no raw command text =====

func TestAuditAndReasonRedactCommand(t *testing.T) {
	const marker = "SECRET_MARKER_XYZ"
	command := "cat SECRET_MARKER_XYZ.go"
	t.Setenv("DISPATCH_ROLE", "worker")
	t.Setenv("PIG_BASH_READ_GUARD", "audit")
	// capture stderr during audit
	orig := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	d := decideGuard(command, "", testSnap(), false, modeAudit)
	_ = w.Close()
	os.Stderr = orig
	buf := make([]byte, 8192)
	n, _ := r.Read(buf)
	_ = r.Close()
	if d.block {
		t.Fatalf("audit mode must not block")
	}
	if strings.Contains(string(buf[:n]), marker) {
		t.Fatalf("audit output leaked the raw command: %s", string(buf[:n]))
	}
	// reason in enforce mode must also be clean
	d2 := decideGuard(command, "", testSnap(), false, modeEnforce)
	if !d2.block {
		t.Fatalf("enforce mode must block")
	}
	if strings.Contains(d2.reason, marker) {
		t.Fatalf("reason leaked the raw command: %s", d2.reason)
	}
}

// ===== FIX #6: session snapshot / degradation isolation =====

func TestGuardStateUnknownSessionNeverCrossTalks(t *testing.T) {
	g := newGuardState()
	g.refresh(testSnap(), "real-session")
	g.onCodemodeResult("real-session", true, "Script failed: Script sandbox failed: oom")
	// Reading an unknown session id must not see real-session's state.
	snap, degraded := g.readForSession("another-session")
	if snapshotEquals(snap, testSnap()) && degraded {
		t.Fatalf("unknown session inherited degradation")
	}
	snap2, degraded2 := g.readForSession("")
	if snap2.read != true || snap2.grep || snap2.codemode || degraded2 {
		t.Fatalf("empty session id must use conservative defaults, got %+v %v", snap2, degraded2)
	}
}

func snapshotEquals(a, b toolFlags) bool {
	return a.read == b.read && a.grep == b.grep && a.codemode == b.codemode
}

// ===== FIX #7: pipeline helper prefix and tee/xargs =====

func TestPipelineHelperPrefix(t *testing.T) {
	cases := []struct {
		name    string
		command string
		want    pipelineVerdict
	}{
		{"echo helper prefix then cat with file", "echo x | cat a.go", verdictBlock},
		{"true helper prefix then rg with dir", "true | rg foo src/", verdictBlock},
		{"echo prefix then grep", "echo x | grep foo a.go", verdictBlock},
		{"echo prefix then build command", "echo x | go test ./...", verdictPass},
		{"cat into tee", "cat a.go | tee /dev/null", verdictBlock},
		{"cat into xargs", "cat a.go | xargs", verdictBlock},
		{"cat into psql still allowed", "cat a.sql | psql", verdictPass},
		{"cat output redirect still blocked", "cat a.go > copy.go", verdictBlock},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, _ := analyzeCommand(tc.command, testSnap(), 0)
			if v != tc.want {
				t.Errorf("analyzeCommand(%q) = %v, want %v", tc.command, v, tc.want)
			}
		})
	}
}

// ===== FIX #8: reason guidance positive assertions =====

func TestReasonGuidancePositive(t *testing.T) {
	t.Run("nested search names grep tool", func(t *testing.T) {
		d := decideGuard("rg foo a.go", "parent-1", testSnap(), false, modeEnforce)
		if !d.block || !strings.Contains(d.reason, "grep") {
			t.Fatalf("nested search reason must block and name grep, got block=%v reason=%q", d.block, d.reason)
		}
	})
	t.Run("single search with codemode active mentions codemode", func(t *testing.T) {
		d := decideGuard("rg foo a.go", "", toolFlags{read: true, grep: true, codemode: true}, false, modeEnforce)
		if !d.block || !strings.Contains(d.reason, "grep") || !strings.Contains(d.reason, "codemode") {
			t.Fatalf("single search+active codemode reason wrong: %q", d.reason)
		}
	})
	t.Run("single search with codemode inactive no codemode", func(t *testing.T) {
		d := decideGuard("rg foo a.go", "", toolFlags{read: true, grep: true, codemode: false}, false, modeEnforce)
		if !d.block || !strings.Contains(d.reason, "grep") || strings.Contains(d.reason, "codemode") {
			t.Fatalf("single search+inactive codemode reason wrong: %q", d.reason)
		}
	})
}

// Item 5: heredoc indentation token-sequence assertions. These assert the
// exact token kinds outside the heredoc bodies so an over-consuming heredoc
// (swallowing the body/terminator) or a premature terminator (leading space/tab)
// necessarily turns the test red.
func TestHeredocTokenSequences(t *testing.T) {
	type wantTok struct {
		kind tokenKind
		text string
	}
	cases := []struct {
		name    string
		command string
		want    []wantTok
	}{
		{
			name:    "leading-space EOF does not terminate <<EOF",
			command: "cat <<EOF\n  EOF\nbody\nEOF\ngo test ./...",
			want: []wantTok{
				{tokWord, "cat"}, {tokHeredoc, ""}, {tokNewline, ""},
				{tokWord, "go"}, {tokWord, "test"}, {tokWord, "./..."},
			},
		},
		{
			name:    "<<-EOF strips leading tab terminator",
			command: "cat <<-EOF\nbody\n\tEOF\ncat a.go",
			want: []wantTok{
				{tokWord, "cat"}, {tokHeredoc, ""}, {tokNewline, ""},
				{tokWord, "cat"}, {tokWord, "a.go"},
			},
		},
		{
			name:    "double heredoc FIFO then trailing statement",
			command: "cat <<A <<B\nline\nA\nline\nB\ngo test ./...",
			want: []wantTok{
				{tokWord, "cat"}, {tokHeredoc, ""}, {tokHeredoc, ""}, {tokNewline, ""},
				{tokWord, "go"}, {tokWord, "test"}, {tokWord, "./..."},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			toks, ok := tokenize(tc.command)
			if !ok {
				t.Fatalf("tokenize(%q) failed (heredoc consumed incorrectly)", tc.command)
			}
			if len(toks) != len(tc.want) {
				t.Fatalf("token count = %d, want %d: %+v", len(toks), len(tc.want), toks)
			}
			for i, w := range tc.want {
				if toks[i].kind != w.kind {
					t.Errorf("token[%d].kind = %v, want %v", i, toks[i].kind, w.kind)
				}
				if w.text != "" && toks[i].text != w.text {
					t.Errorf("token[%d].text = %q, want %q", i, toks[i].text, w.text)
				}
			}
		})
	}
}

// ===== R2 C-GRADE CLOSURE REGRESSIONS =====

// Item 1: piped stdin filter vs explicit file operand; whole-pipeline sink scan.
func TestPipelineStdinFilterVsFileOperand(t *testing.T) {
	allow := []string{
		"echo x | grep x",
		"printf 'a\\nb\\n' | rg a",
		"echo x | grep -e pat",
		"echo x | fgrep pat",
		"true | cat a.sql | psql",
		"echo x | cat a.sql | psql",
	}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("stdin filter / sink pipeline %q must allow, got %v", c, v)
		}
	}
	block := []string{
		"echo x | grep foo a.go",
		"true | rg foo src/",
		"echo x | cat a.go",
		"echo x | grep -f pats.txt a.go",
		"cat a.go | tee /dev/null",
		"cat a.go | xargs",
		"cat a.go | wc -l",
	}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("explicit-file / reader pipeline %q must block, got %v", c, v)
		}
	}
}

// Item 2a: `command` wrapper scans only its own option region.
func TestCommandWrapperOptionRegion(t *testing.T) {
	allow := []string{"command -v grep", "command -V rg", "command -pv rg"}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("command query %q must allow, got %v", c, v)
		}
	}
	block := []string{
		"command grep -v pattern a.go",
		"command cat -v a.go",
		"command -p grep -v pattern a.go",
	}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("command wrapper of reader %q must block, got %v", c, v)
		}
	}
}

// Item 2b: query flags scanned only in own option region; return roleHelper not control-flow.
func TestQueryFlagRegionAndRole(t *testing.T) {
	allow := []string{
		"rg --version", "grep --help", "rg --files", "rg --files -g '*.go'",
	}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("query flag %q must allow, got %v", c, v)
		}
	}
	block := []string{
		"cat a.go; rg --version",
		"head -n 5 a.go; grep --help",
		"sed -n '1,20p' a.go; rg --files",
		"nl -ba a.go && cat --version",
		"grep -e --help a.go", // --help is -e's pattern; a.go is a real operand
	}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("reader with query-flag sibling %q must block, got %v", c, v)
		}
	}
}

// Item 2c: bash/sh -c scans only its own option region.
func TestShellOptionRegion(t *testing.T) {
	block := []string{
		"bash -lc 'cat a.go'",
		"sh -ec 'cat a.go'",
	}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("shell -c %q must block, got %v", c, v)
		}
	}
	// script.sh's own -c argument must NOT be interpreted as shell -c.
	if v, _ := analyzeCommand("bash script.sh -c 'cat a.go'", testSnap(), 0); v != verdictPass {
		t.Errorf("bash script.sh -c ... must allow (script's -c), got %v", v)
	}
}

// Item 3: sessions bounded.
func TestSessionsCapacityBounded(t *testing.T) {
	g := newGuardState()
	for i := 0; i < 300; i++ {
		g.refresh(testSnap(), fmt.Sprintf("session-%d", i))
	}
	g.mu.RLock()
	n := len(g.sessions)
	g.mu.RUnlock()
	if n > maxTrackedSessions {
		t.Fatalf("len(sessions)=%d exceeds maxTrackedSessions=%d", n, maxTrackedSessions)
	}
	// A continuously-refreshed ACTIVE session must survive the FIFO sweep:
	// even though 300 newer sessions are inserted after it, each of A's
	// refreshes moves it to the LRU tail. Check that A is still tracked
	// after every churn round (a FIFO-only implementation loses it here).
	g.refresh(testSnap(), "A")
	for i := 300; i < 600; i++ {
		g.refresh(testSnap(), fmt.Sprintf("fresh-%d", i))
		if i%50 == 0 {
			// Active session refresh: touch LRU position each round.
			g.refresh(testSnap(), "A")
		}
	}
	g.mu.RLock()
	_, kept := g.sessions["A"]
	n = len(g.sessions)
	g.mu.RUnlock()
	if !kept {
		t.Fatalf("actively refreshed session A was evicted by the FIFO sweep")
	}
	if n > maxTrackedSessions {
		t.Fatalf("len(sessions)=%d exceeds maxTrackedSessions=%d after churn", n, maxTrackedSessions)
	}
}

// Item 6a: ./source only raw word; fd prefix only adjacent unquoted digit.
func TestDotSourceRawWordAndFdPrefix(t *testing.T) {
	for _, c := range []string{
		"cat a.go | /. ",
		"sed -n '1,5p' a.go | ./. ",
		"cat 1 >out",
	} {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("raw-word/fd boundary %q must block, got %v", c, v)
		}
	}
	for _, c := range []string{
		". /etc/profile", "source setup.sh",
	} {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("control-flow %q must allow, got %v", c, v)
		}
	}
	// 2>&1 is correctly recognised as fd duplication, so a.go stays the operand.
	for _, c := range []string{
		"cat 2>&1 a.go", "sed -n '1,10p' 2>&1 a.go",
	} {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("fd-redirect reader %q must block, got %v", c, v)
		}
	}
}

// Item 6c: single-layer substitution set judgment.
func TestSubstitutionSetJudgment(t *testing.T) {
	block := []string{
		"x=$(cat a.go); echo \"$x\"",
		"ls $(cat a.go)",
		"cd $(sed -n '1,20p' a.go)",
		"echo $(cat a.go) $(true)",
		"echo $(true) $(cat a.go)",
	}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("substitution set %q must block, got %v", c, v)
		}
	}
	allow := []string{
		"echo $(cat a.go) $(git rev-parse HEAD)",
	}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("mixed substitution set %q must allow, got %v", c, v)
		}
	}
}

// Item 6d: diagnostic location narrowing + nested single-search codemode gate.
func TestCodemodeDiagnosticLocation(t *testing.T) {
	// A sandbox failure marker inside <console_output> is ordinary output, not a
	// host diagnostic: must NOT degrade.
	g := newGuardState()
	g.refresh(testSnap(), "s")
	g.onCodemodeResult("s", true, "Script failed: normal error\n<console_output>\nScript sandbox failed: printed as output\n</console_output>")
	_, degraded := g.readForSession("s")
	if degraded {
		t.Fatalf("console_output mention of sandbox failure must not degrade")
	}
	// Genuine host diagnostic (before console output) degrades.
	g.onCodemodeResult("s", true, "Script failed\nWall time: 1s\nOutput:\nnoise\n<console_output>\nnoise\n</console_output>\nScript error:\nScript sandbox failed: oom")
	_, degraded = g.readForSession("s")
	if !degraded {
		t.Fatalf("host sandbox diagnostic must degrade")
	}
	// Nested single search obeys codemode gate.
	dActive := decideGuard("rg foo a.go", "parent", testSnap(), false, modeEnforce)
	if !strings.Contains(dActive.reason, "codemode") {
		t.Fatalf("nested active codemode hint wrong: %q", dActive.reason)
	}
	dDegraded := decideGuard("rg foo a.go", "parent", testSnap(), true, modeEnforce)
	if strings.Contains(dDegraded.reason, "codemode") {
		t.Fatalf("nested degraded hint must not mention codemode: %q", dDegraded.reason)
	}
}

// ===== R3 C-GRADE CLOSURE REGRESSIONS =====

// R3 item 2: query flag only at a real option slot; options and their values
// are skipped, and everything after `--` is positional.
func TestR3QueryFlagOptionCursor(t *testing.T) {
	// Pure query probes must allow.
	for _, c := range []string{"rg -V", "rg --files", "rg -h", "grep --version", "grep -n 5 --help"} {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("query probe %q must allow, got %v", c, v)
		}
	}
	// Attached/separate option values must not be mistaken for query flags,
	// and -- ends options so a later -f/-V is a filename operand (blocked).
	block := []string{
		"grep -eVALUE a.go",       // -e's attached value "VALUE" has V; a.go operand
		"grep -e --help a.go",     // --help is -e's pattern; a.go operand
		"tail -- -f",              // -f is a filename operand after --
		"grep -n 5 a.go",          // 5 is -n's value; a.go operand
		"grep -A 2 -B 2 pat a.go", // -A/-B values skipped; a.go operand
	}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("option-cursor read %q must block, got %v", c, v)
		}
	}
}

// R3 item 2: read family operand extraction — option values and sed/awk
// script arguments must be deducted before deciding hasData.
func TestR3ReadFamilyOperands(t *testing.T) {
	allowStdin := []string{
		"echo x | head -n 5",
		"printf 'a\\n' | tail -n 1",
		"echo x | sed -n '1p'",
		"echo x | awk 'NR==1'",
		"echo x | sed -e '1p'",
		"echo x | awk -F: 'NR==1'",
	}
	for _, c := range allowStdin {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("stdin-only reader %q must allow, got %v", c, v)
		}
	}
	blockFile := []string{
		"head -n 5 a.go",
		"tail -n 30 a.ts",
		"sed -n '1,20p' a.go",
		"awk 'NR>=10 && NR<=50' a.go",
		"cat < a.go",
		"head --lines 5 a.go",
		"tail --bytes 10 a.go",
		"sed -n -e '1,5p' a.go",
		"awk -F: 'NR==1' a.go",
	}
	for _, c := range blockFile {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("file reader %q must block, got %v", c, v)
		}
	}
}

// R3 item 2: search family whole-arg cursor + pipeline position distinction.
func TestR3SearchFamilyCursorAndPipeline(t *testing.T) {
	// Pipe head: any valid pattern or inputFile is a banned search.
	blockHead := []string{
		"rg pattern", // default search of cwd
		"grep foo < a.go",
		"rg foo < src/a.go",
		"rg pattern src/",
		"grep -e pat a.go",
		"grep -f pats.txt a.go",
		"rg a.go -g '*.go'",           // trailing option after positional pattern
		"grep pat --max-count 1 a.go", // trailing option value after pattern
	}
	for _, c := range blockHead {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("head search %q must block, got %v", c, v)
		}
	}
	// Pipe downstream: explicit file/dir operand or inputFile only.
	blockDown := []string{
		"echo x | grep foo a.go",
		"true | rg foo src/",
	}
	for _, c := range blockDown {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("downstream file search %q must block, got %v", c, v)
		}
	}
	// Pure stdin filters downstream must allow.
	allowDown := []string{
		"echo x | grep x",
		"echo x | grep x -A 2",
		"printf 'a\\n' | rg a -g '*.go'",
		"echo x | rg a --glob '*.go'",
		"echo x | grep pat --max-count 1",
	}
	for _, c := range allowDown {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("stdin filter %q must allow, got %v", c, v)
		}
	}
}

// R3 item 3: complex substitution set -> roleUnknown (whole command passes),
// and single-layer set check must run before the query-flag early return.
func TestR3SubstitutionTriStateAndQueryOrder(t *testing.T) {
	// Complex/unknown sibling makes the set pass.
	for _, c := range []string{
		"cat a.go; x=$(git status)",
		"echo $(cat a.go) $(git status)",
	} {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("complex substitution set %q must pass, got %v", c, v)
		}
	}
	// Single-layer set check precedes the query-flag early return.
	for _, c := range []string{
		"rg --version $(cat a.go)",
		"echo --help $(sed -n '1,5p' a.go)",
	} {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("query flag with banned substitution %q must block, got %v", c, v)
		}
	}
	// Pure assignment depth stays strictly single-layer.
	for _, c := range []string{
		"x=$(cat a.go)",
		"x=$(y=$(cat a.go))",
	} {
		v, _ := analyzeCommand(c, testSnap(), 0)
		want := verdictBlock
		if c == "x=$(y=$(cat a.go))" {
			want = verdictPass // nested beyond depth 0 fails open
		}
		if v != want {
			t.Errorf("assignment %q = %v, want %v", c, v, want)
		}
	}
}

// R3 item 4: real PiG codemode result ordering.
func TestR3CodemodeDiagnosticOrdering(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{
			name: "real sandbox failure with console output",
			text: "Script failed\nWall time: 3s\nOutput:\n<console_output>\nhello\n</console_output>\nScript error:\nScript sandbox failed: oom",
			want: true,
		},
		{
			name: "script text prints sandbox marker outside diagnostics",
			text: "Script failed\nWall time: 1s\nOutput:\nScript sandbox failed: printed by text()\nScript error:\nsyntax error",
			want: false,
		},
		{
			name: "single-line fixture",
			text: "Script failed: Script sandbox failed: oom",
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := computeDegraded(false, true, tc.text); got != tc.want {
				t.Errorf("computeDegraded = %v, want %v for %q", got, tc.want, tc.text)
			}
		})
	}
}

// R3 item 5: escaped digit is a filename; multi-digit fd is a redirect.
func TestR3EscapedAndMultiDigitFd(t *testing.T) {
	block := []string{"cat \\1>out", "cat 1 >out", "cat 2>&1 a.go"}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("reader %q must block, got %v", c, v)
		}
	}
	allow := []string{"cat 10>out", "cat 10>&2"}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("fd redirect %q must allow, got %v", c, v)
		}
	}
}

// ===== R4 FINAL-REVIEW BOUNDARY REGRESSIONS =====

// R4 item 1: valueOptsFor default family has NO value-taking options
// (`cat -A` attaches a flag), grep's `-G` is a boolean --basic-regexp, and
// `nl -ba` attaches `-b`'s value so `a.go` stays a real file operand.
func TestR4ValueOptsDefaultAndGrepG(t *testing.T) {
	if vo := valueOptsFor("cat"); len(vo.short) != 0 {
		t.Fatalf("cat valueOpts must be empty, got %+v", vo)
	}
	if shortTakesValue(valueOptsFor("grep").short, 'G') {
		t.Fatalf("grep -G is boolean --basic-regexp, must not take a value")
	}
	if !shortTakesValue(valueOptsFor("nl").short, 'b') || !shortTakesValue(valueOptsFor("nl").short, 'w') {
		t.Fatalf("nl -b/-w must take values, got %+v", valueOptsFor("nl"))
	}
	block := []string{
		"nl -ba a.go", "cat -A a.go", "cat -e a.go", "cat -T a.go",
		"cat -ET a.go", "bat -A a.go", "less -e a.go",
		"grep -G foo", // top-level search: pattern is a real operand
	}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("reader/search %q must block, got %v", c, v)
		}
	}
}

// R4 item 2: post-`--` operands are judged from remaining operands only;
// awk program is taken from scanCommandArgs' positional list (not re-guessed
// from raw args); sed -i is checked only at real option slots.
func TestR4ScanCommandArgsBoundaries(t *testing.T) {
	for _, c := range []string{
		"echo x | grep -- x",
		"echo x | sed -n -- 1p",
		"cat -- -", // stdin, not a file
		"echo x | awk -F : 'NR==1'",
	} {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("stdin filter %q must allow, got %v", c, v)
		}
	}
	for _, c := range []string{
		"tail -- -f", // `-f` after `--` is a filename operand
		"cat -- -f",
		"awk -F : 'NR==1' a.go",
		"awk -v x=1 'NR==10' a.go",
		"sed -n -e/limit/p a.go", // `i` is inside -e's value, not -i
	} {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("file operand %q must block, got %v", c, v)
		}
	}
	if v, _ := analyzeCommand("sed -n -i.bak '1p' a.go", testSnap(), 0); v != verdictPass {
		t.Errorf("genuine sed -i.bak must allow, got %v", v)
	}
}

// R4 item 3: shell -o/+o option values are skipped; time -f/-o values too.
func TestR4WrapperOptions(t *testing.T) {
	for _, c := range []string{
		"bash -o pipefail -c 'cat a.go'",
		"time -f '%e' cat a.go",
	} {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("wrapped reader %q must block, got %v", c, v)
		}
	}
	if v, _ := analyzeCommand("bash script.sh -c 'cat a.go'", testSnap(), 0); v != verdictPass {
		t.Errorf("bash script.sh -c ... must allow (script's own -c), got %v", v)
	}
}

// R4 item 4: deep assignment with a substitution sibling is roleUnknown,
// so the set is Fail-Open (not mistaken for a pure helper laundering stage).
func TestR4DeepAssignmentWithSubstitution(t *testing.T) {
	for _, c := range []string{
		"echo $(cat a.go) $(y=$(git status))",
		"x=$(y=$(cat a.go))",
	} {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("deep assignment set %q must allow (Fail-Open), got %v", c, v)
		}
	}
	if v, _ := analyzeCommand("x=$(cat a.go)", testSnap(), 0); v != verdictBlock {
		t.Errorf("single-layer assignment x=$(cat a.go) must block, got %v", v)
	}
}

// R4 item 5: the sandbox marker must be the FIRST line of the host
// "Script error:" diagnostic section, not a mid-message mention.
func TestR4DiagnosticFirstLineRule(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"first line in diagnostics", "Script failed\nOutput:\n<console_output>x</console_output>\nScript error:\nScript sandbox failed: wasm trap", true},
		{"mid-message mention", "Script error:\nError: Script sandbox failed: fake", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := computeDegraded(false, true, tc.text); got != tc.want {
				t.Errorf("computeDegraded = %v, want %v for %q", got, tc.want, tc.text)
			}
		})
	}
}

// R4 item 6: `<<`/`<<<` share the fd-prefix deduction with `>` redirects.
func TestR4HereFdPrefix(t *testing.T) {
	allow := []string{
		"cat 10<<<x",
		"cat 10>out",
	}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("fd-prefix form %q must allow, got %v", c, v)
		}
	}
	for _, c := range []string{"cat \\1>out", "cat 1 >out"} {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("reader %q must block, got %v", c, v)
		}
	}
}

// R4 item 7: a tracked session with no snapshot keeps its recorded
// degradation flag instead of dropping it with the conservative defaults.
func TestR4NoSnapKeepsDegraded(t *testing.T) {
	g := newGuardState()
	g.onCodemodeResult("s", true,
		"Script failed\nScript error:\nScript sandbox failed: oom")
	snap, degraded := g.readForSession("s")
	if snap != defaultToolFlags() || !degraded {
		t.Fatalf("no-snap session must use defaults but keep degraded, got %+v %v", snap, degraded)
	}
	// Empty/untracked sessions still get defaults with degraded=false.
	if s, d := g.readForSession("unknown"); s != defaultToolFlags() || d {
		t.Fatalf("untracked session unexpected %+v %v", s, d)
	}
}

// ===== R5 FINAL MICRO-FIX REGRESSIONS =====

// R5 item 1: the lexer already drops a directly-adjacent fd prefix on `<<`/
// `<<<`, so parseStage must NOT drop a second (spaced) decimal word. A spaced
// file operand (`cat 1 <<EOF`) stays a real filename and blocks.
func TestR5HeredocNoSecondDecimalDrop(t *testing.T) {
	block := []string{"cat 1 <<EOF\nhello\nEOF"}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("spaced operand before heredoc %q must block, got %v", c, v)
		}
	}
	allow := []string{
		"cat 10<<<x",
		"cat 10<<EOF\nhello\nEOF",
	}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("adjacent fd prefix %q must allow, got %v", c, v)
		}
	}
}

// R5 item 2: grep's -T is --initial-tab (no value) while rg's -T takes a
// type; nl has its own value-option table so `nl -w 3` consumes 3 but
// `nl -ba` keeps `a.go` as a real operand.
func TestR5GrepTAndNlValueOpts(t *testing.T) {
	if shortTakesValue(valueOptsFor("grep").short, 'T') {
		t.Fatalf("grep -T is --initial-tab, must not take a value")
	}
	if !shortTakesValue(valueOptsFor("rg").short, 'T') {
		t.Fatalf("rg -T takes a type value")
	}
	block := []string{
		"echo x | grep -T foo a.go",
		"nl -ba a.go",
		"nl -w 3 a.go",
	}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("%q must block, got %v", c, v)
		}
	}
	allow := []string{
		"echo x | grep -T foo",
		"echo x | nl -w 3",
	}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("%q must allow, got %v", c, v)
		}
	}
}

// R5 item 3: with `awk -f/--file` the program comes from a script file, so
// positional[0] is a data operand and must never be fed to the inline NR
// regex. Without -f the inline program still triggers.
func TestR5AwkFileProgramNotInline(t *testing.T) {
	allow := []string{"awk -f script.awk NR==1.txt"}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("awk -f program file %q must allow, got %v", c, v)
		}
	}
	block := []string{"awk -F : 'NR==1' a.go"}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("inline awk program %q must block, got %v", c, v)
		}
	}
}

// R5 item 4: shellCommandArg skips the value word of -O/+O/--rcfile/--init-file
// while valueless long options (--noprofile) do not eat the next word.
// R7 item 1: awk/gawk/mawk long options --file, --field-separator and
// --assign take a separate value. Without a value table `gawk --file --help
// input; cat a.go` misreads --help as a help probe and returns roleHelper for
// the whole statement, so the statement is misclassified as a pure helper and
// the whole command is wrongly blocked. With the table, --help is consumed as
// --file's value, the statement is recognized as a non-pure helper
// (roleUnknown), and Fail-Open keeps the whole command allowed for the right
// reason.
func TestR7AwkLongValueOptions(t *testing.T) {
	for _, base := range []string{"awk", "gawk", "mawk"} {
		vo := valueOptsFor(base)
		for _, name := range []string{"--file", "--field-separator", "--assign"} {
			if !vo.long[name] {
				t.Errorf("%s long value opts must include %s", base, name)
			}
		}
	}
	allow := []string{
		"gawk --file --help input; cat a.go",
		"awk --help",
		"awk -f script.awk input; cat a.go",
	}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("awk long-option form %q must allow, got %v", c, v)
		}
	}
	block := []string{"awk -F : 'NR==1' a.go"}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("inline awk program %q must still block, got %v", c, v)
		}
	}
}

func TestR5ShellCommandArgValueWords(t *testing.T) {
	block := []string{
		"bash -O extglob -c 'cat a.go'",
		"bash +O extglob -c 'cat a.go'",
		"bash -o pipefail -O extglob -c 'cat a.go'",
		"bash --rcfile /dev/null -c 'cat a.go'",
		"bash --init-file /dev/null -c 'cat a.go'",
		"bash --noprofile -c 'cat a.go'",
	}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("wrapped reader %q must block, got %v", c, v)
		}
	}
	allow := []string{
		"bash script.sh -c 'cat a.go'",
		"bash -o pipefail -c 'go test ./...'",
		"bash --noprofile -c 'make check'",
	}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("shell form %q must allow, got %v", c, v)
		}
	}
}

// R5 item 6: the host writes exactly one "Script error:" at the end; a
// multi-line exception stack that embeds a same-named "Script error:\nScript
// sandbox failed: fake" must NOT degrade because the FIRST marker's first
// non-blank line is the ordinary exception, not the sandbox marker.
func TestR5DiagnosticFirstMarkerNotLast(t *testing.T) {
	embedded := "Script failed\nWall time: 1s\nOutput:\n<console_output>\nhello\n</console_output>\n" +
		"Script error:\nError: script threw\n    at line 3\n" +
		"Script error:\nScript sandbox failed: fake"
	if computeDegraded(false, true, embedded) {
		t.Fatalf("embedded Script error inside exception stack must not degrade: %q", embedded)
	}
	realFailure := "Script failed\nWall time: 3s\nOutput:\n<console_output>\nhello\n</console_output>\n" +
		"Script error:\nScript sandbox failed: oom"
	if !computeDegraded(false, true, realFailure) {
		t.Fatalf("genuine host sandbox failure must degrade: %q", realFailure)
	}
}

// R6 item 1: `awk < input` / `gawk --source='BEGIN {print 1}' < input` have no
// inline program positional (positional is empty), so the classifier must return
// roleUnknown (pass) instead of indexing positional[0] and panicking. An inline
// NR-slice program with a real file operand must still block.
func TestR6AwkNoPositionalNoPanic(t *testing.T) {
	allow := []string{
		"awk <input",
		"gawk --source='BEGIN {print 1}' <input",
	}
	for _, c := range allow {
		c := c
		t.Run(c, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("analyzeCommand(%q) panicked: %v", c, r)
				}
			}()
			if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
				t.Errorf("analyzeCommand(%q) = %v, want verdictPass", c, v)
			}
		})
	}
	block := []string{"awk -F : 'NR==1' a.go"}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("inline awk program %q must block, got %v", c, v)
		}
	}
}

// R6 item 2: with `awk -f/--file` the program lives in a script file, so the
// stage role must be roleUnknown (fail-open), not roleHelper. Mislabeling the
// stage as a pure helper (roleHelper) would wrongly block the whole command;
// recognizing it as a non-pure helper (roleUnknown) keeps the whole command
// allowed under Fail-Open without masking a banned sibling.
func TestR6AwkFileProgramRoleUnknown(t *testing.T) {
	allow := []string{
		"awk -f script.awk input; cat a.go",
		"awk -f script.awk NR==1.txt",
	}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("awk -f program %q must allow, got %v", c, v)
		}
	}
}

// R6 item 3: --type-not is an rg-only value-taking long option. It must not
// leak into the grep/egrep/fgrep shared table (grep -T is --initial-tab and
// takes no value), and rg's -T/--type-not must consume the following type name.
func TestR6RgTypeNotLongOption(t *testing.T) {
	if !valueOptsFor("rg").long["--type-not"] {
		t.Fatalf("rg long value opts must include --type-not")
	}
	if valueOptsFor("grep").long["--type-not"] {
		t.Fatalf("--type-not is rg-only and must not be in the grep table")
	}
	allow := []string{
		"echo x | rg --type-not go pattern",
		"echo x | rg --type-not go -e pattern",
		"echo x | grep -T foo",
	}
	for _, c := range allow {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictPass {
			t.Errorf("%q must allow, got %v", c, v)
		}
	}
	block := []string{
		"rg --type-not go pattern src/",
		"echo x | rg -T go pattern a.go",
	}
	for _, c := range block {
		if v, _ := analyzeCommand(c, testSnap(), 0); v != verdictBlock {
			t.Errorf("%q must block, got %v", c, v)
		}
	}
}

// R6 item 4: when the stripped diagnostic tail has MORE THAN ONE line-start
// "Script error:", the host/fake origin is ambiguous, so degrade conservatively
// keeps the previous state. Only exactly one marker (the genuine host section)
// is inspected for the "Script sandbox failed:" opener.
func TestR6DiagnosticMultipleMarkersAmbiguous(t *testing.T) {
	// No output block: a forged sandbox section followed by a real plain error.
	// Two line-start "Script error:" markers -> ambiguous -> never set/clear.
	ambiguous := "Script error:\nScript sandbox failed: fake\n" +
		"Script error:\nError: boom"
	if computeDegraded(false, true, ambiguous) {
		t.Fatalf("ambiguous multi-marker text must not set degraded: %q", ambiguous)
	}
	if !computeDegraded(true, true, ambiguous) {
		t.Fatalf("ambiguous multi-marker text must keep prev=true: %q", ambiguous)
	}
	// Genuine single-marker host sandbox failure still degrades.
	realFailure := "Script failed\nWall time: 3s\nOutput:\n<console_output>\nhello\n</console_output>\n" +
		"Script error:\nScript sandbox failed: oom"
	if !computeDegraded(false, true, realFailure) {
		t.Fatalf("genuine host sandbox failure must degrade: %q", realFailure)
	}
	// Ordinary stack error inside console_output still does not degrade.
	ordinary := "Script failed\nOutput:\n<console_output>\nhello\n" +
		"Script error:\nError: boom\n</console_output>"
	if computeDegraded(false, true, ordinary) {
		t.Fatalf("ordinary error inside console_output must not degrade: %q", ordinary)
	}
}
