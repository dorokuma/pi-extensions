package engram

import sdk "github.com/Pi-in-Go/PiG/extensions/sdk"

// toolName is the single multiplexed tool the backend MCP server exposes.
const toolName = "engram"

// engramSchema mirrors the backend's Args contract
// (engram/internal/mcpserver/server.go): same property names, same JSON types,
// same required set. Keeping it aligned means the host-side schema check and
// the backend's own validation agree, so a malformed call is refused before a
// subprocess is started.
func engramSchema() sdk.Schema {
	return sdk.Schema{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"description": "Operation: prime, recall, timeline, batch_get, record, link, graph, check_diff, audit, verify, consolidate, doctor, list, get, supersede, archive, sync_push, sync_pull",
			},
			"project_path": map[string]any{
				"type":        "string",
				"description": "Optional absolute path inside a Git repository or worktree. Defaults to the session working directory; required when connected via a multi-repo MCP hub (pass the target repo or .wt worktree absolute path).",
			},
			"kind":             map[string]any{"type": "string", "description": "Memory kind: decision, pitfall, invariant, or dead_end"},
			"status":           map[string]any{"type": "string", "description": "Filter status for list: active, superseded, archived, or all"},
			"detail_level":     map[string]any{"type": "string", "description": "Progressive disclosure tier for recall: index, summary (default), or full"},
			"summary":          map[string]any{"type": "string", "description": "Concise 1-line engineering fact (required for record)"},
			"detail":           map[string]any{"type": "string", "description": "Supporting rationale, root cause, or rule detail"},
			"paths":            stringArraySchema("Repo-relative file paths or globs (e.g. internal/store/**)"),
			"symbols":          stringArraySchema("Optional code symbol names anchored by this memory or targeted in recall"),
			"tags":             stringArraySchema("Optional short tags"),
			"query":            map[string]any{"type": "string", "description": "Free-text or semantic query for 4-channel RRF recall"},
			"branch":           map[string]any{"type": "string", "description": "Optional branch filter for list or timeline"},
			"id":               map[string]any{"type": "string", "description": "Target memory ID (for get, verify, graph, supersede, archive)"},
			"ids":              stringArraySchema("Shortlisted memory IDs for batch_get"),
			"new_id":           map[string]any{"type": "string", "description": "Replacement memory ID (for supersede)"},
			"from_id":          map[string]any{"type": "string", "description": "Source memory ID for action=link"},
			"to_id":            map[string]any{"type": "string", "description": "Target memory ID for action=link"},
			"relation":         map[string]any{"type": "string", "description": "Directed edge relation for link: supersedes, relates_to, depends_on, contradicts, derived_from"},
			"note":             map[string]any{"type": "string", "description": "Optional annotation for link edge"},
			"anchor_id":        map[string]any{"type": "string", "description": "Center record ID for action=timeline"},
			"before":           map[string]any{"type": "integer", "description": "Records before anchor_id in timeline (default 3)"},
			"after":            map[string]any{"type": "integer", "description": "Records after anchor_id in timeline (default 3)"},
			"depth":            map[string]any{"type": "integer", "description": "Graph traversal hop depth (1..3, default 2)"},
			"as_of":            map[string]any{"type": "string", "description": "Bi-temporal point-in-time RFC3339 or YYYY-MM-DD timestamp for historical recall"},
			"since":            map[string]any{"type": "string", "description": "Timeline lower bound RFC3339 or YYYY-MM-DD"},
			"until":            map[string]any{"type": "string", "description": "Timeline upper bound RFC3339 or YYYY-MM-DD"},
			"staged":           map[string]any{"type": "boolean", "description": "Inspect staged git diff in check_diff"},
			"base_ref":         map[string]any{"type": "string", "description": "Compare base_ref...HEAD in check_diff (e.g. main)"},
			"supersedes_id":    map[string]any{"type": "string", "description": "Existing memory ID to mark superseded when recording a replacement"},
			"confidence":       map[string]any{"type": "number", "description": "Optional initial confidence in (0, 1]"},
			"max_tokens":       map[string]any{"type": "integer", "description": "Maximum token budget for recall/prime/check_diff output"},
			"limit":            map[string]any{"type": "integer", "description": "Maximum number of records to return"},
			"include_inactive": map[string]any{"type": "boolean", "description": "Include superseded/archived records in recall"},
			"no_graph":         map[string]any{"type": "boolean", "description": "Disable 1-hop graph neighbor boost during recall"},
			"archive_merged_dead_ends": map[string]any{
				"type":        "boolean",
				"description": "When auditing, automatically archive dead_end records from merged branches (write switch; refused in read-only sessions)",
			},
			"apply": map[string]any{
				"type":        "boolean",
				"description": "Apply safe hygiene actions during action=consolidate (write switch; refused in read-only sessions)",
			},
			"fix": map[string]any{
				"type":        "boolean",
				"description": "Auto-repair permissions, FTS5 parity, orphan edges, and vectors in action=doctor (write switch; refused in read-only sessions)",
			},
			"ledger":       map[string]any{"type": "boolean", "description": "Sync via repo-tracked .engram/ledger.jsonl instead of refs/notes/engram"},
			"allow_redact": map[string]any{"type": "boolean", "description": "Allow redacting non-PEM credentials instead of rejecting"},
			"force":        map[string]any{"type": "boolean", "description": "Allow inserting even if an identical active record exists"},
		},
		"required": []string{"action"},
	}
}

func stringArraySchema(description string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": description,
		"items":       map[string]any{"type": "string"},
	}
}
