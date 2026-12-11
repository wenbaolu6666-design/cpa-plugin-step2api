package cpa

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/stepstudio"
)

func fixtureOasis(accessExpiry, refreshExpiry time.Time) string {
	jwt := func(expires time.Time) string {
		return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(
			[]byte(fmt.Sprintf("{\"exp\":%d}", expires.Unix()))) + ".test"
	}
	return stepstudio.CombineToken(jwt(accessExpiry), jwt(refreshExpiry))
}

func TestLegacyCredentialSchedulesAndRenewsWhenIdle(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	token := fixtureOasis(now.Add(20*time.Minute), now.Add(24*time.Hour))
	nextToken := fixtureOasis(now.Add(40*time.Minute), now.Add(48*time.Hour))
	p := NewPlugin(nil)
	t.Cleanup(p.cancel)
	studio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != stepstudio.PassportRefresh || r.Method != http.MethodPost || r.Header.Get("oasis-webid") != "known-web" {
			t.Error("refresh request used the wrong endpoint or web identity")
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		if cookie, err := r.Cookie("Oasis-Token"); err != nil || cookie.Value != token {
			t.Error("refresh request used the wrong credential")
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"token": nextToken})
	}))
	defer studio.Close()
	p.config.BaseURL = studio.URL

	data, err := p.handleAuthParse(mustJSON(t, pluginapi.AuthParseRequest{
		Provider: ProviderID,
		FileName: "Step-Studio-preserved.json",
		RawJSON: mustJSON(t, map[string]any{
			"type": ProviderID, "account_id": "preserved", "oasis_token": token, "web_id": "known-web",
			"note": "existing note", "prefix": "custom", "excluded_models": []string{"old-model"},
		}),
	}))
	if err != nil {
		t.Fatal(err)
	}
	auth := data.(pluginapi.AuthParseResponse).Auth
	if auth.FileName != "Step-Studio-preserved.json" || auth.Disabled || auth.Metadata["prefix"] != "custom" {
		t.Fatal("legacy metadata or filename changed")
	}
	want := now.Add(20*time.Minute - authRefreshLeadSeconds*time.Second)
	if auth.Metadata["refresh_interval_seconds"] != authRefreshLeadSeconds || !auth.NextRefreshAfter.Equal(want) {
		t.Fatalf("initial schedule = %v, want %v", auth.NextRefreshAfter, want)
	}
	refresh, err := p.handleAuthRefresh(mustJSON(t, pluginapi.AuthRefreshRequest{
		AuthID: auth.ID, AuthProvider: auth.Provider, Metadata: auth.Metadata,
	}))
	if err != nil {
		t.Fatal(err)
	}
	result := refresh.(pluginapi.AuthRefreshResponse)
	want = now.Add(40*time.Minute - authRefreshLeadSeconds*time.Second)
	if !result.NextRefreshAfter.Equal(want) || result.Auth.Metadata["oasis_token"] != nextToken ||
		result.Auth.Metadata["note"] != "existing note" {
		t.Fatal("renewal did not preserve metadata, rotate the token, and schedule the next refresh")
	}
	if access, _, err := stepstudio.SplitToken(nextToken); err != nil || result.Auth.Metadata["access_token"] != access {
		t.Fatal("renewal did not expose the access token to the host")
	}
	auth = stepAuthData(AuthFilePayload{OasisToken: token, Disabled: true}, "", nil)
	if !auth.NextRefreshAfter.IsZero() || auth.Metadata["refresh_interval_seconds"] != nil {
		t.Fatal("disabled credentials must not get scheduled")
	}
}

func TestAuthRefreshAcceptsUnchangedButValidAccessToken(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	token := fixtureOasis(now.Add(20*time.Minute), now.Add(24*time.Hour))
	p := NewPlugin(nil)
	t.Cleanup(p.cancel)
	studio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
	}))
	defer studio.Close()
	p.config.BaseURL = studio.URL
	auth := stepAuthData(AuthFilePayload{AccountID: "stable", OasisToken: token, WebID: "known-web"}, "Step-Studio-stable.json", nil)
	refresh, err := p.handleAuthRefresh(mustJSON(t, pluginapi.AuthRefreshRequest{
		AuthID: auth.ID, AuthProvider: auth.Provider, Metadata: auth.Metadata,
	}))
	if err != nil {
		t.Fatal(err)
	}
	result := refresh.(pluginapi.AuthRefreshResponse)
	want := now.Add(20*time.Minute - authRefreshLeadSeconds*time.Second)
	if result.Auth.Metadata["oasis_token"] != token || !result.NextRefreshAfter.Equal(want) {
		t.Fatal("valid idempotent renewal was rejected or rescheduled incorrectly")
	}
}

func TestAuthRefreshRejectsUnchangedExpiredAccessToken(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	token := fixtureOasis(now.Add(-time.Minute), now.Add(24*time.Hour))
	p := NewPlugin(nil)
	t.Cleanup(p.cancel)
	studio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
	}))
	defer studio.Close()
	p.config.BaseURL = studio.URL
	auth := stepAuthData(AuthFilePayload{AccountID: "expired", OasisToken: token, WebID: "known-web"}, "Step-Studio-expired.json", nil)
	if _, err := p.handleAuthRefresh(mustJSON(t, pluginapi.AuthRefreshRequest{
		AuthID: auth.ID, AuthProvider: auth.Provider, Metadata: auth.Metadata,
	})); err == nil {
		t.Fatal("unchanged expired access token was accepted")
	}
}

