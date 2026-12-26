package pivcc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// Ports the pure decision logic of src/hooks/before-compact.ts: cut selection,
// tail budgeting, smart keep-tail, auto-continue gating and the stats strings.
// The extension-facing wiring lives in extension.go.

// CompactionStats is before-compact.ts CompactionStats.
type CompactionStats struct {
	Summarized               int              `json:"summarized"`
	Kept                     int              `json:"kept"`
	KeptUserTurns            int              `json:"keptUserTurns"`
	TotalUserTurns           int              `json:"totalUserTurns"`
	RequestedKeepUserTurns   int              `json:"requestedKeepUserTurns"`
	KeepUserTurnsExplicit    bool             `json:"keepUserTurnsExplicit"`
	KeepFallbackToCompactAll bool             `json:"keepFallbackToCompactAll"`
	BudgetCut                string           `json:"budgetCut,omitempty"`
	KeptTokensEst            int              `json:"keptTokensEst"`
	SmartKeepAdjusted        bool             `json:"smartKeepAdjusted,omitempty"`
	SmartFromKeep            int              `json:"smartFromKeep,omitempty"`
	Reason                   CompactionReason `json:"reason,omitempty"`
	WillRetry                bool             `json:"willRetry,omitempty"`
}

// BudgetCutKind is before-compact.ts BudgetCutKind.
type BudgetCutKind string

const (
	// BudgetCutNoAnchor is a budget cut with no user-turn anchor.
	BudgetCutNoAnchor BudgetCutKind = "no_anchor"
	// BudgetCutOversizedTail is a budget cut because the kept tail was oversized.
	BudgetCutOversizedTail BudgetCutKind = "oversized_tail"
)

// OVERSIZED_TAIL_FACTOR is before-compact.ts OVERSIZED_TAIL_FACTOR.
const OversizedTailFactor = 2.5

// Smart tail thresholds (before-compact.ts MIN/MAX_SMART_TAIL_TOKENS).
const (
	MinSmartTailTokens = 5000
	MaxSmartTailTokens = 25000
)

// Adaptive tail budget constants (v0.3.0): a 128k-class window keeps a much
// smaller tail so a compaction does not immediately re-trigger.
const (
	CompactWindowThresholdTokens = 160000
	CompactOversizedTailFactor   = 1.5
	MinAdaptiveTailTokens        = 4000
)

// TailBudgetPolicy is the resolved tail-budget policy for one compaction.
type TailBudgetPolicy struct {
	MinTokens       int
	MaxTokens       int
	OversizedFactor float64
	ContextWindow   int
}

// ResolveTailBudgetPolicy derives the tail budget from the model's context
// window and any explicit settings override. 200k/1M and unknown windows keep
// the historical 25000 * 2.5 budget; 128k-class windows (<= 160000) drop to
// clamp(window/8, 4000, 25000) with a 1.5 oversized factor.
func ResolveTailBudgetPolicy(contextWindow int, settings PiVccSettings) TailBudgetPolicy {
	maxTokens := MaxSmartTailTokens
	switch {
	case settings.MaxSmartTailTokens > 0:
		maxTokens = settings.MaxSmartTailTokens
	case contextWindow > 0:
		maxTokens = clampInt(contextWindow/8, MinAdaptiveTailTokens, MaxSmartTailTokens)
	}
	minTokens := MinSmartTailTokens
	if maxTokens/2 < minTokens {
		minTokens = maxTokens / 2
	}
	factor := OversizedTailFactor
	switch {
	case settings.OversizedTailFactor > 0:
		factor = settings.OversizedTailFactor
	case (contextWindow > 0 && contextWindow <= CompactWindowThresholdTokens) || maxTokens <= 18000:
		factor = CompactOversizedTailFactor
	}
	return TailBudgetPolicy{
		MinTokens:       minTokens,
		MaxTokens:       maxTokens,
		OversizedFactor: factor,
		ContextWindow:   contextWindow,
	}
}

// AutoContinueCustomType is before-compact.ts AUTO_CONTINUE_CUSTOM_TYPE.
const AutoContinueCustomType = "pi-vcc-auto-continue"

// OwnCutCancelReason is before-compact.ts OwnCutCancelReason.
type OwnCutCancelReason string

