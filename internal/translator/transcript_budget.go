package translator

import (
	"encoding/json"
	"fmt"
	"strings"
)

// TranscriptTrim reports how a transcript was shortened to fit the upstream
// body limit. Trimming happens at message boundaries so a tool call is never
// separated from its result, and omitted work is summarised instead of being
// silently replaced by a hole in the middle of the conversation.
type TranscriptTrim struct {
	Unfit             bool // no safe representation fits; caller must not send a partial transcript
	Omitted           bool
	DroppedMessages   int
	DroppedResults    int
	LedgerEntries     int
	Compressed        bool
	CompressedResults int
	ReclaimedBytes    int
}

const transcriptInstruction = "### Instruction\n" +
	"Continue the outstanding user task. A tool result records an attempt, not completion of the whole task. " +
	"For steps already completed successfully, " +
	"do not repeat those steps, do not re-run the same discovery commands, and do not just restate the plan. " +
	"Reply to the final user message."

const transcriptOmittedHeader = "### Earlier work already completed (details omitted to fit the upstream length limit)"

func renderTranscriptBlock(msg ChatMessage) string {
	switch msg.Role {
	case "user":
		return "### User\n" + msg.Content
	case "assistant":
		if len(msg.ToolCalls) > 0 {
			tcBytes, _ := json.Marshal(msg.ToolCalls)
			return "### Assistant (tool calls)\n" + string(tcBytes) + "\n" + msg.Content
		}
		return "### Assistant\n" + msg.Content
	case "tool":
		return fmt.Sprintf("### Tool result (%s)\n%s", msg.ToolCallID, msg.Content)
	case "developer":
		return "### System update\n" + msg.Content
	default:
		return fmt.Sprintf("### %s\n%s", msg.Role, msg.Content)
	}
}

// transcriptUnits groups an assistant tool-call message together with the tool
// results that answer it, so trimming never orphans a call or a result.
func transcriptUnits(messages []ChatMessage) [][]int {
	var units [][]int
	for i := 0; i < len(messages); i++ {
		unit := []int{i}
		if messages[i].Role == "assistant" && len(messages[i].ToolCalls) > 0 {
			for j := i + 1; j < len(messages) && messages[j].Role == "tool"; j++ {
				unit = append(unit, j)
				i = j
			}
		}
		units = append(units, unit)
	}
	return units
}

type compressStats struct {
	Compressed int
	Reclaimed  int
}

// Keep the newest two user messages, the nearest plain assistant message
// between them (the plan being approved), and the latest plain assistant
// message after the newest request (e.g. a pending commitment). Preserve
// chronology; this selects by role boundaries, not guessed language/intent.
func taskAnchorIndices(messages []ChatMessage) map[int]bool {
	out := make(map[int]bool, 4)
	users := 0
	var gotAssistant [2]bool
	for i := len(messages) - 1; i >= 0; i-- {
		msg := messages[i]
		if msg.Role == "user" {
			out[i] = true
			users++
			if users == 2 {
				break
			}
			continue
		}
		if !gotAssistant[users] && msg.Role == "assistant" && len(msg.ToolCalls) == 0 && strings.TrimSpace(msg.Content) != "" {
			out[i] = true
			gotAssistant[users] = true
		}
	}
	return out
}

// compressToolResults shortens verbose tool results to their head and tail so
// every executed step stays visible to the model. Deleting whole steps is what
// makes the model redo work it already finished, so compression is preferred.
func compressToolResults(messages []ChatMessage, head, tail int) ([]ChatMessage, compressStats) {
	out := make([]ChatMessage, len(messages))
	copy(out, messages)
	stats := compressStats{}
	anchors := taskAnchorIndices(messages)
	for i := range out {
		if anchors[i] {
			continue
		}
		if out[i].Role == "assistant" && len(out[i].ToolCalls) > 0 {
			compressedCalls := make([]any, len(out[i].ToolCalls))
			for j, call := range out[i].ToolCalls {
				compressedCalls[j] = compressToolCall(call, head, tail, &stats)
			}
			out[i].ToolCalls = compressedCalls
			out[i].Content = compressText(out[i].Content, head, tail, &stats, "正文已压缩")
			continue
		}
		switch out[i].Role {
		case "tool":
			out[i].Content = compressText(out[i].Content, head, tail, &stats, "结果已压缩")
		case "assistant", "developer":
			out[i].Content = compressText(out[i].Content, head, tail, &stats, "正文已压缩")
		}
	}
	return out, stats
}

