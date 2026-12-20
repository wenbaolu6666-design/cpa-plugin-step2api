package stepstudio

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	CreateConversationPath     = "/api/step.openapi.devcenter.Dashboard/CreateConversation"
	PlaygroundStreamPath       = "/api/stdhttp/v1/studio/stream"
	StudioFileUploadPath       = "/api/stdhttp/v1/studio/file"
	QueryStudioRateLimitPath   = "/api/step.openapi.devcenter.Dashboard/QueryStudioRateLimit"
	GetStepPlanStatusPath      = "/api/step.openapi.devcenter.Dashboard/GetStepPlanStatus"
	QueryAccountBalancePath    = "/api/step.openapi.devcenter.Dashboard/QueryAccountBalance"
	QueryStepPlanRateLimitPath = "/api/step.openapi.devcenter.Dashboard/QueryStepPlanRateLimit"
)

type PlatformAccountBalanceResponse struct {
	Balance           string `json:"balance"`
	Payment           string `json:"payment"`
	CostTotal         string `json:"cost_total"`
	Voucher           string `json:"voucher"`
	Credit            string `json:"credit"`
	VoucherExpireTime int64  `json:"voucher_expire_time"`
}

type StepPlanCreditBucket struct {
	Type           int    `json:"type"`
	CreditTotal    string `json:"credit_total"`
	CreditResidual string `json:"credit_residual"`
	ExpireAt       string `json:"expire_at"`
	NextResetAt    string `json:"next_reset_at"`
}

type StepPlanCreditRateLimit struct {
	SubscriptionCreditLeftRate  float64                `json:"subscription_credit_left_rate"`
	SubscriptionCreditResetTime string                 `json:"subscription_credit_reset_time"`
	TopupCreditLeftRate         float64                `json:"topup_credit_left_rate"`
	CreditBuckets               []StepPlanCreditBucket `json:"credit_buckets"`
}

type StepPlanRateLimitResponse struct {
	Status                 int                      `json:"status"`
	Desc                   string                   `json:"desc"`
	PlanFamily             int                      `json:"plan_family"`
	FiveHourUsageLeftRate  float64                  `json:"five_hour_usage_left_rate"`
	FiveHourUsageResetTime string                   `json:"five_hour_usage_reset_time"`
	WeeklyUsageLeftRate    float64                  `json:"weekly_usage_left_rate"`
	WeeklyUsageResetTime   string                   `json:"weekly_usage_reset_time"`
	PlanCreditRateLimit    *StepPlanCreditRateLimit `json:"plan_credit_rate_limit"`
}

type StudioCreditRateLimit struct {
	SubscriptionCreditLeftRate  float64 `json:"subscription_credit_left_rate"`
	SubscriptionCreditResetTime string  `json:"subscription_Credit_reset_time"`
}

type StudioRateLimitResponse struct {
	FreeRate               float64                `json:"free_rate"`
	FiveHourUsageLeftRate  float64                `json:"five_hour_usage_left_rate"`
	FiveHourUsageResetTime string                 `json:"five_hour_usage_reset_time"`
	WeeklyUsageLeftRate    float64                `json:"weekly_usage_left_rate"`
	WeeklyUsageResetTime   string                 `json:"weekly_usage_reset_time"`
	CreditRateLimit        *StudioCreditRateLimit `json:"credit_rate_limit"`
}

type StepPlanSubscription struct {
	PlanType    int    `json:"plan_type"`
	Name        string `json:"name"`
	Status      int    `json:"status"`
	PayChannel  int    `json:"pay_channel"`
	ActivatedAt string `json:"activated_at"`
	ExpiredAt   string `json:"expired_at"`
	AutoRenew   bool   `json:"auto_renew"`
	PlanID      string `json:"plan_id"`
	PlanFamily  int    `json:"plan_family"`
}

type StepPlanStatusResponse struct {
	Status       int                   `json:"status"`
	Desc         string                `json:"desc"`
	Subscription *StepPlanSubscription `json:"subscription"`
	NextRenew    *StepPlanNextRenew    `json:"next_renew"`
}

type StepPlanNextRenew struct {
	PlanName     string `json:"plan_name"`
	BillingCycle int    `json:"billing_cycle"`
	Amount       string `json:"amount"`
	NextDeductAt string `json:"next_deduct_at"`
}

type ChatModelConfig struct {
	TopP             *float64 `json:"top_p,omitempty"`
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty"`
	MaxTokens        int      `json:"max_tokens,omitempty"`
	Temperature      float64  `json:"temperature"`
	Thinking         bool     `json:"thinking"`
	Effort           string   `json:"effort,omitempty"`
}