const (
	// CancelNoLiveMessages means the live window holds nothing renderable.
	CancelNoLiveMessages OwnCutCancelReason = "no_live_messages"
	// CancelTooFewLiveMessages means there are two or fewer live messages.
	CancelTooFewLiveMessages OwnCutCancelReason = "too_few_live_messages"
)

// EntryWithMessage is before-compact.ts EntryWithMessage: one live entry and its
// agent message.
type EntryWithMessage struct {
	EntryID string
	Type    string
	Message map[string]any
}

// OwnCutResult is before-compact.ts OwnCutResult.
type OwnCutResult struct {
	OK bool
	// Reason is why the cut was cancelled (OK false).
	Reason OwnCutCancelReason
	// Messages are the messages to summarize.
	Messages []map[string]any
	// SelectedIDs are the entry ids parallel to Messages.
	SelectedIDs []string
	// FirstKeptEntryID is the id of the first kept entry ("" = compact all).
	FirstKeptEntryID         string
	CompactAll               bool
	KeptUserTurns            int
	TotalUserTurns           int
	RequestedKeepUserTurns   int
	KeepFallbackToCompactAll bool
	BudgetCut                BudgetCutKind
}

// formatTokens is before-compact.ts formatTokens(): "1.2k" above 999.
func formatTokens(n int) string {
	if n >= 1000 {
		return jsFixed1(float64(n)/1000) + "k"
	}
	return jsNumberString(float64(n))
}

// FormatCompactionStats is before-compact.ts formatCompactionStats().
func FormatCompactionStats(stats CompactionStats) string {
	if stats.BudgetCut != "" {
		reason := "oversized tail"
		if stats.BudgetCut == string(BudgetCutNoAnchor) {
			reason = "no user anchor"
		}
		return "pi-vcc: kept ~" + formatTokens(stats.KeptTokensEst) + " tok tail (mid-turn cut, " + reason +
			"), summarized " + jsNumberString(float64(stats.Summarized)) + "."
	}
	notes := []string{"summarized " + jsNumberString(float64(stats.Summarized))}
	if stats.SmartKeepAdjusted {
		notes = append(notes, "smart-keep")
	}
	return "pi-vcc: kept " + jsNumberString(float64(stats.KeptUserTurns)) + "/" +
		jsNumberString(float64(stats.TotalUserTurns)) + " turns, ~" + formatTokens(stats.KeptTokensEst) + " tok (" +
		strings.Join(notes, ", ") + ")."
}

// ReadCompactionEventContext is before-compact.ts readCompactionEventContext():
// the event's reason and willRetry.
func ReadCompactionEventContext(event map[string]any) (CompactionReason, bool) {
	var reason CompactionReason
	if text, ok := event["reason"].(string); ok {
		switch text {
		case "manual", "threshold", "overflow":
			reason = CompactionReason(text)
		}
	}
	willRetry, _ := event["willRetry"].(bool)
	return reason, willRetry
}

// ParsedCompactionInstructions is before-compact.ts parseCompactionInstructions().
type ParsedCompactionInstructions struct {
	IsPiVcc               bool
	KeepUserTurns         int
	KeepUserTurnsExplicit bool
	FollowUpPrompt        string
	HasFollowUpPrompt     bool
}

// ParseCompactionInstructions is before-compact.ts parseCompactionInstructions().
func ParseCompactionInstructions(customInstructions string) ParsedCompactionInstructions {
	trimmed := jsTrimSpace(customInstructions)
	if trimmed == PiVccCompactInstruction {
		return ParsedCompactionInstructions{IsPiVcc: true, KeepUserTurns: 1}
	}
	keepPrefix := PiVccCompactInstruction + " "
	if strings.HasPrefix(trimmed, keepPrefix) {
		parsed := ParseKeepAndPrompt(trimmed[len(keepPrefix):])
		out := ParsedCompactionInstructions{IsPiVcc: true, KeepUserTurns: 1}
		if parsed.HasKeepUserTurns {
			out.KeepUserTurns = parsed.KeepUserTurns
		}
		out.KeepUserTurnsExplicit = parsed.KeepUserTurnsExplicit
		return out
	}
	parsed := ParseKeepAndPrompt(customInstructions)
	out := ParsedCompactionInstructions{KeepUserTurns: 1}
	if parsed.HasKeepUserTurns {
		out.KeepUserTurns = parsed.KeepUserTurns
	}
	out.KeepUserTurnsExplicit = parsed.KeepUserTurnsExplicit
	if parsed.FollowUpPrompt != "" {
		out.FollowUpPrompt = parsed.FollowUpPrompt
		out.HasFollowUpPrompt = true
	}
	return out
}

