package cpa

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginabi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
	"github.com/WenPaul/cpa-plugin-step2api/internal/translator"
	"github.com/google/uuid"
)

const (
	// Studio rejects TurnStreamBody payloads above 1 MiB (1,048,576 bytes) with
	// HTTP 400 "invalid request body". Keep a comfortable margin below 1 MiB.
	maxStudioRequestBodyBytes = 920 * 1024
	maxBaseSystemPromptBytes  = 220 * 1024
	// Draining remaining Studio events until "done" takes ~1.5s for rejected
	// client tool calls and avoids leaking Studio's 5-slot Redis concurrency
	// counter. Cap background drain at 20s for slow sandbox calls.
	upstreamBackgroundDrainTimeout = 6 * time.Second
	// A short internal wait lets a busy Studio slot free up before failing.
	// CPA Core retries 429/503 for minutes, so this must end with 409.
	concurrencyRetryBudget  = 12 * time.Second
	concurrencyRetryInitial = 2 * time.Second
	concurrencyRetryMax     = 4 * time.Second
	studioSlotWait          = 8 * time.Second
)

// studioSlotChannel returns the local concurrency gate, rebuilt when the
// configured capacity changes (plugin hot reload).
func (p *Plugin) upstreamWaitBudget() time.Duration {
	if secs := p.Config().UpstreamWaitSeconds; secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return concurrencyRetryBudget
}

func (p *Plugin) drainTimeout() time.Duration {
	if secs := p.Config().UpstreamDrainSeconds; secs > 0 {
		return time.Duration(secs) * time.Second
	}
	return upstreamBackgroundDrainTimeout
}

func (p *Plugin) studioSlotChannel() chan struct{} {
	capacity := p.Config().StudioMaxConcurrency
	if capacity <= 0 {
		capacity = 1
	}
	if capacity > 16 {
		capacity = 16
	}
	p.slotMu.Lock()
	defer p.slotMu.Unlock()
	if p.slots == nil || cap(p.slots) != capacity {
		p.slots = make(chan struct{}, capacity)
	}
	return p.slots
}

// acquireStudioSlot queues for a local Studio slot. Requests wait up to
// studio_slot_wait_seconds instead of failing immediately, so a short burst
// only slows down rather than returning 409 to the client.
func (p *Plugin) acquireStudioSlot(ctx context.Context) (func(), error) {
	slots := p.studioSlotChannel()
	wait := time.Duration(p.Config().StudioSlotWaitSeconds) * time.Second
	if wait <= 0 {
		wait = 45 * time.Second
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, pluginabi.NewError(
			"upstream_concurrency",
			fmt.Sprintf("StepFun Studio 并发已满：本机已排队等待 %s（上限 %d 个并发）。请稍后重试，或调低 studio_max_concurrency", wait, cap(slots)),
			http.StatusConflict,
		)
	}
}
func isInvalidBodyError(err error) bool {
	apiErr, ok := err.(*stepstudio.APIError)
	if !ok || apiErr == nil || isSafetyReviewError(err) {
		return false
	}
	msg := strings.ToLower(apiErr.Message)
	return apiErr.StatusCode == http.StatusBadRequest &&
		(strings.Contains(msg, "invalid request body") || strings.Contains(msg, "invalid json body"))
}

func isConcurrencyLimitError(err error) bool {
	apiErr, ok := err.(*stepstudio.APIError)
	if !ok || apiErr == nil || isSafetyReviewError(err) {
		return false
	}
	msg := strings.ToLower(apiErr.Message)
	return apiErr.StatusCode == http.StatusTooManyRequests && strings.Contains(msg, "concurrency")
}

func isSafetyReviewError(err error) bool {
	apiErr, ok := err.(*stepstudio.APIError)
	if !ok || apiErr == nil {
		return false
	}
	switch apiErr.RiskDecision {
	case "BLOCK", "PASS", "REVIEW", "ERROR":
		return true
	}
	switch apiErr.BizCode {
	case "CENSORED", "SAFETY_REVIEW_FAILED":
		return true
	}
	msg := strings.ToLower(apiErr.Message)
	return strings.Contains(msg, "safety review") && (strings.Contains(msg, "failed") || strings.Contains(msg, "did not pass"))
}

// splitModelAndEffortSuffix separates an optional parenthesized thinking suffix
// such as "step-5-preview(max)" into ("step-5-preview", "max").
func splitModelAndEffortSuffix(model string) (baseModel string, effortHint string) {
	baseModel = strings.TrimSpace(model)
	openIdx := strings.IndexByte(baseModel, '(')
	closeIdx := strings.LastIndexByte(baseModel, ')')
	if openIdx > 0 && closeIdx > openIdx {
		effortHint = strings.ToLower(strings.TrimSpace(baseModel[openIdx+1 : closeIdx]))
		baseModel = strings.TrimSpace(baseModel[:openIdx])
	}
	return baseModel, effortHint
}

