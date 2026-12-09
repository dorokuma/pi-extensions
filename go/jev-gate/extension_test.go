package jevgate

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	excludetoolsguard "github.com/dorokuma/pi-extensions/go/exclude-tools-guard"
)

// TestExecuteCheckInvalidTask pins the invalid-task branch and its shape.
func TestExecuteCheckInvalidTask(t *testing.T) {
	result := ExecuteCheck(map[string]any{"payload": "text"})
	if !result.IsError {
		t.Fatal("invalid task must be an error result")
	}
	want := "jev_check: invalid task undefined; expected one of " + taskList()
	if result.Content != want {
		t.Fatalf("content = %q, want %q", result.Content, want)
	}
	details, _ := result.Details.(map[string]any)
	if details["summary"] != want {
		t.Fatalf("details = %v", result.Details)
	}
	structured, _ := result.StructuredContent.(map[string]any)
	if structured["error"] != want {
		t.Fatalf("structuredContent = %v", structured)
	}

	unknown := ExecuteCheck(map[string]any{"task": "judge", "payload": "text"})
	if !unknown.IsError || !strings.Contains(unknown.Content, "jev_check: invalid task judge") {
		t.Fatalf("unknown task = %q", unknown.Content)
	}
}

// TestExecuteCheckEmptyPayload pins the empty-payload branch.
func TestExecuteCheckEmptyPayload(t *testing.T) {
	result := ExecuteCheck(map[string]any{"task": "gate_scan", "payload": "   \n\t "})
	if !result.IsError {
		t.Fatal("empty payload must be an error result")
	}
	if result.Content != "jev_check: payload is empty; nothing to judge" {
		t.Fatalf("content = %q", result.Content)
	}
}

// TestExecuteCheckContractLintRole pins the role requirement.
func TestExecuteCheckContractLintRole(t *testing.T) {
	want := "jev_check: contract_lint requires role in " + roleList()
	for _, params := range []map[string]any{
		{"task": "contract_lint", "payload": "text"},
		{"task": "contract_lint", "payload": "text", "role": ""},
		{"task": "contract_lint", "payload": "text", "role": "wizard"},
	} {
		result := ExecuteCheck(params)
		if !result.IsError || result.Content != want {
			t.Fatalf("params %v → %q, want %q", params, result.Content, want)
		}
	}
}

// gateScanBody is one complete gate_scan answer set.
const gateScanBody = `{"model":"clef","answers":{` +
	`"g1_evidence_missing_fields":{"noul":0.92},` +
	`"g1_criterion_not_executed":{"noul":0.02},` +
	`"g2_unresolved_must_fix":{"noul":0.5},` +
	`"g3_unresolved_fatal_doubt":{"noul":0.03},` +
	`"g4_leftovers_unrecorded":{"noul":0.04}},` +
	`"usage":{"input_tokens":10,"output_tokens":2}}`

// TestExecuteCheckSuccess pins the rendered content and structured result.
func TestExecuteCheckSuccess(t *testing.T) {
	server := jsonServer(t, http.StatusOK, gateScanBody)
	result := executeCheck(newTestAPI(server, 24000, 2*time.Second), context.Background(),
		map[string]any{"task": "gate_scan", "payload": "report body"})
	if result.IsError {
		t.Fatalf("unexpected error: %q", result.Content)
	}
	lines := strings.Split(result.Content, "\n")
	if lines[0] != "task=gate_scan model=clef" {
		t.Fatalf("headline = %q", lines[0])
	}
	if lines[1] != "verdict: gates FLAGGED(>=0.8): g1_evidence_missing_fields | gates UNCERTAIN(0.35-0.8, confirm manually): g2_unresolved_must_fix" {
		t.Fatalf("verdict line = %q", lines[1])
	}
	if lines[2] != "note: 单向信任：命中即可阻断；中间带仅提示人工确认，避免对干净交付误报。" {
		t.Fatalf("note line = %q", lines[2])
	}
	wantProbs := "probs: g1_evidence_missing_fields=0.92, g1_criterion_not_executed=0.02, g2_unresolved_must_fix=0.50, g3_unresolved_fatal_doubt=0.03, g4_leftovers_unrecorded=0.04"
	if lines[3] != wantProbs {
		t.Fatalf("probs line = %q, want %q", lines[3], wantProbs)
	}
	if lines[4] != "usage: in=10 out=2" {
		t.Fatalf("usage line = %q", lines[4])
	}
	if lines[len(lines)-1] != advisory {
		t.Fatalf("last line = %q", lines[len(lines)-1])
	}

	structured, _ := result.StructuredContent.(map[string]any)
	if structured["task"] != "gate_scan" || structured["model"] != "clef" || structured["advisory"] != true {
		t.Fatalf("structured = %v", structured)
	}
	verdict, _ := structured["verdict"].([]string)
	if len(verdict) != 2 {
		t.Fatalf("structured verdict = %v", structured["verdict"])
	}
	probabilities, _ := structured["probabilities"].(map[string]any)
	if probabilities["g1_evidence_missing_fields"] != 0.92 {
		t.Fatalf("probabilities = %v", probabilities)
	}
	usage, _ := structured["usage"].(map[string]any)
	if usage["input"] != 10.0 || usage["output"] != 2.0 {
		t.Fatalf("structured usage = %v", structured["usage"])
	}
	details, _ := result.Details.(map[string]any)
	if want := strings.Join(verdict, " | "); details["summary"] != want {
		t.Fatalf("details summary = %v, want %q", result.Details, want)
	}
}

