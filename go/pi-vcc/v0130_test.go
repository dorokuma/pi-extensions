package pivcc

import (
	"strings"
	"testing"
)

func TestNestedCalls_NormalizeBriefRankAndExtractors(t *testing.T) {
	messages := []map[string]any{
		{
			"role": "assistant",
			"content": []any{
				map[string]any{
					"type": "toolCall",
					"id":   "cm-1",
					"name": "codemode",
					"arguments": map[string]any{
						"code": "// @options: {\"timeout\":5}\n// @goal: inspect and commit\nimport x from 'y';\nawait tools.read({path:\"a.go\"});\n",
					},
				},
			},
		},
		{
			"role":       "toolResult",
			"toolCallId": "cm-1",
			"toolName":   "codemode",
			"content":    []any{map[string]any{"type": "text", "text": "[main abc1234] fix: nested"}},
			"nestedCalls": map[string]any{
				"complete": true,
				"calls": []any{
					map[string]any{"name": "read", "arguments": map[string]any{"path": "a.go"}, "status": "ok"},
					map[string]any{"name": "read", "arguments": map[string]any{"path": "a.go"}, "status": "ok"},
					map[string]any{"name": "edit", "arguments": map[string]any{"path": "b.go", "oldText": "x", "newText": "y"}, "status": "ok"},
					map[string]any{"name": "bash", "arguments": map[string]any{"command": `git commit -m "fix: nested"`}, "status": "ok"},
				},
			},
		},
	}

	blocks := Normalize(messages, []int{10, 11})
	if len(blocks) != 2 || len(blocks[0].Nested) != 4 {
		t.Fatalf("Normalize nested failed: %#v", blocks)
	}

	// Brief shows collapsed repeated calls + goal + parent (#N).
	brief := StringifyBrief(BuildBriefSections(blocks))
	if !strings.Contains(brief, `* codemode: read "a.go" x2, edit "b.go", bash "git commit -m "fix: nested"" | goal: inspect and commit (#10)`) {
		t.Fatalf("brief missing nested summary:\n%s", brief)
	}

	// Files, Commits, and Rank all see nested calls.
	sec := BuildSections(BuildSectionsInput{Blocks: blocks, TrackCommands: []string{"git"}})
	if !strings.Contains(strings.Join(sec.FilesAndChanges, "\n"), "Modified: b.go") ||
		!strings.Contains(strings.Join(sec.FilesAndChanges, "\n"), "Read: a.go") {
		t.Fatalf("FilesAndChanges missing nested files: %#v", sec.FilesAndChanges)
	}
	if len(sec.Commits) != 1 || sec.Commits[0] != "abc1234: fix: nested" {
		t.Fatalf("Commits missing nested commit: %#v", sec.Commits)
	}
	if len(sec.TrackedCommands) != 1 || !strings.Contains(sec.TrackedCommands[0], "git: git commit") {
		t.Fatalf("TrackedCommands missing nested bash: %#v", sec.TrackedCommands)
	}

	// Rank scores codemode script using its highest-value nested call (edit-tool=34).
	ranked := scoreBlock(blocks[0], 0, 2, map[string]bool{"b.go": true}, nil)
	if ranked.Score < 34+18 {
		t.Fatalf("ranked score too low (%d, reasons=%v), want >= 52", ranked.Score, ranked.Reasons)
	}

	// Script without nested calls or goal falls back to first non-noise line of code.
	fallback := toolOneLiner(NormalizedBlock{
		Kind: KindToolCall,
		Name: "codemode",
		Args: map[string]any{"code": "// comment\nimport { x } from 'y';\nconst res = await tools.status();"},
	})
	if fallback != `* codemode "const res = await tools.status();"` {
		t.Fatalf("scriptPreview fallback = %q", fallback)
	}
}

