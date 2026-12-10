package cpa

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginabi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
)

type HostCallFunc func(method string, payload []byte) ([]byte, error)

type rpcRegistration struct {
	SchemaVersion uint32             `json:"schema_version"`
	Metadata      pluginapi.Metadata `json:"metadata"`
	Capabilities  rpcCapabilities    `json:"capabilities"`
}

type rpcCapabilities struct {
	ModelProvider          bool                         `json:"model_provider"`
	AuthProvider           bool                         `json:"auth_provider"`
	Scheduler              bool                         `json:"scheduler"`
	ModelRouter            bool                         `json:"model_router"`
	Executor               bool                         `json:"executor"`
	ExecutorModelScope     pluginapi.ExecutorModelScope `json:"executor_model_scope,omitempty"`
	ExecutorInputFormats   []string                     `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats  []string                     `json:"executor_output_formats,omitempty"`
	RequestLifecyclePlugin bool                         `json:"request_lifecycle_plugin"`
	CommandLinePlugin      bool                         `json:"command_line_plugin"`
	ManagementAPI          bool                         `json:"management_api"`
	QuotaProvider          bool                         `json:"quota_provider"`
}

type Plugin struct {
	mu           sync.RWMutex
	ctx          context.Context
	cancel       context.CancelFunc
	config       PluginConfig
	hostCall     HostCallFunc
	loginStateMu sync.Mutex
	authLogin    *authLoginSession
	blockedMu    sync.RWMutex
	blockedUntil map[string]time.Time
	tokenCacheMu sync.RWMutex
	tokenCache   map[string]string

	browserLoginMu     sync.Mutex
	browserLogin       *BrowserLoginSession
	browserLoginCancel context.CancelFunc

	slotMu sync.Mutex
	slots  chan struct{}

	catalog studioCatalog
}

func NewPlugin(hostCall HostCallFunc) *Plugin {
	ctx, cancel := context.WithCancel(context.Background())
	return &Plugin{
		ctx:          ctx,
		cancel:       cancel,
		hostCall:     hostCall,
		config:       DefaultPluginConfig(),
		blockedUntil: make(map[string]time.Time),
		tokenCache:   make(map[string]string),
	}
}

func (p *Plugin) SetHostCall(fn HostCallFunc) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hostCall = fn
}

func (p *Plugin) Config() PluginConfig {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.config
}

func (p *Plugin) HandleMethod(method string, raw []byte) (any, error) {
	switch method {
	case pluginabi.MethodPluginRegister:
		return p.handleRegister(raw)
	case pluginabi.MethodPluginReconfigure, "plugin.reload":
		return p.handleReload(raw)
	case pluginabi.MethodPluginQuiesce:
		return map[string]any{"quiesced": true}, nil
	case pluginabi.MethodPluginShutdown:
		p.cancel()
		return map[string]any{"shutdown": true}, nil

	case pluginabi.MethodAuthIdentifier:
		return p.handleAuthIdentifier()
	case pluginabi.MethodAuthParse:
		return p.handleAuthParse(raw)
	case pluginabi.MethodAuthLoginStart:
		return p.handleAuthLoginStart(raw)
	case pluginabi.MethodAuthLoginPoll:
		return p.handleAuthLoginPoll(raw)
	case pluginabi.MethodAuthRefresh:
		return p.handleAuthRefresh(raw)

	case pluginabi.MethodModelStatic:
		return p.handleModelStatic(raw)
	case pluginabi.MethodModelForAuth:
		return p.handleModelForAuth(raw)
	case pluginabi.MethodModelRoute:
		return p.handleModelRoute(raw)

	case pluginabi.MethodExecutorIdentifier:
		return p.handleExecutorIdentifier()
	case pluginabi.MethodExecutorExecute:
		return p.handleExecutorExecute(raw)
	case pluginabi.MethodExecutorExecuteStream:
		return p.handleExecutorExecuteStream(raw)
	case pluginabi.MethodExecutorCountTokens:
		return p.handleExecutorCountTokens(raw)

	case pluginabi.MethodQuotaIdentifier:
		return p.handleQuotaIdentifier()
	case pluginabi.MethodQuotaDescribe:
		return p.handleQuotaDescribe()
	case pluginabi.MethodQuotaFetch:
		return p.handleQuotaFetch(raw)

	case pluginabi.MethodCommandLineRegister:
		return p.handleCLIRegister()
	case pluginabi.MethodCommandLineExecute:
		return p.handleCLIRun(raw)

	case pluginabi.MethodManagementRegister:
		return p.handleManagementRegister(raw)
	case pluginabi.MethodManagementHandle:
		return p.handleManagementHandle(raw)
	case pluginabi.MethodRequestComplete:
		return p.handleRequestComplete(raw)

	default:
		return nil, fmt.Errorf("unknown method: %s", method)
	}
}

var studioEffortOptions = []string{"auto", "low", "medium", "high", "xhigh", "max"}

func (p *Plugin) handleRegister(raw []byte) (any, error) {
	if len(raw) > 0 {
		var in struct {
			ConfigYAML []byte `json:"config_yaml"`
		}
		if err := json.Unmarshal(raw, &in); err == nil && len(in.ConfigYAML) > 0 {
			if cfg, err := ParsePluginConfig(in.ConfigYAML); err == nil {
				p.mu.Lock()
				p.config = cfg
				p.mu.Unlock()
			}
		}
	}

	return rpcRegistration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             PluginID,
			Version:          Version,
			Author:           "wenbaolu6666-design",
			GitHubRepository: "https://github.com/wenbaolu6666-design/cpa-plugin-step2api",
			Logo:             "https://raw.githubusercontent.com/wenbaolu6666-design/cpa-plugin-step2api/main/assets/logo.png",
			ConfigFields: []pluginapi.ConfigField{
				{
					Name:        "base_url",
					Type:        pluginapi.ConfigFieldTypeString,
					Default:     "https://studio.stepfun.com",
					Description: "StepFun AI Studio base URL",
				},
				{Name: "playground_thinking", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Playground · 思考模式。留空沿用原有思考设置。"},
				{Name: "playground_effort", Type: pluginapi.ConfigFieldTypeEnum, EnumValues: studioEffortOptions, Description: "Playground · 思考强度。auto 使用所选模型的 Studio 默认档位。"},
				{Name: "playground_web_search", Type: pluginapi.ConfigFieldTypeBoolean, Description: "Playground · 联网搜索。开启后允许模型搜索网页。留空沿用原有设置。"},
				{Name: "playground_temperature", Type: pluginapi.ConfigFieldTypeNumber, Default: 1, Description: "Playground · 随机性，0 到 1。越低越稳定，越高越多样。留空使用 Studio 默认。"},
				{Name: "playground_top_p", Type: pluginapi.ConfigFieldTypeNumber, Default: 0.95, Description: "Playground · 核采样，0 到 1。值越低，模型从越少的候选词中选取。"},
				{Name: "playground_max_tokens", Type: pluginapi.ConfigFieldTypeInteger, Default: 64000, Description: "Playground · 输出上限，1 到 64000。限制单次回答可生成的 Token 数。"},
				{Name: "playground_frequency_penalty", Type: pluginapi.ConfigFieldTypeNumber, Default: 0, Description: "Playground · 重复惩罚，0 到 2。值越高，模型越少重复已经出现的词。"},
				{Name: "task_thinking", Type: pluginapi.ConfigFieldTypeBoolean, Description: "新建任务 · 思考模式。只作用于 -task 模型。留空沿用原有设置。"},
				{Name: "task_effort", Type: pluginapi.ConfigFieldTypeEnum, EnumValues: studioEffortOptions, Description: "新建任务 · 思考强度。auto 使用所选模型的 Studio 默认档位。"},
				{
					Name:        "studio_max_concurrency",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Default:     2,
					Description: "同时发送到 Studio 的最大请求数。",
				},
				{
					Name:        "studio_slot_wait_seconds",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Default:     45,
					Description: "Studio 并发占满时等待本地槽位的秒数。",
				},
				{
					Name:        "upstream_concurrency_wait_seconds",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Default:     90,
					Description: "Studio 返回并发已满时的重试预算（秒）。",
				},
				{
					Name:        "browser_path",
					Type:        pluginapi.ConfigFieldTypeString,
					Description: "Studio 登录所用浏览器的路径，留空自动选择。",
				},
			},
		},
		Capabilities: rpcCapabilities{
			ModelProvider:          true,
			ModelRouter:            true,
			AuthProvider:           true,
			Executor:               true,
			ExecutorModelScope:     pluginapi.ExecutorModelScopeBoth,
			ExecutorInputFormats:   []string{"chat-completions"},
			ExecutorOutputFormats:  []string{"chat-completions"},
			RequestLifecyclePlugin: true,
			CommandLinePlugin:      true,
			ManagementAPI:          true,
			QuotaProvider:          true,
		},
	}, nil
}

func (p *Plugin) handleReload(raw []byte) (any, error) {
	return p.handleRegister(raw)
}

func (p *Plugin) callHost(method string, req any) ([]byte, error) {
	if p.hostCall == nil {
		return nil, fmt.Errorf("hostCall is nil")
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	rawResp, err := p.hostCall(method, payload)
	if err != nil {
		return nil, err
	}
	return rawResp, nil
}

func (p *Plugin) emitStreamChunk(streamID string, payload []byte) error {
	req := map[string]any{
		"stream_id": streamID,
		"payload":   payload,
	}
	_, err := p.callHost(pluginabi.MethodHostStreamEmit, req)
	return err
}

func (p *Plugin) closeStream(streamID string, streamErr *pluginabi.Error) error {
	req := map[string]any{
		"stream_id": streamID,
	}
	if streamErr != nil {
		req["error"] = streamErr.Message
		req["error_detail"] = streamErr
	}
	_, err := p.callHost(pluginabi.MethodHostStreamClose, req)
	return err
}
