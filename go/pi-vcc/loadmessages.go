package pivcc

import (
	"strings"
)

// Ports src/core/load-messages.ts and src/core/lineage.ts.

// LoadedMessages is load-messages.ts LoadedMessages.
type LoadedMessages struct {
	Rendered    []RenderedEntry
	RawMessages []map[string]any
}

// ExtensionMessageOptions configures loading custom_message entries under
// neighbouring #N indices (#77).
type ExtensionMessageOptions struct {
	SkipTypes []string
}

// LoadAllMessages is load-messages.ts loadAllMessages(sessionFile, full, allowedEntryIDs).
func LoadAllMessages(sessionFile string, full bool, allowedEntryIDs map[string]bool) LoadedMessages {
	return LoadAllMessagesWithOptions(sessionFile, full, allowedEntryIDs, nil)
}

// LoadAllMessagesWithOptions loads counted messages and, when extOpts is
// non-nil, extension custom_messages placed under neighbouring #N entries (#77).
func LoadAllMessagesWithOptions(sessionFile string, full bool, allowedEntryIDs map[string]bool, extOpts *ExtensionMessageOptions) LoadedMessages {
	loaded := LoadedMessages{}
	places := newGlobalIndexBuilder()
	waiting := make(map[string]map[string]any)

	pushExtensionMessage := func(entry map[string]any, index int) {
		if shown, ok := RenderExtensionMessage(entry, index, full); ok {
			loaded.Rendered = append(loaded.Rendered, shown)
			loaded.RawMessages = append(loaded.RawMessages, ExtensionMessage(entry))
		}
	}

	_, _ = ForEachJSONLLine(sessionFile, func(line []byte) {
		if len(line) == 0 {
			return
		}
		entry, ok := decodeJSONObject(line)
		if !ok {
			return
		}
		place := places.addPlace(entry)
		id, _ := entry["id"].(string)
		onPath := allowedEntryIDs == nil || allowedEntryIDs[id]

		if !place.HasIndex {
			if extOpts == nil || !onPath {
				return
			}
			customType, _ := entry["customType"].(string)
			if !IsExtensionMessageEntry(entry) || containsStr(extOpts.SkipTypes, customType) {
				return
			}
			if place.HasAfter {
				pushExtensionMessage(entry, place.After)
			} else if id != "" {
				waiting[id] = entry
			}
			return
		}

		for _, wid := range place.Before {
			if held, ok := waiting[wid]; ok {
				delete(waiting, wid)
				pushExtensionMessage(held, place.Index)
			}
		}

		message, _ := entry["message"].(map[string]any)
		if onPath && messageRole(message) != "system" {
			loaded.Rendered = append(loaded.Rendered, RenderMessage(message, place.Index, full))
			loaded.RawMessages = append(loaded.RawMessages, message)
		}
	})
	return loaded
}

// LineageEntryLike is lineage.ts LineageEntryLike: the entry shape the lineage
// helpers need.
type LineageEntryLike map[string]any

// LineageSessionManager is lineage.ts LineageSessionManagerLike.
type LineageSessionManager interface {
	// GetBranch is the active conversation path, oldest first.
	GetBranch() ([]LineageEntryLike, error)
	// GetEntries is every entry of the session, in file order.
	GetEntries() ([]LineageEntryLike, error)
}

// GetActiveLineageEntryIDs is lineage.ts getActiveLineageEntryIds(): the ids on
// the active path, falling back to every entry's id, then to empty.
func GetActiveLineageEntryIDs(manager LineageSessionManager) map[string]bool {
	if manager != nil {
		if branch, err := manager.GetBranch(); err == nil && len(branch) > 0 {
			out := make(map[string]bool, len(branch))
			for _, entry := range branch {
				if id, ok := entry["id"].(string); ok && id != "" {
					out[id] = true
				}
			}
			return out
		}
		if all, err := manager.GetEntries(); err == nil {
			out := make(map[string]bool, len(all))
			for _, entry := range all {
				if id, ok := entry["id"].(string); ok && id != "" {
					out[id] = true
				}
			}
			return out
		}
	}
	return map[string]bool{}
}

var _ = strings.Join
