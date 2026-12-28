package engram

import (
	"reflect"
	"strings"
	"testing"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// registeredEvents reads the extension's registered lifecycle handlers through
// reflection: the SDK exposes no accessor, and "no before_agent_start hook" is
// exactly the property that keeps the per-turn system prefix stable.
func registeredEvents(t *testing.T, ext *sdk.Extension) []string {
	t.Helper()
	handlers := reflect.ValueOf(ext).Elem().FieldByName("handlers")
	if !handlers.IsValid() {
		t.Fatal("sdk.Extension has no handlers field; update the registration test")
	}
	events := make([]string, 0, handlers.Len())
	for i := 0; i < handlers.Len(); i++ {
		events = append(events, handlers.Index(i).FieldByName("Event").String())
	}
	return events
}

func registeredToolNames(t *testing.T, ext *sdk.Extension) []string {
	t.Helper()
	tools := reflect.ValueOf(ext).Elem().FieldByName("tools")
	if !tools.IsValid() {
		t.Fatal("sdk.Extension has no tools field; update the registration test")
	}
	names := make([]string, 0, tools.Len())
	for i := 0; i < tools.Len(); i++ {
		names = append(names, tools.Index(i).FieldByName("Name").String())
	}
	return names
}

func TestExtensionRegistersSingleDirectToolAndNoPromptHook(t *testing.T) {
	ext := Extension()
	if ext == nil || ext.Name() != "engram" {
		t.Fatalf("unexpected Extension(): %v", ext)
	}
	if got := registeredToolNames(t, ext); len(got) != 1 || got[0] != "engram" {
		t.Fatalf("registered tools = %q, want exactly [engram]", got)
	}
	events := registeredEvents(t, ext)
	for _, event := range events {
		if event == "before_agent_start" {
			t.Fatalf("before_agent_start must not be registered (per-turn system prefix stays stable); handlers=%q", events)
		}
	}
	if len(events) != 1 || events[0] != "session_shutdown" {
		t.Fatalf("handlers = %q, want only session_shutdown", events)
	}
}

func TestToolDefinition(t *testing.T) {
	rt := newEngine(roleSnapshot{DispatchRole: "verifier"}, nil)
	def := rt.toolDef()
	if def.Name != "engram" || def.Label != "Engram" {
		t.Fatalf("unexpected tool identity: %+v", def)
	}
	if def.Exposure != sdk.ToolExposureDirect {
		t.Fatalf("Exposure = %q, want direct (model top level and codemode tools.engram)", def.Exposure)
	}
	if def.Execute == nil {
		t.Fatal("Execute must be set")
	}
	if def.Annotations == nil || def.Annotations.ReadOnlyHint == nil || !*def.Annotations.ReadOnlyHint {
		t.Fatalf("a read-only session must advertise readOnlyHint=true: %+v", def.Annotations)
	}
	if def.Annotations.DestructiveHint == nil || *def.Annotations.DestructiveHint {
		t.Fatalf("destructiveHint must be false: %+v", def.Annotations)
	}

	writable := newEngine(roleSnapshot{DispatchRole: "worker"}, nil).toolDef()
	if writable.Annotations == nil || writable.Annotations.ReadOnlyHint == nil || *writable.Annotations.ReadOnlyHint {
		t.Fatalf("a writable session must not advertise readOnlyHint: %+v", writable.Annotations)
	}

	if got := def.Parameters["type"]; got != "object" {
		t.Fatalf("schema type = %v", got)
	}
	if got := def.Parameters["additionalProperties"]; got != false {
		t.Fatalf("additionalProperties = %v, want false", got)
	}
	required, ok := def.Parameters["required"].([]string)
	if !ok || len(required) != 1 || required[0] != "action" {
		t.Fatalf("required = %v, want [action]", def.Parameters["required"])
	}
	properties, ok := def.Parameters["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties missing: %v", def.Parameters["properties"])
	}
	// The schema mirrors the backend's Args struct: every field it accepts is
	// declared, with the matching JSON type.
	want := map[string]string{
		"action": "string", "project_path": "string", "kind": "string", "status": "string",
		"detail_level": "string", "summary": "string", "detail": "string", "paths": "array",
		"symbols": "array", "tags": "array", "query": "string", "branch": "string",
		"id": "string", "ids": "array", "new_id": "string", "from_id": "string", "to_id": "string",
		"relation": "string", "note": "string", "anchor_id": "string", "before": "integer",
		"after": "integer", "depth": "integer", "as_of": "string", "since": "string",
		"until": "string", "staged": "boolean", "base_ref": "string", "supersedes_id": "string",
		"confidence": "number", "max_tokens": "integer", "limit": "integer",
		"include_inactive": "boolean", "no_graph": "boolean",
		"archive_merged_dead_ends": "boolean", "apply": "boolean", "fix": "boolean",
		"ledger": "boolean", "allow_redact": "boolean", "force": "boolean",
	}
	if len(properties) != len(want) {
		t.Fatalf("schema declares %d properties, want %d", len(properties), len(want))
	}
	for name, wantType := range want {
		prop, ok := properties[name].(map[string]any)
		if !ok {
			t.Fatalf("property %q missing from the schema", name)
		}
		if prop["type"] != wantType {
			t.Fatalf("property %q type = %v, want %v", name, prop["type"], wantType)
		}
		if desc, _ := prop["description"].(string); desc == "" {
			t.Fatalf("property %q has no description", name)
		}
	}
}

// /engram-info is purely local: it reports the binary, the mode and its
// snapshot basis, allowed-roots and the subprocess state, and never spawns.
func TestInfoTextIsLocalAndComplete(t *testing.T) {
	harness := newStubHarness(t, "echo")
	rt := harness.engine(roleSnapshot{DispatchRole: "reviewer"})

	before := rt.infoText()
	for _, want := range []string{
		"engram extension v" + Version,
		"binary: " + harness.bin,
		"mode: read-only — DISPATCH_ROLE=reviewer",
		"allowed-roots: /root/workspace",
		"argv: mcp --read-only --allowed-roots /root/workspace --require-project-path",
		"subprocess: not started",
	} {
		if !strings.Contains(before, want) {
			t.Fatalf("info text missing %q:\n%s", want, before)
		}
	}
	if got := rt.client().spawnCount(); got != 0 {
		t.Fatalf("/engram-info spawned %d subprocess(es)", got)
	}

	if _, err := rt.call(t.Context(), "/root/workspace/demo", map[string]any{"action": "prime"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	after := rt.infoText()
	if !strings.Contains(after, "subprocess: running (spawned 1)") {
		t.Fatalf("info text after a call:\n%s", after)
	}
}

func TestInfoTextReportsMissingBinary(t *testing.T) {
	rt := newEngine(roleSnapshot{}, []string{"/nonexistent/engram"})
	text := rt.infoText()
	if !strings.Contains(text, "binary: (not found)") {
		t.Fatalf("info text:\n%s", text)
	}
	if !strings.Contains(text, "mode: writable — interactive main session") {
		t.Fatalf("info text:\n%s", text)
	}
}