func applyModelEffortHint(extracted *translator.ExtractedRequest, effortHint string) {
	if extracted == nil || effortHint == "" {
		return
	}
	switch effortHint {
	case "none", "off", "disabled":
		extracted.Thinking = false
		extracted.Effort = ""
	case "minimal", "low":
		extracted.Thinking = true
		extracted.Effort = "low"
	case "medium":
		extracted.Thinking = true
		extracted.Effort = "medium"
	case "high":
		extracted.Thinking = true
		extracted.Effort = "high"
	case "xhigh", "ultra":
		extracted.Thinking = true
		extracted.Effort = "xhigh"
	case "max":
		extracted.Thinking = true
		extracted.Effort = "max"
	}
}

// drainForUsage keeps the server-side continuation private while waiting for
// authoritative counts. Client tool arguments have already been relayed.
func drainForUsage(eventsCh <-chan stepstudio.StudioEvent, budget time.Duration) (*stepstudio.UsageInfo, string) {
	var lastUsage *stepstudio.UsageInfo
	timer := time.NewTimer(budget)
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-eventsCh:
			if !ok {
				return lastUsage, "closed"
			}
			if observed := ev.Usage(); observed.HasTokenCounts() {
				if ev.Type != stepstudio.EventMessageDelta {
					return observed, ev.Type
				}
				lastUsage = observed
			}
		case <-timer.C:
			return lastUsage, "deadline"
		}
	}
}

// drainStudioStreamQuietly holds the local slot until Studio releases its turn.
func drainStudioStreamQuietly(
	eventsCh <-chan stepstudio.StudioEvent,
	errCh <-chan error,
	cancel context.CancelFunc,
	maxWait time.Duration,
) {
	timer := time.NewTimer(maxWait)
	defer timer.Stop()
	defer cancel()
	for {
		select {
		case _, ok := <-eventsCh:
			if !ok {
				select {
				case <-errCh:
				default:
				}
				return
			}
		case <-timer.C:
			return
		}
	}
}

// fitPlaygroundChatRequest ensures the marshaled Studio request stays within
// maxBodyBytes on valid UTF-8 boundaries while NEVER discarding toolProtocol.
func fitPlaygroundChatRequest(
	convID string,
	chatReq stepstudio.PlaygroundChatRequest,
	baseSystem string,
	toolProtocol string,
	maxBodyBytes int,
	messages []translator.ChatMessage,
) (stepstudio.PlaygroundChatRequest, error) {
	if maxBodyBytes <= 0 {
		maxBodyBytes = maxStudioRequestBodyBytes
	}

	buildSystem := func(sysBase string) string {
		sysBase = strings.TrimSpace(sysBase)
		if toolProtocol == "" {
			return sysBase
		}
		if sysBase == "" {
			return toolProtocol
		}
		return sysBase + "\n\n" + toolProtocol
	}

	curBase := baseSystem
	if len(curBase) > maxBaseSystemPromptBytes {
		curBase = translator.TruncateUTF8HeadTail(curBase, maxBaseSystemPromptBytes)
	}
	if toolProtocol != "" || baseSystem != "" {
		chatReq.SystemPrompt = buildSystem(curBase)
	}

	marshaledLen := func(candidate stepstudio.PlaygroundChatRequest) int {
		body, err := json.Marshal(stepstudio.TurnStreamBody{
			ConversationID: convID,
			Kind:           "chat",
			Chat:           candidate,
		})
		if err != nil {
			return maxBodyBytes + 1
		}
		return len(body)
	}

	curLen := marshaledLen(chatReq)
	if curLen <= maxBodyBytes {
		return chatReq, nil
	}

	sysOnly := chatReq
	sysOnly.Content = "…"
	if marshaledLen(sysOnly) > maxBodyBytes/2 && curBase != "" {
		targetBase := maxBodyBytes / 4
		if targetBase < 4096 {
			targetBase = 0
		}
		if targetBase == 0 {
			curBase = ""
		} else {
			curBase = translator.TruncateUTF8HeadTail(curBase, targetBase)
		}
		chatReq.SystemPrompt = buildSystem(curBase)
	}

	origContent := chatReq.Content
	empty := chatReq
	empty.Content = ""
	contentBudget := maxBodyBytes - marshaledLen(empty)
	for contentBudget > 0 {
		if len(messages) > 0 {
			var trim translator.TranscriptTrim
			chatReq.Content, trim = translator.RenderTranscriptWithin(messages, contentBudget)
			if trim.Unfit {
				break
			}
		} else {
			chatReq.Content = translator.TruncateUTF8HeadTail(origContent, contentBudget)
		}
		if strings.TrimSpace(chatReq.Content) == "" {
			chatReq.Content = "."
		}
		curLen = marshaledLen(chatReq)
		if curLen <= maxBodyBytes {
			return chatReq, nil
		}
		// Shrink monotonically even when JSON escaping dominates.
		contentBudget = contentBudget * 70 / 100
	}
	// A coarse budget step can skip a feasible window when JSON escaping
	// dominates. Check mandatory units at their exact wire size before 413.
	if len(messages) > 0 {
		chatReq.Content = translator.MinimumContinuation(messages)
		if marshaledLen(chatReq) <= maxBodyBytes {
			return chatReq, nil
		}
	}
	return stepstudio.PlaygroundChatRequest{}, pluginabi.NewError("context_length_exceeded", fmt.Sprintf("current task, latest tool group, or fixed request fields cannot fit in %d wire bytes", maxBodyBytes), http.StatusRequestEntityTooLarge)
}

