package cpa

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginabi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
	"github.com/WenPaul/cpa-plugin-step2api/internal/translator"
)

// Diagnostics for transcript fitting. Diagnostic only: it never changes the
// request that is sent upstream.

type diagSinkFunc func(level string, message string, fields map[string]any)

var diagSink diagSinkFunc

// SetDiagSink installs the diagnostics sink used by request/fit diagnostics.
func SetDiagSink(fn diagSinkFunc) { diagSink = fn }

func emitDiag(level string, message string, fields map[string]any) {
	if diagSink != nil {
		defer func() { _ = recover() }()
		diagSink(level, message, fields)
	}
}

const (
	transcriptResultMarker   = "### Tool result ("
	transcriptCallMarker     = "### Assistant (tool calls)"
	transcriptTruncateMarker = "中间历史因长度限制已省略"
)

func countMarker(s string, marker string) int { return strings.Count(s, marker) }

func transcriptResultIDs(s string) map[string]bool {
	ids := make(map[string]bool)
	idx := 0
	for {
		i := strings.Index(s[idx:], transcriptResultMarker)
		if i < 0 {
			break
		}
		start := idx + i + len(transcriptResultMarker)
		end := strings.IndexByte(s[start:], ')')
		if end < 0 {
			break
		}
		ids[s[start:start+end]] = true
		idx = start + end
	}
	return ids
}

func extractJSONIDFields(line string) []string {
	var ids []string
	const key = `"id":"`
	idx := 0
	for {
		i := strings.Index(line[idx:], key)
		if i < 0 {
			break
		}
		pos := idx + i
		if pos > 0 && line[pos-1] == '\\' {
			idx = pos + len(key)
			continue
		}
		start := pos + len(key)
		end := strings.IndexByte(line[start:], '"')
		if end < 0 {
			break
		}
		ids = append(ids, line[start:start+end])
		idx = start + end
	}
	return ids
}

func transcriptCallIDs(s string) []string {
	var ids []string
	idx := 0
	for {
		i := strings.Index(s[idx:], transcriptCallMarker)
		if i < 0 {
			break
		}
		lineStart := idx + i + len(transcriptCallMarker)
		if lineStart < len(s) && s[lineStart] == '\n' {
			lineStart++
		}
		nl := strings.IndexByte(s[lineStart:], '\n')
		if nl < 0 {
			break
		}
		ids = append(ids, extractJSONIDFields(s[lineStart:lineStart+nl])...)
		idx = lineStart + nl
	}
	return ids
}

// emitRequestDiag reports what the host handed to the plugin before fitting.
func emitRequestDiag(rawPayload []byte, extracted *translator.ExtractedRequest, transcript string) {
	if diagSink == nil {
		return
	}
	defer func() { _ = recover() }()
	emitDiag("info", "Step-Studio request diag", map[string]any{
		"payload_bytes":       len(rawPayload),
		"messages":            len(extracted.Messages),
		"tools":               len(extracted.Tools),
		"base_system_bytes":   len(extracted.BaseSystem),
		"tool_protocol_bytes": len(extracted.ToolProtocol),
		"transcript_bytes":    len(transcript),
		"transcript_results":  countMarker(transcript, transcriptResultMarker),
		"transcript_calls":    countMarker(transcript, transcriptCallMarker),
	})
}

// emitFitDiag reports one fitPlaygroundChatRequest outcome.
func emitFitDiag(attempt string, convID string, before string, after stepstudio.PlaygroundChatRequest, baseSystem string, toolProtocol string, maxBodyBytes int) {
	if diagSink == nil {
		return
	}
	defer func() { _ = recover() }()
	body, err := json.Marshal(stepstudio.TurnStreamBody{ConversationID: convID, Kind: "chat", Chat: after})
	bodyBytes := -1
	if err == nil {
		bodyBytes = len(body)
	}
	resultIDs := transcriptResultIDs(after.Content)
	orphans := 0
	for _, id := range transcriptCallIDs(after.Content) {
		if !resultIDs[id] {
			orphans++
		}
	}
	droppedPct := 0.0
	if len(before) > 0 {
		droppedPct = 100 * float64(len(before)-len(after.Content)) / float64(len(before))
	}
	level := "info"
	if len(after.Content) < len(before) {
		level = "warn"
	}
	emitDiag(level, "Step-Studio fit diag", map[string]any{
		"attempt":             attempt,
		"content_before":      len(before),
		"content_after":       len(after.Content),
		"dropped_pct":         droppedPct,
		"body_bytes":          bodyBytes,
		"max_body_bytes":      maxBodyBytes,
		"system_prompt_bytes": len(after.SystemPrompt),
		"base_system_bytes":   len(baseSystem),
		"tool_protocol_bytes": len(toolProtocol),
		"truncated":           len(after.Content) < len(before),
		"truncate_marker":     strings.Contains(after.Content, transcriptTruncateMarker),
		"results_before":      countMarker(before, transcriptResultMarker),
		"results_after":       countMarker(after.Content, transcriptResultMarker),
		"calls_before":        countMarker(before, transcriptCallMarker),
		"calls_after":         countMarker(after.Content, transcriptCallMarker),
		"orphan_calls_after":  orphans,
	})
}

func (p *Plugin) diagSink(level string, message string, fields map[string]any) {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var builder strings.Builder
	builder.WriteString(message)
	for _, key := range keys {
		builder.WriteString(" | ")
		builder.WriteString(key)
		builder.WriteString("=")
		builder.WriteString(fmt.Sprintf("%v", fields[key]))
	}
	_, _ = p.callHost(pluginabi.MethodHostLog, map[string]any{
		"level":   level,
		"message": builder.String(),
		"fields":  fields,
	})
}
