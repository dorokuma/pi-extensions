package engram

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// toolResult is the PiG tool result shape: the text blocks the model reads and
// is_error, which the host surfaces as a failed tool call.
type toolResult struct {
	Content []contentBlock `json:"content"`
	Details map[string]any `json:"details"`
	IsError bool           `json:"is_error,omitempty"`
}

func textResult(text string, details map[string]any) toolResult {
	return toolResult{
		Content: []contentBlock{{Type: "text", Text: text}},
		Details: details,
	}
}

func errorResult(text string, details map[string]any) toolResult {
	r := textResult(text, details)
	r.IsError = true
	return r
}

func boolPtr(v bool) *bool { return &v }

// engine is one extension instance: the immutable role snapshot taken at
// Extension() time plus the lazily created MCP client.
type engine struct {
	role roleSnapshot
	bins []string

	// command is the subprocess factory. Tests inject a stub; production uses
	// exec.Command on a path resolved from bins.
	command func(name string, args ...string) *exec.Cmd

	mu sync.Mutex
	cl *client
}

func newEngine(role roleSnapshot, bins []string) *engine {
	return &engine{role: role, bins: bins}
}

func (rt *engine) client() *client {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.cl == nil {
		rt.cl = newClient(rt.role.readOnly(), rt.bins, rt.command)
	}
	return rt.cl
}

// Extension is PiG's factory entry point.
//
// The role snapshot is taken here, once, from the launch environment and
// os.Args. Nothing in this extension reads DISPATCH_* or os.Args afterwards, so
// a later in-process environment rewrite cannot promote a read-only session.
func Extension() *sdk.Extension {
	return newExtension(snapshotFromOS(), defaultBinCandidates())
}

func newExtension(role roleSnapshot, bins []string) *sdk.Extension {
	rt := newEngine(role, bins)
	e := sdk.New("engram")
	e.RegisterTool(rt.toolDef())
	e.RegisterCommand("engram-info", sdk.CommandOptions{
		Description: "查看 engram 扩展状态（二进制路径、读写模式与快照依据、allowed-roots、子进程状态）",
		Handler: func(ctx sdk.Context, _ string) error {
			ctx.Notify(rt.infoText(), "info")
			return nil
		},
	})
	e.OnSessionShutdown(func(_ sdk.Context, _ map[string]any) (any, error) {
		rt.shutdown()
		return nil, nil
	})
	return e
}

// shutdown tears the backend process group down within a bounded time.
func (rt *engine) shutdown() {
	rt.mu.Lock()
	cl := rt.cl
	rt.mu.Unlock()
	if cl != nil {
		cl.stop()
	}
}

// toolDef registers the single multiplexed engram tool statically. Nothing here
// touches the system prompt at runtime: there is no before_agent_start hook, so
// the per-turn system/developer prefix is never rewritten by this extension.
func (rt *engine) toolDef() sdk.ToolDefinition {
	return sdk.ToolDefinition{
		Name:     toolName,
		Label:    "Engram",
		Exposure: sdk.ToolExposureDirect,
		Description: "Git-native bi-temporal living memory & diff guard (single multiplexed entry). " +
			"Actions: prime, recall(paths|symbols|query|detail_level=index|summary|full|as_of), timeline(anchor_id), " +
			"batch_get(ids), record(kind,summary,paths,symbols), link(from_id,relation,to_id), graph(id), " +
			"check_diff(staged|base_ref), audit, verify(id), consolidate(apply), doctor(fix), list, get, supersede, archive, sync_push, sync_pull.",
		PromptSnippet: "engram: Git-native engineering memory of the repository (prime/recall/check_diff/record and more via action=)",
		PromptGuidelines: []string{
			"Use engram with action=\"prime\" or action=\"recall\" before re-deriving repository conventions, and action=\"check_diff\" before proposing a change.",
			"engram in a read-only session refuses write actions (record/link/verify/supersede/archive/sync_push/sync_pull) and the write switches apply/fix/archive_merged_dead_ends; do not retry them.",
		},
		Annotations: &sdk.ToolAnnotations{
			ReadOnlyHint:    boolPtr(rt.role.readOnly()),
			DestructiveHint: boolPtr(false),
			OpenWorldHint:   boolPtr(false),
		},
		Parameters: engramSchema(),
		Execute:    rt.execute,
	}
}

// sdkContext adapts sdk.Context to context.Context. sdk.Context exposes Done
// and Err only; it carries no deadline and no values.
type sdkContext struct{ sdk.Context }

func (sdkContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (sdkContext) Value(any) any               { return nil }

func (rt *engine) execute(ctx sdk.Context, params map[string]any) (any, error) {
	return rt.call(sdkContext{ctx}, ctx.Cwd(), params)
}

// call is the whole tool path: gate, argument completion, backend RPC, result
// mapping. cwd is passed in explicitly so the gate and the completion can be
// exercised without a host session.
func (rt *engine) call(ctx context.Context, cwd string, params map[string]any) (any, error) {
	details := map[string]any{"mode": rt.role.mode()}
	action, ok := params["action"].(string)
	if !ok {
		action = ""
	}
	details["action"] = normalizeAction(action)

	if rt.role.readOnly() {
		// The latch runs before anything else: no subprocess is spawned and no
		// RPC is written for a refused call.
		gated, err := gateReadOnly(params)
		if err != nil {
			return errorResult(err.Error(), details), nil
		}
		details["action"] = gated
	}

	args := fillProjectPath(params, cwd)

	out, err := rt.client().callTool(ctx, args, defaultCallTimeout)
	if err != nil {
		return errorResult(err.Error(), details), nil
	}
	text := joinContent(out.Content)
	if out.IsError {
		if text == "" {
			text = "engram: the backend reported an error without a message"
		}
		return errorResult(text, details), nil
	}
	if text == "" {
		text = "engram: the backend returned an empty result"
	}
	return textResult(text, details), nil
}

func joinContent(blocks []contentBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if block.Text == "" {
			continue
		}
		parts = append(parts, block.Text)
	}
	return strings.Join(parts, "\n")
}

// infoText is the /engram-info body. It is purely local: it never spawns the
// backend and never sends an RPC.
func (rt *engine) infoText() string {
	bin := resolveBinary(rt.bins)
	if bin == "" {
		bin = "(not found)"
	}
	rt.mu.Lock()
	cl := rt.cl
	rt.mu.Unlock()
	state := "not started"
	spawns := 0
	if cl != nil {
		spawns = cl.spawnCount()
		if cl.running() {
			state = fmt.Sprintf("running (spawned %d)", spawns)
		} else {
			state = fmt.Sprintf("stopped (spawned %d; next call restarts)", spawns)
		}
	}
	return strings.Join([]string{
		"engram extension v" + Version,
		"binary: " + bin,
		"candidates: " + strings.Join(rt.bins, ", "),
		"mode: " + rt.role.mode() + " — " + rt.role.basis(),
		"allowed-roots: " + allowedRootsArg,
		"argv: " + strings.Join(procArgs(rt.role.readOnly()), " "),
		"subprocess: " + state,
	}, "\n")
}