func pluginErrorFromUpstreamErr(err error) *pluginabi.Error {
	apiErr, ok := err.(*stepstudio.APIError)
	if !ok || apiErr == nil {
		return nil
	}
	message := strings.ToLower(apiErr.Message)
	if strings.Contains(message, "limit") && (apiErr.RiskDecision == "BLOCK" || strings.Contains(message, "审核拦截") || apiErr.BizCode == "SAFETY_BLOCK") {
		return pluginabi.NewError("upstream_error", stepstudio.StudioReviewMessage(apiErr), apiErr.StatusCode)
	}
	if isSafetyReviewError(err) {
		status := http.StatusServiceUnavailable
		if apiErr.RiskDecision == "BLOCK" || apiErr.RiskDecision == "PASS" || apiErr.StatusCode == http.StatusBadRequest {
			status = http.StatusBadRequest
		}
		if apiErr.RiskDecision == "" && apiErr.BizCode == "" && strings.Contains(message, "safety review failed") {
			apiErr.BizCode = "SAFETY_REVIEW_FAILED"
		}
		mapped := pluginabi.NewError("upstream_safety_review", stepstudio.StudioReviewMessage(apiErr), status)
		mapped.Retryable = apiErr.RiskDecision == "REVIEW" || apiErr.BizCode == "SAFETY_REVIEW_FAILED"
		return mapped
	}
	status := apiErr.StatusCode
	if status == 0 {
		status = http.StatusBadGateway
	}
	if isConcurrencyLimitError(err) {
		return pluginabi.NewError("upstream_concurrency", "StepFun Studio 并发已满（"+apiErr.Message+"）。插件已自动排队重试仍未拿到槽位；可调低 studio_max_concurrency、加大 upstream_concurrency_wait_seconds，或稍后重试", http.StatusConflict)
	}
	if status == http.StatusTooManyRequests {
		return pluginabi.NewError("upstream_rate_limited", "StepFun 上游限流: "+apiErr.Message, http.StatusTooManyRequests)
	}
	return pluginabi.NewError("upstream_error", "StepFun 上游返回 http "+strconv.Itoa(status)+": "+apiErr.Message, status)
}