func compressText(content string, head, tail int, stats *compressStats, label string) string {
	marker := fmt.Sprintf("\n…[%s：原 %d 字节，保留首尾]…\n", label, len(content))
	if len(content) <= head+tail+len(marker) {
		return content
	}
	compressed := TruncateUTF8Head(content, head) + marker + TruncateUTF8Tail(content, tail)
	stats.Compressed++
	stats.Reclaimed += len(content) - len(compressed)
	return compressed
}

// compressToolCall shortens the arguments of a client tool call. Long shell
// commands dominate real transcripts, so shrinking them keeps every executed
// step visible instead of dropping whole turns.
func compressToolCall(call any, head, tail int, stats *compressStats) any {
	record, ok := call.(map[string]any)
	if !ok {
		return call
	}
	fn, ok := record["function"].(map[string]any)
	if !ok {
		return call
	}
	args, _ := fn["arguments"].(string)
	marker := fmt.Sprintf("…[参数已压缩：原 %d 字节]…", len(args))
	if len(args) <= head+tail+len(marker) {
		return call
	}
	cloned := make(map[string]any, len(record))
	for key, value := range record {
		cloned[key] = value
	}
	clonedFn := make(map[string]any, len(fn))
	for key, value := range fn {
		clonedFn[key] = value
	}
	clonedFn["arguments"] = TruncateUTF8Head(args, head) + marker + TruncateUTF8Tail(args, tail)
	cloned["function"] = clonedFn
	stats.Compressed++
	stats.Reclaimed += len(args) - len(clonedFn["arguments"].(string))
	return cloned
}

func toolCallLedgerEntry(call any) string {
	record, ok := call.(map[string]any)
	if !ok {
		return ""
	}
	name := ""
	args := ""
	if fn, ok := record["function"].(map[string]any); ok {
		name, _ = fn["name"].(string)
		args, _ = fn["arguments"].(string)
	}
	if name == "" {
		name, _ = record["name"].(string)
	}
	if name == "" {
		return ""
	}
	args = strings.Join(strings.Fields(args), " ")
	if len(args) > 100 {
		args = TruncateUTF8Head(args, 100)
	}
	if args == "" {
		return "- " + name
	}
	return "- " + name + ": " + args
}

