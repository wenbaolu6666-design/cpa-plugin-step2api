package cpa

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
	"github.com/WenPaul/cpa-plugin-step2api/internal/translator"
)

func reuseTestClient(t *testing.T, created *atomic.Int32) *stepstudio.Client {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := created.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"conversation":{"conversation_id":"conv_%d"}}`, n)
	}))
	t.Cleanup(server.Close)
	return stepstudio.NewClient(server.URL, "not-a-jwt", "web", server.Client())
}

func reuseMessages(n int) []translator.ChatMessage {
	msgs := []translator.ChatMessage{{Role: "user", Content: "task"}}
	for i := 0; i < n; i++ {
		msgs = append(msgs,
			translator.ChatMessage{Role: "assistant", Content: fmt.Sprintf("step %d", i)},
			translator.ChatMessage{Role: "user", Content: fmt.Sprintf("next %d", i)},
		)
	}
	return msgs
}

func TestPlanConversationTurnReusesAndSendsOnlyDelta(t *testing.T) {
	var created atomic.Int32
	client := reuseTestClient(t, &created)
	p := NewPlugin(nil)
	ctx := context.Background()

	first := reuseMessages(3)
	id1, turn1, err := p.planConversationTurn(ctx, client, "sess|auth|model", &translator.ExtractedRequest{Messages: first, SystemPrompt: "sys"})
	if err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if len(turn1) != len(first) {
		t.Fatalf("first turn must carry full history, got %d", len(turn1))
	}

	second := append(append([]translator.ChatMessage{}, first...), translator.ChatMessage{Role: "user", Content: "brand new"})
	id2, turn2, err := p.planConversationTurn(ctx, client, "sess|auth|model", &translator.ExtractedRequest{Messages: second, SystemPrompt: "sys"})
	if err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if id2 != id1 {
		t.Fatalf("expected conversation reuse, got %s then %s", id1, id2)
	}
	if len(turn2) != 1 || turn2[0].Content != "brand new" {
		t.Fatalf("expected only the new message, got %d messages", len(turn2))
	}
	if created.Load() != 1 {
		t.Fatalf("expected exactly one upstream conversation, got %d", created.Load())
	}
}

func TestPlanConversationTurnFallsBackOnDivergence(t *testing.T) {
	var created atomic.Int32
	client := reuseTestClient(t, &created)
	p := NewPlugin(nil)
	ctx := context.Background()
	key := "sess|auth|model"

	base := reuseMessages(3)
	if _, _, err := p.planConversationTurn(ctx, client, key, &translator.ExtractedRequest{Messages: base, SystemPrompt: "sys"}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	edited := append([]translator.ChatMessage{}, base...)
	edited[1].Content = "rewritten history"
	edited = append(edited, translator.ChatMessage{Role: "user", Content: "after edit"})
	_, turn, err := p.planConversationTurn(ctx, client, key, &translator.ExtractedRequest{Messages: edited, SystemPrompt: "sys"})
	if err != nil {
		t.Fatalf("edited: %v", err)
	}
	if len(turn) != len(edited) {
		t.Fatal("edited history must fall back to a full transcript")
	}

	grown := append(append([]translator.ChatMessage{}, base...), translator.ChatMessage{Role: "user", Content: "new"})
	_, turn2, err := p.planConversationTurn(ctx, client, key, &translator.ExtractedRequest{Messages: grown, SystemPrompt: "changed system"})
	if err != nil {
		t.Fatalf("system change: %v", err)
	}
	if len(turn2) != len(grown) {
		t.Fatal("changed system prompt must start a fresh conversation")
	}

	if _, turn3, err := p.planConversationTurn(ctx, client, "", &translator.ExtractedRequest{Messages: grown, SystemPrompt: "changed system"}); err != nil || len(turn3) != len(grown) {
		t.Fatal("missing session key must disable reuse")
	}
}
