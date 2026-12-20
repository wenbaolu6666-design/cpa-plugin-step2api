package stepstudio

import (
	"encoding/json"
	"strconv"
	"strings"
)

const (
	EventMessageStart      = "message_start"
	EventContentBlockStart = "content_block_start"
	EventReasoningDelta    = "reasoning_delta"
	EventTextDelta         = "text_delta"
	EventToolCallStart     = "tool_call_start"
	EventToolCallDelta     = "tool_call_delta"
	EventContentBlockStop  = "content_block_stop"
	EventMessageDelta      = "message_delta"
	EventMessageStop       = "message_stop"
	EventFinal             = "final"
	EventDone              = "done"
	EventError             = "error"
)

type StudioEvent struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// Usage returns the provider's counters when the event carries them.
func (e StudioEvent) Usage() *UsageInfo {
	switch e.Type {
	case EventMessageDelta, EventMessageStop, EventFinal, EventDone:
	default:
		return nil
	}
	var record struct {
		Usage *UsageInfo `json:"usage"`
	}
	if err := json.Unmarshal(e.Data, &record); err != nil {
		return nil
	}
	return record.Usage
}

type MessageStartData struct {
	MessageID string `json:"message_id"`
}

type ContentBlockStartData struct {
	BlockIndex int    `json:"block_index"`
	BlockType  string `json:"block_type"`
}

type DeltaData struct {
	BlockIndex int    `json:"block_index"`
	Delta      string `json:"delta"`
}

type ToolCallStartData struct {
	BlockIndex    int    `json:"block_index"`
	ToolCallID    string `json:"tool_call_id"`
	ToolName      string `json:"tool_name"`
	ArgumentsJSON string `json:"arguments_json"`
}

type ToolCallDeltaData struct {
	BlockIndex   int    `json:"block_index"`
	Delta        string `json:"delta"`
	ProgressText string `json:"progress_text,omitempty"`
}

type UsageInfo struct {
	TokensIn     FlexInt `json:"tokens_in"`
	TokensOut    FlexInt `json:"tokens_out"`
	CachedTokens FlexInt `json:"cached_tokens"`
}

// HasTokenCounts distinguishes absent or empty usage from actual counters.
func (u *UsageInfo) HasTokenCounts() bool {
	return u != nil && (u.TokensIn > 0 || u.TokensOut > 0 || u.CachedTokens > 0)
}

// FlexInt accepts both JSON numbers and quoted numeric strings. Studio sends
// token counters as strings in the terminal "final" event.
type FlexInt int

func (f *FlexInt) UnmarshalJSON(data []byte) error {
	raw := strings.Trim(strings.TrimSpace(string(data)), "\"")
	if raw == "" || raw == "null" {
		*f = 0
		return nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return err
	}
	*f = FlexInt(value)
	return nil
}

type MessageDeltaData struct {
	FinishReason string     `json:"finish_reason"`
	Usage        *UsageInfo `json:"usage,omitempty"`
}

type FinalData struct {
	MessageID string     `json:"message_id"`
	Usage     *UsageInfo `json:"usage,omitempty"`
}

type ErrorData struct {
	Code         string `json:"code"`
	Message      string `json:"message"`
	RiskDecision string `json:"risk_decision,omitempty"`
	Raw          string `json:"-"`
}
