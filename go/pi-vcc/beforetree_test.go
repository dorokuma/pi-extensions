package pivcc

import (
	"os"
	"strings"
	"testing"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

func TestHandleSessionBeforeTree_Guards(t *testing.T) {
	cfg := t.TempDir() + "/cfg.json"
	t.Setenv("PI_VCC_CONFIG_PATH", cfg)
	ScaffoldSettingsAt(cfg)

	if got := handleSessionBeforeTree(sdk.Context{}, map[string]any{}); got != nil {
		t.Fatalf("missing preparation = %#v, want nil", got)
	}
	if got := handleSessionBeforeTree(sdk.Context{}, map[string]any{
		"preparation": map[string]any{"userWantsSummary": false, "entriesToSummarize": []any{map[string]any{"type": "message"}}},
	}); got != nil {
		t.Fatalf("userWantsSummary=false = %#v, want nil", got)
	}
	if got := handleSessionBeforeTree(sdk.Context{}, map[string]any{
		"preparation": map[string]any{
			"userWantsSummary":   true,
			"customInstructions": "focus on tests",
			"entriesToSummarize": []any{map[string]any{"type": "message"}},
		},
	}); got != nil {
		t.Fatalf("customInstructions set = %#v, want nil", got)
	}
	if got := handleSessionBeforeTree(sdk.Context{}, map[string]any{
		"preparation": map[string]any{
			"userWantsSummary":    true,
			"replaceInstructions": true,
			"entriesToSummarize":  []any{map[string]any{"type": "message"}},
		},
	}); got != nil {
		t.Fatalf("replaceInstructions=true = %#v, want nil", got)
	}
	if got := handleSessionBeforeTree(sdk.Context{}, map[string]any{
		"preparation": map[string]any{"userWantsSummary": true, "entriesToSummarize": []any{}},
	}); got != nil {
		t.Fatalf("empty entriesToSummarize = %#v, want nil", got)
	}

	if err := os.WriteFile(cfg, []byte(`{"summarizeBranches":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := handleSessionBeforeTree(sdk.Context{}, map[string]any{
		"preparation": map[string]any{
			"userWantsSummary":   true,
			"entriesToSummarize": []any{map[string]any{"id": "e1", "type": "message", "message": map[string]any{"role": "user", "content": "hello world"}}},
		},
	}); got != nil {
		t.Fatalf("summarizeBranches=false = %#v, want nil", got)
	}
}

func TestHandleSessionBeforeTree_SummarizesAndMergesPiVccCompaction(t *testing.T) {
	cfg := t.TempDir() + "/cfg.json"
	t.Setenv("PI_VCC_CONFIG_PATH", cfg)
	ScaffoldSettingsAt(cfg)

	entries := []any{
		map[string]any{
			"id":               "c1",
			"type":             "compaction",
			"summary":          "[Files And Changes]\n- Modified: old.go",
			"firstKeptEntryId": "u2",
			"details":          map[string]any{"compactor": "pi-vcc"},
		},
		map[string]any{
			"id":      "u1",
			"type":    "message",
			"message": map[string]any{"role": "user", "content": "before compaction should not re-run"},
		},
		map[string]any{
			"id":      "u2",
			"type":    "message",
			"message": map[string]any{"role": "user", "content": "implement branch summaries for /tree"},
		},
		map[string]any{
			"id":      "a2",
			"type":    "message",
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "done"}}},
		},
	}

	raw := handleSessionBeforeTree(sdk.Context{}, map[string]any{
		"preparation": map[string]any{
			"userWantsSummary":   true,
			"entriesToSummarize": entries,
		},
	})
	res, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("result = %#v, want map", raw)
	}
	summaryObj, _ := res["summary"].(map[string]any)
	summary, _ := summaryObj["summary"].(string)
	if !strings.Contains(summary, "old.go") {
		t.Fatalf("previous pi-vcc compaction was not merged:\n%s", summary)
	}
	if !strings.Contains(summary, "implement branch summaries for /tree") {
		t.Fatalf("live user message missing:\n%s", summary)
	}
	if strings.Contains(summary, "before compaction should not re-run") {
		t.Fatalf("pre-firstKeptEntryId message leaked into summary:\n%s", summary)
	}

	// Non-pi-vcc compaction stays in context as compactionSummary (injected: true, not in [User Messages]).
	otherEntries := []any{
		map[string]any{
			"id":           "c-other",
			"type":         "compaction",
			"summary":      "external summary text",
			"tokensBefore": 1200,
			"details":      map[string]any{"compactor": "other"},
		},
		map[string]any{
			"id":      "u3",
			"type":    "message",
			"message": map[string]any{"role": "user", "content": "real user follow-up"},
		},
	}
	rawOther := handleSessionBeforeTree(sdk.Context{}, map[string]any{
		"preparation": map[string]any{
			"userWantsSummary":   true,
			"entriesToSummarize": otherEntries,
		},
	})
	resOther, _ := rawOther.(map[string]any)
	sumOther, _ := resOther["summary"].(map[string]any)
	textOther, _ := sumOther["summary"].(string)
	if !strings.Contains(textOther, "real user follow-up") {
		t.Fatalf("real user message missing:\n%s", textOther)
	}
	head, _ := splitSummary(textOther)
	if strings.Contains(head, "external summary text") {
		t.Fatalf("non-pi-vcc compaction summary leaked into header:\n%s", head)
	}
}

func TestHandleSessionBeforeTree_ContextEditsAndEmptyFallback(t *testing.T) {
	cfg := t.TempDir() + "/cfg.json"
	t.Setenv("PI_VCC_CONFIG_PATH", cfg)
	ScaffoldSettingsAt(cfg)

	entries := []any{
		map[string]any{
			"id":      "u1",
			"type":    "message",
			"message": map[string]any{"role": "user", "content": "secret omitted request"},
		},
		map[string]any{
			"id":          "ce1",
			"type":        "context_edit",
			"targetId":    "u1",
			"replacement": nil,
		},
	}
	raw := handleSessionBeforeTree(sdk.Context{}, map[string]any{
		"preparation": map[string]any{
			"userWantsSummary":   true,
			"entriesToSummarize": entries,
		},
	})
	res := raw.(map[string]any)
	summary := res["summary"].(map[string]any)["summary"].(string)
	if summary != "No content to summarize." {
		t.Fatalf("summary = %q, want No content to summarize.", summary)
	}
}