// TestExecuteCheckSummaryKeepsEveryVerdictLine pins SF-2: the details summary
// must carry the whole verdict, never only the first line — a UNCERTAIN band
// with no FLAGGED gate, and a material disagreement, must survive in it.
func TestExecuteCheckSummaryKeepsEveryVerdictLine(t *testing.T) {
	t.Run("gate_scan_uncertain_only", func(t *testing.T) {
		// No gate reaches 0.8, so the only line is the UNCERTAIN band: the
		// summary must still name the field a human has to confirm.
		body := `{"answers":{` +
			`"g1_evidence_missing_fields":{"noul":0.2},` +
			`"g1_criterion_not_executed":{"noul":0.02},` +
			`"g2_unresolved_must_fix":{"noul":0.5},` +
			`"g3_unresolved_fatal_doubt":{"noul":0.03},` +
			`"g4_leftovers_unrecorded":{"noul":0.04}},` +
			`"usage":{"input_tokens":1,"output_tokens":1}}`
		server := jsonServer(t, http.StatusOK, body)
		result := executeCheck(newTestAPI(server, 24000, 2*time.Second), context.Background(),
			map[string]any{"task": "gate_scan", "payload": "report body"})
		if result.IsError {
			t.Fatalf("unexpected error: %q", result.Content)
		}
		details, _ := result.Details.(map[string]any)
		summary, _ := details["summary"].(string)
		if !strings.Contains(summary, "UNCERTAIN") || !strings.Contains(summary, "g2_unresolved_must_fix") {
			t.Fatalf("summary must keep the UNCERTAIN band: %q", summary)
		}
		if strings.Contains(summary, "FLAGGED") {
			t.Fatalf("no gate was flagged: %q", summary)
		}
	})
	t.Run("disagreement_keeps_material_line", func(t *testing.T) {
		body := `{"answers":{` +
			`"has_material_disagreement":{"noul":0.9},` +
			`"same_finding_set":{"noul":0.2},` +
			`"relation":{"choice":"b_raises_new","probabilities":{"b_raises_new":0.9,"agrees":0.05,"b_refutes_a":0.05,"both_raise_different":0.0,"b_defers":0.0},"confidence":0.9}},` +
			`"usage":{"input_tokens":1,"output_tokens":1}}`
		server := jsonServer(t, http.StatusOK, body)
		result := executeCheck(newTestAPI(server, 24000, 2*time.Second), context.Background(),
			map[string]any{"task": "disagreement", "payload": "A\n---\nB"})
		if result.IsError {
			t.Fatalf("unexpected error: %q", result.Content)
		}
		details, _ := result.Details.(map[string]any)
		summary, _ := details["summary"].(string)
		if !strings.Contains(summary, "material disagreement: YES") || !strings.Contains(summary, "relation: b_raises_new") {
			t.Fatalf("summary must keep both verdict lines: %q", summary)
		}
	})
}