// NormalizeKeepUserTurns is before-compact.ts normalizeKeepUserTurns(): a
// non-finite or negative request becomes 0.
func NormalizeKeepUserTurns(keepUserTurns int) int {
	if keepUserTurns < 0 {
		return 0
	}
	return keepUserTurns
}

// entryField reads an entry's string field.
func entryField(entry map[string]any, key string) string {
	text, _ := entry[key].(string)
	return text
}

// isSkippedCustom is before-compact.ts isSkippedCustom(): a custom_message the
// user listed in skipCustomTypes.
func isSkippedCustom(message map[string]any, skipCustomTypes []string) bool {
	if messageRole(message) != "custom" {
		return false
	}
	customType, _ := message["customType"].(string)
	for _, skipped := range skipCustomTypes {
		if skipped == customType {
			return true
		}
	}
	return false
}

// toLlmSafe is before-compact.ts toLlmSafe(): convertToLlm for one message, as
// the summarizer input path runs it. A message it drops yields nothing.
func toLlmSafe(message map[string]any) []map[string]any {
	if message == nil {
		return nil
	}
	return sdk.ConvertToLlm([]map[string]any{message})
}

// summarizerInputMessage is summary-messages.ts toSummaryMessage()'s conversion:
// convertToLlm turns custom_message, branchSummary, compactionSummary and
// bashExecution into plain user messages. Keep `!cmd` (bashExecution) intact
// for the brief transcript, and mark custom / branchSummary / compactionSummary
// injected so [User Messages] reads only what the user wrote (#67).
func summarizerInputMessage(message, converted map[string]any) map[string]any {
	switch messageRole(message) {
	case "bashExecution":
		return message
	case "custom", "branchSummary", "compactionSummary":
		out := make(map[string]any, len(converted)+1)
		for key, value := range converted {
			out[key] = value
		}
		out["injected"] = true
		return out
	}
	return converted
}

// prefixHasRenderableContent is before-compact.ts prefixHasRenderableContent():
// whether the prefix contributes at least one block after the skipCustomTypes
// filter, convertToLlm and normalize.
func prefixHasRenderableContent(prefix []EntryWithMessage, skipCustomTypes []string) bool {
	messages := make([]map[string]any, 0, len(prefix))
	for _, item := range prefix {
		if isSkippedCustom(item.Message, skipCustomTypes) {
			continue
		}
		messages = append(messages, toLlmSafe(item.Message)...)
	}
	return len(Normalize(messages, nil)) > 0
}

// toLiveMessage is before-compact.ts toLiveMessage(): a non-message entry that
// carries LLM-context text becomes its agent-message form.
func toLiveMessage(entry map[string]any) map[string]any {
	kind := entryField(entry, "type")
	if kind == "message" {
		message, ok := entry["message"].(map[string]any)
		if !ok || message == nil {
			return nil
		}
		return message
	}
	if kind == "custom_message" {
		out := map[string]any{
			"role":       "custom",
			"customType": entry["customType"],
			"content":    entry["content"],
			"display":    entry["display"],
			"details":    entry["details"],
		}
		if timestamp := prefixTimestamp(entry); timestamp != nil {
			out["timestamp"] = timestamp
		}
		return out
	}
	if kind == "branch_summary" {
		out := map[string]any{
			"role":    "branchSummary",
			"summary": entry["summary"],
			"fromId":  entry["fromId"],
		}
		if timestamp := prefixTimestamp(entry); timestamp != nil {
			out["timestamp"] = timestamp
		}
		return out
	}
	return nil
}

// prefixTimestamp is `new Date(entry.timestamp).getTime()` for a present value.
func prefixTimestamp(entry map[string]any) any {
	value, present := entry["timestamp"]
	if !present || value == nil {
		return nil
	}
	return value
}

// contextEditSpec is the latest context_edit for one targetId.
// omit is true when replacement is JSON null (PiG/Pi: drop from model context).
// content is replacement.content when the edit rewrites the target.
type contextEditSpec struct {
	omit    bool
	content any
	has     bool
}