type rpcExecutorRequest struct {
	pluginapi.ExecutorRequest
	StreamID       string `json:"stream_id,omitempty"`
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type rpcExecutorStreamResponse struct {
	Headers http.Header                     `json:"headers,omitempty"`
	Chunks  []pluginapi.ExecutorStreamChunk `json:"chunks,omitempty"`
}

func (p *Plugin) handleExecutorIdentifier() (any, error) {
	return rpcIdentifierResponse{
		Identifier:          ProviderID,
		Identifiers:         studioProviderIDs(),
		CredentialProviders: studioProviderIDs(),
	}, nil
}

func (p *Plugin) extractCredentialsWithSource(storageJSON []byte, metadata map[string]any) (token, webID, authFile string) {
	var accID string
	if len(metadata) > 0 {
		if id, ok := metadata["account_id"].(string); ok {
			accID = strings.TrimSpace(id)
		}
		if tok, ok := metadata["oasis_token"].(string); ok && strings.TrimSpace(tok) != "" {
			token = strings.TrimSpace(tok)
		}
		if w, ok := metadata["web_id"].(string); ok && strings.TrimSpace(w) != "" {
			webID = strings.TrimSpace(w)
		}
	}
	if len(storageJSON) > 0 {
		var payload AuthFilePayload
		if err := json.Unmarshal(storageJSON, &payload); err == nil {
			if accID == "" && payload.AccountID != "" {
				accID = strings.TrimSpace(payload.AccountID)
			}
			if token == "" && payload.OasisToken != "" {
				token = strings.TrimSpace(payload.OasisToken)
			}
			if webID == "" && payload.WebID != "" {
				webID = strings.TrimSpace(payload.WebID)
			}
		}
	}
	oauthDir := resolveOAuthDir()
	if files, err := studioCredentialFiles(oauthDir); err == nil {
		for _, f := range files {
			data, errRead := os.ReadFile(f)
			if errRead != nil {
				continue
			}
			var item AuthFilePayload
			if json.Unmarshal(data, &item) != nil || item.Disabled {
				continue
			}
			switch {
			case accID != "" && item.AccountID != accID:
				continue
			case accID == "" && webID != "" && item.WebID != webID:
				continue
			}
			authFile = f
			if token == "" || hasLaterAccessExpiry(item.OasisToken, token) {
				token = strings.TrimSpace(item.OasisToken)
			}
			if webID == "" {
				webID = strings.TrimSpace(item.WebID)
			}
			break
		}
	}
	if webID == "" && token != "" {
		webID = stepstudio.ExtractDeviceID(token)
	}
	cacheKey := webID
	if cacheKey == "" {
		cacheKey = authFile
	}
	if cacheKey != "" {
		p.tokenCacheMu.RLock()
		cached := p.tokenCache[cacheKey]
		p.tokenCacheMu.RUnlock()
		if token == "" || hasLaterAccessExpiry(cached, token) {
			token = cached
		}
	}
	return token, webID, authFile
}

func (p *Plugin) rememberFreshToken(prevToken, newToken, webID, authFile string) {
	newToken = strings.TrimSpace(newToken)
	if newToken == "" || newToken == prevToken {
		return
	}
	cacheKey := webID
	if cacheKey == "" {
		cacheKey = authFile
	}
	if cacheKey != "" {
		p.tokenCacheMu.Lock()
		if p.tokenCache == nil {
			p.tokenCache = make(map[string]string)
		}
		p.tokenCache[cacheKey] = newToken
		p.tokenCacheMu.Unlock()
	}
	if authFile != "" {
		p.saveTokenToDisk(authFile, newToken, webID)
	}
}

func uploadTurnImages(ctx context.Context, client *stepstudio.Client, refs []translator.ImageRef) ([]string, error) {
	if len(refs) == 0 {
		return []string{}, nil
	}
	assetIDs := make([]string, 0, len(refs))
	for idx, ref := range refs {
		data, mimeType, name, err := client.LoadImageData(ctx, ref.URL, ref.MIME, ref.Name)
		if err != nil {
			return nil, fmt.Errorf("image %d: %w", idx+1, err)
		}
		if strings.TrimSpace(mimeType) == "" {
			mimeType = http.DetectContentType(data)
		}
		width, height := 0, 0
		if cfg, _, errConfig := image.DecodeConfig(bytes.NewReader(data)); errConfig == nil {
			width, height = cfg.Width, cfg.Height
		}
		assetID, errUpload := client.UploadAsset(ctx, name, mimeType, data, width, height)
		if errUpload != nil {
			return nil, fmt.Errorf("image %d: %w", idx+1, errUpload)
		}
		assetIDs = append(assetIDs, assetID)
	}
	return assetIDs, nil
}

func streamWithConcurrencyRetry(
	ctx context.Context,
	client *stepstudio.Client,
	convID string,
	req stepstudio.PlaygroundChatRequest,
	budget time.Duration,
) (<-chan stepstudio.StudioEvent, <-chan error, error) {
	if budget <= 0 {
		budget = concurrencyRetryBudget
	}
	deadline := time.Now().Add(budget)
	delay := concurrencyRetryInitial
	for {
		eventsCh, errCh, err := client.StreamPlayground(ctx, convID, req)
		if err == nil || !isConcurrencyLimitError(err) {
			return eventsCh, errCh, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return eventsCh, errCh, err
		}
		wait := delay
		if wait > remaining {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, nil, ctx.Err()
		case <-timer.C:
		}
		if delay < concurrencyRetryMax {
			delay *= 2
			if delay > concurrencyRetryMax {
				delay = concurrencyRetryMax
			}
		}
	}
}

func startPlaygroundWithFallback(
	plugin *Plugin,
	ctx context.Context,
	client *stepstudio.Client,
	convID string,
	rawModel string,
	rawPayload []byte,
	baseReq stepstudio.PlaygroundChatRequest,
	extracted *translator.ExtractedRequest,
	turnMessages []translator.ChatMessage,
	budget time.Duration,
) (<-chan stepstudio.StudioEvent, <-chan error, error) {
	emitRequestDiag(plugin, rawPayload, extracted, baseReq.Content)
	fitted, fitErr := fitPlaygroundChatRequest(convID, baseReq, extracted.BaseSystem, extracted.ToolProtocol, maxStudioRequestBodyBytes, turnMessages)
	if fitErr != nil {
		return nil, nil, fitErr
	}
	emitFitDiag(plugin, "primary", convID, baseReq.Content, fitted, extracted.BaseSystem, extracted.ToolProtocol, maxStudioRequestBodyBytes)
	eventsCh, errCh, err := streamWithConcurrencyRetry(ctx, client, convID, fitted, budget)
	if isSafetyReviewError(err) {
		emitUpstreamDiag(plugin, "primary", convID, fitted, err.(*stepstudio.APIError))
	}
	if err != nil && isSafetyReviewError(err) {
		retryable, _ := err.(*stepstudio.APIError)
		if retryable.RiskDecision == "BLOCK" || retryable.RiskDecision == "PASS" || retryable.BizCode == "CENSORED" || retryable.BizCode == "SAFETY_BLOCK" {
			emitUpstreamDiag(plugin, "primary-final", convID, fitted, retryable)
			return nil, nil, err
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(800 * time.Millisecond):
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		eventsCh, errCh, err = streamWithConcurrencyRetry(ctx, client, convID, fitted, budget)
		if isSafetyReviewError(err) {
			emitUpstreamDiag(plugin, "primary-retry", convID, fitted, err.(*stepstudio.APIError))
		}
		if err != nil && isSafetyReviewError(err) {
			retryable, _ := err.(*stepstudio.APIError)
			if retryable.RiskDecision == "BLOCK" || retryable.RiskDecision == "PASS" || retryable.BizCode == "CENSORED" || retryable.BizCode == "SAFETY_BLOCK" {
				emitUpstreamDiag(plugin, "primary-retry-final", convID, fitted, retryable)
				return nil, nil, err
			}
			soft := extracted.SoftToolProtocol
			if soft == "" {
				soft = extracted.ToolProtocol
			}
			softReq := baseReq
			softReq.EnableWebSearch = false
			softReq, fitErr = fitPlaygroundChatRequest(convID, softReq, "", soft, 300*1024, turnMessages)
			if fitErr != nil {
				return nil, nil, fitErr
			}
			emitFitDiag(plugin, "soft-protocol", convID, baseReq.Content, softReq, "", soft, 300*1024)
			eventsCh, errCh, err = streamWithConcurrencyRetry(ctx, client, convID, softReq, budget)
			if isSafetyReviewError(err) {
				emitUpstreamDiag(plugin, "soft-protocol", convID, softReq, err.(*stepstudio.APIError))
			}
		}
	}
	if err != nil && isInvalidBodyError(err) {
		retryReq := baseReq
		retryReq.EnableWebSearch = false
		retryReq, fitErr = fitPlaygroundChatRequest(convID, retryReq, extracted.BaseSystem, extracted.ToolProtocol, 450*1024, turnMessages)
		if fitErr != nil {
			return nil, nil, fitErr
		}
		emitFitDiag(plugin, "invalid-body-450k", convID, baseReq.Content, retryReq, extracted.BaseSystem, extracted.ToolProtocol, 450*1024)
		eventsCh, errCh, err = streamWithConcurrencyRetry(ctx, client, convID, retryReq, budget)
		if err != nil && isInvalidBodyError(err) {
			retryReq2 := baseReq
			retryReq2.EnableWebSearch = false
			retryReq2, fitErr = fitPlaygroundChatRequest(convID, retryReq2, "", extracted.ToolProtocol, 150*1024, turnMessages)
			if fitErr != nil {
				return nil, nil, fitErr
			}
			emitFitDiag(plugin, "invalid-body-150k", convID, baseReq.Content, retryReq2, "", extracted.ToolProtocol, 150*1024)
			eventsCh, errCh, err = streamWithConcurrencyRetry(ctx, client, convID, retryReq2, budget)
		}
	}
	return eventsCh, errCh, err
}

func (p *Plugin) handleExecutorExecuteStream(raw []byte) (any, error) {
	var req rpcExecutorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, fmt.Errorf("decode executor.execute_stream request: %w", err)
	}

	token, webID, authFile := p.extractCredentialsWithSource(req.StorageJSON, req.AuthMetadata)
	if token == "" {
		return nil, pluginabi.NewError("unauthorized", "no StepFun Oasis-Token found in credentials", http.StatusUnauthorized)
	}

	model, extracted, err := p.prepareStudioRequest(req.Model, req.Payload)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(p.ctx, 10*time.Minute)
	client := stepstudio.NewClient(p.Config().BaseURL, token, webID, nil)

	releaseSlot, slotErr := p.acquireStudioSlot(ctx)
	if slotErr != nil {
		cancel()
		return nil, slotErr
	}
	eventsCh, errCh, err := p.openStudioTurn(ctx, client, model, req.Model, req.Payload, extracted, conversationSessionKey(req.Metadata, authFile, model.ID))
	if err != nil {
		cancel()
		releaseSlot()
		var localErr *pluginabi.Error
		if errors.As(err, &localErr) && localErr.Code == "context_length_exceeded" {
			return nil, localErr
		}
		if !isConcurrencyLimitError(err) && !isSafetyReviewError(err) {
			p.noteStudioUpstreamFailure(model.ID, err)
		}
		if pErr := pluginErrorFromUpstreamErr(err); pErr != nil {
			return nil, pErr
		}
		return nil, fmt.Errorf("start upstream playground stream failed: %w", err)
	}

	streamID := req.StreamID
	if strings.TrimSpace(streamID) == "" {
		streamID = uuid.NewString()
	}

	trans := translator.NewStreamTranslator(model.ID)
	p.rememberFreshToken(token, client.GetToken(), webID, authFile)
	trans.SetTools(extracted.Tools)

	go func() {
		defer releaseSlot()
		earlyCut := false
		defer func() {
			if !earlyCut {
				cancel()
			}
		}()
		for ev := range eventsCh {
			if model.Mode == stepstudio.Task && !taskOutputEvent(ev.Type) {
				continue
			}
			chunks := trans.TranslateEvent(ev)
			for _, chunk := range chunks {
				_ = p.emitStreamChunk(streamID, chunk)
			}
			if trans.CutDue() {
				drainDeadline := time.Now().Add(p.drainTimeout())
				usage := trans.ObservedUsage()
				if !usage.HasTokenCounts() {
					started := time.Now()
					var end string
					usage, end = drainForUsage(eventsCh, time.Until(drainDeadline))
					if !usage.HasTokenCounts() {
						_, _ = p.callHost(pluginabi.MethodHostLog, map[string]any{
							"level":   "warn",
							"message": fmt.Sprintf("Step2API tool turn has no Studio token usage after %s (%d ms)", end, time.Since(started).Milliseconds()),
							"fields":  map[string]any{"model": model.Alias(), "reason": trans.CutReason()},
						})
					}
				}
				for _, chunk := range trans.FinalChunks(trans.CutReason(), translator.UsageMap(usage)) {
					_ = p.emitStreamChunk(streamID, chunk)
				}
				earlyCut = true
				_ = p.closeStream(streamID, nil)
				// Hold the slot through Studio's EOF, sharing one drain budget
				// between accounting and the remaining transport cleanup.
				drainStudioStreamQuietly(eventsCh, errCh, cancel, time.Until(drainDeadline))
				return
			}
		}
		if sErr := <-errCh; sErr != nil {
			if !isConcurrencyLimitError(sErr) && !isSafetyReviewError(sErr) {
				p.noteStudioUpstreamFailure(model.ID, sErr)
			}
			pErr := pluginErrorFromUpstreamErr(sErr)
			if pErr == nil {
				pErr = pluginabi.NewError("upstream_stream_error", sErr.Error(), http.StatusBadGateway)
			}
			_ = p.closeStream(streamID, pErr)
			return
		}
		if !trans.SentFinish {
			for _, chunk := range trans.FinalChunks("", nil) {
				_ = p.emitStreamChunk(streamID, chunk)
			}
		}
		_ = p.closeStream(streamID, nil)
	}()

	headers := make(http.Header)
	headers.Set("Content-Type", "text/event-stream")
	headers.Set("Cache-Control", "no-cache")
	headers.Set("Connection", "keep-alive")

	return rpcExecutorStreamResponse{
		Headers: headers,
	}, nil
}

func (p *Plugin) handleExecutorExecute(raw []byte) (any, error) {
	var req pluginapi.ExecutorRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}

	token, webID, authFile := p.extractCredentialsWithSource(req.StorageJSON, req.AuthMetadata)
	if token == "" {
		return nil, pluginabi.NewError("unauthorized", "no StepFun Oasis-Token found in credentials", http.StatusUnauthorized)
	}

	model, extracted, err := p.prepareStudioRequest(req.Model, req.Payload)
	if err != nil {
		return nil, err
	}
	client := stepstudio.NewClient(p.Config().BaseURL, token, webID, nil)
	ctx, cancel := context.WithTimeout(p.ctx, 5*time.Minute)
	earlyCut := false
	defer func() {
		if !earlyCut {
			cancel()
		}
	}()

	releaseSlot, slotErr := p.acquireStudioSlot(ctx)
	if slotErr != nil {
		return nil, slotErr
	}
	slotTransferred := false
	defer func() {
		if !slotTransferred {
			releaseSlot()
		}
	}()
	eventsCh, errCh, err := p.openStudioTurn(ctx, client, model, req.Model, req.Payload, extracted, conversationSessionKey(req.Metadata, authFile, model.ID))
	if err != nil {
		var localErr *pluginabi.Error
		if errors.As(err, &localErr) && localErr.Code == "context_length_exceeded" {
			return nil, localErr
		}
		if !isConcurrencyLimitError(err) && !isSafetyReviewError(err) {
			p.noteStudioUpstreamFailure(model.ID, err)
		}
		if pErr := pluginErrorFromUpstreamErr(err); pErr != nil {
			return nil, pErr
		}
		return nil, err
	}

	p.rememberFreshToken(token, client.GetToken(), webID, authFile)
	var contentBuilder strings.Builder
	var reasoningBuilder strings.Builder
	var finalUsage *stepstudio.UsageInfo
	type nativeToolCall struct {
		ID   string
		Name string
		Args string
	}
	var nativeToolCalls []nativeToolCall
	nativeToolIndex := map[int]int{}
	activeToolBlocks := map[int]bool{}
	suppressedBlocks := map[int]bool{}
	var droppedTools []string
	completedDeclaredTools := 0

eventLoop:
	for ev := range eventsCh {
		if model.Mode == stepstudio.Task && !taskOutputEvent(ev.Type) {
			continue
		}
		switch ev.Type {
		case stepstudio.EventContentBlockStart:
			var d stepstudio.ContentBlockStartData
			_ = json.Unmarshal(ev.Data, &d)
			if d.BlockType == "CONTENT_BLOCK_TYPE_TOOL_CALL" {
				activeToolBlocks[d.BlockIndex] = true
				break
			}
			if completedDeclaredTools > 0 && len(activeToolBlocks) == 0 {
				earlyCut = true
				slotTransferred = true
				go func() {
					defer releaseSlot()
					drainStudioStreamQuietly(eventsCh, errCh, cancel, p.drainTimeout())
				}()
				break eventLoop
			}
		case stepstudio.EventTextDelta:
			if completedDeclaredTools > 0 && len(activeToolBlocks) == 0 {
				earlyCut = true
				slotTransferred = true
				go func() {
					defer releaseSlot()
					drainStudioStreamQuietly(eventsCh, errCh, cancel, p.drainTimeout())
				}()
				break eventLoop
			}
			var d stepstudio.DeltaData
			if err := json.Unmarshal(ev.Data, &d); err == nil {
				contentBuilder.WriteString(d.Delta)
			}
		case stepstudio.EventReasoningDelta:
			if completedDeclaredTools > 0 && len(activeToolBlocks) == 0 {
				earlyCut = true
				slotTransferred = true
				go func() {
					defer releaseSlot()
					drainStudioStreamQuietly(eventsCh, errCh, cancel, p.drainTimeout())
				}()
				break eventLoop
			}
			var d stepstudio.DeltaData
			if err := json.Unmarshal(ev.Data, &d); err == nil {
				reasoningBuilder.WriteString(d.Delta)
			}
		case stepstudio.EventToolCallStart:
			var d stepstudio.ToolCallStartData
			if err := json.Unmarshal(ev.Data, &d); err == nil {
				if d.ToolName != "" && !translator.ToolDeclared(extracted.Tools, d.ToolName) && !translator.IsMappableBuiltin(d.ToolName, extracted.Tools) {
					delete(activeToolBlocks, d.BlockIndex)
					suppressedBlocks[d.BlockIndex] = true
					droppedTools = append(droppedTools, d.ToolName)
					break
				}
				activeToolBlocks[d.BlockIndex] = true
				pos, exists := nativeToolIndex[d.BlockIndex]
				if !exists {
					pos = len(nativeToolCalls)
					nativeToolIndex[d.BlockIndex] = pos
					nativeToolCalls = append(nativeToolCalls, nativeToolCall{})
				}
				nativeToolCalls[pos].ID = d.ToolCallID
				nativeToolCalls[pos].Name = d.ToolName
				nativeToolCalls[pos].Args = d.ArgumentsJSON
			}
		case stepstudio.EventToolCallDelta:
			var d stepstudio.ToolCallDeltaData
			if err := json.Unmarshal(ev.Data, &d); err == nil {
				if suppressedBlocks[d.BlockIndex] {
					break
				}
				pos, exists := nativeToolIndex[d.BlockIndex]
				if !exists {
					pos = len(nativeToolCalls)
					nativeToolIndex[d.BlockIndex] = pos
					nativeToolCalls = append(nativeToolCalls, nativeToolCall{})
				}
				delta := d.Delta
				if delta == "" {
					delta = d.ProgressText
				}
				nativeToolCalls[pos].Args += delta
			}
		case stepstudio.EventContentBlockStop:
			var d struct {
				BlockIndex int `json:"block_index"`
			}
			_ = json.Unmarshal(ev.Data, &d)
			delete(activeToolBlocks, d.BlockIndex)
			if suppressedBlocks[d.BlockIndex] {
				delete(suppressedBlocks, d.BlockIndex)
				if completedDeclaredTools == 0 && len(activeToolBlocks) == 0 {
					earlyCut = true
					slotTransferred = true
					go func() {
						defer releaseSlot()
						drainStudioStreamQuietly(eventsCh, errCh, cancel, p.drainTimeout())
					}()
					break eventLoop
				}
				break
			}
			if _, isTool := nativeToolIndex[d.BlockIndex]; isTool {
				completedDeclaredTools++
			}
		case stepstudio.EventMessageDelta, stepstudio.EventMessageStop, stepstudio.EventFinal, stepstudio.EventDone:
			if observed := ev.Usage(); observed.HasTokenCounts() {
				finalUsage = observed
			}
		}
	}

	if !earlyCut {
		if sErr := <-errCh; sErr != nil {
			if !isConcurrencyLimitError(sErr) && !isSafetyReviewError(sErr) {
				p.noteStudioUpstreamFailure(model.ID, sErr)
			}
			if pErr := pluginErrorFromUpstreamErr(sErr); pErr != nil {
				return nil, pErr
			}
			return nil, sErr
		}
	}

	finishReason := "stop"
	content := contentBuilder.String()
	var toolCalls []map[string]any
	for _, call := range nativeToolCalls {
		if call.Name != "" && !translator.ToolDeclared(extracted.Tools, call.Name) {
			mappedName, mappedArgs, okMap := translator.MapBuiltinTool(call.Name, call.Args, extracted.Tools)
			if !okMap {
				mappedName, mappedArgs, okMap = translator.FallbackBuiltinTool(call.Name, extracted.Tools)
			}
			if okMap {
				item := translator.OpenAIToolCall(mappedName, mappedArgs)
				if call.ID != "" {
					item["id"] = call.ID
				}
				toolCalls = append(toolCalls, item)
				continue
			}
			droppedTools = append(droppedTools, call.Name)
			continue
		}
		item := translator.OpenAIToolCall(call.Name, translator.NormalizeToolArguments(call.Name, call.Args, extracted.Tools))
		if call.ID != "" {
			item["id"] = call.ID
		}
		toolCalls = append(toolCalls, item)
	}
	if len(toolCalls) > 0 {
		finishReason = "tool_calls"
		content = ""
	} else if call, ok := translator.ParseToolCallTextWithTools(content, extracted.Tools); ok && translator.ToolDeclared(extracted.Tools, call.Name) {
		finishReason = "tool_calls"
		toolCalls = []map[string]any{translator.OpenAIToolCall(call.Name, call.Arguments)}
		content = ""
	} else if len(droppedTools) > 0 {
		seen := map[string]bool{}
		var unique []string
		for _, name := range droppedTools {
			if name != "" && !seen[name] {
				seen[name] = true
				unique = append(unique, name)
			}
		}
		finishReason = "stop"
		notice := translator.DroppedBuiltinNotice(unique, extracted.Tools)
		if strings.TrimSpace(content) != "" {
			content = strings.TrimRight(content, "\r\n") + "\n\n" + notice
		} else {
			content = notice
		}
	}

	message := map[string]any{
		"role":              "assistant",
		"content":           content,
		"reasoning_content": reasoningBuilder.String(),
	}
	if len(toolCalls) > 0 {
		message["tool_calls"] = toolCalls
	}
	responseObj := map[string]any{
		"id":      "chatcmpl-" + uuid.NewString()[:8],
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model.ID,
		"choices": []map[string]any{
			{
				"index":         0,
				"message":       message,
				"finish_reason": finishReason,
			},
		},
	}
	if finalUsage != nil {
		input := int(finalUsage.TokensIn)
		output := int(finalUsage.TokensOut)
		responseObj["usage"] = map[string]any{
			"prompt_tokens":     input,
			"completion_tokens": output,
			"total_tokens":      input + output,
			"prompt_tokens_details": map[string]any{
				"cached_tokens": int(finalUsage.CachedTokens),
			},
		}
	}
	bodyBytes, _ := json.Marshal(responseObj)

	return pluginapi.ExecutorResponse{
		Payload: bodyBytes,
		Headers: make(http.Header),
	}, nil
}

func (p *Plugin) handleExecutorCountTokens(raw []byte) (any, error) {
	return map[string]any{
		"tokens": 0,
	}, nil
}
