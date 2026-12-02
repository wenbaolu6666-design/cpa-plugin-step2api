package stepplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginabi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
)

const (
	ProviderID = "step-plan"
	Version    = "0.1.0-test.20261203.2"
	modelID    = "step-5"
	modelAlias = ProviderID + "/" + modelID
	clientName = "cli-proxy-api"
)

type Plugin struct {
	ctx      context.Context
	cancel   context.CancelFunc
	client   *http.Client
	authBase string
	apiBase  string
	hostCall func(string, []byte) ([]byte, error)
	loginsMu sync.Mutex
	logins   map[string]*login
}

func NewPlugin(hostCall func(string, []byte) ([]byte, error)) *Plugin {
	ctx, cancel := context.WithCancel(context.Background())
	return &Plugin{
		ctx: ctx, cancel: cancel, hostCall: hostCall,
		client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		authBase: "https://platform.stepfun.com",
		apiBase:  "https://api.stepfun.com/step_plan/v1",
		logins:   make(map[string]*login),
	}
}

func (p *Plugin) HandleMethod(method string, raw []byte) (any, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		return map[string]any{
			"schema_version": pluginabi.SchemaVersion,
			"metadata": pluginapi.Metadata{
				Name: ProviderID, Version: Version, Author: "WenPaul",
				GitHubRepository: "https://github.com/wenbaolu6666-design/cpa-plugin-step2api",
			},
			"capabilities": map[string]any{
				"auth_provider": true, "model_provider": true, "executor": true,
				"executor_model_scope":    pluginapi.ExecutorModelScopeOAuth,
				"executor_input_formats":  []string{"chat-completions"},
				"executor_output_formats": []string{"chat-completions"},
			},
		}, nil
	case pluginabi.MethodPluginQuiesce, pluginabi.MethodPluginShutdown:
		p.cancel()
		return struct{}{}, nil
	case pluginabi.MethodAuthIdentifier:
		return map[string]any{
			"identifier": ProviderID, "identifiers": []string{ProviderID},
			"credential_providers": []string{ProviderID},
			"entries":              []pluginapi.AuthProviderEntry{{Identifier: ProviderID, Name: "Step Plan"}},
		}, nil
	case pluginabi.MethodExecutorIdentifier:
		return map[string]any{
			"identifier": ProviderID, "identifiers": []string{ProviderID},
			"credential_providers": []string{ProviderID},
		}, nil
	case pluginabi.MethodAuthLoginStart:
		return p.startLogin()
	case pluginabi.MethodAuthLoginPoll:
		var req pluginapi.AuthLoginPollRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return p.pollLogin(req.State)
	case pluginabi.MethodAuthParse:
		return parseAuth(raw)
	case pluginabi.MethodAuthRefresh:
		return refreshAuth(raw)
	case pluginabi.MethodModelStatic:
		return pluginapi.ModelResponse{Provider: ProviderID, Models: []pluginapi.ModelInfo{}}, nil
	case pluginabi.MethodModelForAuth:
		return modelsForAuth(raw)
	case pluginabi.MethodExecutorExecute, pluginabi.MethodExecutorExecuteStream:
		return p.execute(raw, method == pluginabi.MethodExecutorExecuteStream)
	case pluginabi.MethodExecutorCountTokens:
		return nil, pluginabi.NewError("not_implemented", "Step Plan token counting is unavailable in this build", http.StatusNotImplemented)
	default:
		return nil, fmt.Errorf("unknown method: %s", method)
	}
}

func modelsForAuth(raw []byte) (pluginapi.ModelResponse, error) {
	out := pluginapi.ModelResponse{Provider: ProviderID, Models: []pluginapi.ModelInfo{}}
	var req pluginapi.AuthModelRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return out, err
	}
	if req.AuthProvider != ProviderID || readKey(req.StorageJSON, req.Metadata) == "" {
		return out, nil
	}
	out.Models = append(out.Models, pluginapi.ModelInfo{
		ID: modelAlias, Name: modelID, DisplayName: modelAlias, Object: "model", OwnedBy: ProviderID,
		ContextLength: 1024000, MaxCompletionTokens: 64000,
		SupportedInputModalities:  []string{"text", "image"},
		SupportedOutputModalities: []string{"text"},
	})
	return out, nil
}

func (p *Plugin) call(method string, payload any) error {
	if p.hostCall == nil {
		return errors.New("CPA host callback unavailable")
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	raw, err := p.hostCall(method, data)
	if err != nil {
		return err
	}
	var reply pluginabi.Envelope
	if len(raw) > 0 && json.Unmarshal(raw, &reply) == nil && !reply.OK {
		return errors.New("CPA host rejected stream callback")
	}
	return nil
}

func upstreamError(status int, operation string) *pluginabi.Error {
	if status == http.StatusUnauthorized {
		return pluginabi.NewError("unauthorized", operation+": Step Plan credential rejected; sign in again", status)
	}
	return pluginabi.NewError("upstream_error", fmt.Sprintf("%s: Step Plan returned HTTP %d", strings.TrimSpace(operation), status), status)
}

func noRefreshBefore() time.Time {
	return time.Date(9999, time.January, 1, 0, 0, 0, 0, time.UTC)
}