// collectContextEdits walks branch entries in order; later edits for the same
// targetId win (session-manager.ts buildSessionProjection edits Map).
func collectContextEdits(branchEntries []map[string]any) map[string]contextEditSpec {
	edits := map[string]contextEditSpec{}
	for _, entry := range branchEntries {
		if entryField(entry, "type") != "context_edit" {
			continue
		}
		targetID := entryField(entry, "targetId")
		if targetID == "" {
			continue
		}
		replacement, present := entry["replacement"]
		if !present || replacement == nil {
			edits[targetID] = contextEditSpec{omit: true, has: true}
			continue
		}
		replObj, ok := replacement.(map[string]any)
		if !ok || replObj == nil {
			edits[targetID] = contextEditSpec{omit: true, has: true}
			continue
		}
		edits[targetID] = contextEditSpec{content: replObj["content"], has: true}
	}
	return edits
}

// applyContextEditToMessage is session-manager.ts projectContextEntry /
// applyContextEditReplacement for the roles CollectLiveMessages surfaces.
// A null replacement yields nil (omit). The returned map is a shallow copy
// so the source entry's message is left unchanged.
func applyContextEditToMessage(message map[string]any, edit contextEditSpec) map[string]any {
	if !edit.has {
		return message
	}
	if edit.omit {
		return nil
	}
	role, _ := message["role"].(string)
	content := edit.content
	switch role {
	case "user", "custom":
		// replacement.content used as-is
	case "assistant", "toolResult":
		if text, ok := content.(string); ok {
			content = []any{map[string]any{"type": "text", "text": text}}
		}
	default:
		return message
	}
	out := make(map[string]any, len(message)+1)
	for k, v := range message {
		out[k] = v
	}
	out["content"] = content
	return out
}

// appendLiveMessage converts entry to a live EntryWithMessage, applying any
// context_edit for its id. Compaction and non-message entries yield nothing.
func appendLiveMessage(live []EntryWithMessage, entry map[string]any, edits map[string]contextEditSpec) []EntryWithMessage {
	if entryField(entry, "type") == "compaction" {
		return live
	}
	id := entryField(entry, "id")
	if edit, ok := edits[id]; ok && edit.omit {
		return live
	}
	message := toLiveMessage(entry)
	if message == nil {
		return live
	}
	if edit, ok := edits[id]; ok {
		message = applyContextEditToMessage(message, edit)
		if message == nil {
			return live
		}
	}
	return append(live, EntryWithMessage{EntryID: id, Type: entryField(entry, "type"), Message: message})
}

// CollectLiveMessages is before-compact.ts collectLiveMessages(): the entries of
// the live window, with the orphan-recovery rule for a missing firstKeptEntryId.
//
// When the branch holds context_edit entries, Pi's buildSessionProjection would
// apply them; the extension subprocess has SessionManager.BuildSessionProjection
// only for the live host session, not for an arbitrary branchEntries slice, so
// this port applies the same jsonl semantics locally (targetId omit/replace).
func CollectLiveMessages(branchEntries []map[string]any) []EntryWithMessage {
	edits := collectContextEdits(branchEntries)

	lastCompactionIdx := -1
	lastKeptID := ""
	for i := len(branchEntries) - 1; i >= 0; i-- {
		if entryField(branchEntries[i], "type") == "compaction" {
			lastCompactionIdx = i
			lastKeptID = entryField(branchEntries[i], "firstKeptEntryId")
			break
		}
	}

	hasPriorCompaction := lastCompactionIdx >= 0
	hasValidKeptID := lastKeptID != ""
	if hasValidKeptID {
		found := false
		for _, entry := range branchEntries {
			if entryField(entry, "id") == lastKeptID {
				found = true
				break
			}
		}
		hasValidKeptID = found
	}
	orphanRecovery := hasPriorCompaction && !hasValidKeptID

	live := make([]EntryWithMessage, 0, len(branchEntries))
	if orphanRecovery {
		for i := lastCompactionIdx + 1; i < len(branchEntries); i++ {
			live = appendLiveMessage(live, branchEntries[i], edits)
		}
		return live
	}

	foundKept := lastKeptID == ""
	for _, entry := range branchEntries {
		if !foundKept && entryField(entry, "id") == lastKeptID {
			foundKept = true
		}
		if !foundKept {
			continue
		}
		live = appendLiveMessage(live, entry, edits)
	}
	return live
}

