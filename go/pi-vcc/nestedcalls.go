package pivcc

// Ports src/core/nested-calls.ts (#74): tool calls made inside another tool
// (e.g. a codemode script's tools.* calls), recorded as nestedCalls on the
// calling tool's toolResult message.

// ToolCallPart is one extracted tool call (name + arguments).
type ToolCallPart struct {
	Name string
	Args map[string]any
}

// NestedCallsOf reads nestedCalls.calls from a toolResult message.
func NestedCallsOf(msg map[string]any) []NestedCall {
	if msg == nil || messageRole(msg) != "toolResult" {
		return nil
	}
	nc, ok := msg["nestedCalls"].(map[string]any)
	if !ok || nc == nil {
		return nil
	}
	calls, ok := nc["calls"].([]any)
	if !ok {
		return nil
	}
	out := make([]NestedCall, 0, len(calls))
	for _, raw := range calls {
		call, ok := raw.(map[string]any)
		if !ok || call == nil {
			continue
		}
		name, _ := call["name"].(string)
		if name == "" {
			continue
		}
		args, _ := call["arguments"].(map[string]any)
		if args == nil {
			args = map[string]any{}
		}
		item := NestedCall{Name: name, Args: args}
		if status, _ := call["status"].(string); status == "error" || status == "unfinished" {
			item.Status = status
		}
		if errText, _ := call["error"].(string); errText != "" {
			item.Error = errText
		}
		out = append(out, item)
	}
	return out
}

// NestedRecordIncomplete is true when nestedCalls.complete === false.
func NestedRecordIncomplete(msg map[string]any) bool {
	if msg == nil {
		return false
	}
	nc, ok := msg["nestedCalls"].(map[string]any)
	if !ok || nc == nil {
		return false
	}
	complete, ok := nc["complete"].(bool)
	return ok && !complete
}

// ToolCallsOf returns every tool call an entry holds for recall: an assistant
// message's toolCall content parts, or a toolResult's nestedCalls.
func ToolCallsOf(msg map[string]any) []ToolCallPart {
	if msg == nil {
		return nil
	}
	if messageRole(msg) == "toolResult" {
		nested := NestedCallsOf(msg)
		out := make([]ToolCallPart, 0, len(nested))
		for _, n := range nested {
			out = append(out, ToolCallPart{Name: n.Name, Args: n.Args})
		}
		return out
	}
	parts := toolCallParts(msg["content"])
	out := make([]ToolCallPart, 0, len(parts))
	for _, part := range parts {
		name, _ := part["name"].(string)
		args, _ := part["arguments"].(map[string]any)
		if args == nil {
			args = map[string]any{}
		}
		out = append(out, ToolCallPart{Name: name, Args: args})
	}
	return out
}

// WithNestedCalls expands each tool_call followed by its nested calls as
// tool_call blocks of their own under the parent's #N source index.
func WithNestedCalls(blocks []NormalizedBlock) []NormalizedBlock {
	out := make([]NormalizedBlock, 0, len(blocks))
	for _, b := range blocks {
		out = append(out, b)
		if b.Kind != KindToolCall || len(b.Nested) == 0 {
			continue
		}
		for _, n := range b.Nested {
			out = append(out, NormalizedBlock{
				Kind:        KindToolCall,
				Name:        n.Name,
				Args:        n.Args,
				SourceIndex: b.SourceIndex,
				HasSource:   b.HasSource,
			})
		}
	}
	return out
}
