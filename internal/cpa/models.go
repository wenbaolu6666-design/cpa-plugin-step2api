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
	for _, key := range []string{ProviderID, "step2api", "stepstudio", "stepfun"} {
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
}

func loadLocalAccounts() []localAccountInfo {
	oauthDir := resolveOAuthDir()
	files, err := filepath.Glob(filepath.Join(oauthDir, "step2api-*.json"))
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
			})
		}
	}
	return accounts
}

func isModelGloballyOrAllAccountsExcluded(modelID string, globalRules []string, accounts []localAccountInfo) bool {
	clean := strings.ToLower(strings.TrimSpace(modelID))
	for _, r := range globalRules {
		if matchesPattern(clean, r) {
			return true
		}
	}
	if len(accounts) == 0 {
		return false
	}
	enabledCount := 0
	excludedCount := 0
	for _, acc := range accounts {
		if acc.Disabled {
			continue
		}
		enabledCount++
		accExcluded := false
		for _, p := range acc.ExcludedModels {
			if matchesPattern(clean, p) {
				accExcluded = true
				break
			}
		}
		if accExcluded {
			excludedCount++
		}
	}
	if enabledCount == 0 {
		return true
	}
	return excludedCount == enabledCount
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

	rawModels := aliasCatalogModels()
	var filtered []pluginapi.ModelInfo
	for _, m := range rawModels {
		if !isModelGloballyOrAllAccountsExcluded(catalogBaseModelID(m.ID), globalRules, accounts) {
			filtered = append(filtered, m)
		}
	}

	return pluginapi.ModelResponse{
		Provider: ProviderID,
		Models:   filtered,
	}, nil
}

func (p *Plugin) handleModelForAuth(raw []byte) (any, error) {
	var req rpcAuthModelRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}

	var payload AuthFilePayload
	if len(req.StorageJSON) > 0 {
		_ = json.Unmarshal(req.StorageJSON, &payload)
	}

	isDisabled := payload.Disabled
	if dis, ok := req.Metadata["disabled"].(bool); ok && dis {
		isDisabled = true
	}
	if isDisabled {
		return pluginapi.ModelResponse{
			Provider: ProviderID,
			Models:   []pluginapi.ModelInfo{},
		}, nil
	}

	globalRules := getGlobalExcludedRules(req.Host.ExcludedModels)
	var accRules []string
	accRules = append(accRules, globalRules...)
	accRules = append(accRules, payload.ExcludedModels...)

	rawModels := aliasCatalogModels()
	var filtered []pluginapi.ModelInfo
	for _, m := range rawModels {
		excluded := false
		for _, r := range accRules {
			if matchesPattern(m.ID, r) || matchesPattern(catalogBaseModelID(m.ID), r) {
				excluded = true
				break
			}
		}
		if !excluded {
			filtered = append(filtered, m)
		}
	}

	return pluginapi.ModelResponse{
		Provider: ProviderID,
		Models:   filtered,
	}, nil
}

// buildCatalogModels exposes only the step2api/ prefixed ids. Registering the
// bare ids as well would list the same model twice under one credential.
// staticCatalogModels lists only the step2api/ prefixed ids so the shared
// /v1/models catalog has no duplicates.
func staticCatalogModels() []pluginapi.ModelInfo {
	base := stepstudio.BuildPluginStaticModels()
	out := make([]pluginapi.ModelInfo, 0, len(base))
	for _, model := range base {
		alias := model
		alias.ID = ProviderID + "/" + model.ID
		if alias.DisplayName == "" {
			alias.DisplayName = model.ID
		}
		out = append(out, alias)
	}
	return out
}

// authCatalogModels lists the bare StepFun ids. Core resolves a credential by
// the provider-native model name, so the auth entry must keep the bare id;
// exposing it only here avoids showing two identical models per credential.
func authCatalogModels() []pluginapi.ModelInfo {
	return stepstudio.BuildPluginStaticModels()
}