type ChatModelPayload struct {
	ModelID string          `json:"model_id"`
	Config  ChatModelConfig `json:"config"`
}

type PlaygroundChatRequest struct {
	Model           ChatModelPayload `json:"model"`
	Content         string           `json:"content"`
	SystemPrompt    string           `json:"system_prompt,omitempty"`
	AssetIDs        []string         `json:"asset_ids"`
	EnableWebSearch bool             `json:"enable_web_search"`
}

type TurnStreamBody struct {
	ConversationID string                `json:"conversation_id"`
	Kind           string                `json:"kind"`
	Chat           PlaygroundChatRequest `json:"chat"`
}

type APIError struct {
	StatusCode   int    `json:"status_code"`
	Code         int    `json:"code"`
	BizCode      string `json:"biz_code"`
	Message      string `json:"message"`
	RiskDecision string `json:"risk_decision,omitempty"`
	Raw          string `json:"raw,omitempty"`
}

func (e *APIError) Error() string {
	if e.BizCode != "" {
		return fmt.Sprintf("stepfun upstream http %d (biz_code=%s): %s", e.StatusCode, e.BizCode, e.Message)
	}
	return fmt.Sprintf("stepfun upstream http %d: %s", e.StatusCode, e.Message)
}

type Client struct {
	baseURL    string
	token      string
	webID      string
	httpClient *http.Client
	mu         sync.RWMutex
}

func NewClient(baseURL, oasisToken, webID string, client *http.Client) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	if client == nil {
		client = &http.Client{
			Timeout: 300 * time.Second,
		}
	}
	if webID == "" {
		webID = ExtractDeviceID(oasisToken)
		if webID == "" {
			webID = uuid.NewString()
		}
	}
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		token:      oasisToken,
		webID:      webID,
		httpClient: client,
	}
}

func (c *Client) SetToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token = token
}

func (c *Client) GetToken() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.token
}

func (c *Client) EnsureFreshToken(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if NeedsRefresh(c.token, DefaultMarginSec*time.Second) {
		newTok, err := RefreshToken(ctx, c.httpClient, c.baseURL, c.token, c.webID)
		if err != nil {
			return fmt.Errorf("ensure fresh token failed: %w", err)
		}
		c.token = newTok
	}
	return nil
}

func (c *Client) applyHeaders(req *http.Request) {
	c.mu.RLock()
	tok := c.token
	webID := c.webID
	c.mu.RUnlock()

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "Oasis-Token="+tok)
	req.Header.Set("oasis-appid", AppID)
	req.Header.Set("oasis-platform", Platform)
	req.Header.Set("oasis-language", Language)
	if webID != "" {
		req.Header.Set("oasis-webid", webID)
	}
}

func (c *Client) QueryRateLimit(ctx context.Context) (*StudioRateLimitResponse, error) {
	_ = c.EnsureFreshToken(ctx)

	targetURL := c.baseURL + QueryStudioRateLimitPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader("{}"))
	if err != nil {
		return nil, fmt.Errorf("create rate limit request: %w", err)
	}
	c.applyHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rate limit http error: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusUnauthorized {
		if newTok, errRef := RefreshToken(ctx, c.httpClient, c.baseURL, c.GetToken(), c.webID); errRef == nil && newTok != "" {
			c.SetToken(newTok)
			reqRetry, _ := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader("{}"))
			c.applyHeaders(reqRetry)
			if respRetry, errRetry := c.httpClient.Do(reqRetry); errRetry == nil {
				defer respRetry.Body.Close()
				if respRetry.StatusCode < 400 {
					bodyBytes, _ = io.ReadAll(respRetry.Body)
					resp.StatusCode = respRetry.StatusCode
				}
			}
		}
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("rate limit returned http %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var res StudioRateLimitResponse
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, fmt.Errorf("unmarshal rate limit response: %w", err)
	}
	return &res, nil
}

func (c *Client) GetStepPlanStatus(ctx context.Context) (*StepPlanStatusResponse, error) {
	_ = c.EnsureFreshToken(ctx)

	targetURL := c.baseURL + GetStepPlanStatusPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader("{}"))
	if err != nil {
		return nil, fmt.Errorf("create step plan request: %w", err)
	}
	c.applyHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("step plan http error: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusUnauthorized {
		if newTok, errRef := RefreshToken(ctx, c.httpClient, c.baseURL, c.GetToken(), c.webID); errRef == nil && newTok != "" {
			c.SetToken(newTok)
			reqRetry, _ := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader("{}"))
			c.applyHeaders(reqRetry)
			if respRetry, errRetry := c.httpClient.Do(reqRetry); errRetry == nil {
				defer respRetry.Body.Close()
				if respRetry.StatusCode < 400 {
					bodyBytes, _ = io.ReadAll(respRetry.Body)
					resp.StatusCode = respRetry.StatusCode
				}
			}
		}
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("step plan returned http %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var res StepPlanStatusResponse
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, fmt.Errorf("unmarshal step plan response: %w", err)
	}
	return &res, nil
}

