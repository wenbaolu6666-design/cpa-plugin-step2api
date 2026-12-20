package cpa

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginabi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
	"github.com/WenPaul/cpa-plugin-step2api/internal/translator"
	"github.com/tidwall/gjson"
)

func (p *Plugin) prepareStudioRequest(requested string, payload []byte) (stepstudio.ModelInfo, *translator.ExtractedRequest, error) {
	cfg := p.Config()
	requested, effort := splitModelAndEffortSuffix(CleanModelName(requested, cfg.ModelPrefix))
	id, mode := stepstudio.ParseModel(requested)
	model, found := p.catalog.find(id, mode)
	if !found {
		return model, nil, pluginabi.NewError("model_not_found", "Studio does not list this model for "+string(mode), http.StatusNotFound)
	}
	thinking, defaultEffort, search := cfg.studioDefaults(mode)
	extracted, err := translator.ParseOpenAIRequest(payload, thinking, defaultEffort, search)
	if err != nil {
		return model, nil, err
	}
	body := gjson.ParseBytes(payload)
	if mode == stepstudio.Task {
		if parameter := unsupportedTaskParameter(body, extracted); parameter != "" {
			return model, nil, pluginabi.NewError("unsupported_task_parameter",
				"Studio Task does not accept "+parameter+" through this interface; use the -playground model for API chat controls", http.StatusBadRequest)
		}
	}
	if len(extracted.Images) > 0 && !model.SupportsVision {
		return model, nil, pluginabi.NewError("unsupported_image_input", "This Studio model does not accept image input", http.StatusBadRequest)
	}
	applyModelEffortHint(extracted, effort)
	applyStudioModelSettings(model, extracted, body, cfg)
	return model, extracted, nil
}

func unsupportedTaskParameter(body gjson.Result, extracted *translator.ExtractedRequest) string {
	if len(extracted.Images) > 8 {
		return "more than eight image attachments"
	}
	if len(extracted.Tools) != 0 {
		return "client-provided tools"
	}
	for _, key := range []string{"temperature", "top_p", "max_tokens", "max_completion_tokens", "max_output_tokens", "frequency_penalty", "presence_penalty", "stop"} {
		if value := body.Get(key); value.Exists() && value.Type != gjson.Null {
			return key
		}
	}
	if body.Get("web_search").Bool() || body.Get("enable_web_search").Bool() {
		return "an explicit web_search switch"
	}
	return ""
}

func (cfg PluginConfig) studioDefaults(mode stepstudio.Mode) (bool, string, bool) {
	thinking := cfg.DefaultThinking
	effort := cfg.DefaultEffort
	webSearch := false
	thinkingOverride, effortOverride := cfg.TaskThinking, cfg.TaskEffort
	if mode == stepstudio.Playground {
		thinkingOverride, effortOverride = cfg.PlaygroundThinking, cfg.PlaygroundEffort
		webSearch = cfg.DefaultWebSearch
		webSearch = cfg.PlaygroundWebSearch.value(cfg.DefaultWebSearch)
	}
	thinking = thinkingOverride.value(thinking)
	if effortOverride != "" {
		effort = strings.ToLower(strings.TrimSpace(effortOverride))
	}
	return thinking, effort, webSearch
}

func applyStudioModelSettings(model stepstudio.ModelInfo, req *translator.ExtractedRequest, body gjson.Result, cfg PluginConfig) {
	if !model.SupportsThinking {
		req.Thinking = false
	}
	switch {
	case !req.Thinking:
		req.Effort = ""
	case !slices.Contains(model.AllowedEfforts, req.Effort):
		ordered := []string{"low", "medium", "high", "xhigh", "max"}
		start := slices.Index(ordered, req.Effort)
		req.Effort = model.DefaultEffort
		for i := start; i >= 0; i-- {
			if slices.Contains(model.AllowedEfforts, ordered[i]) {
				req.Effort = ordered[i]
				break
			}
		}
	}
	if !model.SupportsWebSearch {
		req.EnableWebSearch = false
	}
	for _, param := range model.Parameters {
		limit := func(v float64) float64 { return min(param.Max, max(param.Min, v)) }
		switch param.Key {
		case "temperature":
			v := param.Default
			if cfg.PlaygroundTemperature != nil {
				v = *cfg.PlaygroundTemperature
			}
			if raw := body.Get(param.Key); raw.Type == gjson.Number {
				v = raw.Float()
			}
			req.Temperature = limit(v)
		case "max_tokens":
			v := param.Default
			if cfg.PlaygroundMaxTokens != nil {
				v = float64(*cfg.PlaygroundMaxTokens)
			}
			for _, field := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
				if body.Get(field).Type == gjson.Number {
					v = float64(req.MaxTokens)
					break
				}
			}
			req.MaxTokens = int(limit(v))
		case "top_p":
			v := param.Default
			if cfg.PlaygroundTopP != nil {
				v = *cfg.PlaygroundTopP
			}
			if req.TopP != nil {
				v = *req.TopP
			}
			v = limit(v)
			req.TopP = &v
		case "frequency_penalty":
			v := param.Default
			if cfg.PlaygroundFrequencyPenalty != nil {
				v = *cfg.PlaygroundFrequencyPenalty
			}
			if req.FrequencyPenalty != nil {
				v = *req.FrequencyPenalty
			}
			v = limit(v)
			req.FrequencyPenalty = &v
		}
	}
}

