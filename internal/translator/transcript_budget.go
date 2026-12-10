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
	Omitted           bool
	DroppedMessages   int
	DroppedResults    int
	LedgerEntries     int
	Compressed        bool
	CompressedResults int
	ReclaimedBytes    int
}

const transcriptInstruction = "### Instruction\n" +
	"Continue from the most recent context above. Everything shown above is already DONE: " +
	"do not repeat those steps, do not re-run the same discovery commands, and do not restate the plan. " +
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

// compressToolResults shortens verbose tool results to their head and tail so
// every executed step stays visible to the model. Deleting whole steps is what
// makes the model redo work it already finished, so compression is preferred.
func compressToolResults(messages []ChatMessage, head, tail int) ([]ChatMessage, compressStats) {
	out := make([]ChatMessage, len(messages))
	copy(out, messages)
	stats := compressStats{}
	for i := range out {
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
			break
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
	for u := len(units) - 1; u >= 0; u-- {
		size := 0
		for _, idx := range units[u] {
			size += len(blocks[idx]) + 2
		}
		if used > 0 && used+size > keepBudget {
			break
		}
		kept[u] = true
		used += size
	}
	if len(units) > 0 && !kept[len(units)-1] {
		kept[len(units)-1] = true
	}
	if len(units) > 1 && !kept[0] && messages[0].Role == "user" && used+len(blocks[0])+2 <= keepBudget {
		kept[0] = true
		used += len(blocks[0]) + 2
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
	if len(out) > maxBytes {
		fallback := compression
		fallback.Omitted = true
		fallback.DroppedMessages = len(messages)
		return TruncateUTF8Tail(full, maxBytes), fallback
	}
	compression.Omitted = true
	compression.DroppedMessages = droppedMessages
	compression.DroppedResults = droppedResults
	compression.LedgerEntries = len(ledger)
	return out, compression
}
