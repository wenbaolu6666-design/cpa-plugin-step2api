package cpa

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
)

type rpcStaticModelRequest struct {
	pluginapi.StaticModelRequest
}

type rpcAuthModelRequest struct {
	pluginapi.AuthModelRequest
}

func matchesPattern(model string, pattern string) bool {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	model = strings.ToLower(strings.TrimSpace(model))
	if pattern == "" || pattern == "null" {
		return false
	}
	if pattern == "*" || pattern == model {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(model, strings.TrimSuffix(pattern, "*"))
	}
	return false
}

func getGlobalExcludedRules(hostExclusions map[string][]string) []string {
	var rules []string
	for _, key := range studioProviderIDs() {
		if list, ok := hostExclusions[key]; ok {
			rules = append(rules, list...)
		}
	}
	return rules
}

type localAccountInfo struct {
	AccountID      string
	Disabled       bool
	ExcludedModels []string
	token          string
	webID          string
}

func loadLocalAccounts() []localAccountInfo {
	oauthDir := resolveOAuthDir()
	files, err := filepath.Glob(filepath.Join(oauthDir, "Step-Studio-*.json"))
	if err != nil || len(files) == 0 {
		return nil
	}
	var accounts []localAccountInfo
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var item AuthFilePayload
		if err := json.Unmarshal(data, &item); err == nil {
			accounts = append(accounts, localAccountInfo{
				AccountID:      item.AccountID,
				Disabled:       item.Disabled,
				ExcludedModels: item.ExcludedModels,
				token:          item.OasisToken,
				webID:          item.WebID,
			})
		}
	}
	return accounts
}

func modeModelExcluded(model stepstudio.ModelInfo, prefix string, rules []string) bool {
	for _, rule := range rules {
		for _, name := range []string{model.ID, model.Alias(), prefix + model.Alias(), prefix + model.ID} {
			if matchesPattern(name, rule) {
				return true
			}
		}
		if model.ID == "step-3.5-flash-2603" && (matchesPattern("step-3.5-flash", rule) ||
			matchesPattern(prefix+"step-3.5-flash", rule)) {
			return true
		}
	}
	return false
}

func accountModelsExcluded(model stepstudio.ModelInfo, prefix string, accounts []localAccountInfo) bool {
	if len(accounts) == 0 {
		return false
	}
	for _, account := range accounts {
		if !account.Disabled && !modeModelExcluded(model, prefix, account.ExcludedModels) {
			return false
		}
	}
	return true
}

func (p *Plugin) handleModelStatic(raw []byte) (any, error) {
	var req rpcStaticModelRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}

	globalRules := getGlobalExcludedRules(req.Host.ExcludedModels)
	accounts := loadLocalAccounts()

	if len(accounts) == 0 {
		return pluginapi.ModelResponse{
			Provider: ProviderID,
			Models:   []pluginapi.ModelInfo{},
		}, nil
	}
	allDisabled := true
	for _, acc := range accounts {
		if !acc.Disabled {
			allDisabled = false
			break
		}
	}
	if allDisabled {
		return pluginapi.ModelResponse{
			Provider: ProviderID,
			Models:   []pluginapi.ModelInfo{},
		}, nil
	}

	cfg := p.Config()
	prefix := cfg.ModelPrefix
	var filtered []pluginapi.ModelInfo
	token, webID := catalogCredential(accounts)
	for _, model := range p.catalogModels(token, webID) {
		if !modeModelExcluded(model, prefix, globalRules) && !accountModelsExcluded(model, prefix, accounts) {
			filtered = append(filtered, model.HostModel(prefix))
		}
	}
	return pluginapi.ModelResponse{Provider: ProviderID, Models: filtered}, nil
}

func (p *Plugin) handleModelForAuth(raw []byte) (any, error) {
	var req rpcAuthModelRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}

	provider := strings.ToLower(strings.TrimSpace(req.AuthProvider))
	if provider == "" {
		provider = ProviderID
	}
	response := pluginapi.ModelResponse{Provider: provider}
	var payload AuthFilePayload
	if len(req.StorageJSON) > 0 {
		_ = json.Unmarshal(req.StorageJSON, &payload)
	}

	isDisabled := payload.Disabled
	if dis, ok := req.Metadata["disabled"].(bool); ok && dis {
		isDisabled = true
	}
	globalRules := getGlobalExcludedRules(req.Host.ExcludedModels)
	var accRules []string
	accRules = append(accRules, globalRules...)
	accRules = append(accRules, payload.ExcludedModels...)

	prefix := p.Config().ModelPrefix
	token := payload.OasisToken
	if value, ok := req.Metadata["oasis_token"].(string); ok && value != "" {
		token = value
	}
	webID := payload.WebID
	if value, ok := req.Metadata["web_id"].(string); ok && value != "" {
		webID = value
	}
	if provider != ProviderID && isOwnProviderKey(provider) && token != "" && req.AuthID != "" {
		payload.OasisToken, payload.WebID, payload.Disabled = token, webID, isDisabled
		if accountID, ok := req.Metadata["account_id"].(string); ok && accountID != "" {
			payload.AccountID = accountID
		}
		response.AuthUpdate = stepAuthData(payload, "", req.Metadata)
		response.AuthUpdate.ID = req.AuthID
	}
	if isDisabled {
		return response, nil
	}
	for _, model := range p.catalogModels(token, webID) {
		if !modeModelExcluded(model, prefix, accRules) {
			response.Models = append(response.Models, model.HostModel(prefix))
		}
	}
	return response, nil
}

func (p *Plugin) handleModelRoute(raw []byte) (any, error) {
	var req pluginapi.ModelRouteRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	cfg := p.Config()
	name := strings.ToLower(strings.TrimSpace(req.RequestedModel))
	prefix := strings.ToLower(cfg.ModelPrefix)
	coreName, effort := splitModelAndEffortSuffix(CleanModelName(name, prefix))
	id, mode := stepstudio.ParseModel(coreName)
	model, known := p.catalog.find(id, mode)
	if !known {
		return pluginapi.ModelRouteResponse{}, nil
	}

	explicit := (prefix != "" && strings.HasPrefix(name, prefix)) ||
		strings.HasPrefix(name, "Step-Studio/") || strings.HasPrefix(name, "stepstudio/")
	if !explicit && !cfg.RouteUnprefixedModels {
		return pluginapi.ModelRouteResponse{}, nil
	}
	if accountModelsExcluded(model, cfg.ModelPrefix, loadLocalAccounts()) {
		return pluginapi.ModelRouteResponse{}, nil
	}
	suffixed := strings.HasSuffix(coreName, "-playground") || strings.HasSuffix(coreName, "-task")
	if !explicit && !suffixed && !p.shouldRouteToStudio(id) {
		return pluginapi.ModelRouteResponse{}, nil
	}
	target := cfg.ModelPrefix + model.Alias()
	if effort != "" {
		target += "(" + effort + ")"
	}
	return pluginapi.ModelRouteResponse{
		Handled: true, TargetKind: pluginapi.ModelRouteTargetProvider,
		Target: ProviderID, TargetModel: target,
	}, nil
}