// aliasCatalogModels exposes a single step2api/ prefixed id per model while
// keeping the provider-native bare name in Name so core can still resolve the
// credential for that model.
func aliasCatalogModels() []pluginapi.ModelInfo {
	base := stepstudio.BuildPluginStaticModels()
	out := make([]pluginapi.ModelInfo, 0, len(base))
	for _, model := range base {
		alias := model
		alias.Name = model.ID
		alias.ID = ProviderID + "/" + model.ID
		if alias.DisplayName == "" {
			alias.DisplayName = model.ID
		}
		out = append(out, alias)
	}
	return out
}

// labeledCatalogModels keeps the provider-native bare id (core resolves
// credentials by it) and publishes the step2api/ prefix as the display label.
func labeledCatalogModels() []pluginapi.ModelInfo {
	base := stepstudio.BuildPluginStaticModels()
	out := make([]pluginapi.ModelInfo, 0, len(base))
	for _, model := range base {
		item := model
		item.Name = model.ID
		item.DisplayName = ProviderID + "/" + model.ID
		out = append(out, item)
	}
	return out
}
func catalogBaseModelID(id string) string {
	id = strings.TrimSpace(id)
	id = strings.TrimPrefix(id, ProviderID+"/")
	id = strings.TrimPrefix(id, "stepstudio/")
	return id
}

func (p *Plugin) handleModelRoute(raw []byte) (any, error) {
	var req pluginapi.ModelRouteRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}

	modelLower := strings.ToLower(strings.TrimSpace(req.RequestedModel))
	prefixLower := strings.ToLower(strings.TrimSpace(p.Config().ModelPrefix))

	accounts := loadLocalAccounts()
	if len(accounts) > 0 {
		allDisabled := true
		for _, acc := range accounts {
			if !acc.Disabled {
				allDisabled = false
				break
			}
		}
		if allDisabled {
			return pluginapi.ModelRouteResponse{Handled: false}, nil
		}
	}

	cleanModel := CleanModelName(modelLower, prefixLower)
	routeModel := cleanModel
	// Strip a thinking/effort suffix such as "step-5-preview(max)" so catalog
	// lookups and failure memory keys stay aligned with the base model id.
	if i := strings.IndexByte(cleanModel, '('); i > 0 {
		cleanModel = strings.TrimSpace(cleanModel[:i])
	}
	if isModelGloballyOrAllAccountsExcluded(cleanModel, nil, accounts) {
		return pluginapi.ModelRouteResponse{Handled: false}, nil
	}

	if prefixLower != "" && strings.HasPrefix(modelLower, prefixLower) {
		return pluginapi.ModelRouteResponse{
			Handled:     true,
			TargetKind:  pluginapi.ModelRouteTargetProvider,
			Target:      ProviderID,
			TargetModel: ProviderID + "/" + cleanModel,
		}, nil
	}

	if strings.HasPrefix(modelLower, "step2api/") || strings.HasPrefix(modelLower, "stepstudio/") {
		return pluginapi.ModelRouteResponse{
			Handled:     true,
			TargetKind:  pluginapi.ModelRouteTargetProvider,
			Target:      ProviderID,
			TargetModel: ProviderID + "/" + cleanModel,
		}, nil
	}

	if p.Config().RouteUnprefixedModels {
		_, known := stepstudio.GetModelInfo(cleanModel)
		if known || strings.HasPrefix(cleanModel, "step-") {
			// Weighted fill between the Step Plan channel and this Studio channel.
			// Plan keeps the configured share; Studio takes the rest so both legs
			// stay warm, and a Plan quota failure shifts all traffic to Studio.
			if p.shouldRouteToStudio(cleanModel) {
				return pluginapi.ModelRouteResponse{
					Handled:     true,
					TargetKind:  pluginapi.ModelRouteTargetProvider,
					Target:      ProviderID,
					TargetModel: routeModel,
				}, nil
			}
			return pluginapi.ModelRouteResponse{Handled: false}, nil
		}
	}

	return pluginapi.ModelRouteResponse{
		Handled: false,
	}, nil
}