func TestNestedCalls_RecallRenderAndToolArgClip(t *testing.T) {
	longCode := strings.Repeat("x", ToolArgChars+25)
	msg := map[string]any{
		"role":     "toolResult",
		"toolName": "codemode",
		"content":  []any{map[string]any{"type": "text", "text": "ok"}},
		"nestedCalls": map[string]any{
			"complete": false,
			"calls": []any{
				map[string]any{"name": "bash", "arguments": map[string]any{"command": "echo hi"}, "status": "error", "error": "boom"},
			},
		},
	}
	rendered := RenderMessage(msg, 3, false)
	if !strings.Contains(rendered.Summary, "calls: bash(command=echo hi) [error: boom] [record incomplete]") {
		t.Fatalf("nestedCallsLine missing: %q", rendered.Summary)
	}

	// summarizeToolArgsFull clips command/query/code at 300 chars unless full=true.
	clipped := summarizeToolArgs(map[string]any{"code": longCode})
	if !strings.HasSuffix(clipped, "\u2026") || jsLen(clipped) != len("code=")+ToolArgChars+1 {
		t.Fatalf("clipped code arg = %q (len=%d)", clipped, jsLen(clipped))
	}
	unclipped := summarizeToolArgsFull(map[string]any{"code": longCode}, true)
	if unclipped != "code="+longCode {
		t.Fatalf("full code arg clipped unexpectedly")
	}

	// GetFileIndicators and DrillDown work on toolResult nestedCalls.
	writeResult := map[string]any{
		"role":     "toolResult",
		"toolName": "codemode",
		"content":  []any{map[string]any{"type": "text", "text": "done"}},
		"nestedCalls": map[string]any{
			"complete": true,
			"calls": []any{
				map[string]any{"name": "write", "arguments": map[string]any{"path": "out.txt", "content": "hello\nworld"}, "status": "ok"},
			},
		},
	}
	inds := GetFileIndicators(writeResult)
	if len(inds) != 1 || inds[0].Path != "out.txt" || inds[0].LineCount != 2 || !inds[0].Drillable {
		t.Fatalf("GetFileIndicators on nestedCalls = %#v", inds)
	}
	calls := findContentBearingCalls(writeResult)
	if len(calls) != 1 || calls[0].Path != "out.txt" || calls[0].Content != "hello\nworld" {
		t.Fatalf("findContentBearingCalls on nestedCalls = %#v", calls)
	}
}

func TestCommits_HeredocSkipAndStrictHashes(t *testing.T) {
	// git commit inside python/cat heredoc is ignored; bash <<EOF heredoc still counts.
	blocks := []NormalizedBlock{
		{
			Kind: KindToolCall,
			Name: "bash",
			Args: map[string]any{"command": "cat > notes.md <<EOF\ngit commit -m \"fake commit\"\nEOF\npython3 - <<PY\nprint('git commit -m \"also fake\"')\nPY"},
		},
		{
			Kind: KindToolResult,
			Name: "bash",
			Text: "wrote notes.md, unrelated hash deadbeef123",
		},
		{
			Kind: KindToolCall,
			Name: "bash",
			Args: map[string]any{"command": "bash <<EOF\ngit commit -m \"real shell heredoc\"\nEOF"},
		},
		{
			Kind: KindToolResult,
			Name: "bash",
			Text: "Could not apply 81dbfe2b in unrelated log",
		},
	}
	commits := ExtractCommits(blocks)
	if len(commits) != 1 || commits[0].Message != "real shell heredoc" {
		t.Fatalf("commits = %#v, want only real shell heredoc commit", commits)
	}
	// Unrelated hex in error text must NOT be attached as commit hash (#71).
	if commits[0].HasHash {
		t.Fatalf("unrelated hash attached to commit: %#v", commits[0])
	}

	// Commit with a subject-matched cut-short line DOES attach hash.
	matched := ExtractCommits([]NormalizedBlock{
		{Kind: KindToolCall, Name: "bash", Args: map[string]any{"command": `git commit -q -m "very long commit subject for test"`}},
		{Kind: KindToolResult, Name: "bash", Text: "abcdef1 very long commit subject…"},
	})
	if len(matched) != 1 || !matched[0].HasHash || matched[0].Hash != "abcdef1" {
		t.Fatalf("subject-matched hash failed: %#v", matched)
	}
}

func TestSearchEntries_CJKBigramRecall(t *testing.T) {
	terms := queryTerms("自审的规则数")
	for _, want := range []string{"自审的规则数", "自审", "审的", "的规", "规则", "则数"} {
		if !containsStr(terms, want) {
			t.Fatalf("queryTerms missing %q: %#v", want, terms)
		}
	}

	// Mixed Latin + CJK keeps Latin intact and pairs CJK.
	mixed := queryTerms("修复OAuth问题")
	for _, want := range []string{"修复OAuth问题", "修复", "OAuth", "问题"} {
		if !containsStr(mixed, want) {
			t.Fatalf("mixed queryTerms missing %q: %#v", want, mixed)
		}
	}

	// Searching "自审的规则数" finds an entry containing "自审规则共 5 条".
	msgs := []map[string]any{
		{"role": "user", "content": "自审规则共 5 条"},
		{"role": "assistant", "content": "unrelated reply"},
	}
	rendered := []RenderedEntry{
		RenderMessage(msgs[0], 0, false),
		RenderMessage(msgs[1], 1, false),
	}
	hits := SearchEntries(rendered, msgs, "自审的规则数")
	if len(hits) != 1 || hits[0].Index != 0 {
		t.Fatalf("CJK bigram search hits = %#v, want entry 0", hits)
	}
}
