package translator

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func budgetMessages(pairs int, filler string) []ChatMessage {
	msgs := []ChatMessage{{Role: "user", Content: "初始任务：核对数据"}}
	for i := 0; i < pairs; i++ {
		msgs = append(msgs, ChatMessage{
			Role: "assistant",
			ToolCalls: []any{map[string]any{
				"id":   fmt.Sprintf("call_%d", i),
				"type": "function",
				"function": map[string]any{
					"name":      "exec_command",
					"arguments": fmt.Sprintf(`{"cmd":"step %d"}`, i),
				},
			}},
		})
		msgs = append(msgs, ChatMessage{Role: "tool", ToolCallID: fmt.Sprintf("call_%d", i), Content: filler})
	}
	msgs = append(msgs, ChatMessage{Role: "user", Content: "继续最后一步"})
	return msgs
}

func renderedCallIDs(text string) []string {
	var ids []string
	rest := text
	for {
		i := strings.Index(rest, "### Assistant (tool calls)\n")
		if i < 0 {
			break
		}
		rest = rest[i+len("### Assistant (tool calls)\n"):]
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			break
		}
		var calls []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(rest[:nl]), &calls); err == nil {
			for _, c := range calls {
				ids = append(ids, c.ID)
			}
		}
		rest = rest[nl:]
	}
	return ids
}

func renderedResultIDs(text string) map[string]bool {
	ids := map[string]bool{}
	rest := text
	for {
		i := strings.Index(rest, "### Tool result (")
		if i < 0 {
			break
		}
		rest = rest[i+len("### Tool result ("):]
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			break
		}
		ids[rest[:end]] = true
		rest = rest[end:]
	}
	return ids
}

func TestRenderTranscriptWithinShortUnchanged(t *testing.T) {
	msgs := budgetMessages(2, "small result")
	full := RenderTranscript(msgs)
	got, trim := RenderTranscriptWithin(msgs, len(full)+1024)
	if got != full {
		t.Fatal("short transcript must not be modified")
	}
	if trim.Omitted {
		t.Fatal("short transcript must not report omission")
	}
}

func TestRenderTranscriptWithinKeepsNewestAndNeverOrphansCalls(t *testing.T) {
	filler := strings.Repeat("tool output line 0123456789\n", 120)
	msgs := budgetMessages(200, filler)
	// Budget small enough that compressing results alone cannot fit, so the
	// message-boundary dropping path is exercised as well.
	const budget = 8 * 1024
	got, trim := RenderTranscriptWithin(msgs, budget)

	if len(got) > budget {
		t.Fatalf("rendered %d bytes exceeds budget %d", len(got), budget)
	}
	if !trim.Omitted || trim.DroppedMessages == 0 {
		t.Fatal("expected omission to be reported")
	}
	if !strings.Contains(got, "### Tool result (call_199)") {
		t.Fatal("newest tool result must survive")
	}
	if !strings.Contains(got, "继续最后一步") {
		t.Fatal("final user message must survive")
	}
	results := renderedResultIDs(got)
	for _, id := range renderedCallIDs(got) {
		if !results[id] {
			t.Fatalf("orphan tool call after trim: %s", id)
		}
	}
	if !strings.Contains(got, transcriptOmittedHeader) {
		t.Fatal("omitted work must be summarised, not silently dropped")
	}
	if trim.LedgerEntries == 0 {
		t.Fatal("expected a ledger of already completed tool calls")
	}
	if !strings.Contains(got, "do not repeat those steps") {
		t.Fatal("instruction must discourage repeating completed work")
	}
}

func TestRenderTranscriptWithinTinyBudgetStillValidUTF8(t *testing.T) {
	msgs := budgetMessages(40, strings.Repeat("中文输出段落\n", 200))
	got, _ := RenderTranscriptWithin(msgs, 4096)
	if len(got) > 4096 {
		t.Fatalf("rendered %d bytes exceeds budget", len(got))
	}
	if !utf8Valid(got) {
		t.Fatal("trimmed transcript must stay valid UTF-8")
	}
}

func TestRenderTranscriptWithinCompressesInsteadOfDroppingSteps(t *testing.T) {
	filler := strings.Repeat("tool output line 0123456789\n", 130)
	msgs := budgetMessages(380, filler)
	const budget = 900 * 1024
	got, trim := RenderTranscriptWithin(msgs, budget)

	if len(got) > budget {
		t.Fatalf("rendered %d bytes exceeds budget %d", len(got), budget)
	}
	if !trim.Compressed || trim.CompressedResults == 0 {
		t.Fatal("expected tool results to be compressed")
	}
	if trim.DroppedMessages != 0 {
		t.Fatalf("no step should be dropped when compression suffices, dropped=%d", trim.DroppedMessages)
	}
	results := renderedResultIDs(got)
	if len(results) != 380 {
		t.Fatalf("all 380 tool results must stay visible, got %d", len(results))
	}
	for _, id := range renderedCallIDs(got) {
		if !results[id] {
			t.Fatalf("orphan tool call: %s", id)
		}
	}
	if !strings.Contains(got, "结果已压缩") {
		t.Fatal("compressed results must be marked")
	}
	if !strings.Contains(got, "### Tool result (call_0)") {
		t.Fatal("the oldest step must still be visible")
	}
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == 0xFFFD {
			return false
		}
	}
	return true
}
