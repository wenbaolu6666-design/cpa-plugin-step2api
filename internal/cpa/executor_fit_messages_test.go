package cpa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginabi"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

	fitted, fitErr := fitPlaygroundChatRequest("conv_msg", req, baseSys, toolProto, maxStudioRequestBodyBytes, msgs)

	if fitErr != nil {
		t.Fatal(fitErr)
	}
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

func TestTaskAnchorSurvivesToolContinuation(t *testing.T) {
	const goal = "Build the synthetic registry and a dry-run script."
	for _, tc := range []struct {
		name       string
		pairs, cap int
	}{
		{"small", 140, 16 * 1024}, {"primary", 4000, maxStudioRequestBodyBytes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs := fitTestMessages(tc.pairs)
			msgs = msgs[:len(msgs)-1] // a tool result, not a fresh user turn
			msgs = append([]translator.ChatMessage{{Role: "developer", Content: "fixture preface"}, {Role: "user", Content: "Old task, superseded."}}, msgs...)
			msgs[2].Content = goal
			req := stepstudio.PlaygroundChatRequest{Content: translator.RenderTranscript(msgs)}
			fitted, fitErr := fitPlaygroundChatRequest("fixture", req, "", "", tc.cap, msgs)
			if fitErr != nil {
				t.Fatal(fitErr)
			}
			body, err := json.Marshal(stepstudio.TurnStreamBody{ConversationID: "fixture", Kind: "chat", Chat: fitted})
			if err != nil || len(body) > tc.cap {
				t.Fatalf("bad body bytes=%d err=%v", len(body), err)
			}
			if !strings.Contains(fitted.Content, fmt.Sprintf("### Tool result (call_%d)", tc.pairs-1)) {
				t.Fatal("lost newest result")
			}
			if strings.Count(fitted.Content, goal) != 1 {
				t.Fatal("lost active user task during tool continuation")
			}
		})
	}
}

func TestTaskAnchorLargeOutputBelowWireLimit(t *testing.T) {
	msgs := fitTestMessages(4)
	msgs = msgs[:len(msgs)-1]
	msgs[len(msgs)-1].Content = strings.Repeat("x", 354879)
	raw := translator.RenderTranscript(msgs)
	req := stepstudio.PlaygroundChatRequest{Content: raw}
	got, fitErr := fitPlaygroundChatRequest("fixture", req, "", "", maxStudioRequestBodyBytes, msgs)
	if fitErr != nil {
		t.Fatal(fitErr)
	}
	if got.Content != raw {
		t.Fatal("unexpected history change for below-cap fixture")
	}
}

func TestTaskAnchorConfirmationAndPlan(t *testing.T) {
	msgs := fitTestMessages(140)
	msgs = msgs[:len(msgs)-1]
	plan := "I will deliver the registry AND run the dry-run."
	goal := strings.Repeat("A", 4450) + "ACCEPTANCE_IN_MIDDLE" + strings.Repeat("Z", 4450)
	msgs = append([]translator.ChatMessage{{Role: "developer", Content: "preface"}, {Role: "user", Content: goal}, {Role: "assistant", Content: plan}, {Role: "user", Content: "Go ahead."}, {Role: "assistant", Content: "Inventory complete."}}, msgs[1:]...)
	req := stepstudio.PlaygroundChatRequest{Content: translator.RenderTranscript(msgs)}
	got, err := fitPlaygroundChatRequest("fixture", req, "", "", 16*1024, msgs)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{goal, plan, "Go ahead.", "Inventory complete.", "### Tool result (call_139)"} {
		if strings.Count(got.Content, part) != 1 {
			t.Fatal("missing or repeated anchor/last result")
		}
	}
}

func TestWireLimitEscapesAndFixedFields(t *testing.T) {
	const cap = 16 * 1024
	for _, c := range []string{"<", ">", "&", "\x01"} {
		req := stepstudio.PlaygroundChatRequest{Content: strings.Repeat(c, 5000)}
		got, err := fitPlaygroundChatRequest("fixture", req, "", "", cap, nil)
		if err != nil {
			t.Fatal(err)
		}
		wire, _ := json.Marshal(stepstudio.TurnStreamBody{ConversationID: "fixture", Kind: "chat", Chat: got})
		if len(wire) > cap {
			t.Fatalf("accepted %d > %d", len(wire), cap)
		}
	}
	for _, req := range []stepstudio.PlaygroundChatRequest{
		{Content: "x", AssetIDs: []string{strings.Repeat("x", cap)}},
		{Content: "x", SystemPrompt: strings.Repeat("x", cap)},
	} {
		if _, err := fitPlaygroundChatRequest("fixture", req, "", req.SystemPrompt, cap, nil); err == nil {
			t.Fatal("accepted unfit fixed fields")
		}
	}
}

