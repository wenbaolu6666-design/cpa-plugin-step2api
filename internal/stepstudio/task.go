package stepstudio

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path/filepath"
	"time"

	"github.com/google/uuid"
)

const (
	createWorkspacePath = "/api/step.openapi.devcenter.AIStudio/CreateStudioWorkspace"
	startTaskPath       = "/api/step.openapi.devcenter.AIStudio/StartStudioWorkspaceRun"
	stopTaskPath        = "/api/step.openapi.devcenter.Dashboard/StopRun"
)

func (c *Client) studioJSON(ctx context.Context, path string, payload, result any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	c.applyHeaders(req)
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body := io.LimitReader(resp.Body, 2<<20)
	if resp.StatusCode >= 400 {
		var failure struct {
			BizCode string `json:"biz_code"`
			Message string `json:"message"`
		}
		_ = json.NewDecoder(body).Decode(&failure)
		return &APIError{StatusCode: resp.StatusCode, BizCode: failure.BizCode, Message: failure.Message}
	}
	return json.NewDecoder(body).Decode(result)
}

// protoID accepts both conventional ProtoJSON string int64s and numbers from
// the Studio web endpoints without passing them through float64.
type protoID string

func (id *protoID) UnmarshalJSON(raw []byte) error {
	var value json.Number
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if _, err := value.Int64(); err != nil {
		return err
	}
	*id = protoID(value)
	return nil
}

type TaskAttachment struct {
	URL  string
	MIME string
	Name string
}

type TaskRequest struct {
	Model       string
	Text        string
	Thinking    bool
	Effort      string
	Attachments []TaskAttachment
}

func (c *Client) StreamTask(ctx context.Context, task TaskRequest) (<-chan StudioEvent, <-chan error, error) {
	if err := c.EnsureFreshToken(ctx); err != nil {
		return nil, nil, err
	}
	var space struct {
		Workspace struct {
			ID protoID `json:"workspace_id"`
		} `json:"workspace"`
	}
	if err := c.studioJSON(ctx, createWorkspacePath, struct{}{}, &space); err != nil {
		return nil, nil, fmt.Errorf("create Studio task workspace: %w", err)
	}
	if space.Workspace.ID == "" {
		return nil, nil, fmt.Errorf("create Studio task workspace returned no ID")
	}
	var conv struct {
		Conversation struct {
			ID protoID `json:"conversation_id"`
		} `json:"conversation"`
	}
	if err := c.studioJSON(ctx, CreateConversationPath, map[string]any{
		"type": "CONVERSATION_TYPE_CHAT", "workspaceId": space.Workspace.ID,
	}, &conv); err != nil {
		return nil, nil, fmt.Errorf("create Studio task conversation: %w", err)
	}
	if conv.Conversation.ID == "" {
		return nil, nil, fmt.Errorf("create Studio task conversation returned no ID")
	}
	var files []string
	for index, file := range task.Attachments {
		path, uploadErr := c.uploadTaskAttachment(ctx, space.Workspace.ID, file)
		if uploadErr != nil {
			return nil, nil, fmt.Errorf("upload Studio task image %d: %w", index+1, uploadErr)
		}
		files = append(files, path)
	}
	config := map[string]any{"thinking": task.Thinking}
	if task.Thinking && task.Effort != "" {
		config["effort"] = task.Effort
	}
	var active struct {
		MessageID protoID `json:"assistant_message_id"`
	}
	request := map[string]any{
		"workspaceId": space.Workspace.ID, "conversationId": conv.Conversation.ID,
		"clientRequestId": uuid.NewString(), "text": task.Text,
		"model": map[string]any{"modelId": task.Model, "config": config},
	}
	if len(files) != 0 {
		request["filePaths"] = files
	}
	err := c.studioJSON(ctx, startTaskPath, request, &active)
	if err != nil {
		return nil, nil, fmt.Errorf("start Studio task: %w", err)
	}
	if active.MessageID == "" {
		return nil, nil, fmt.Errorf("start Studio task returned no assistant message ID")
	}
	eventsURL := fmt.Sprintf("%s/api/stdhttp/v1/studio/workspaces/%s/messages/%s/events?last_seq=0",
		c.baseURL, url.PathEscape(string(space.Workspace.ID)), url.PathEscape(string(active.MessageID)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, eventsURL, nil)
	if err != nil {
		return nil, nil, err
	}
	c.applyHeaders(req)
	req.Header.Set("Accept", "text/event-stream")
	stop := func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = c.studioJSON(stopCtx, stopTaskPath, map[string]any{"messageId": active.MessageID}, &struct{}{})
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		stop()
		return nil, nil, fmt.Errorf("subscribe to Studio task: %w", err)
	}
	events, streamErrors, err := readStudioStream(ctx, resp, stop)
	if err != nil {
		stop()
	}
	return events, streamErrors, err
}

func (c *Client) uploadTaskAttachment(ctx context.Context, workspace protoID, file TaskAttachment) (string, error) {
	data, mediaType, name, err := c.LoadImageData(ctx, file.URL, file.MIME, file.Name)
	if err != nil {
		return "", err
	}
	if len(data) > 10<<20 {
		return "", fmt.Errorf("Studio workspace image exceeds 10 MiB")
	}
	if mediaType == "" {
		mediaType = http.DetectContentType(data)
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": filepath.Base(name)}))
	header.Set("Content-Type", mediaType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return "", err
	}
	if _, err = part.Write(data); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	endpoint := fmt.Sprintf("%s/api/stdhttp/v1/studio/workspaces/%s/files", c.baseURL, url.PathEscape(string(workspace)))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return "", err
	}
	c.applyHeaders(req)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	res, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		return "", &APIError{StatusCode: res.StatusCode, Message: "Studio rejected the workspace upload"}
	}
	var uploaded struct {
		Data struct {
			File struct {
				Path string `json:"path"`
			} `json:"file"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&uploaded); err != nil {
		return "", err
	}
	if uploaded.Data.File.Path == "" {
		return "", fmt.Errorf("Studio workspace upload did not return a file path")
	}
	return uploaded.Data.File.Path, nil
}
