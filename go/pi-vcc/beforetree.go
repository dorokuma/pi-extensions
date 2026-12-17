package pivcc

import sdk "github.com/Pi-in-Go/PiG/extensions/sdk"

// Ports src/hooks/before-tree.ts (#36): VCC branch summaries for /tree.

// RegisterBeforeTreeHook registers the session_before_tree handler so plain
// /tree Summarize runs use the VCC algorithm with no model call.
func RegisterBeforeTreeHook(ext *sdk.Extension) {
	ext.OnEvent(sdk.EventSessionBeforeTree, func(ctx sdk.Context, data map[string]any) (any, error) {
		return handleSessionBeforeTree(ctx, data), nil
	})
}

func handleSessionBeforeTree(ctx sdk.Context, data map[string]any) any {
	preparation, _ := data["preparation"].(map[string]any)
	if preparation == nil {
		return nil
	}
	userWantsSummary, _ := preparation["userWantsSummary"].(bool)
	if !userWantsSummary {
		return nil
	}
	if ci, hasCI := preparation["customInstructions"]; hasCI && ci != nil {
		return nil
	}
	if replace, _ := preparation["replaceInstructions"].(bool); replace {
		return nil
	}
	entriesToSummarize := entrySliceField(preparation, "entriesToSummarize")
	if len(entriesToSummarize) == 0 {
		return nil
	}
	settings := LoadSettingsDefault()
	if !settings.SummarizeBranches {
		return nil
	}
	if ctx.Done() != nil {
		select {
		case <-ctx.Done():
			return map[string]any{"cancel": true}
		default:
		}
	}

	// A compaction pi-vcc wrote is merged as the compaction hook merges it:
	// its sections are the previous summary, and only the messages it does not
	// cover (from its firstKeptEntryId) are summarized again. Any other
	// compaction summary stays in the input below as context.
	var previousSummary string
	var hasPreviousSummary bool
	for i := len(entriesToSummarize) - 1; i >= 0; i-- {
		entry := entriesToSummarize[i]
		if entryField(entry, "type") != "compaction" {
			continue
		}
		if details, ok := entry["details"].(map[string]any); ok {
			if compactor, _ := details["compactor"].(string); compactor == CompactionDetailsCompactor {
				previousSummary, _ = entry["summary"].(string)
				hasPreviousSummary = true
			}
		}
		break
	}

	var entries []EntryWithMessage
	if hasPreviousSummary {
		entries = CollectLiveMessages(entriesToSummarize)
	} else {
		entries = projectEntriesForTree(entriesToSummarize)
	}

	globalIndexByID := globalIndexFor(ctx)
	convertedMessages := make([]map[string]any, 0, len(entries))
	sourceIndices := make([]int, 0, len(entries))
	for _, item := range entries {
		if isSkippedCustom(item.Message, settings.SkipCustomTypes) {
			continue
		}
		converted := toLlmSafe(item.Message)
		if len(converted) == 0 {
			continue
		}
		convertedMessages = append(convertedMessages, summarizerInputMessage(item.Message, converted[0]))
		sourceIndices = append(sourceIndices, lookupGlobalIndex(globalIndexByID, item.EntryID))
	}

	summary := CompileRanked(RankedCompileInput{
		CompileInput: CompileInput{
			Messages:           convertedMessages,
			SourceIndices:      sourceIndices,
			HasPreviousSummary: hasPreviousSummary,
			PreviousSummary:    previousSummary,
			TrackCommands:      settings.TrackCommands,
			OriginalTask:       rootOriginalTaskFor(previousSummary, entriesToSummarize, settings.SkipCustomTypes, globalIndexByID),
		},
		Ranking: &BriefRankingOptions{
			MaxBriefChars: 1100 * DefaultCharsPerToken,
		},
	})
	if summary == "" {
		summary = "No content to summarize."
	}
	return map[string]any{
		"summary": map[string]any{
			"summary": summary,
		},
	}
}

func projectEntriesForTree(entriesToSummarize []map[string]any) []EntryWithMessage {
	edits := collectContextEdits(entriesToSummarize)
	out := make([]EntryWithMessage, 0, len(entriesToSummarize))
	for _, entry := range entriesToSummarize {
		id := entryField(entry, "id")
		if edit, ok := edits[id]; ok && edit.omit {
			continue
		}
		kind := entryField(entry, "type")
		if kind == "compaction" {
			summary, _ := entry["summary"].(string)
			msg := map[string]any{
				"role":         "compactionSummary",
				"summary":      summary,
				"tokensBefore": entry["tokensBefore"],
			}
			if ts := prefixTimestamp(entry); ts != nil {
				msg["timestamp"] = ts
			}
			out = append(out, EntryWithMessage{EntryID: id, Type: kind, Message: msg})
			continue
		}
		msg := toLiveMessage(entry)
		if msg == nil {
			continue
		}
		if edit, ok := edits[id]; ok {
			msg = applyContextEditToMessage(msg, edit)
			if msg == nil {
				continue
			}
		}
		out = append(out, EntryWithMessage{EntryID: id, Type: kind, Message: msg})
	}
	return out
}

func entrySliceField(object map[string]any, key string) []map[string]any {
	rawList, _ := object[key].([]any)
	out := make([]map[string]any, 0, len(rawList))
	for _, raw := range rawList {
		if entry, ok := raw.(map[string]any); ok {
			out = append(out, entry)
		}
	}
	return out
}
