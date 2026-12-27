package pivcc

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// Ports src/core/settings.ts.

// DefaultCharsPerToken etc. are token-estimate.ts constants used by settings'
// neighbour modules; they live in tokenestimate.go.

// PiVccSettings is settings.ts PiVccSettings.
type PiVccSettings struct {
	// OverrideDefaultCompaction makes pi-vcc handle every compaction.
	OverrideDefaultCompaction bool
	// SummarizeBranches uses VCC for plain /tree summaries when the user chooses Summarize.
	SummarizeBranches bool
	// SmartKeepTail boosts the default keep:1 tail when it is small.
	SmartKeepTail bool
	// Debug writes a debug snapshot to /tmp/pi-vcc-debug.json.
	Debug bool
	// SkipForProviders defers compaction to these providers (case-insensitive).
	SkipForProviders []string
	// SkipCustomTypes excludes custom_message entries from the summarizer input.
	SkipCustomTypes []string
	// TrackCommands lists command names to remember across compactions.
	TrackCommands []string
	// MaxSmartTailTokens overrides the smart keep-tail ceiling; 0 means
	// auto-adaptive by the model's context window (v0.3.0).
	MaxSmartTailTokens int
	// OversizedTailFactor overrides the oversized-tail cut factor; 0 means
	// auto-adaptive by the model's context window (v0.3.0).
	OversizedTailFactor float64
	// RecallOutputBytes caps one recall result in UTF-8 bytes (default 16 KB).
	RecallOutputBytes int
	// PairedResultChars clips the tool result shown beside an expanded call.
	PairedResultChars    int
	SoftCompactEnabled   bool
	SoftCompactRatio     float64
	SoftCompactMaxTokens int
}

// DefaultSettings is settings.ts DEFAULT_SETTINGS. Key order matches the TS
// object so the scaffolded file reads the same.
func DefaultSettings() PiVccSettings {
	return PiVccSettings{
		OverrideDefaultCompaction: true,
		SummarizeBranches:         true,
		SmartKeepTail:             true,
		Debug:                     false,
		SkipForProviders:          []string{},
		SkipCustomTypes:           []string{},
		TrackCommands:             []string{},
		MaxSmartTailTokens:        0,
		OversizedTailFactor:       0,
		RecallOutputBytes:         RecallOutputBytes,
		PairedResultChars:         PairedResultChars,
		SoftCompactEnabled:        true,
		SoftCompactRatio:          DefaultSoftCompactRatio,
		SoftCompactMaxTokens:      DefaultSoftCompactMaxTokens,
	}
}

// defaultSettingsJSON is what scaffoldSettings writes for a fresh install: the
// TS `JSON.stringify(DEFAULT_SETTINGS, null, 2) + "\n"`.
const defaultSettingsJSON = `{
  "overrideDefaultCompaction": true,
  "summarizeBranches": true,
  "smartKeepTail": true,
  "debug": false,
  "skipForProviders": [],
  "skipCustomTypes": [],
  "trackCommands": []
}
`

// settingsKeyOrder is the DEFAULT_SETTINGS key order, used both to scaffold
// missing keys and to preserve the file's own key order when rewriting it.
var settingsKeyOrder = []string{
	"overrideDefaultCompaction",
	"summarizeBranches",
	"smartKeepTail",
	"debug",
	"skipForProviders",
	"skipCustomTypes",
	"trackCommands",
}

// SettingsPath is settings.ts settingsPath(): $PI_VCC_CONFIG_PATH when set,
// else the config file in pi's agent directory.
//
// AgentDir() prefers PIG_EXT_HOST_INFO.agentDir (PiG extension host facts),
// then $PI_CODING_AGENT_DIR / $PIG_CODING_AGENT_DIR / $PIG_HOME/agent, so an
// isolated PiG run never reads or writes the production ~/.pi/agent file
// (resolution order is pinned by settings tests).
func SettingsPath() string {
	if custom := strings.TrimSpace(os.Getenv("PI_VCC_CONFIG_PATH")); custom != "" {
		return custom
	}
	return filepath.Join(AgentDir(), "pi-vcc-config.json")
}