func (c *Client) QueryAccountBalance(ctx context.Context) (*PlatformAccountBalanceResponse, error) {
	_ = c.EnsureFreshToken(ctx)

	targetURL := c.baseURL + QueryAccountBalancePath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader("{}"))
	if err != nil {
		return nil, fmt.Errorf("create account balance request: %w", err)
	}
	c.applyHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("account balance http error: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("account balance returned http %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var res PlatformAccountBalanceResponse
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, fmt.Errorf("unmarshal account balance response: %w", err)
	}
	return &res, nil
}

func (c *Client) QueryStepPlanRateLimit(ctx context.Context) (*StepPlanRateLimitResponse, error) {
	_ = c.EnsureFreshToken(ctx)

	targetURL := c.baseURL + QueryStepPlanRateLimitPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, strings.NewReader("{}"))
	if err != nil {
		return nil, fmt.Errorf("create step plan rate limit request: %w", err)
	}
	c.applyHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("step plan rate limit http error: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("step plan rate limit returned http %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var res StepPlanRateLimitResponse
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, fmt.Errorf("unmarshal step plan rate limit response: %w", err)
	}
	return &res, nil
}

// UploadAsset uploads one image/file to Studio and returns its asset_id.
func (c *Client) UploadAsset(ctx context.Context, filename, mimeType string, data []byte, width, height int) (string, error) {
	_ = c.EnsureFreshToken(ctx)

	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{
		"name":     "file",
		"filename": filename,
	}))
	header.Set("Content-Type", mimeType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return "", fmt.Errorf("create upload part: %w", err)
	}
	if _, err := part.Write(data); err != nil {
		return "", fmt.Errorf("write upload part: %w", err)
	}
	if width > 0 && height > 0 {
		if err := writer.WriteField("meta_data", fmt.Sprintf(`{"width":%d,"height":%d}`, width, height)); err != nil {
			return "", fmt.Errorf("write upload metadata: %w", err)
		}
	}
	if err := writer.Close(); err != nil {
		return "", fmt.Errorf("finalize upload body: %w", err)
	}

	assetID, status, err := c.postAsset(ctx, buf.Bytes(), writer.FormDataContentType())
	if status == http.StatusUnauthorized {
		if newTok, errRefresh := RefreshToken(ctx, c.httpClient, c.baseURL, c.GetToken(), c.webID); errRefresh == nil && newTok != "" {
			c.SetToken(newTok)
			assetID, _, err = c.postAsset(ctx, buf.Bytes(), writer.FormDataContentType())
		}
	}
	return assetID, err
}

