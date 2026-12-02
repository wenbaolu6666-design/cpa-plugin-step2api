package stepplan

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginabi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
)

func TestBrowserLoginProducesOnlyPlanCredential(t *testing.T) {
	var proof string
	var authCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authCalls++
		switch r.URL.Path {
		case loginPath + "/init":
			proof = r.Header.Get("Authorization")
			if r.Method != "POST" || !strings.HasPrefix(proof, "Bearer ") || len(proof) != 71 {
				t.Errorf("invalid authorization initializer")
			}
			var data struct {
				Profile string
				Client  map[string]string
			}
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
				t.Errorf("decode login initializer: %v", err)
			}
			if data.Profile != "step_plan" || data.Client["name"] != clientName {
				t.Error("wrong subscription profile or client identity")
			}
			fmt.Fprintf(w, `{"status":0,"flow_id":"flow-123","poll_interval_sec":2,"expires_at":%d}`, time.Now().Add(time.Minute).Unix())
		case loginPath + "/poll/flow-123":
			if r.Method != "GET" || proof != r.Header.Get("Authorization") {
				t.Error("poll did not use the login session proof")
			}
			fmt.Fprint(w, `{"state":"ready","uid":"owner","credential":{"api_key":"example-issued-key","login":{"access_token":"unused-website-session"}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	p := NewPlugin(nil)
	defer p.cancel()
	p.authBase = server.URL
	start, err := p.startLogin()
	if err != nil || !strings.Contains(start.URL, "flow_id=flow-123") || strings.Contains(start.URL, proof) || start.State == "flow-123" {
		t.Fatalf("unexpected start result: %v", err)
	}
	got, err := p.pollLogin(start.State)
	if err != nil || got.Status != pluginapi.AuthLoginStatusSuccess || got.Auth.Metadata["api_key"] != "example-issued-key" {
		t.Fatalf("login did not return Plan credential: %v", err)
	}
	encoded := marshal(t, got)
	if strings.Contains(string(encoded), "unused-website-session") {
		t.Fatal("credential retained unrelated website session")
	}
	repeated, err := p.pollLogin(start.State)
	if err != nil || repeated.Auth.ID != got.Auth.ID || authCalls != 2 {
		t.Fatalf("completed poll was not idempotent: calls=%d err=%v", authCalls, err)
	}
	models, err := modelsForAuth(marshal(t, pluginapi.AuthModelRequest{AuthProvider: ProviderID, Metadata: got.Auth.Metadata}))
	if err != nil || len(models.Models) != 1 || models.Models[0].ID != modelAlias || models.Models[0].DisplayName != modelAlias {
		t.Fatalf("model not published for authenticated account: %v", err)
	}
}

func TestExecutorPreservesToolsAndEmitsNativeSSE(t *testing.T) {
	callbacks := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/step_plan/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer example-issued-key" || r.Header.Get("X-Step-Client") != clientName {
			t.Error("incorrect model endpoint or authentication")
		}
		var body struct {
			Model   string
			Stream  bool
			Options struct {
				IncludeUsage bool `json:"include_usage"`
			} `json:"stream_options"`
			Tools      []json.RawMessage
			ToolChoice string `json:"tool_choice"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Model != modelID || len(body.Tools) != 1 || body.ToolChoice != "auto" {
			t.Error("model wire request did not preserve caller tools")
		}
		if body.Stream {
			if !body.Options.IncludeUsage {
				t.Error("stream did not request usage")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"}}]}\r\n\r\n")
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"usage":{"prompt_tokens":7}}`)
	}))
	defer server.Close()
	p := NewPlugin(func(method string, data []byte) ([]byte, error) {
		var value struct {
			StreamID string `json:"stream_id"`
			Payload  []byte `json:"payload"`
			Error    string `json:"error"`
		}
		if err := json.Unmarshal(data, &value); err != nil || value.StreamID != "stream-1" || value.Error != "" {
			t.Errorf("invalid stream callback: %s, %v", method, err)
		}
		callbacks <- method + ":" + string(value.Payload)
		return []byte(`{"ok":true}`), nil
	})
	defer p.cancel()
	p.apiBase = server.URL + "/step_plan/v1"
	request := marshal(t, executionRequest{
		ExecutorRequest: pluginapi.ExecutorRequest{
			Model: modelAlias, AuthProvider: ProviderID,
			AuthMetadata: map[string]any{"api_key": "example-issued-key"},
			Payload:      []byte(`{"messages":[{"role":"user","content":"test"}],"tools":[{"type":"function","function":{"name":"test"}}],"tool_choice":"auto"}`),
		},
		StreamID: "stream-1",
	})
	got, err := p.execute(request, false)
	if err != nil || !strings.Contains(string(got.(pluginapi.ExecutorResponse).Payload), `"prompt_tokens":7`) {
		t.Fatalf("normal completion failed: %v", err)
	}
	if _, err := p.execute(request, true); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{pluginabi.MethodHostStreamEmit + `:data: {"choices":[`, `"prompt_tokens":10`, pluginabi.MethodHostStreamClose + ":"} {
		select {
		case got := <-callbacks:
			if !strings.Contains(got, want) || strings.Contains(got, "[DONE]") {
				t.Fatalf("unexpected stream callback for %q", want)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for CPA stream callback")
		}
	}
}

func marshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