// TestExecuteCheckContractLintSuccess pins the role echo and missing-field n/a.
func TestExecuteCheckContractLintSuccess(t *testing.T) {
	body := `{"answers":{"has_verdict":{"noul":0.95},"has_findings_with_location":{"noul":0.2},` +
		`"has_severity_levels":{"noul":0.9},"has_concrete_advice":{"noul":0.4}},` +
		`"usage":{"input_tokens":1,"output_tokens":1}}`
	server := jsonServer(t, http.StatusOK, body)
	result := executeCheck(newTestAPI(server, 24000, 2*time.Second), context.Background(),
		map[string]any{"task": "contract_lint", "payload": "review", "role": "reviewer"})
	if result.IsError {
		t.Fatalf("unexpected error: %q", result.Content)
	}
	if !strings.Contains(result.Content, "task=contract_lint role=reviewer model=") {
		t.Fatalf("headline = %q", result.Content)
	}
	if !strings.Contains(result.Content, "MISSING(<0.35): has_findings_with_location") {
		t.Fatalf("missing field must be reported: %q", result.Content)
	}
	structured, _ := result.StructuredContent.(map[string]any)
	if structured["role"] != "reviewer" {
		t.Fatalf("structured role = %v", structured["role"])
	}
}

// TestExecuteCheckTruncation pins the truncation headline and structured field.
func TestExecuteCheckTruncation(t *testing.T) {
	server := jsonServer(t, http.StatusOK, gateScanBody)
	api := newTestAPI(server, 5, 2*time.Second)
	result := executeCheck(api, context.Background(), map[string]any{"task": "gate_scan", "payload": "abcdefghij"})
	if !strings.Contains(result.Content, "TRUNCATED: sent 5/10 chars") {
		t.Fatalf("content = %q", result.Content)
	}
	structured, _ := result.StructuredContent.(map[string]any)
	truncated, ok := structured["truncated"].(map[string]any)
	if !ok || truncated["originalChars"] != 10 || truncated["usedChars"] != 5 {
		t.Fatalf("structured truncated = %v", structured["truncated"])
	}
}

// TestExecuteCheckHTTPError pins the catch branch.
func TestExecuteCheckHTTPError(t *testing.T) {
	server := jsonServer(t, http.StatusTooManyRequests, "quota exhausted")
	result := executeCheck(newTestAPI(server, 24000, 2*time.Second), context.Background(),
		map[string]any{"task": "gate_scan", "payload": "report"})
	if !result.IsError {
		t.Fatal("HTTP failure must be an error result")
	}
	if !strings.HasPrefix(result.Content, "jev_check failed: HTTP 429 from ") ||
		!strings.Contains(result.Content, "quota exhausted") {
		t.Fatalf("content = %q", result.Content)
	}
	structured, _ := result.StructuredContent.(map[string]any)
	if structured["task"] != "gate_scan" || structured["advisory"] != true || structured["error"] == nil {
		t.Fatalf("structured = %v", structured)
	}
	details, _ := result.Details.(map[string]any)
	if details["summary"] != result.Content {
		t.Fatalf("details = %v", result.Details)
	}
}

// TestJevCheckSchema pins every field of the parameter schema.
func TestJevCheckSchema(t *testing.T) {
	schema := jevCheckSchema()
	if schema["type"] != "object" {
		t.Fatalf("schema type = %v", schema["type"])
	}
	properties, _ := schema["properties"].(map[string]any)
	for _, name := range []string{"task", "payload", "role"} {
		if _, ok := properties[name]; !ok {
			t.Fatalf("parameter %q missing", name)
		}
	}
	task, _ := properties["task"].(map[string]any)
	enum, _ := task["enum"].([]any)
	if len(enum) != 5 || enum[0] != "contract_lint" || enum[4] != "source_audit" {
		t.Fatalf("task enum = %v", task["enum"])
	}
	role, _ := properties["role"].(map[string]any)
	roleEnum, _ := role["enum"].([]any)
	if len(roleEnum) != 7 || roleEnum[0] != "scout" || roleEnum[6] != "oracle" {
		t.Fatalf("role enum = %v", role["enum"])
	}
	required, _ := schema["required"].([]any)
	if len(required) != 2 || required[0] != "task" || required[1] != "payload" {
		t.Fatalf("required = %v", schema["required"])
	}
}

// TestToolDefinition pins the registration fields the TS version sets.
func TestToolDefinition(t *testing.T) {
	definition := toolDefinition(DefaultJevAPI())
	if definition.Name != "jev_check" || definition.Label != "JEV Check" {
		t.Fatalf("definition = %+v", definition)
	}
	if !strings.Contains(definition.Description, "System One") {
		t.Fatalf("description = %q", definition.Description)
	}
	if definition.PromptSnippet != "Structured classifier checks (contract / gates / triage / disagreement / sourcing)" {
		t.Fatalf("prompt snippet = %q", definition.PromptSnippet)
	}
	if len(definition.PromptGuidelines) != 6 {
		t.Fatalf("guidelines = %d", len(definition.PromptGuidelines))
	}
	for _, guideline := range definition.PromptGuidelines {
		if !strings.Contains(guideline, "jev_check") {
			t.Fatalf("guideline must name the tool: %q", guideline)
		}
	}
	if definition.Annotations == nil || definition.Annotations.ReadOnlyHint == nil || !*definition.Annotations.ReadOnlyHint {
		t.Fatalf("annotations = %+v (the tool must be read-only)", definition.Annotations)
	}
	if definition.Execute == nil {
		t.Fatal("Execute must be set")
	}
}