// AgentDir is pi's getAgentDir() for this host. It resolves through
// resolveAgentDir: PIG_EXT_HOST_INFO.agentDir (via sdk.AgentDir; what PiG
// actually injects into extension subprocesses), then $PI_CODING_AGENT_DIR,
// $PIG_CODING_AGENT_DIR, $PIG_HOME/agent, else ~/.pig/agent — never ~/.pi.
func AgentDir() string {
	return resolveAgentDir()
}

// expandHome expands a leading "~" the way a shell would.
func expandHome(path string) string {
	return expandAgentDirHome(path)
}

// readJSONObject is settings.ts readJson(): a parsed object, or nil when the
// file is missing, unreadable, or not a JSON object.
func readJSONObject(path string) map[string]any {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var parsed any
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil
	}
	object, ok := parsed.(map[string]any)
	if !ok {
		return nil
	}
	return object
}

// coerceStringArray is settings.ts coerceStringArray(): only string elements
// survive, and a non-array value fails closed to empty.
func coerceStringArray(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, isString := item.(string); isString {
			out = append(out, s)
		}
	}
	return out
}

// LoadSettings is settings.ts loadSettings(). The path is injectable for tests;
// LoadSettingsDefault uses SettingsPath().
func LoadSettings(path string) PiVccSettings {
	merged := DefaultSettings()
	parsed := readJSONObject(path)
	if parsed == nil {
		return merged
	}
	merged = mergeSettings(merged, parsed)
	// A blind spread would leak a malformed array value (e.g. a bare string,
	// where .includes becomes substring matching) into the provider check.
	merged.SkipForProviders = coerceStringArray(parsed["skipForProviders"])
	merged.SkipCustomTypes = coerceStringArray(parsed["skipCustomTypes"])
	// Blank names would match every command; duplicates would repeat lines.
	merged.TrackCommands = dedupeTrimmedNonEmpty(coerceStringArray(parsed["trackCommands"]))
	return merged
}

// LoadSettingsDefault loads the settings from SettingsPath().
func LoadSettingsDefault() PiVccSettings {
	return LoadSettings(SettingsPath())
}

// mergeSettings is `{ ...DEFAULT_SETTINGS, ...parsed }` with each boolean field
// coerced the way TS's truthiness leaves it when the key is present: a
// non-boolean value reaches the boolean field as JSON's own truthiness, so only
// a literal false (or another falsy JSON value) turns it off.
func mergeSettings(base PiVccSettings, parsed map[string]any) PiVccSettings {
	if value, present := parsed["overrideDefaultCompaction"]; present {
		base.OverrideDefaultCompaction = jsonTruthy(value)
	}
	if value, present := parsed["summarizeBranches"]; present {
		base.SummarizeBranches = jsonTruthy(value)
	}
	if value, present := parsed["smartKeepTail"]; present {
		base.SmartKeepTail = jsonTruthy(value)
	}
	if value, present := parsed["debug"]; present {
		base.Debug = jsonTruthy(value)
	}
	if value, present := parsed["softCompactEnabled"]; present {
		base.SoftCompactEnabled = jsonTruthy(value)
	}
	if number, ok := finitePositiveNumber(parsed, "softCompactRatio"); ok {
		base.SoftCompactRatio = clampFloat(number, 0.25, 0.95)
	}
	if number, ok := finitePositiveNumber(parsed, "softCompactMaxTokens"); ok {
		base.SoftCompactMaxTokens = int(clampFloat(number, 32000, 2000000))
	}
	if number, ok := finitePositiveNumber(parsed, "maxSmartTailTokens"); ok {
		base.MaxSmartTailTokens = clampInt(int(number), 1000, 200000)
	}
	if number, ok := finitePositiveNumber(parsed, "oversizedTailFactor"); ok {
		base.OversizedTailFactor = clampFloat(number, 1.0, 10.0)
	}
	if number, ok := finitePositiveNumber(parsed, "recallOutputBytes"); ok {
		base.RecallOutputBytes = clampInt(int(number), 4096, 204800)
	}
	if number, ok := finitePositiveNumber(parsed, "pairedResultChars"); ok {
		base.PairedResultChars = clampInt(int(number), 500, 50000)
	}
	return base
}

