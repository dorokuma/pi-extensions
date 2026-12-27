package pivcc

import (
	"math"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	DefaultSoftCompactRatio     = 0.70
	DefaultSoftCompactMaxTokens = 300000
	SoftCompactSummaryMargin    = 12000
	MinLiveMessagesForSoftCut   = 4
	DefaultHostReserveTokens    = 16384
)

type sessionSoftCompactState struct {
	pending, inFlight, awaitingPostUsage     bool
	dynamicFloorTokens, lastCancelledTokens  int
	lastCompactedLeafID, lastCancelledLeafID string
	observedTokens                           int
}

type SoftCompactEvalInput struct {
	Settings              PiVccSettings
	Provider              string
	ContextWindow         int
	ContextTokens         int
	HostReserveTokens     int
	SystemTokens          int
	LiveMessages          int
	HasTokens             bool
	StopReason, LeafID    string
	CompactedLeafInBranch bool
	CancelledLeafInBranch bool
	State                 sessionSoftCompactState
}

type SoftCompactDecision struct {
	Trigger                     bool
	SoftCap, EffectiveThreshold int
	State                       sessionSoftCompactState
}

// EvaluateSoftCompact observes real usage, never starts compaction. Its returned
// state consumes post-compaction usage even if a later guard vetoes the cut.
func EvaluateSoftCompact(input SoftCompactEvalInput) SoftCompactDecision {
	d := SoftCompactDecision{State: input.State}
	s := input.Settings
	if !s.SoftCompactEnabled || !s.OverrideDefaultCompaction || providerSkipped(input.Provider, s.SkipForProviders) || input.ContextWindow <= 0 || !input.HasTokens || input.ContextTokens <= 0 {
		return d
	}
	d.SoftCap = min(int(math.Floor(s.SoftCompactRatio*float64(input.ContextWindow))), s.SoftCompactMaxTokens)
	policy := ResolveTailBudgetPolicy(input.ContextWindow, s)
	compactedBranchChanged := d.State.lastCompactedLeafID != "" && !input.CompactedLeafInBranch
	if compactedBranchChanged {
		// /tree moved away from the compressed branch: its observation expires.
		d.State.awaitingPostUsage = false
		d.State.dynamicFloorTokens = 0
		d.State.lastCompactedLeafID = ""
	}
	if d.State.lastCancelledTokens > 0 && (d.State.lastCancelledLeafID != "" && !input.CancelledLeafInBranch || d.State.lastCancelledLeafID == "" && compactedBranchChanged) {
		// Cancellation backoff belongs only to the branch where it occurred.
		d.State.lastCancelledTokens = 0
		d.State.lastCancelledLeafID = ""
	}
	if d.State.awaitingPostUsage {
		d.State.awaitingPostUsage = false
		if input.ContextTokens >= d.SoftCap {
			d.State.dynamicFloorTokens = input.ContextTokens + max(policy.MaxTokens, MaxSmartTailTokens)
			return d
		} else {
			d.State.dynamicFloorTokens = 0
		}
	}
	reserve := input.HostReserveTokens
	if reserve <= 0 {
		reserve = DefaultHostReserveTokens
	}
	hardCap := input.ContextWindow - reserve
	d.EffectiveThreshold = max(d.SoftCap, input.SystemTokens+policy.MaxTokens+SoftCompactSummaryMargin, d.State.dynamicFloorTokens)
	if input.StopReason != "stop" && input.StopReason != "length" || input.ContextTokens > hardCap || d.EffectiveThreshold >= hardCap || input.ContextTokens <= d.EffectiveThreshold || d.State.inFlight {
		return d
	}
	if input.LeafID != "" && input.LeafID == d.State.lastCompactedLeafID || d.State.lastCancelledTokens > 0 && input.ContextTokens < d.State.lastCancelledTokens+policy.MaxTokens || input.LiveMessages < MinLiveMessagesForSoftCut {
		return d
	}
	d.Trigger = true
	return d
}

func recallIdentityOf(ctx sdk.Context) (file, id string, err error) {
	p, err := ctx.GetSessionFile()
	if err != nil {
		return "", "", err
	}
	if p != nil {
		file = *p
	}
	id, err = ctx.GetSessionID()
	return file, id, err
}

func softKeyOf(ctx sdk.Context) (string, error) {
	file, id, err := recallIdentityOf(ctx)
	if err != nil {
		return "", err
	}
	key, _, err := recallKey(file, id)
	return key, err
}

func hostReserveOf(ctx sdk.Context) int {
	settings, err := ctx.GetSettings()
	if err == nil {
		if compaction, ok := settings["compaction"].(map[string]any); ok {
			if model, err := ctx.GetModelInfo(); err == nil && model != nil {
				if overrides, ok := compaction["modelOverrides"].(map[string]any); ok {
					if override, ok := overrides[model.Provider+"/"+model.ID].(map[string]any); ok {
						if n, ok := finitePositiveNumber(override, "reserveTokens"); ok && n == math.Trunc(n) {
							return int(clampFloat(n, 1, 2000000))
						}
					}
				}
			}
			if n, ok := finitePositiveNumber(compaction, "reserveTokens"); ok {
				return int(clampFloat(n, 1, 2000000))
			}
		}
	}
	return DefaultHostReserveTokens
}