func (c *Client) postAsset(ctx context.Context, body []byte, contentType string) (string, int, error) {
	targetURL := c.baseURL + StudioFileUploadPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return "", 0, fmt.Errorf("create upload request: %w", err)
	}
	c.applyHeaders(req)
	req.Header.Set("Content-Type", contentType)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("upload asset http error: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		var payload struct {
			Code    int    `json:"code"`
			BizCode string `json:"biz_code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(bodyBytes, &payload) == nil && (payload.BizCode != "" || payload.Message != "") {
			return "", resp.StatusCode, &APIError{
				StatusCode: resp.StatusCode,
				Code:       payload.Code,
				BizCode:    payload.BizCode,
				Message:    payload.Message,
				Raw:        string(bodyBytes),
			}
		}
		return "", resp.StatusCode, fmt.Errorf("upload asset returned http %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var parsed struct {
		Data struct {
			Asset struct {
				AssetID string `json:"asset_id"`
			} `json:"asset"`
		} `json:"data"`
	}
	if err := json.Unmarshal(bodyBytes, &parsed); err != nil {
		return "", resp.StatusCode, fmt.Errorf("decode upload asset response: %w", err)
	}
	if strings.TrimSpace(parsed.Data.Asset.AssetID) == "" {
		return "", resp.StatusCode, fmt.Errorf("upload asset response missing asset_id: %s", string(bodyBytes))
	}
	return parsed.Data.Asset.AssetID, resp.StatusCode, nil
}

func (c *Client) CreateConversation(ctx context.Context) (string, error) {
	_ = c.EnsureFreshToken(ctx)

	bodyJSON, _ := json.Marshal(map[string]any{
		"type": "CONVERSATION_TYPE_CHAT",
	})

	targetURL := c.baseURL + CreateConversationPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(bodyJSON))
	if err != nil {
		return "", fmt.Errorf("create conversation request: %w", err)
	}
	c.applyHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("create conversation http error: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("create conversation returned http %d: %s", resp.StatusCode, string(bodyBytes))
	}

	var res struct {
		Conversation struct {
			ConversationID string `json:"conversation_id"`
		} `json:"conversation"`
	}
	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return "", fmt.Errorf("unmarshal create conversation response: %w", err)
	}
	if res.Conversation.ConversationID == "" {
		return "", errors.New("empty conversation_id returned from upstream")
	}
	return res.Conversation.ConversationID, nil
}

func (c *Client) StreamPlayground(
	ctx context.Context,
	conversationID string,
	chatReq PlaygroundChatRequest,
) (<-chan StudioEvent, <-chan error, error) {
	_ = c.EnsureFreshToken(ctx)

	body := TurnStreamBody{
		ConversationID: conversationID,
		Kind:           "chat",
		Chat:           chatReq,
	}
	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal stream request body: %w", err)
	}

	targetURL := c.baseURL + PlaygroundStreamPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, nil, fmt.Errorf("create stream request: %w", err)
	}
	c.applyHeaders(req)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("post stream error: %w", err)
	}
	return readStudioStream(ctx, resp, nil)
}

func studioStreamError(data ErrorData) *APIError {
	apiErr := &APIError{StatusCode: http.StatusInternalServerError, Code: 0, BizCode: data.Code, Message: data.Message, RiskDecision: data.RiskDecision, Raw: data.Raw}
	if apiErr.BizCode == "CENSORED" || apiErr.BizCode == "SAFETY_BLOCK" || apiErr.BizCode == "SAFETY_REVIEW_FAILED" || apiErr.RiskDecision == "BLOCK" || apiErr.RiskDecision == "PASS" || strings.Contains(strings.ToLower(apiErr.Message), "safety review") {
		apiErr.StatusCode = http.StatusBadRequest
	}
	return normalizeStudioAPIError(apiErr)
}

func normalizeStudioAPIError(apiErr *APIError) *APIError {
	if apiErr == nil {
		return nil
	}
	normalized := strings.ToLower(apiErr.Message)
	if strings.Contains(normalized, "limit") && (apiErr.BizCode == "CENSORED" || apiErr.BizCode == "SAFETY_BLOCK" || strings.Contains(normalized, "concurrency")) {
		return apiErr
	}
	if apiErr.RiskDecision == "BLOCK" || apiErr.RiskDecision == "PASS" || strings.Contains(normalized, "内容审核明确拦截") || strings.Contains(normalized, "明确拦截") || strings.Contains(normalized, "内容审核拦截") || strings.Contains(normalized, "审核拦截为异常") {
		apiErr.RiskDecision = strings.ToUpper(strings.TrimSpace(apiErr.RiskDecision))
		if apiErr.RiskDecision == "" && apiErr.BizCode == "" {
			apiErr.BizCode = "SAFETY_BLOCK"
		}
	} else if strings.Contains(normalized, "safety") && strings.Contains(normalized, "review") && strings.Contains(normalized, "did not pass") {
		apiErr.RiskDecision = "BLOCK"
	} else if strings.Contains(normalized, "审核未能完成") || (apiErr.BizCode == "CENSORED" && apiErr.RiskDecision == "" && strings.Contains(normalized, "未完成")) {
		apiErr.BizCode = "SAFETY_REVIEW_FAILED"
	} else if strings.Contains(normalized, "safety") && strings.Contains(normalized, "review") && strings.Contains(normalized, "failed") {
		apiErr.BizCode = "SAFETY_REVIEW_FAILED"
	}
	if apiErr.BizCode == "SAFETY_REVIEW_FAILED" || strings.Contains(normalized, "未完成内容审核") || strings.Contains(normalized, "审核被中断") {
		apiErr.BizCode = "SAFETY_REVIEW_FAILED"
	}
	if apiErr.RiskDecision == "BLOCK" && apiErr.BizCode == "" {
		apiErr.BizCode = "SAFETY_BLOCK"
	}
	apiErr.Message = StudioReviewMessage(apiErr)
	return apiErr
}

func StudioReviewMessage(apiErr *APIError) string {
	if apiErr == nil {
		return ""
	}
	switch apiErr.RiskDecision {
	case "BLOCK":
		if strings.Contains(strings.ToLower(apiErr.Message), "limit") {
			return apiErr.Message
		}
		return "StepFun 内容审核明确拦截，本轮已停止。若确认是正常内容，请向服务方反馈。"
	case "PASS":
		return "StepFun 内容审核返回异常时不放行，本轮已停止。请稍后重试。"
	}
	if apiErr.BizCode == "SAFETY_REVIEW_FAILED" || strings.Contains(strings.ToLower(apiErr.Message), "未完成内容审核") {
		return "StepFun 未完成内容审核；未确认具体拦截结论，本轮已停止。"
	}
	if apiErr.BizCode == "CENSORED" {
		return "StepFun 内容审核未通过，本轮已停止。若确认是正常内容，请向服务方反馈。"
	}
	return apiErr.Message
}

func parseStudioStreamError(data json.RawMessage) *APIError {
	var errData ErrorData
	_ = json.Unmarshal(data, &errData)
	if errData.RiskDecision == "" {
		var nested struct {
			Data struct {
				RiskDecision string `json:"risk_decision"`
			} `json:"data"`
		}
		if json.Unmarshal(data, &nested) == nil {
			errData.RiskDecision = nested.Data.RiskDecision
		}
	}
	return normalizeStudioAPIError(studioStreamError(errData))
}

func normalizeStudioHTTPError(code int, bizCode, message, decision string, body []byte) *APIError {
	apiErr := normalizeStudioAPIError(studioStreamError(ErrorData{Code: bizCode, Message: message, RiskDecision: decision, Raw: string(body)}))
	apiErr.Code = code
	apiErr.StatusCode = http.StatusBadRequest
	return apiErr
}

func ReadStudioStreamForTest(ctx context.Context, resp *http.Response) (<-chan StudioEvent, <-chan error, error) {
	return readStudioStream(ctx, resp, nil)
}

func readStudioStream(ctx context.Context, resp *http.Response, stopIncomplete func()) (<-chan StudioEvent, <-chan error, error) {
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		errBytes, _ := io.ReadAll(resp.Body)
		var apiErrPayload struct {
			Code    int    `json:"code"`
			BizCode string `json:"biz_code"`
			Message string `json:"message"`
			Data    struct {
				RiskDecision string `json:"risk_decision"`
			} `json:"data"`
		}
		if json.Unmarshal(errBytes, &apiErrPayload) == nil && (apiErrPayload.BizCode != "" || apiErrPayload.Data.RiskDecision != "") {
			return nil, nil, normalizeStudioHTTPError(apiErrPayload.Code, apiErrPayload.BizCode, apiErrPayload.Message, apiErrPayload.Data.RiskDecision, errBytes)
		}
		return nil, nil, fmt.Errorf("upstream stream returned http %d: %s", resp.StatusCode, string(errBytes))
	}

	eventsCh := make(chan StudioEvent, 16)
	errCh := make(chan error, 1)

	go func() {
		defer resp.Body.Close()
		defer close(eventsCh)
		defer close(errCh)
		completed := false
		defer func() {
			if !completed && stopIncomplete != nil && ctx.Err() != nil {
				stopIncomplete()
			}
		}()

		reader := bufio.NewReader(resp.Body)
		var eventData strings.Builder

		for {
			select {
			case <-ctx.Done():
				errCh <- ctx.Err()
				return
			default:
			}

			line, err := reader.ReadString('\n')
			if err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				errCh <- fmt.Errorf("read stream line error: %w", err)
				return
			}

			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if eventData.Len() > 0 {
					var ev StudioEvent
					if err := json.Unmarshal([]byte(eventData.String()), &ev); err == nil {
						if ev.Type == EventError {
							errCh <- parseStudioStreamError(ev.Data)
							return
						}
						select {
						case eventsCh <- ev:
						case <-ctx.Done():
							errCh <- ctx.Err()
							return
						}
						if ev.Type == EventDone {
							completed = true
							return
						}
					}
					eventData.Reset()
				}
				continue
			}

			if strings.HasPrefix(line, "data: ") {
				eventData.WriteString(strings.TrimPrefix(line, "data: "))
			} else if strings.HasPrefix(line, "data:") {
				eventData.WriteString(strings.TrimPrefix(line, "data:"))
			}
		}

		if eventData.Len() > 0 {
			var ev StudioEvent
			if json.Unmarshal([]byte(eventData.String()), &ev) == nil && ev.Type == EventError {
				errCh <- parseStudioStreamError(ev.Data)
				return
			}
		}
	}()

	return eventsCh, errCh, nil
}