// TestProviderConfig pins the registerProvider payload.
func TestProviderConfig(t *testing.T) {
	config := Config{BaseURL: "http://127.0.0.1:3425/v1", ModelID: "group/classifier"}
	payload := providerConfig(config, "magpie")
	if payload["name"] != "Magpie (Jev / Clef)" || payload["baseUrl"] != config.BaseURL || payload["apiKey"] != "magpie" {
		t.Fatalf("payload = %v", payload)
	}
	models, _ := payload["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models = %v", payload["models"])
	}
	model, _ := models[0].(map[string]any)
	if model["type"] != "classifier" || model["api"] != classifierAPI || model["id"] != "group/classifier" {
		t.Fatalf("model = %v", model)
	}
	if model["baseUrl"] != config.BaseURL || model["contextWindow"] != 65536 {
		t.Fatalf("model = %v", model)
	}
	cost, _ := model["cost"].(map[string]any)
	if cost["input"] != 0.24 {
		t.Fatalf("cost = %v", model["cost"])
	}
	classifiers, ok := payload["classifiers"].(map[string]sdk.ProviderClassifyFunc)
	if !ok || classifiers[classifierAPI] == nil {
		t.Fatalf("classifiers = %v", payload["classifiers"])
	}
	// The config must stay encodable for the register frame: callbacks are
	// stripped before the wire, so the rest has to be plain JSON.
	copy := sdk.ProviderConfig{}
	for key, value := range payload {
		if key == "classifiers" {
			continue
		}
		copy[key] = value
	}
	if _, err := json.Marshal(copy); err != nil {
		t.Fatalf("provider config is not encodable: %v", err)
	}
}

// recordingRegistrar captures every RegisterProvider/RegisterTool call so the
// branch assertions observe real registrations instead of trusting a returned
// handle (MF-6: the previous test only checked Name() and could not fail).
type recordingRegistrar struct {
	providers map[string][]sdk.ProviderConfig
	tools     []sdk.ToolDefinition
}

func newRecordingRegistrar() *recordingRegistrar {
	return &recordingRegistrar{providers: map[string][]sdk.ProviderConfig{}}
}

func (r *recordingRegistrar) RegisterProvider(name string, config sdk.ProviderConfig) {
	r.providers[name] = append(r.providers[name], config)
}

func (r *recordingRegistrar) RegisterTool(definition sdk.ToolDefinition) {
	r.tools = append(r.tools, definition)
}