// userIndicesOf is the `role === "user"` position scan.
func userIndicesOf(live []EntryWithMessage) []int {
	out := make([]int, 0, len(live))
	for i, item := range live {
		if messageRole(item.Message) == "user" {
			out = append(out, i)
		}
	}
	return out
}

// messagesOf maps the live window's agent messages.
func messagesOf(live []EntryWithMessage) []map[string]any {
	out := make([]map[string]any, 0, len(live))
	for _, item := range live {
		out = append(out, item.Message)
	}
	return out
}

// idsOf maps the live window's entry ids.
func idsOf(live []EntryWithMessage) []string {
	out := make([]string, 0, len(live))
	for _, item := range live {
		out = append(out, item.EntryID)
	}
	return out
}

// BuildOwnCut is before-compact.ts buildOwnCut(): the cut pi-vcc makes itself,
// so it can summarize a window pi's own cut would leave empty.
func BuildOwnCut(branchEntries []map[string]any, keepUserTurns int, skipCustomTypes []string) OwnCutResult {
	normalizedKeep := NormalizeKeepUserTurns(keepUserTurns)
	live := CollectLiveMessages(branchEntries)

	if len(live) == 0 {
		return OwnCutResult{Reason: CancelNoLiveMessages}
	}
	if len(live) <= 2 {
		return OwnCutResult{Reason: CancelTooFewLiveMessages}
	}
	// A window with nothing renderable compiles to "" whichever cut is chosen,
	// so treat it as nothing to compact.
	if !prefixHasRenderableContent(live, skipCustomTypes) {
		return OwnCutResult{Reason: CancelNoLiveMessages}
	}

	userIndices := userIndicesOf(live)
	compactAll := func(fallback bool) OwnCutResult {
		return OwnCutResult{
			OK:                       true,
			Messages:                 messagesOf(live),
			SelectedIDs:              idsOf(live),
			FirstKeptEntryID:         "",
			CompactAll:               true,
			KeptUserTurns:            0,
			TotalUserTurns:           len(userIndices),
			RequestedKeepUserTurns:   normalizedKeep,
			KeepFallbackToCompactAll: fallback,
		}
	}

	if normalizedKeep <= 0 {
		return compactAll(false)
	}

	targetUserIdx := len(userIndices) - normalizedKeep
	cutIdx := -1
	if targetUserIdx >= 0 {
		cutIdx = userIndices[targetUserIdx]
	}
	if cutIdx <= 0 {
		return compactAll(true)
	}
	if !prefixHasRenderableContent(live[:cutIdx], skipCustomTypes) {
		return compactAll(true)
	}

	return OwnCutResult{
		OK:                       true,
		Messages:                 messagesOf(live[:cutIdx]),
		SelectedIDs:              idsOf(live[:cutIdx]),
		FirstKeptEntryID:         live[cutIdx].EntryID,
		KeptUserTurns:            len(userIndices) - targetUserIdx,
		TotalUserTurns:           len(userIndices),
		RequestedKeepUserTurns:   normalizedKeep,
		KeepFallbackToCompactAll: false,
	}
}

// FindBudgetCutIndex is before-compact.ts findBudgetCutIndex(): walk the tail
// backwards to the token budget, then snap forward off any toolResult.
func FindBudgetCutIndex(live []EntryWithMessage, maxTokens int, charsPerToken float64) int {
	acc := 0
	crossed := -1
	for i := len(live) - 1; i >= 0; i-- {
		acc += EstimateMessageContentTokens(live[i].Message["content"], charsPerToken)
		if acc >= maxTokens {
			crossed = i
			break
		}
	}
	if crossed < 0 {
		return -1
	}
	start := crossed
	if start < 1 {
		start = 1
	}
	for j := start; j < len(live); j++ {
		if messageRole(live[j].Message) != "toolResult" {
			return j
		}
	}
	return -1
}

// ApplyTailBudgetOptions is before-compact.ts applyTailBudget's options.
type ApplyTailBudgetOptions struct {
	MaxTokens       int
	OversizedFactor float64
	CharsPerToken   float64
	SkipCustomTypes []string
}

