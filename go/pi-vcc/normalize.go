package pivcc

import "fmt"

// Ports src/core/normalize.ts: pi messages -> NormalizedBlocks.
//
// A message is the flat role-discriminated JSON object the wire carries, so the
// port reads it as a map exactly as the TS original reads its `message` object.

type callPartKey struct {
	msgIdx  int
	partIdx int
}

// nestedByCallPart pairs each assistant toolCall part with nestedCalls from
// its matching toolResult before the next assistant message (#74).
func nestedByCallPart(messages []map[string]any) map[callPartKey][]NestedCall {
	byPart := make(map[callPartKey][]NestedCall)
	for i := 0; i < len(messages); i++ {
		msg := messages[i]
		if messageRole(msg) != "assistant" {
			continue
		}
		parts, isArray := msg["content"].([]any)
		if !isArray {
			continue
		}
		open := make(map[string]callPartKey)
		for partIdx, rawPart := range parts {
			part, isObject := rawPart.(map[string]any)
			if !isObject {
				continue
			}
			if kind, _ := part["type"].(string); kind == "toolCall" {
				if id, ok := part["id"].(string); ok {
					open[id] = callPartKey{msgIdx: i, partIdx: partIdx}
				}
			}
		}
		for j := i + 1; j < len(messages) && len(open) > 0; j++ {
			res := messages[j]
			role := messageRole(res)
			if role == "assistant" {
				break
			}
			if role != "toolResult" {
				continue
			}
			callID, _ := res["toolCallId"].(string)
			key, ok := open[callID]
			if !ok {
				continue
			}
			if nested := NestedCallsOf(res); len(nested) > 0 {
				byPart[key] = nested
			}
			delete(open, callID)
		}
	}
	return byPart
}

// normalizeOne is normalize.ts normalizeOne(). msgPos is the index in messages;
// msgIndex/hasIndex are the entry's session-global index.
func normalizeOne(msg map[string]any, msgPos int, msgIndex int, hasIndex bool, nestedByPart map[callPartKey][]NestedCall) []NormalizedBlock {
	role, _ := msg["role"].(string)

	switch role {
	case "user":
		blocks := make([]NormalizedBlock, 0, 2)
		text := Sanitize(TextOf(msg["content"]))
		// normalize.ts: `injected === true` marks an extension custom_message
		// that convertToLlm turned into a user message (hooks/before-compact.ts).
		injected, _ := msg["injected"].(bool)
		if text != "" {
			blocks = append(blocks, userBlockInjected(text, msgIndex, hasIndex, injected))
		}
		if content, ok := msg["content"].([]any); ok {
			for _, rawPart := range content {
				part, isObject := rawPart.(map[string]any)
				if !isObject {
					continue
				}
				if kind, _ := part["type"].(string); kind == "image" {
					mimeType, _ := part["mimeType"].(string)
					blocks = append(blocks, userBlock("[image: "+mimeType+"]", msgIndex, hasIndex))
				}
			}
		}
		if len(blocks) > 0 {
			return blocks
		}
		return []NormalizedBlock{userBlock("", msgIndex, hasIndex)}

	case "bashExecution":
		command, _ := msg["command"].(string)
		output, _ := msg["output"].(string)
		block := NormalizedBlock{
			Kind:        KindBash,
			Command:     command,
			Output:      output,
			SourceIndex: msgIndex,
			HasSource:   hasIndex,
		}
		// TS keeps `exitCode: number | undefined`; a JSON null decodes to nil
		// and is `undefined` there.
		if exit, ok := msg["exitCode"].(float64); ok {
			block.ExitCode = int(exit)
			block.HasExit = true
		} else if exit, ok := msg["exitCode"].(int); ok {
			block.ExitCode = exit
			block.HasExit = true
		}
		if cancelled, _ := msg["cancelled"].(bool); cancelled {
			block.Cancelled = true
		}
		return []NormalizedBlock{block}

	case "toolResult":
		toolName, _ := msg["toolName"].(string)
		block := NormalizedBlock{
			Kind:        KindToolResult,
			Name:        toolName,
			Text:        Sanitize(TextOf(msg["content"])),
			SourceIndex: msgIndex,
			HasSource:   hasIndex,
		}
		if id, _ := msg["toolCallId"].(string); id != "" {
			block.ToolCallID = id
		}
		if isError, _ := msg["isError"].(bool); isError {
			block.IsError = true
		}
		if details, _ := msg["details"].(map[string]any); details != nil {
			if code, hasCode := exitCodeField(details, "exitCode"); hasCode {
				block.ExitCode = code
				block.HasExit = true
			}
		}
		if nested := NestedCallsOf(msg); len(nested) > 0 {
			block.Nested = nested
		}
		return []NormalizedBlock{block}

	case "assistant":
		content, present := msg["content"]
		if !present || content == nil {
			return nil
		}
		if text, isString := content.(string); isString {
			return []NormalizedBlock{{
				Kind:        KindAssistant,
				Text:        Sanitize(text),
				SourceIndex: msgIndex,
				HasSource:   hasIndex,
			}}
		}
		parts, isArray := content.([]any)
		if !isArray {
			return nil
		}
		blocks := make([]NormalizedBlock, 0, len(parts))
		for partIdx, rawPart := range parts {
			part, isObject := rawPart.(map[string]any)
			if !isObject {
				continue
			}
			switch kind, _ := part["type"].(string); kind {
			case "text":
				text, _ := part["text"].(string)
				blocks = append(blocks, NormalizedBlock{
					Kind:        KindAssistant,
					Text:        Sanitize(text),
					SourceIndex: msgIndex,
					HasSource:   hasIndex,
				})
			case "toolCall":
				name, _ := part["name"].(string)
				args, _ := part["arguments"].(map[string]any)
				nested := nestedByPart[callPartKey{msgIdx: msgPos, partIdx: partIdx}]
				block := NormalizedBlock{
					Kind:        KindToolCall,
					Name:        name,
					Args:        args,
					SourceIndex: msgIndex,
					HasSource:   hasIndex,
					Nested:      nested,
				}
				if id, _ := part["id"].(string); id != "" {
					block.ToolCallID = id
				}
				blocks = append(blocks, block)
			}
		}
		return blocks
	}
	return nil
}

// Normalize is normalize.ts normalize(): every message expanded into blocks.
func Normalize(messages []map[string]any, sourceIndices []int) []NormalizedBlock {
	nestedByPart := nestedByCallPart(messages)
	out := make([]NormalizedBlock, 0, len(messages))
	for i, msg := range messages {
		index := i
		hasIndex := true
		if sourceIndices != nil {
			if i < len(sourceIndices) {
				index = sourceIndices[i]
				hasIndex = index >= 0
			} else {
				hasIndex = false
			}
		}
		out = append(out, normalizeOne(msg, i, index, hasIndex, nestedByPart)...)
	}
	return out
}

// messageRole reads a message's role, which every message needs.
func messageRole(msg map[string]any) string {
	role, _ := msg["role"].(string)
	return role
}

var _ = fmt.Sprintf