// TestNewExtensionBranches drives both factory branches without a host and
// without the production herdr socket (the identity verdict is injected), and
// asserts the registrations each branch must perform.
func TestNewExtensionBranches(t *testing.T) {
	api := JevAPI{
		Config: Config{BaseURL: "http://127.0.0.1:3425/v1", ModelID: DefaultModelID, MaxStateChars: 24000, TimeoutMs: 2000, Timeout: 2 * time.Second},
		Lookup: KeyLookup{Getenv: func(name string) string {
			if name == "MAGPIE_API_KEY" {
				return "test-key"
			}
			return ""
		}},
		Client: &http.Client{},
	}

	t.Run("main_agent_registers_tool_and_provider", func(t *testing.T) {
		registrar := newRecordingRegistrar()
		wireExtension(registrar, func() bool { return false }, api)

		// The jev_check tool must be registered exactly once.
		if len(registrar.tools) != 1 || registrar.tools[0].Name != "jev_check" {
			t.Fatalf("tools = %+v, want exactly jev_check", registrar.tools)
		}

		// Exactly the magpie-jev provider must be registered, with the
		// group/classifier model and the typesafe-system-one classifier callback.
		magpie, ok := registrar.providers[ProviderID]
		if !ok || len(magpie) != 1 {
			t.Fatalf("providers = %v, want exactly one %q registration", registrar.providers, ProviderID)
		}
		config := magpie[0]
		models, _ := config["models"].([]any)
		if len(models) != 1 {
			t.Fatalf("models = %v", config["models"])
		}
		model, _ := models[0].(map[string]any)
		if model["id"] != "group/classifier" || model["api"] != "typesafe-system-one" {
			t.Fatalf("model = %v", model)
		}
		classifiers, _ := config["classifiers"].(map[string]sdk.ProviderClassifyFunc)
		if classifiers["typesafe-system-one"] == nil {
			t.Fatalf("classifiers = %v", config["classifiers"])
		}

		// The built-in typesafe provider must not be touched on the main agent.
		if _, cleared := registrar.providers[BuiltinClassifierProvider]; cleared {
			t.Fatalf("main agent must not re-register %q", BuiltinClassifierProvider)
		}
	})

	t.Run("subagent_registers_nothing_but_clears_typesafe", func(t *testing.T) {
		registrar := newRecordingRegistrar()
		wireExtension(registrar, func() bool { return true }, api)

		if len(registrar.tools) != 0 {
			t.Fatalf("subagent must not register tools, got %+v", registrar.tools)
		}
		if _, ok := registrar.providers[ProviderID]; ok {
			t.Fatalf("subagent must not register %q", ProviderID)
		}
		typesafe, ok := registrar.providers[BuiltinClassifierProvider]
		if !ok || len(typesafe) != 1 {
			t.Fatalf("subagent must clear %q exactly once, providers = %v", BuiltinClassifierProvider, registrar.providers)
		}
		models, _ := typesafe[0]["models"].([]any)
		if models == nil || len(models) != 0 {
			t.Fatalf("typesafe models = %v, want empty []any{}", typesafe[0]["models"])
		}
	})
}

// TestExecuteCheckConcurrent hammers one endpoint from several goroutines; run
// with -race this also covers the shared maps of the verdict builders.
func TestExecuteCheckConcurrent(t *testing.T) {
	server := jsonServer(t, http.StatusOK, gateScanBody)
	api := newTestAPI(server, 24000, 2*time.Second)
	var waitGroup sync.WaitGroup
	errorsFound := make(chan string, 64)
	for worker := 0; worker < 8; worker++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			for iteration := 0; iteration < 8; iteration++ {
				result := executeCheck(api, context.Background(), map[string]any{"task": "gate_scan", "payload": "report"})
				if result.IsError {
					errorsFound <- result.Content
					return
				}
			}
		}()
	}
	waitGroup.Wait()
	close(errorsFound)
	for message := range errorsFound {
		t.Fatalf("concurrent call failed: %s", message)
	}
}

// TestExecuteCheckRequestBodyIsSmall guards against a payload that is silently
// re-encoded per call (the body must be the caller's text, not a JSON dump).
func TestExecuteCheckRequestBodyIsSmall(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		raw, _ := io.ReadAll(request.Body)
		if !bytes.Contains(raw, []byte(`"state":"plain text"`)) {
			t.Errorf("request body = %s", raw)
		}
		_, _ = io.WriteString(writer, gateScanBody)
	}))
	defer server.Close()
	result := executeCheck(newTestAPI(server, 24000, 2*time.Second), context.Background(),
		map[string]any{"task": "gate_scan", "payload": "plain text"})
	if result.IsError {
		t.Fatalf("unexpected error: %q", result.Content)
	}
}

// ---- Cross-extension Packed Cell regression (MF-2) ------------------------
//
// PIG_HARNESS_ARGV_FILE is process-level state shared by every member of a
// packed cell. An earlier implementation deleted the variable inside each
// extension's argv bridge, so whichever extension resolved its identity first
// blinded every sibling that read it later (e.g. at EventSessionStart). These
// tests pin both init orders: whichever extension runs first must leave the
// variable readable, and both must still hit the launch marker inside it.
//
// Each order isolates BOTH default argv caches with fresh injected caches
// (jev-gate: IdentityEnv.ArgvCache; exclude-tools-guard:
// IdentityEnv.ArgvCache + LoadEffectiveArgsWithCache) so the second order
// cannot ride the first order's cached argv — the file must really be read
// again. The role marker is unique per order for the same reason: stale
// cache would still be a marker but never the CURRENT order's marker.