// finitePositiveNumber reads an optional numeric setting, rejecting bools,
// strings, NaN/Inf and non-positive values (fail-closed: keep the default).
func finitePositiveNumber(parsed map[string]any, key string) (float64, bool) {
	value, present := parsed[key]
	if !present {
		return 0, false
	}
	var number float64
	switch typed := value.(type) {
	case float64:
		number = typed
	case int:
		number = float64(typed)
	default:
		return 0, false
	}
	if math.IsNaN(number) || math.IsInf(number, 0) || number <= 0 {
		return 0, false
	}
	return number, true
}

// clampInt bounds value to [low, high].
func clampInt(value, low, high int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

// clampFloat bounds value to [low, high].
func clampFloat(value, low, high float64) float64 {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

// jsonTruthy is JS truthiness for a JSON value.
func jsonTruthy(value any) bool {
	switch value := value.(type) {
	case nil:
		return false
	case bool:
		return value
	case float64:
		return value != 0
	case string:
		return value != ""
	}
	return true
}

// dedupeTrimmedNonEmpty is `[...new Set(arr.map(s => s.trim()).filter(Boolean))]`.
func dedupeTrimmedNonEmpty(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		trimmed := jsTrimSpace(item)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

// ScaffoldSettings is settings.ts scaffoldSettings(), at SettingsPath():
//   - missing file  -> created with the full default block,
//   - invalid JSON  -> untouched,
//   - valid object  -> missing default keys filled in, existing values kept.
//
// Errors are swallowed: TS's scaffoldSettings is best-effort so a broken file
// never crashes extension load.
func ScaffoldSettings() {
	ScaffoldSettingsAt(SettingsPath())
}

// ScaffoldSettingsAt is ScaffoldSettings for an explicit path (tests).
func ScaffoldSettingsAt(path string) {
	if path == "" {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			_ = os.WriteFile(path, []byte(defaultSettingsJSON), 0o644)
		}
		return
	}
	parsed := readJSONObject(path)
	if parsed == nil {
		return // don't clobber
	}
	changed := false
	for _, key := range settingsKeyOrder {
		if _, present := parsed[key]; !present {
			parsed[key] = defaultSettingsValue(key)
			changed = true
		}
	}
	if !changed {
		return
	}
	_ = os.WriteFile(path, []byte(marshalOrderedSettings(parsed)), 0o644)
}

// defaultSettingsValue is DEFAULT_SETTINGS[key] as a JSON value.
func defaultSettingsValue(key string) any {
	switch key {
	case "overrideDefaultCompaction", "summarizeBranches", "smartKeepTail":
		return true
	case "debug":
		return false
	case "skipForProviders", "skipCustomTypes", "trackCommands":
		return []any{}
	}
	return nil
}

// marshalOrderedSettings writes the known keys first in DEFAULT_SETTINGS order,
// then any unknown keys in sorted order, 2-space indented, with a trailing
// newline — the TS `JSON.stringify(next, null, 2) + "\n"` shape.
func marshalOrderedSettings(parsed map[string]any) string {
	var b strings.Builder
	b.WriteString("{\n")
	written := 0
	writeField := func(key string, value any) {
		if written > 0 {
			b.WriteString(",\n")
		}
		written++
		b.WriteString("  ")
		b.WriteString(quoteJSONString(key))
		b.WriteString(": ")
		b.WriteString(indentJSON(value, 2))
	}
	for _, key := range settingsKeyOrder {
		if value, present := parsed[key]; present {
			writeField(key, value)
		}
	}
	rest := make([]string, 0, len(parsed))
	for key := range parsed {
		if !isSettingsKey(key) {
			rest = append(rest, key)
		}
	}
	sortStrings(rest)
	for _, key := range rest {
		writeField(key, parsed[key])
	}
	if written > 0 {
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	return b.String()
}

func isSettingsKey(key string) bool {
	for _, known := range settingsKeyOrder {
		if known == key {
			return true
		}
	}
	return false
}
