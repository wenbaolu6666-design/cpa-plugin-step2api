package cpa

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginabi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
	"github.com/WenPaul/cpa-plugin-step2api/internal/translator"
)

// Diagnostics for transcript fitting. Diagnostic only: it never changes the
// request that is sent upstream.

type diagSinkFunc func(level string, message string, fields map[string]any)

var (
	diagMu   sync.RWMutex
	diagSink diagSinkFunc
)

// SetDiagSink replaces the shared sink used by non-plugin diagnostics.
func SetDiagSink(fn diagSinkFunc) {
	diagMu.Lock()
	defer diagMu.Unlock()
	diagSink = fn
}

func emitDiagnostic(sink diagSinkFunc, level string, message string, fields map[string]any) {
	defer func() { _ = recover() }()
	if sink != nil {
		sink(level, message, fields)
		return
	}
	diagMu.RLock()
	fallback := diagSink
	diagMu.RUnlock()
	if fallback != nil {
		fallback(level, message, fields)
	}
}

func emitDiagFor(plugin *Plugin, level string, message string, fields map[string]any) {
	if plugin != nil {
		plugin.diagMu.Lock()
		sink := plugin.diag
		plugin.diagMu.Unlock()
		if sink != nil {
			emitDiagnostic(sink, level, message, fields)
			return
		}
	}
	emitDiag(level, message, fields)
}

func emitDiag(level string, message string, fields map[string]any) {
	emitDiagnostic(nil, level, message, fields)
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
func emitRequestDiag(plugin *Plugin, rawPayload []byte, extracted *translator.ExtractedRequest, transcript string) {
	defer func() { _ = recover() }()
	emitDiagFor(plugin, "info", "Step-Studio request diag", map[string]any{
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
func emitFitDiag(plugin *Plugin, attempt string, convID string, before string, after stepstudio.PlaygroundChatRequest, baseSystem string, toolProtocol string, maxBodyBytes int) {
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
	emitDiagFor(plugin, level, "Step-Studio fit diag", map[string]any{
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

func emitUpstreamDiag(plugin *Plugin, attempt string, convID string, req stepstudio.PlaygroundChatRequest, reviewErr *stepstudio.APIError) {
	defer func() { _ = recover() }()
	decision := "inconclusive"
	if reviewErr != nil && strings.TrimSpace(reviewErr.RiskDecision) != "" {
		decision = strings.ToUpper(strings.TrimSpace(reviewErr.RiskDecision))
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(req.Content))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(req.SystemPrompt))
	emitDiagFor(plugin, "warn", "Step-Studio upstream review diag", map[string]any{
		"attempt": attempt, "conv_id": convID, "review_decision": decision,
		"wire_hash":     strconv.FormatUint(h.Sum64(), 16),
		"content_bytes": len(req.Content), "system_bytes": len(req.SystemPrompt),
		"has_truncation": strings.Contains(req.Content, "[Earlier transcript omitted.]"),
		"review_outcome": reviewErr.RiskDecision,
	})
}

func (p *Plugin) logLine(level string, message string, fields map[string]any) {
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