// ApplyTailBudget is before-compact.ts applyTailBudget(): rescue default-path
// sessions whose user-turn-anchored tail is absent or oversized.
func ApplyTailBudget(branchEntries []map[string]any, cut OwnCutResult, opts ApplyTailBudgetOptions) OwnCutResult {
	if !cut.OK {
		return cut
	}
	maxTokens := opts.MaxTokens
	if maxTokens == 0 {
		maxTokens = MaxSmartTailTokens
	}
	factor := opts.OversizedFactor
	if factor == 0 {
		factor = OversizedTailFactor
	}
	live := CollectLiveMessages(branchEntries)
	renders := func(idx int) bool {
		if idx < 0 || idx > len(live) {
			return false
		}
		return prefixHasRenderableContent(live[:idx], opts.SkipCustomTypes)
	}
	userCount := func(items []EntryWithMessage) int {
		count := 0
		for _, item := range items {
			if messageRole(item.Message) == "user" {
				count++
			}
		}
		return count
	}

	budgetResult := func(idx int, kind BudgetCutKind) OwnCutResult {
		return OwnCutResult{
			OK:                       true,
			Messages:                 messagesOf(live[:idx]),
			SelectedIDs:              idsOf(live[:idx]),
			FirstKeptEntryID:         live[idx].EntryID,
			CompactAll:               false,
			KeptUserTurns:            userCount(live[idx:]),
			TotalUserTurns:           userCount(live),
			RequestedKeepUserTurns:   cut.RequestedKeepUserTurns,
			KeepFallbackToCompactAll: false,
			BudgetCut:                kind,
		}
	}

	// Case A: no user anchor -> compact-all. Re-cut to a token budget unless
	// the compact-all came from an explicit keep:0.
	if cut.CompactAll {
		if !cut.KeepFallbackToCompactAll {
			return cut
		}
		idx := FindBudgetCutIndex(live, maxTokens, opts.CharsPerToken)
		if idx < 0 || !renders(idx) {
			return cut
		}
		return budgetResult(idx, BudgetCutNoAnchor)
	}

	// Case B: oversized user-boundary tail.
	tailStart := len(cut.Messages)
	tailTokens := 0
	for i := tailStart; i < len(live); i++ {
		tailTokens += EstimateMessageContentTokens(live[i].Message["content"], opts.CharsPerToken)
	}
	if float64(tailTokens) <= float64(maxTokens)*factor {
		return cut
	}
	idx := FindBudgetCutIndex(live, maxTokens, opts.CharsPerToken)
	if idx <= tailStart {
		return cut
	}
	return budgetResult(idx, BudgetCutOversizedTail)
}

// ResolveSmartKeepOptions is before-compact.ts ResolveSmartKeepOptions.
type ResolveSmartKeepOptions struct {
	BranchEntries []map[string]any
	// RequestedKeepUserTurns is the user's keep:N, or -1 when unspecified.
	RequestedKeepUserTurns int
	// Explicit is true when the user typed keep:N.
	Explicit bool
	// SmartKeepTail is the setting toggle.
	SmartKeepTail bool
	// MinTokens and MaxTokens override the thresholds (tests).
	MinTokens     int
	MaxTokens     int
	CharsPerToken float64
}

// ResolveSmartKeepResult is before-compact.ts ResolveSmartKeepResult.
type ResolveSmartKeepResult struct {
	KeepUserTurns int
	SmartAdjusted bool
	FromKeep      int
}

// tailTokensForKeep is before-compact.ts tailTokensForKeep(): the tail's token
// estimate, or ok=false when keep would trigger compact-all or cancel.
func tailTokensForKeep(branchEntries []map[string]any, keepUserTurns int, charsPerToken float64) (int, bool) {
	cut := BuildOwnCut(branchEntries, keepUserTurns, nil)
	if !cut.OK || cut.CompactAll {
		return 0, false
	}
	idx := -1
	for i, entry := range branchEntries {
		if entryField(entry, "id") == cut.FirstKeptEntryID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return 0, false
	}
	chars := 0
	for _, entry := range branchEntries[idx:] {
		if entryField(entry, "type") != "message" {
			continue
		}
		message, _ := entry["message"].(map[string]any)
		var content any
		if message != nil {
			content = message["content"]
		}
		chars += EstimateMessageContentChars(content)
	}
	return EstimateTokensFromChars(float64(chars), charsPerToken), true
}

