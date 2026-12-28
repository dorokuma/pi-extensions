package engram

import (
	"fmt"
	"path/filepath"
	"strings"
)

// action names of the single multiplexed engram tool.
const (
	actionAudit       = "audit"
	actionConsolidate = "consolidate"
	actionDoctor      = "doctor"
)

// readOnlyActions is the closed set of engram actions a read-only session may
// reach. It is an allow-list on purpose: an unknown action fails closed instead
// of being forwarded to the backend.
var readOnlyActions = map[string]bool{
	"prime":       true,
	"recall":      true,
	"timeline":    true,
	"batch_get":   true,
	"graph":       true,
	"check_diff":  true,
	"list":        true,
	"get":         true,
	actionAudit:   true,
	"consolidate": true,
	"doctor":      true,
}

// writeActions are the mutating engram actions. They are listed separately only
// so the refusal names the reason; the allow-list above already rejects them.
var writeActions = map[string]bool{
	"record":    true,
	"link":      true,
	"verify":    true,
	"supersede": true,
	"archive":   true,
	"sync_push": true,
	"sync_pull": true,
}

// dualStateFlag is a boolean parameter that turns an otherwise read-only action
// into a writer.
type dualStateFlag struct {
	name   string
	action string
}

// dualStateFlags is ordered so the refusal text is deterministic.
var dualStateFlags = []dualStateFlag{
	{name: "archive_merged_dead_ends", action: actionAudit},
	{name: "apply", action: actionConsolidate},
	{name: "fix", action: actionDoctor},
}

// normalizeAction mirrors the backend's own normalization
// (engram/internal/mcpserver: strings.ToLower(strings.TrimSpace(args.Action)))
// so the gate and the server always agree on what an action name means.
func normalizeAction(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// gateReadOnly enforces the read-only latch on a tool call before any
// subprocess is spawned or any RPC is written. It returns the normalized action
// on success.
//
// It is defense in depth: the backend is also launched with --read-only, so a
// bug here must never be the only thing standing between a read-only session
// and a write.
func gateReadOnly(params map[string]any) (string, error) {
	raw, ok := params["action"]
	if !ok {
		return "", fmt.Errorf(`engram: read-only session requires a string "action" (allowed: %s)`, allowedActionList())
	}
	text, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf(`engram: read-only session requires a string "action", got %T`, raw)
	}
	action := normalizeAction(text)
	if action == "" {
		return "", fmt.Errorf(`engram: read-only session requires a non-empty "action" (allowed: %s)`, allowedActionList())
	}
	if writeActions[action] {
		return "", fmt.Errorf("engram: action %q is a write action and this session is read-only (%s)", action, "DISPATCH_ROLE snapshot: only worker and the interactive main session may write")
	}
	if !readOnlyActions[action] {
		return "", fmt.Errorf("engram: action %q is not allowed in a read-only session (allowed: %s)", action, allowedActionList())
	}
	if err := gateDualStateFlags(params); err != nil {
		return "", err
	}
	return action, nil
}

// gateDualStateFlags refuses a write switch on the dual-state read actions.
// The parameter is refused whenever it is present and is not boolean false —
// true and non-boolean values such as "true" or 1 are refused too, because a
// backend that coerces them would perform the write.
func gateDualStateFlags(params map[string]any) error {
	for _, flag := range dualStateFlags {
		value, present := params[flag.name]
		if !present {
			continue
		}
		if b, isBool := value.(bool); isBool && !b {
			continue
		}
		return fmt.Errorf("engram: read-only session refuses %s=%#v (write switch of action=%s)", flag.name, value, flag.action)
	}
	return nil
}

// allowedActionList renders the allow-list in a stable order for error text.
func allowedActionList() string {
	return strings.Join([]string{
		"prime", "recall", "timeline", "batch_get", "graph", "check_diff",
		"list", "get", "audit", "consolidate", "doctor",
	}, ", ")
}

// fillProjectPath returns a shallow copy of params with project_path completed
// from cwd. The caller's map is never modified.
//
// A missing or blank project_path is filled with filepath.Clean(cwd) when cwd
// is a non-empty absolute path. An explicit value (including a non-string one)
// is passed through untouched: confinement stays the backend's job, enforced by
// --allowed-roots /root/workspace --require-project-path.
func fillProjectPath(params map[string]any, cwd string) map[string]any {
	out := make(map[string]any, len(params)+1)
	for key, value := range params {
		out[key] = value
	}
	blank := true
	if raw, present := out["project_path"]; present {
		if text, isString := raw.(string); !isString || strings.TrimSpace(text) != "" {
			blank = false
		}
	}
	if !blank {
		return out
	}
	if cwd == "" || !filepath.IsAbs(cwd) {
		return out
	}
	out["project_path"] = filepath.Clean(cwd)
	return out
}
