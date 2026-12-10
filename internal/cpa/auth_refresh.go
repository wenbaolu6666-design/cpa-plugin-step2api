package cpa

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
)

// The host uses refresh_interval_seconds to opt plugin credentials into its
// scheduler. NextRefreshAfter keeps credentials out of the queue until they
// are near the end of their actual access-token lifetime.
const authRefreshLeadSeconds = stepstudio.DefaultMarginSec

func stepAuthData(payload AuthFilePayload, fileName string, metadata map[string]any) pluginapi.AuthData {
	if metadata == nil {
		metadata = make(map[string]any)
	}
	metadata["type"] = ProviderID
	metadata["provider"] = ProviderID
	metadata["oauth_provider"] = OAuthProviderID
	metadata["auth_kind"] = "oauth"
	if payload.AccountID != "" {
		metadata["account_id"] = payload.AccountID
	}
	if payload.WebID != "" {
		metadata["web_id"] = payload.WebID
	}
	if payload.Note != "" {
		metadata["note"] = payload.Note
	}
	if payload.Name != "" {
		metadata["name"] = payload.Name
	}
	metadata["oasis_token"] = payload.OasisToken
	var next time.Time
	delete(metadata, "refresh_interval_seconds")
	delete(metadata, "expires_at")
	delete(metadata, "access_token")
	access, refresh, err := stepstudio.SplitToken(payload.OasisToken)
	if err == nil {
		metadata["access_token"] = access
		accessExpiry := stepstudio.GetTokenExpiration(access)
		refreshExpiry := stepstudio.GetTokenExpiration(refresh)
		if !accessExpiry.IsZero() {
			metadata["expires_at"] = accessExpiry.UTC().Format(time.RFC3339)
		}
		if !payload.Disabled && !accessExpiry.IsZero() && refreshExpiry.After(time.Now()) {
			metadata["refresh_interval_seconds"] = authRefreshLeadSeconds
			next = accessExpiry.Add(-authRefreshLeadSeconds * time.Second)
		}
	}
	return pluginapi.AuthData{
		Provider: ProviderID, ID: payload.AccountID, FileName: fileName,
		Label: PluginName + " (" + payload.AccountID + ")", Disabled: payload.Disabled,
		Metadata: metadata, Attributes: map[string]string{"oauth_provider": OAuthProviderID},
		NextRefreshAfter: next,
	}
}

func (p *Plugin) handleAuthRefresh(raw []byte) (any, error) {
	var req rpcAuthRefreshRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, fmt.Errorf("decode auth.refresh request: %w", err)
	}
	var payload AuthFilePayload
	_ = json.Unmarshal(req.StorageJSON, &payload)
	// Metadata is the host's current credential and takes precedence over
	// StorageJSON, which can still describe the previous persisted token.
	if value, ok := req.Metadata["oasis_token"].(string); ok && strings.TrimSpace(value) != "" {
		payload.OasisToken = strings.TrimSpace(value)
	}
	if value, ok := req.Metadata["web_id"].(string); ok && strings.TrimSpace(value) != "" {
		payload.WebID = strings.TrimSpace(value)
	}
	if value, ok := req.Metadata["account_id"].(string); ok && value != "" {
		payload.AccountID = value
	}
	if payload.AccountID == "" {
		payload.AccountID = req.AuthID
	}
	if value, ok := req.Metadata["disabled"].(bool); ok {
		payload.Disabled = value
	}
	if payload.OasisToken == "" {
		return nil, fmt.Errorf("no oasis_token in auth metadata or storage")
	}

	ctx, cancel := context.WithTimeout(p.ctx, 20*time.Second)
	defer cancel()
	newToken, err := stepstudio.RefreshToken(ctx, nil, p.Config().BaseURL, payload.OasisToken, payload.WebID)
	if err != nil {
		return nil, fmt.Errorf("refresh StepFun Studio credential: %w", err)
	}
	if !hasUsableRefreshedAccess(newToken, payload.OasisToken, time.Now()) {
		return nil, fmt.Errorf("Studio refresh did not return a usable access token")
	}
	payload.OasisToken = newToken
	auth := stepAuthData(payload, "", req.Metadata)
	// Auth.ID can differ from the provider's account_id after importing a file.
	// Keep the host record ID when writing the new credential.
	auth.ID = req.AuthID
	return pluginapi.AuthRefreshResponse{Auth: auth, NextRefreshAfter: auth.NextRefreshAfter}, nil
}

func hasUsableRefreshedAccess(candidate, current string, now time.Time) bool {
	candidateAccess, _, err := stepstudio.SplitToken(candidate)
	if err != nil {
		return false
	}
	candidateExpiry := stepstudio.GetTokenExpiration(candidateAccess)
	if candidateExpiry.IsZero() {
		return false
	}
	if candidateExpiry.After(now) {
		return true
	}
	currentAccess, _, _ := stepstudio.SplitToken(current)
	return candidateExpiry.After(stepstudio.GetTokenExpiration(currentAccess))
}

func hasLaterAccessExpiry(candidate, current string) bool {
	candidateAccess, _, err := stepstudio.SplitToken(candidate)
	if err != nil {
		return false
	}
	currentAccess, _, _ := stepstudio.SplitToken(current)
	return stepstudio.GetTokenExpiration(candidateAccess).After(stepstudio.GetTokenExpiration(currentAccess))
}
