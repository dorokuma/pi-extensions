package pivcc

// Ports src/core/global-indices.ts: the single definition of the `#N` index
// space shared by the summary refs and recall (#77 extension message placement).

// RecallCommandType is global-indices.ts RECALL_COMMAND_TYPE: the customType
// posted by /pi-vcc-recall.
const RecallCommandType = "vcc-recall"

// IsCountedMessageEntry is global-indices.ts isCountedMessageEntry(): the
// entries the global `#N` index counts.
func IsCountedMessageEntry(entry map[string]any) bool {
	if entry == nil {
		return false
	}
	kind, _ := entry["type"].(string)
	return kind == "message" && entry["message"] != nil
}

// IsExtensionMessageEntry is global-indices.ts isExtensionMessageEntry(): a
// custom_message added by an extension (excluding /pi-vcc-recall output).
func IsExtensionMessageEntry(entry map[string]any) bool {
	if entry == nil {
		return false
	}
	kind, _ := entry["type"].(string)
	ct, _ := entry["customType"].(string)
	return kind == "custom_message" && ct != RecallCommandType
}

// EntryPlace is global-indices.ts EntryPlace: where one entry sits in `#N`.
type EntryPlace struct {
	Index    int
	HasIndex bool
	After    int
	HasAfter bool
	Before   []string
}

type globalIndexBuilder struct {
	byID         map[string]int
	ambiguous    map[string]bool
	shownAt      map[string]int
	seen         map[string]bool
	waiting      map[string][]string
	placed       map[string]bool
	messageIndex int
}

func newGlobalIndexBuilder() *globalIndexBuilder {
	return &globalIndexBuilder{
		byID:      make(map[string]int),
		ambiguous: make(map[string]bool),
		shownAt:   make(map[string]int),
		seen:      make(map[string]bool),
		waiting:   make(map[string][]string),
		placed:    make(map[string]bool),
	}
}

func usableEntryID(entry map[string]any) string {
	id, _ := entry["id"].(string)
	return id
}

func (b *globalIndexBuilder) setRef(id string, index int) {
	if _, present := b.byID[id]; present || b.ambiguous[id] {
		delete(b.byID, id)
		b.ambiguous[id] = true
		return
	}
	b.byID[id] = index
}

func (b *globalIndexBuilder) setShownAt(id string, index int, hasIndex bool) {
	if id == "" {
		return
	}
	if b.seen[id] {
		delete(b.shownAt, id)
		return
	}
	b.seen[id] = true
	if hasIndex {
		b.shownAt[id] = index
	}
}

func (b *globalIndexBuilder) wait(id string, repeated bool, ids []string) {
	if id == "" {
		return
	}
	if repeated {
		delete(b.waiting, id)
	} else if len(ids) > 0 {
		b.waiting[id] = ids
	}
}

func (b *globalIndexBuilder) addPlace(entry map[string]any) EntryPlace {
	id := usableEntryID(entry)
	parentID, _ := entry["parentId"].(string)
	var parentAt int
	var hasParentAt bool
	var carried []string
	if parentID != "" {
		parentAt, hasParentAt = b.shownAt[parentID]
		carried = b.waiting[parentID]
	}
	repeated := id != "" && b.seen[id]

	if !IsCountedMessageEntry(entry) {
		b.setShownAt(id, parentAt, hasParentAt)
		own := ""
		if id != "" && IsExtensionMessageEntry(entry) {
			own = id
		}
		if hasParentAt {
			if own != "" {
				b.setRef(own, parentAt)
			}
			return EntryPlace{After: parentAt, HasAfter: true}
		}
		if own != "" && repeated {
			delete(b.byID, own)
			b.ambiguous[own] = true
		}
		nextCarried := carried
		if own != "" {
			nextCarried = make([]string, len(carried)+1)
			copy(nextCarried, carried)
			nextCarried[len(carried)] = own
		}
		b.wait(id, repeated, nextCarried)
		return EntryPlace{}
	}

	index := b.messageIndex
	b.messageIndex++
	if id != "" {
		b.setRef(id, index)
	}
	message, _ := entry["message"].(map[string]any)
	if messageRole(message) == "system" {
		b.setShownAt(id, parentAt, hasParentAt)
		if !hasParentAt {
			b.wait(id, repeated, carried)
		}
		return EntryPlace{Index: index, HasIndex: true}
	}
	b.setShownAt(id, index, true)
	var before []string
	for _, x := range carried {
		if b.placed[x] || b.ambiguous[x] {
			continue
		}
		b.placed[x] = true
		b.setRef(x, index)
		before = append(before, x)
	}
	return EntryPlace{Index: index, HasIndex: true, Before: before}
}

func (b *globalIndexBuilder) add(entry map[string]any) {
	b.addPlace(entry)
}

func (b *globalIndexBuilder) result() map[string]int {
	out := make(map[string]int, len(b.byID))
	for id, index := range b.byID {
		out[id] = index
	}
	return out
}

// BuildGlobalIndexByID is global-indices.ts buildGlobalIndexById().
func BuildGlobalIndexByID(entries []map[string]any) map[string]int {
	builder := newGlobalIndexBuilder()
	for _, entry := range entries {
		builder.add(entry)
	}
	return builder.result()
}

// LoadGlobalIndexByID is global-indices.ts loadGlobalIndexById().
func LoadGlobalIndexByID(sessionFile string) map[string]int {
	builder := newGlobalIndexBuilder()
	found, err := ForEachJSONLLine(sessionFile, func(line []byte) {
		if len(line) == 0 {
			return
		}
		entry, ok := decodeJSONObject(line)
		if !ok {
			return
		}
		builder.add(entry)
	})
	if err != nil || !found {
		return nil
	}
	return builder.result()
}