func TestUnfitParallelGroupIsRejected(t *testing.T) {
	msgs := fitTestMessages(380)
	calls := translator.ChatMessage{Role: "assistant"}
	grouped := []translator.ChatMessage{msgs[0], calls}
	for i := 1; i < len(msgs)-1; i += 2 {
		grouped[1].ToolCalls = append(grouped[1].ToolCalls, msgs[i].ToolCalls...)
		result := msgs[i+1]
		result.Content = "done"
		grouped = append(grouped, result)
	}
	req := stepstudio.PlaygroundChatRequest{Content: translator.RenderTranscript(grouped)}
	got, err := fitPlaygroundChatRequest("fixture", req, "", "", 16*1024, grouped)
	if err == nil || got.Content != "" {
		t.Fatal("must refuse rather than send orphaned results")
	}
}

func TestUnfitPayloadDoesNotPostTurn(t *testing.T) {
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { posts.Add(1); http.Error(w, "unexpected", 500) }))
	defer server.Close()
	client := stepstudio.NewClient(server.URL, "synthetic", "web", server.Client())
	msgs := []translator.ChatMessage{{Role: "user", Content: strings.Repeat("k", maxStudioRequestBodyBytes+1)}}
	req := stepstudio.PlaygroundChatRequest{Content: translator.RenderTranscript(msgs)}
	_, _, err := startPlaygroundWithFallback(nil, context.Background(), client, "fixture", "fixture", nil, req, &translator.ExtractedRequest{}, msgs, time.Second)
	var localErr *pluginabi.Error
	if !errors.As(err, &localErr) || localErr.Code != "context_length_exceeded" || localErr.HTTPStatus != 413 || posts.Load() != 0 {
		t.Fatalf("expected local 413 and zero turn posts, got err=%v posts=%d", err, posts.Load())
	}
}

func TestWireLimitMinimumAnchorsWithEscaping(t *testing.T) {
	goal := strings.Repeat("a", 11540) + strings.Repeat("<", 460)
	msgs := fitTestMessages(160)
	msgs = msgs[:len(msgs)-1]
	msgs[0].Content = goal
	for i := range msgs {
		if msgs[i].Role == "tool" {
			msgs[i].Content = strings.Repeat("<", 1000)
		}
	}
	msgs = append([]translator.ChatMessage{{Role: "user", Content: "Earlier scope."}}, msgs...)
	req := stepstudio.PlaygroundChatRequest{Content: translator.RenderTranscript(msgs)}
	got, err := fitPlaygroundChatRequest("fixture", req, "", "", 16384, msgs)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(stepstudio.TurnStreamBody{ConversationID: "fixture", Kind: "chat", Chat: got})
	if len(body) > 16384 || !strings.Contains(got.Content, goal) || !strings.Contains(got.Content, "### Tool result (call_159)") {
		t.Fatal("lost feasible mandatory continuation")
	}
}

func TestCheckpointMarkerAtChatBoundary(t *testing.T) {
	// This is supplied input, not an authenticated source or a restore operation.
	const marker = "[task-checkpoint-restored-by-context-checkpoint] SYNTHETIC_REGISTRY_SCOPE"
	for _, role := range []string{"system", "developer"} {
		data, _ := json.Marshal(map[string]any{"messages": []any{
			map[string]any{"role": role, "content": marker},
			map[string]any{"role": "user", "content": "Run the synthetic dry-run."},
		}})
		extracted, err := translator.ParseOpenAIRequest(data, false, "", false)
		if err != nil {
			t.Fatal(err)
		}
		msgs := fitTestMessages(140)
		extracted.Messages = append(extracted.Messages, msgs[1:len(msgs)-1]...)
		req := stepstudio.PlaygroundChatRequest{Content: translator.RenderTranscript(extracted.Messages), SystemPrompt: extracted.SystemPrompt}
		got, err := fitPlaygroundChatRequest("fixture", req, extracted.BaseSystem, extracted.ToolProtocol, 16*1024, extracted.Messages)
		if err != nil {
			t.Fatal(err)
		}
		wire, _ := json.Marshal(stepstudio.TurnStreamBody{ConversationID: "fixture", Kind: "chat", Chat: got})
		// No provider call. Inspect what an isolated HTTP recipient actually reads.
		seen := make(chan bool, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var turn stepstudio.TurnStreamBody
			e := json.NewDecoder(r.Body).Decode(&turn)
			seen <- e == nil && strings.Count(turn.Chat.SystemPrompt, marker) == 1 && strings.Contains(turn.Chat.Content, "Run the synthetic dry-run.") && strings.Contains(turn.Chat.Content, "### Tool result (call_139)")
			w.WriteHeader(204)
		}))
		res, e := srv.Client().Post(srv.URL, "application/json", strings.NewReader(string(wire)))
		if e != nil {
			srv.Close()
			t.Fatal(e)
		}
		res.Body.Close()
		srv.Close()
		if !<-seen {
			t.Fatal("marker/task/result missing at fake HTTP recipient")
		}
	}
}