func taskOutputEvent(event string) bool {
	switch event {
	case stepstudio.EventMessageStart, stepstudio.EventTextDelta, stepstudio.EventReasoningDelta,
		stepstudio.EventMessageDelta, stepstudio.EventMessageStop, stepstudio.EventFinal, stepstudio.EventDone:
		return true
	default:
		return false
	}
}

func (p *Plugin) openStudioTurn(ctx context.Context, client *stepstudio.Client, model stepstudio.ModelInfo,
	requested string, payload []byte, extracted *translator.ExtractedRequest, sessionKey string) (<-chan stepstudio.StudioEvent, <-chan error, error) {
	text := strings.TrimSpace(translator.RenderTranscript(extracted.Messages))
	if text == "" {
		return nil, nil, pluginabi.NewError("invalid_request", "Studio requires a text prompt", http.StatusBadRequest)
	}
	if model.Mode == stepstudio.Task {
		if instructions := strings.TrimSpace(extracted.BaseSystem); instructions != "" {
			text = fmt.Sprintf("Instructions:\n%s\n\nConversation:\n%s", instructions, text)
		}
		var attachments []stepstudio.TaskAttachment
		for _, image := range extracted.Images {
			attachments = append(attachments, stepstudio.TaskAttachment{URL: image.URL, MIME: image.MIME, Name: image.Name})
		}
		return client.StreamTask(ctx, stepstudio.TaskRequest{
			Model: model.ID, Text: text, Thinking: extracted.Thinking, Effort: extracted.Effort, Attachments: attachments,
		})
	}
	assets, err := uploadTurnImages(ctx, client, extracted.Images)
	if err != nil {
		return nil, nil, pluginabi.NewError("image_upload_failed", "上传图片到 StepFun Studio 失败: "+err.Error(), http.StatusBadGateway)
	}
	conversation, turnMessages, err := p.planConversationTurn(ctx, client, sessionKey, extracted)
	if err != nil {
		return nil, nil, fmt.Errorf("create Studio conversation: %w", err)
	}
	turnText := strings.TrimSpace(translator.RenderTranscript(turnMessages))
	if turnText == "" {
		p.dropConversation(sessionKey)
		conversation, turnMessages, err = p.planConversationTurn(ctx, client, "", extracted)
		if err != nil {
			return nil, nil, fmt.Errorf("create Studio conversation: %w", err)
		}
		turnText = strings.TrimSpace(translator.RenderTranscript(turnMessages))
	}
	chat := stepstudio.PlaygroundChatRequest{
		Model: stepstudio.ChatModelPayload{
			ModelID: model.ID,
			Config: stepstudio.ChatModelConfig{
				MaxTokens: extracted.MaxTokens, Temperature: extracted.Temperature, TopP: extracted.TopP,
				FrequencyPenalty: extracted.FrequencyPenalty, Thinking: extracted.Thinking, Effort: extracted.Effort,
			},
		},
		Content: turnText, SystemPrompt: extracted.SystemPrompt, AssetIDs: assets, EnableWebSearch: extracted.EnableWebSearch,
	}
	events, errCh, err := startPlaygroundWithFallback(p, ctx, client, conversation, requested, payload, chat, extracted, turnMessages, p.upstreamWaitBudget())
	if err != nil && !isSafetyReviewError(err) && !strings.Contains(strings.ToLower(err.Error()), "invalid request body") {
		p.dropConversation(sessionKey)
	}
	return events, errCh, err
}
