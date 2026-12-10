package cpa

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
	"github.com/WenPaul/cpa-plugin-step2api/internal/translator"
)

func fitTestMessages(pairs int) []translator.ChatMessage {
	filler := strings.Repeat("tool output line 0123456789\n", 120)
	msgs := []translator.ChatMessage{{Role: "user", Content: "初始任务"}}
	for i := 0; i < pairs; i++ {
		msgs = append(msgs, translator.ChatMessage{
			Role: "assistant",
			ToolCalls: []any{map[string]any{
				"id":       fmt.Sprintf("call_%d", i),
				"type":     "function",
				"function": map[string]any{"name": "exec_command", "arguments": fmt.Sprintf(`{"cmd":"step %d"}`, i)},
			}},
		})
		msgs = append(msgs, translator.ChatMessage{Role: "tool", ToolCallID: fmt.Sprintf("call_%d", i), Content: filler})
	}
	return append(msgs, translator.ChatMessage{Role: "user", Content: "继续最后一步"})
}

func TestFitPlaygroundChatRequestMessageAwareTrim(t *testing.T) {
	msgs := fitTestMessages(300)
	turnText := translator.RenderTranscript(msgs)
	baseSys := "系统规范"
	toolProto := "Available tools (JSON):\n[{\"name\":\"exec_command\"}]"

	req := stepstudio.PlaygroundChatRequest{
		Model:        stepstudio.ChatModelPayload{ModelID: "step-5-preview"},
		Content:      turnText,
		SystemPrompt: baseSys + "\n\n" + toolProto,
		AssetIDs:     []string{},
	}

	fitted := fitPlaygroundChatRequest("conv_msg", req, baseSys, toolProto, maxStudioRequestBodyBytes, msgs)
	body, err := json.Marshal(stepstudio.TurnStreamBody{ConversationID: "conv_msg", Kind: "chat", Chat: fitted})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if len(body) > maxStudioRequestBodyBytes {
		t.Fatalf("body %d exceeds cap %d", len(body), maxStudioRequestBodyBytes)
	}
	if len(fitted.Content) >= len(turnText) {
		t.Fatal("expected the transcript to be trimmed")
	}
	if !strings.Contains(fitted.SystemPrompt, toolProto) {
		t.Fatal("tool protocol must be preserved")
	}
	if !strings.Contains(fitted.Content, "### Tool result (call_299)") {
		t.Fatal("newest tool result must survive")
	}
	if !strings.Contains(fitted.Content, "继续最后一步") {
		t.Fatal("final user message must survive")
	}
	if !strings.Contains(fitted.Content, "结果已压缩") {
		t.Fatal("verbose tool results must be compressed rather than deleted")
	}
	if !strings.Contains(fitted.Content, "### Tool result (call_0)") {
		t.Fatal("the oldest executed step must still be visible")
	}

	results := map[string]bool{}
	rest := fitted.Content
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
		results[rest[:end]] = true
		rest = rest[end:]
	}
	if len(results) != 300 {
		t.Fatalf("all 300 tool results must stay visible, got %d", len(results))
	}
	rest = fitted.Content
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
				if !results[c.ID] {
					t.Fatalf("orphan tool call after trim: %s", c.ID)
				}
			}
		}
		rest = rest[nl:]
	}
}