func TestSaveTokenToDiskPersistsRotatedRefreshWithValidAccess(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	accessExpiry := now.Add(20 * time.Minute)
	previous := fixtureOasis(accessExpiry, now.Add(24*time.Hour))
	rotated := fixtureOasis(accessExpiry, now.Add(48*time.Hour))
	dir := t.TempDir()
	path := filepath.Join(dir, "Step-Studio-stable.json")
	original := map[string]any{"oasis_token": previous, "web_id": "old-web", "expires_at": accessExpiry.UTC().Format(time.RFC3339)}
	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	p := NewPlugin(nil)
	t.Cleanup(p.cancel)
	p.saveTokenToDisk(path, rotated, "new-web")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved["oasis_token"] != rotated || saved["web_id"] != "new-web" || saved["expires_at"] != accessExpiry.UTC().Format(time.RFC3339) {
		t.Fatal("rotated refresh token with valid access was not persisted")
	}
}

func TestHostLoginUsesOnlyTheRequestedSessionAndReturnsOneCredential(t *testing.T) {
	p := NewPlugin(nil)
	t.Cleanup(p.cancel)
	first, err := p.handleAuthLoginStart(nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := p.handleAuthLoginStart(nil)
	if err != nil {
		t.Fatal(err)
	}
	prior, current := first.(pluginapi.AuthLoginStartResponse), second.(pluginapi.AuthLoginStartResponse)
	link, err := url.Parse(current.URL)
	if err != nil || link.Hostname() != "127.0.0.1" || strings.Contains(current.URL, "/accounts") {
		t.Fatalf("invalid host login URL: %s", current.URL)
	}
	resp, err := http.Get("http://" + link.Host + "/login/invalid")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("wrong state returned HTTP %d", resp.StatusCode)
	}
	dir := t.TempDir()
	poll := func(state string) pluginapi.AuthLoginPollResponse {
		t.Helper()
		value, pollErr := p.handleAuthLoginPoll(mustJSON(t, pluginapi.AuthLoginPollRequest{
			State: state, Host: pluginapi.HostConfigSummary{AuthDir: dir},
		}))
		if pollErr != nil {
			t.Fatal(pollErr)
		}
		return value.(pluginapi.AuthLoginPollResponse)
	}
	if poll(prior.State).Status != pluginapi.AuthLoginStatusError || poll(current.State).Status != pluginapi.AuthLoginStatusPending {
		t.Fatal("replaced or unstarted authorization reported the wrong status")
	}
	account := AuthFilePayload{AccountID: "test-credential", OasisToken: "access...refresh", WebID: "test-web"}
	p.browserLogin = &BrowserLoginSession{ID: current.State, Status: browserLoginSuccess, Account: &account}
	result := poll(current.State)
	if result.Status != pluginapi.AuthLoginStatusSuccess || len(result.Auths) != 0 ||
		result.Auth.FileName != "Step-Studio-test-credential.json" || result.Auth.Metadata["web_id"] != "test-web" {
		t.Fatal("successful authorization did not return exactly one host credential")
	}
	if _, err := os.Stat(filepath.Join(dir, result.Auth.FileName)); !os.IsNotExist(err) {
		t.Fatalf("plugin persisted the account before the host: %v", err)
	}
}

func TestSignedInStudioAccountKeepsItsLegacyFile(t *testing.T) {
	dir := t.TempDir()
	studioToken := func(id, device string) string {
		claims := fmt.Sprintf("{\"exp\":%d,\"oasis_id\":%s,\"activated\":true,\"mode\":2,\"device_id\":%q}", time.Now().Add(time.Hour).Unix(), id, device)
		jwt := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".test"
		return stepstudio.CombineToken(jwt, jwt)
	}
	for name, id := range map[string]string{"earlier-other": "9007199254740992", "legacy": "9007199254740993"} {
		path := filepath.Join(dir, "Step-Studio-"+name+".json")
		entry := map[string]any{
			"account_id": name, "oasis_token": studioToken(id, "old-device"),
			"name": "given name", "note": "my note", "disabled": true,
		}
		if err := os.WriteFile(path, mustJSON(t, entry), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	payload, err := stepFunAccount("", studioToken("9007199254740993", "new-device"), "new-device")
	if err != nil {
		t.Fatal(err)
	}
	name, metadata, err := matchLoginCredential(dir, &payload)
	if err != nil || name != "Step-Studio-legacy.json" {
		t.Fatalf("re-login selected %q: %v", name, err)
	}
	if payload.AccountID != "legacy" || payload.Name != "given name" || !payload.Disabled || metadata["note"] != "my note" {
		t.Fatal("re-login did not preserve the existing credential and its settings")
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestConfigAllowsDefaultSearchAndThinkingOverrides(t *testing.T) {
	cfg, err := ParsePluginConfig([]byte("plugins:\n  configs:\n    Step-Studio:\n      default_thinking: false\n"))
	if err != nil || cfg.DefaultThinking || !cfg.DefaultWebSearch || cfg.BaseURL == "" {
		t.Fatalf("thinking override or inherited defaults lost: %#v (%v)", cfg, err)
	}
	cfg, err = ParsePluginConfig([]byte("plugins:\n  configs:\n    Step-Studio:\n      default_web_search: false\n"))
	if err != nil || cfg.DefaultWebSearch || !cfg.DefaultThinking {
		t.Fatalf("search override or inherited thinking lost: %#v (%v)", cfg, err)
	}
}
