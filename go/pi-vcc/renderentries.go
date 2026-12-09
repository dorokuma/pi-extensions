package pivcc

import "strings"

// Ports src/core/render-entries.ts: one session message rendered as a recall
// entry.

// nestedErrorChars is render-entries.ts NESTED_ERROR_CHARS.
const nestedErrorChars = 100

// RenderedEntry is render-entries.ts RenderedEntry.
type RenderedEntry struct {
	Index   int
	Role    string
	Summary string
	Files   []string
	// Attached is true on an extension message shown under another entry's #N (#77).
	Attached bool
}

// ExtensionMessage builds the message map form of a custom_message entry (#77).
func ExtensionMessage(entry map[string]any) map[string]any {
	return map[string]any{
		"role":       "custom",
		"customType": entry["customType"],
		"content":    entry["content"],
	}
}

// RenderExtensionMessage renders a custom_message under the #N of an adjacent
// counted entry, or returns false if its text is empty (#77).
func RenderExtensionMessage(entry map[string]any, index int, full bool) (RenderedEntry, bool) {
	text := TextOf(entry["content"])
	if jsTrimSpace(text) == "" {
		return RenderedEntry{}, false
	}
	roleSuffix := "unknown"
	if ct, ok := entry["customType"].(string); ok && ct != "" {
		roleSuffix = ct
	}
	summary := text
	if !full {
		summary = Clip(text, 300)
	}
	return RenderedEntry{
		Index:    index,
		Role:     "ext:" + roleSuffix,
		Summary:  summary,
		Attached: true,
	}, true
}

// toolCallParts is render-entries.ts toolCallParts(): every toolCall block of a
// message's content.
func toolCallParts(content any) []map[string]any {
	parts, ok := content.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(parts))
	for _, raw := range parts {
		part, isObject := raw.(map[string]any)
		if !isObject {
			continue
		}
		if kind, _ := part["type"].(string); kind == "toolCall" {
			out = append(out, part)
		}
	}
	return out
}

// toolCalls renders a message's tool calls as `name(args-summary), …`.
func toolCalls(content any, full bool) string {
	parts := toolCallParts(content)
	rendered := make([]string, 0, len(parts))
	for _, part := range parts {
		name, _ := part["name"].(string)
		args, _ := part["arguments"].(map[string]any)
		if args == nil {
			args = map[string]any{}
		}
		rendered = append(rendered, name+"("+summarizeToolArgsFull(args, full)+")")
	}
	return strings.Join(rendered, ", ")
}

// nestedCallsLine is render-entries.ts nestedCallsLine() (#74).
func nestedCallsLine(msg map[string]any, full bool) string {
	calls := NestedCallsOf(msg)
	if len(calls) == 0 {
		return ""
	}
	items := make([]string, 0, len(calls))
	for _, c := range calls {
		errText := c.Error
		if errText != "" && !full && jsLen(errText) > nestedErrorChars {
			errText = jsSlice(errText, 0, nestedErrorChars) + "\u2026"
		}
		status := ""
		if c.Status == "error" {
			if errText != "" {
				status = " [error: " + errText + "]"
			} else {
				status = " [error]"
			}
		} else if c.Status != "" {
			status = " [" + c.Status + "]"
		}
		items = append(items, c.Name+"("+summarizeToolArgsFull(c.Args, full)+")"+status)
	}
	text := strings.Join(items, ", ")
	line := text
	if !full && jsLen(text) > ToolArgChars {
		line = jsSlice(text, 0, ToolArgChars) + "\u2026"
	}
	incomplete := ""
	if NestedRecordIncomplete(msg) {
		incomplete = " [record incomplete]"
	}
	return "calls: " + line + incomplete
}

// extractFilesFromContent is render-entries.ts extractFilesFromContent():
// `toolCallParts(content).flatMap((c) => extractPaths(c.arguments))` — every
// path each tool call names.
func extractFilesFromContent(content any) []string {
	parts := toolCallParts(content)
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		args, _ := part["arguments"].(map[string]any)
		if args == nil {
			args = map[string]any{}
		}
		out = append(out, ExtractPaths(args)...)
	}
	return out
}

// RenderMessage is render-entries.ts renderMessage().
func RenderMessage(msg map[string]any, index int, full bool) RenderedEntry {
	role := messageRole(msg)
	if role == "user" {
		text := TextOf(msg["content"])
		if !full {
			text = Clip(text, 300)
		}
		return RenderedEntry{Index: index, Role: "user", Summary: text}
	}
	if role == "toolResult" {
		text := TextOf(msg["content"])
		if !full {
			text = Clip(text, 200)
		}
		toolName, _ := msg["toolName"].(string)
		calls := nestedCallsLine(msg, full)
		body := text
		if calls != "" {
			body = calls + "\n" + text
		}
		return RenderedEntry{Index: index, Role: "tool_result", Summary: "[" + toolName + "] " + body}
	}
	// bashExecution has command+output instead of content.
	if role == "bashExecution" {
		command, _ := msg["command"].(string)
		output, _ := msg["output"].(string)
		raw := "$ " + command + "\n" + output
		text := raw
		if !full {
			text = Clip(raw, 300)
		}
		return RenderedEntry{Index: index, Role: "bash", Summary: text}
	}
	text := TextOf(msg["content"])
	if !full {
		text = Clip(text, 300)
	}
	tools := toolCalls(msg["content"], full)
	files := extractFilesFromContent(msg["content"])
	summary := text
	if tools != "" {
		summary = tools + "\n" + text
	}
	entry := RenderedEntry{Index: index, Role: "assistant", Summary: summary}
	if len(files) > 0 {
		entry.Files = files
	}
	return entry
}