// RenderTranscriptWithin renders the transcript and, when it exceeds maxBytes,
// drops the oldest complete message groups while keeping the newest context and
// a compact ledger of the work that was already done.
func RenderTranscriptWithin(messages []ChatMessage, maxBytes int) (string, TranscriptTrim) {
	full := RenderTranscript(messages)
	if maxBytes <= 0 || len(full) <= maxBytes || len(messages) == 0 {
		return full, TranscriptTrim{}
	}

	original := messages
	compression := TranscriptTrim{}
	for _, level := range [][2]int{{1024, 1024}, {512, 512}, {256, 256}, {128, 128}, {64, 64}} {
		compressed, stats := compressToolResults(original, level[0], level[1])
		if stats.Compressed == 0 {
			continue
		}
		rendered := RenderTranscript(compressed)
		if len(rendered) <= maxBytes {
			return rendered, TranscriptTrim{
				Compressed:        true,
				CompressedResults: stats.Compressed,
				ReclaimedBytes:    stats.Reclaimed,
			}
		}
		messages = compressed
		compression = TranscriptTrim{
			Compressed:        true,
			CompressedResults: stats.Compressed,
			ReclaimedBytes:    stats.Reclaimed,
		}
	}

	blocks := make([]string, len(messages))
	for i, msg := range messages {
		blocks[i] = renderTranscriptBlock(msg)
	}
	units := transcriptUnits(messages)

	ledgerReserve := maxBytes / 10
	if ledgerReserve > 16*1024 {
		ledgerReserve = 16 * 1024
	}
	if ledgerReserve < 512 {
		ledgerReserve = 512
	}
	const headerAllowance = 256
	keepBudget := maxBytes - len(transcriptInstruction) - 2 - ledgerReserve - headerAllowance
	if keepBudget < 0 {
		keepBudget = 0
	}

	kept := make([]bool, len(units))
	used := 0
	// The latest user turn owns the outstanding task even when the wire
	// transcript ends in tool results. Reserve it before spending the budget
	// on recent units; keep it in chronological order and emit it only once.
	pin := func(u int) {
		if kept[u] {
			return
		}
		kept[u] = true
		for _, idx := range units[u] {
			used += len(blocks[idx]) + 2
		}
	}
	// The current task and most recent group are indivisible.
	pin(len(units) - 1)
	anchors := taskAnchorIndices(original)
	for u, unit := range units {
		if anchors[unit[0]] {
			pin(u)
		}
	}
	// The ledger is optional. Let mandatory units borrow its reservation.
	if used > keepBudget {
		keepBudget = used
	}
	for u := len(units) - 1; u >= 0; u-- {
		if kept[u] {
			continue
		}
		size := 0
		for _, idx := range units[u] {
			size += len(blocks[idx]) + 2
		}
		if used+size > keepBudget {
			break
		}
		pin(u)
	}
	if !kept[0] && messages[0].Role == "user" && used+len(blocks[0])+2 <= keepBudget {
		pin(0)
	}

	var ledger []string
	droppedMessages := 0
	droppedResults := 0
	for u, unit := range units {
		if kept[u] {
			continue
		}
		for _, idx := range unit {
			droppedMessages++
			msg := messages[idx]
			if msg.Role == "tool" {
				droppedResults++
			}
			if msg.Role == "assistant" {
				for _, call := range msg.ToolCalls {
					if entry := toolCallLedgerEntry(call); entry != "" {
						ledger = append(ledger, entry)
					}
				}
			}
		}
	}
	if len(ledger) > 150 {
		ledger = ledger[len(ledger)-150:]
	}

	var parts []string
	if droppedMessages > 0 {
		header := fmt.Sprintf("%s\n共省略 %d 条消息（含 %d 个工具结果）。这些步骤已经执行完成，请勿重复执行。",
			transcriptOmittedHeader, droppedMessages, droppedResults)
		body := strings.Join(ledger, "\n")
		if len(body) > ledgerReserve {
			body = TruncateUTF8Tail(body, ledgerReserve)
		}
		if body != "" {
			parts = append(parts, header+"\n"+body)
		} else {
			parts = append(parts, header)
		}
	}
	for u, unit := range units {
		if !kept[u] {
			continue
		}
		for _, idx := range unit {
			parts = append(parts, blocks[idx])
		}
	}
	parts = append(parts, transcriptInstruction)

	out := strings.Join(parts, "\n\n")
	if len(out) > maxBytes && droppedMessages > 0 {
		// First shed optional ledger text, never bytes from a message group.
		parts[0] = "[Earlier transcript omitted.]"
		out = strings.Join(parts, "\n\n")
	}
	if len(out) > maxBytes {
		return "", TranscriptTrim{Unfit: true}
	}
	compression.Omitted = true
	compression.DroppedMessages = droppedMessages
	compression.DroppedResults = droppedResults
	compression.LedgerEntries = len(ledger)
	return out, compression
}

// MinimumContinuation is the last safe representation before rejecting a turn.
// Keep required message units and all call/result IDs; compress verbose tool
// values, never plain user requests or their associated assistant replies.
func MinimumContinuation(messages []ChatMessage) string {
	if len(messages) == 0 {
		return ""
	}
	compressed, _ := compressToolResults(messages, 64, 64)
	units := transcriptUnits(messages)
	anchors := taskAnchorIndices(messages)
	parts := []string{}
	omitted := false
	for u, unit := range units {
		if !anchors[unit[0]] && u != len(units)-1 {
			omitted = true
			continue
		}
		for _, idx := range unit {
			parts = append(parts, renderTranscriptBlock(compressed[idx]))
		}
	}
	if omitted {
		parts = append([]string{"[Earlier transcript omitted.]"}, parts...)
	}
	parts = append(parts, transcriptInstruction)
	return strings.Join(parts, "\n\n")
}