func registerSoftCompactHooks(ext *sdk.Extension, state *extensionState) {
	ext.OnEvent(sdk.EventTurnEnd, func(ctx sdk.Context, data map[string]any) (any, error) {
		key, err := softKeyOf(ctx)
		if err != nil {
			return nil, err
		}
		// Clear stale intent even for toolUse/error/unknown usage.
		state.mu.Lock()
		state.softFor(key).pending = false
		state.mu.Unlock()
		message, _ := data["message"].(map[string]any)
		stop, _ := message["stopReason"].(string)
		usage, err := ctx.GetContextUsage()
		if err != nil {
			return nil, err
		}
		if usage == nil || usage.Tokens == nil {
			return nil, nil
		}
		leaf, err := ctx.GetLeafID()
		if err != nil {
			return nil, err
		}
		branch, err := ctx.GetBranch()
		if err != nil {
			return nil, err
		}
		live := 0
		for _, entry := range branch {
			if entry.Type == "compaction" {
				live = 0
			} else if entry.Type == "message" {
				live++
			}
		}
		prompt, _ := ctx.GetSystemPrompt() // Missing prompt is explicitly a zero estimate.
		input := SoftCompactEvalInput{
			Settings: LoadSettingsDefault(), Provider: modelProviderOf(ctx),
			ContextWindow: usage.ContextWindow, ContextTokens: *usage.Tokens, HasTokens: true,
			HostReserveTokens: hostReserveOf(ctx), SystemTokens: int(math.Ceil(float64(jsLen(prompt)) / 4)),
			LiveMessages: live, StopReason: stop,
		}
		if leaf != nil {
			input.LeafID = *leaf
		}
		state.mu.Lock()
		soft := state.softFor(key)
		input.State = *soft
		for _, entry := range branch {
			if entry.ID == soft.lastCompactedLeafID {
				input.CompactedLeafInBranch = true
			}
			if entry.ID == soft.lastCancelledLeafID {
				input.CancelledLeafInBranch = true
			}
		}
		d := EvaluateSoftCompact(input)
		*soft = d.State
		soft.pending, soft.observedTokens = d.Trigger, *usage.Tokens
		state.mu.Unlock()
		return nil, nil
	})
	ext.OnEvent(sdk.EventAgentSettled, func(ctx sdk.Context, _ map[string]any) (any, error) {
		key, err := softKeyOf(ctx)
		if err != nil {
			return nil, err
		}
		state.mu.Lock()
		soft := state.softFor(key)
		ready := soft.pending && !soft.inFlight
		state.mu.Unlock()
		if !ready {
			return nil, nil
		}
		idle, err := ctx.IsIdle()
		if err != nil {
			return nil, err
		}
		queued, err := ctx.HasPendingMessages()
		if err != nil {
			return nil, err
		}
		if !idle || queued {
			return nil, nil
		}
		state.mu.Lock()
		soft = state.softFor(key)
		if !soft.pending || soft.inFlight {
			state.mu.Unlock()
			return nil, nil
		}
		soft.pending, soft.inFlight = false, true
		state.mu.Unlock()
		ctx.CompactWithOptions(sdk.CompactOptions{
			OnComplete: func(_ map[string]any) {
				state.mu.Lock()
				defer state.mu.Unlock()
				soft := state.softFor(key)
				soft.inFlight, soft.pending, soft.awaitingPostUsage = false, false, true
				soft.lastCancelledTokens, soft.dynamicFloorTokens = 0, 0
				soft.lastCancelledLeafID = ""
			},
			OnError: func(_ error) {
				leaf, _ := ctx.GetLeafID()
				state.mu.Lock()
				defer state.mu.Unlock()
				soft := state.softFor(key)
				soft.inFlight, soft.pending = false, false
				soft.lastCancelledTokens = soft.observedTokens
				soft.lastCancelledLeafID = ""
				if leaf != nil {
					soft.lastCancelledLeafID = *leaf
				}
			},
		})
		return nil, nil
	})
	ext.OnEvent(sdk.EventSessionCompactFailed, func(ctx sdk.Context, _ map[string]any) (any, error) {
		key, err := softKeyOf(ctx)
		if err != nil {
			return nil, err
		}
		leaf, err := ctx.GetLeafID()
		if err != nil {
			return nil, err
		}
		state.mu.Lock()
		defer state.mu.Unlock()
		soft := state.softFor(key)
		soft.inFlight, soft.pending = false, false
		soft.lastCancelledTokens = soft.observedTokens
		soft.lastCancelledLeafID = ""
		if leaf != nil {
			soft.lastCancelledLeafID = *leaf
		}
		return nil, nil
	})
}