// packedCellArgvFixture installs a PIG_HARNESS_ARGV_FILE carrying a
// ["--name","role-<marker>"] launch marker and clears every other identity
// input so the only reason either extension can return "subagent" is that
// file. It returns the expected marker substring.
func packedCellArgvFixture(t *testing.T, marker string) (string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "argv.json")
	if err := os.WriteFile(path, []byte(`["--name","role-`+marker+`"]`), 0o600); err != nil {
		t.Fatalf("write argv file: %v", err)
	}
	// Clear the real packed-cell environment this test process may run under
	// (DISPATCH_ROLE/PIG_EXT_* are set inside a live cell): any of them would
	// fail-closed for a different reason and hide what is being measured.
	for _, key := range os.Environ() {
		name, _, _ := strings.Cut(key, "=")
		switch {
		case strings.HasPrefix(name, "PIG_EXT_"):
			t.Setenv(name, "")
		case name == "DISPATCH_ROLE" || name == "PI_SUBAGENT" || name == "PI_ROLE" || name == "HC_TERMINAL_ID":
			t.Setenv(name, "")
		}
	}
	t.Setenv("PIG_HARNESS_ARGV_FILE", path)
	return path, "launch marker: argv has --name role-"
}

// assertPackedCellArgvHit asserts both extensions resolved as subagent
// BECAUSE of the argv bridge marker (not for any unrelated fail-closed
// reason), and that PIG_HARNESS_ARGV_FILE stayed readable afterwards.
func assertPackedCellArgvHit(t *testing.T, path, want, jevReason, guardReason string) {
	t.Helper()
	if got := os.Getenv("PIG_HARNESS_ARGV_FILE"); got != path {
		t.Fatalf("PIG_HARNESS_ARGV_FILE must stay readable for packed cell siblings, got %q", got)
	}
	if !strings.Contains(jevReason, want) {
		t.Fatalf("jev-gate reason = %q, want the argv bridge launch marker", jevReason)
	}
	if !strings.Contains(guardReason, want) {
		t.Fatalf("exclude-tools-guard reason = %q, want the argv bridge launch marker", guardReason)
	}
	// Negative-marker only: the file must never be able to elevate a session —
	// both verdicts went subagent, verified by the reasons above.
}

// TestPackedCellArgvFileSharedAcrossExtensions runs both init orders with
// each order's argv caches freshly isolated: whichever extension resolves
// first must leave the shared file readable, and the sibling must hit the
// CURRENT order's launch marker through its own fresh read.
func TestPackedCellArgvFileSharedAcrossExtensions(t *testing.T) {
	for _, order := range []struct {
		name     string
		jevFirst bool
	}{
		{"JevFirst", true},
		{"GuardFirst", false},
	} {
		t.Run(order.name, func(t *testing.T) {
			path, want := packedCellArgvFixture(t, "packed-"+order.name)

			// Fresh caches per side per order — never the process defaults.
			jevEnv := IdentityEnv{Getenv: os.Getenv, Args: []string{"runner"}, ArgvCache: &ArgvCache{}}
			guardEnv := excludetoolsguard.IdentityEnv{Getenv: os.Getenv, Args: []string{"runner"}, ArgvCache: &excludetoolsguard.ArgvCache{}}

			var jevSub, guardSub bool
			var jevReason, guardReason string
			if order.jevFirst {
				extension := Extension()
				if extension == nil || extension.Name() != "jev-gate" {
					t.Fatalf("jev-gate Extension() = %v", extension)
				}
				jevSub, jevReason = resolveAgentIdentityWithEnv(jevEnv)
				guardSub, guardReason = excludetoolsguard.ResolveAgentIdentityWithEnv(guardEnv)
			} else {
				guardSub, guardReason = excludetoolsguard.ResolveAgentIdentityWithEnv(guardEnv)
				extension := Extension()
				if extension == nil || extension.Name() != "jev-gate" {
					t.Fatalf("jev-gate Extension() = %v", extension)
				}
				jevSub, jevReason = resolveAgentIdentityWithEnv(jevEnv)
			}
			if !jevSub || !guardSub {
				t.Fatalf("both extensions must resolve subagent via the shared argv file: jev=%v guard=%v", jevSub, guardSub)
			}

			// A third fresh cache proves the bridge file itself is still
			// readable after both resolutions (not merely served from cache).
			args, err := excludetoolsguard.LoadEffectiveArgsWithCache(os.Getenv, []string{"runner"}, &excludetoolsguard.ArgvCache{})
			if err != nil {
				t.Fatalf("LoadEffectiveArgsWithCache: %v", err)
			}
			if joined := strings.Join(args, " "); joined != "runner --name role-packed-"+order.name {
				t.Fatalf("effective args = %v, must still read the shared file", args)
			}

			assertPackedCellArgvHit(t, path, want, jevReason, guardReason)
		})
	}
}