// ResolveSmartKeepUserTurns is before-compact.ts resolveSmartKeepUserTurns().
func ResolveSmartKeepUserTurns(opts ResolveSmartKeepOptions) ResolveSmartKeepResult {
	minTokens := opts.MinTokens
	if minTokens == 0 {
		minTokens = MinSmartTailTokens
	}
	maxTokens := opts.MaxTokens
	if maxTokens == 0 {
		maxTokens = MaxSmartTailTokens
	}
	baseKeep := opts.RequestedKeepUserTurns
	if baseKeep < 0 {
		baseKeep = 1
	}

	if opts.Explicit || !opts.SmartKeepTail {
		return ResolveSmartKeepResult{KeepUserTurns: baseKeep, FromKeep: baseKeep}
	}

	baseTokens, ok := tailTokensForKeep(opts.BranchEntries, baseKeep, opts.CharsPerToken)
	if !ok || baseTokens > minTokens {
		return ResolveSmartKeepResult{KeepUserTurns: baseKeep, FromKeep: baseKeep}
	}

	baseCut := BuildOwnCut(opts.BranchEntries, baseKeep, nil)
	totalUserTurns := 0
	if baseCut.OK {
		totalUserTurns = baseCut.TotalUserTurns
	}

	selected := baseKeep
	for k := baseKeep + 1; k <= totalUserTurns; k++ {
		tokens, ok := tailTokensForKeep(opts.BranchEntries, k, opts.CharsPerToken)
		if !ok || tokens > maxTokens {
			break
		}
		selected = k
	}
	return ResolveSmartKeepResult{KeepUserTurns: selected, SmartAdjusted: selected != baseKeep, FromKeep: baseKeep}
}

// reasonMessages is before-compact.ts REASON_MESSAGES.
var reasonMessages = map[OwnCutCancelReason]string{
	CancelNoLiveMessages:     "pi-vcc: Nothing to compact (no live messages)",
	CancelTooFewLiveMessages: "pi-vcc: Too few messages to compact",
}

// ReasonMessage is REASON_MESSAGES[reason].
func ReasonMessage(reason OwnCutCancelReason) string {
	return reasonMessages[reason]
}

// WriteDebugSnapshot writes the debug JSON atomically with 0600 permissions
// inside a 0700 directory when enabled. It never fails the caller and refuses
// to follow a symlinked parent directory.
func WriteDebugSnapshot(path string, enabled bool, data any) {
	if !enabled || strings.TrimSpace(path) == "" {
		return
	}
	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	tmp, err := os.CreateTemp(dir, ".pi-vcc-debug-*.tmp")
	if err != nil {
		return
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return
	}
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return
	}
	cleanup = false
}

// previewContent is before-compact.ts previewContent(): a 300-char preview of a
// message's content, for the debug snapshot.
func previewContent(content any) string {
	if text, ok := content.(string); ok {
		return jsSlice(text, 0, 300)
	}
	parts, ok := content.([]any)
	if !ok {
		return ""
	}
	lines := make([]string, 0, len(parts))
	for _, rawPart := range parts {
		part, isObject := rawPart.(map[string]any)
		if !isObject {
			continue
		}
		switch kind, _ := part["type"].(string); kind {
		case "text":
			text, _ := part["text"].(string)
			lines = append(lines, text)
		case "toolCall":
			name, _ := part["name"].(string)
			lines = append(lines, "[toolCall:"+name+"]")
		case "thinking":
			lines = append(lines, "[thinking]")
		case "image":
			mimeType, _ := part["mimeType"].(string)
			lines = append(lines, "[image:"+mimeType+"]")
		default:
			lines = append(lines, "["+kind+"]")
		}
	}
	return jsSlice(strings.Join(lines, "\n"), 0, 300)
}

// SectionHeaders is `[...summary.matchAll(/^\[(.+?)\]/gm)].map(m => m[1])`: the
// section names a compiled summary carries.
var sectionHeaderRe = mustCompile(`(?m)^\[([^\n\r\x{2028}\x{2029}]+?)\]`)

// SectionHeaders returns the section names of a compiled summary, in order.
func SectionHeaders(summary string) []string {
	matches := sectionHeaderRe.FindAllStringSubmatch(summary, -1)
	out := make([]string, 0, len(matches))
	for _, match := range matches {
		out = append(out, match[1])
	}
	return out
}
