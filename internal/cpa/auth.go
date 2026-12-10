package cpa

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
)

type AuthFilePayload struct {
	Type           string   `json:"type"`
	Provider       string   `json:"provider,omitempty"`
	OAuthProvider  string   `json:"oauth_provider,omitempty"`
	AccountID      string   `json:"account_id,omitempty"`
	Name           string   `json:"name,omitempty"`
	Phone          string   `json:"phone,omitempty"`
	OasisToken     string   `json:"oasis_token,omitempty"`
	WebID          string   `json:"web_id,omitempty"`
	Note           string   `json:"note,omitempty"`
	Disabled       bool     `json:"disabled,omitempty"`
	ExcludedModels []string `json:"excluded_models,omitempty"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

type rpcIdentifierResponse struct {
	Identifier          string                        `json:"identifier"`
	Identifiers         []string                      `json:"identifiers,omitempty"`
	CredentialProviders []string                      `json:"credential_providers,omitempty"`
	Entries             []pluginapi.AuthProviderEntry `json:"entries,omitempty"`
}

type rpcAuthLoginStartRequest struct {
	pluginapi.AuthLoginStartRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type rpcAuthLoginPollRequest struct {
	pluginapi.AuthLoginPollRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type rpcAuthRefreshRequest struct {
	pluginapi.AuthRefreshRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

func (p *Plugin) handleAuthIdentifier() (any, error) {
	return rpcIdentifierResponse{
		Identifier:          ProviderID,
		Identifiers:         []string{ProviderID},
		CredentialProviders: []string{"step2api", "stepstudio", "stepfun"},
		Entries: []pluginapi.AuthProviderEntry{
			{
				Identifier: ProviderID,
				Name:       PluginName,
				Logo:       "https://raw.githubusercontent.com/wenbaolu6666-design/cpa-plugin-step2api/main/assets/logo.png",
			},
		},
	}, nil
}

func (p *Plugin) handleAuthParse(raw []byte) (any, error) {
	var req pluginapi.AuthParseRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, fmt.Errorf("decode auth.parse request: %w", err)
	}

	var payload AuthFilePayload
	var metadata map[string]any
	if len(req.RawJSON) > 0 {
		_ = json.Unmarshal(req.RawJSON, &payload)
		_ = json.Unmarshal(req.RawJSON, &metadata)
	}

	token := strings.TrimSpace(payload.OasisToken)
	if token == "" && len(req.RawJSON) > 0 {
		token, _ = stepstudio.ExtractCookieTokens(string(req.RawJSON))
	}
	if token == "" && req.Provider != ProviderID && payload.Type != ProviderID {
		return pluginapi.AuthParseResponse{}, nil
	}

	accID := payload.AccountID
	if accID == "" {
		accID = payload.Phone
	}
	if accID == "" {
		accID = payload.Name
	}
	if accID == "" {
		if dev := stepstudio.ExtractDeviceID(token); dev != "" {
			accID = "step-" + dev[:min(8, len(dev))]
		} else {
			accID = "step-account"
		}
	}
	payload.AccountID = accID
	payload.OasisToken = token
	auth := stepAuthData(payload, strings.TrimSpace(req.FileName), metadata)
	return pluginapi.AuthParseResponse{Handled: true, Auth: auth}, nil
}
