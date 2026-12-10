package cpa

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"strings"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
	"github.com/WenPaul/cpa-plugin-step2api/internal/translator"
)

// Studio keeps conversation context server-side, so a follow-up turn only needs
// the messages the client added since the previous turn. Re-sending the whole
// transcript every turn is what forced history truncation and made the model
// redo work it had already finished.
const (
	conversationReuseTTL = 30 * time.Minute
	conversationReuseMax = 64
)

type studioConversation struct {
	id        string
	hashes    []uint64
	systemSig uint64
	used      time.Time
}

func fingerprintString(value string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(value))
	return h.Sum64()
}

func messageFingerprint(msg translator.ChatMessage) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(msg.Role))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(msg.ToolCallID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(msg.Content))
	if len(msg.ToolCalls) > 0 {
		if raw, err := json.Marshal(msg.ToolCalls); err == nil {
			_, _ = h.Write(raw)
		}
	}
	return h.Sum64()
}

func fingerprintMessages(messages []translator.ChatMessage) []uint64 {
	out := make([]uint64, len(messages))
	for i, msg := range messages {
		out[i] = messageFingerprint(msg)
	}
	return out
}

// conversationSessionKey binds reuse to one client session, credential and
// model. Without a session identifier reuse is disabled and every request keeps
// the previous full-transcript behaviour.
func conversationSessionKey(metadata map[string]any, authFile, modelID string) string {
	for _, key := range []string{"canonical_session_id", "execution_session_id"} {
		if value, ok := metadata[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value) + "|" + authFile + "|" + modelID
		}
	}
	return ""
}

func (p *Plugin) dropConversation(key string) {
	if key == "" {
		return
	}
	p.convMu.Lock()
	delete(p.convs, key)
	p.convMu.Unlock()
}

func (p *Plugin) evictConversationsLocked() {
	for len(p.convs) > conversationReuseMax {
		oldestKey := ""
		var oldest time.Time
		for key, st := range p.convs {
			if oldestKey == "" || st.used.Before(oldest) {
				oldestKey, oldest = key, st.used
			}
		}
		if oldestKey == "" {
			return
		}
		delete(p.convs, oldestKey)
	}
}

// planConversationTurn reuses the session's Studio conversation and returns only
// the messages that are new since the previous turn. Any divergence (compaction,
// edited history, changed system prompt, expired state) falls back to a fresh
// conversation carrying the full transcript.
func (p *Plugin) planConversationTurn(ctx context.Context, client *stepstudio.Client, key string,
	extracted *translator.ExtractedRequest) (string, []translator.ChatMessage, error) {
	messages := extracted.Messages
	systemSig := fingerprintString(extracted.SystemPrompt)

	if key != "" {
		p.convMu.Lock()
		st := p.convs[key]
		if st != nil && time.Since(st.used) > conversationReuseTTL {
			delete(p.convs, key)
			st = nil
		}
		if st != nil && st.systemSig == systemSig && len(messages) > len(st.hashes) {
			match := true
			for i, hash := range st.hashes {
				if messageFingerprint(messages[i]) != hash {
					match = false
					break
				}
			}
			if match {
				delta := messages[len(st.hashes):]
				st.hashes = fingerprintMessages(messages)
				st.used = time.Now()
				id := st.id
				p.convMu.Unlock()
				return id, delta, nil
			}
		}
		p.convMu.Unlock()
	}

	id, err := client.CreateConversation(ctx)
	if err != nil {
		return "", nil, err
	}
	if key != "" {
		p.convMu.Lock()
		if p.convs == nil {
			p.convs = make(map[string]*studioConversation)
		}
		p.convs[key] = &studioConversation{
			id: id, hashes: fingerprintMessages(messages), systemSig: systemSig, used: time.Now(),
		}
		p.evictConversationsLocked()
		p.convMu.Unlock()
	}
	return id, messages, nil
}
