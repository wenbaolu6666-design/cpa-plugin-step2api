package cpa

import (
	"encoding/json"
	"testing"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginabi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
)

func TestPluginLifecycle(t *testing.T) {
	p := NewPlugin(nil)

	println("STEP 1")
	// 1. Register
	res, err := p.HandleMethod(pluginabi.MethodPluginRegister, nil)
	if err != nil {
		t.Fatalf("register failed: %v", err)
	}
	reg, ok := res.(rpcRegistration)
	if !ok || reg.SchemaVersion != pluginabi.SchemaVersion || reg.Metadata.GitHubRepository == "" {
		if reg.Metadata.Logo != "https://raw.githubusercontent.com/wenbaolu6666-design/cpa-plugin-step2api/main/assets/logo.png" {
			t.Errorf("expected logo to be set, got %q", reg.Metadata.Logo)
		}
		t.Errorf("unexpected register response: %v", res)
	}
	if !reg.Capabilities.QuotaProvider {
		t.Errorf("expected QuotaProvider capability to be true")
	}

	println("STEP 2")
	// 2. Model Static
	res, err = p.HandleMethod(pluginabi.MethodModelStatic, nil)
	if err != nil {
		t.Fatalf("model.static failed: %v", err)
	}
	_, ok = res.(pluginapi.ModelResponse)
	if !ok {
		t.Errorf("unexpected static models response: %v", res)
	}

	println("STEP 3")
	// 3. Model Route
	routeReq := pluginapi.ModelRouteRequest{
		RequestedModel: "step-3.5-flash",
	}
	rawRoute, _ := json.Marshal(routeReq)
	// The router performs a weighted fill between the Step Plan channel and this
	// Studio channel (default 3:1), so a small sample must contain both outcomes.
	handledToPlugin := 0
	for i := 0; i < 8; i++ {
		res, err = p.HandleMethod(pluginabi.MethodModelRoute, rawRoute)
		if err != nil {
			t.Fatalf("model.route failed: %v", err)
		}
		rResp, ok := res.(pluginapi.ModelRouteResponse)
		if !ok {
			t.Fatalf("unexpected route response type: %T", res)
		}
		if rResp.Handled {
			if rResp.Target != ProviderID {
				t.Fatalf("plugin route target = %q, want %q", rResp.Target, ProviderID)
			}
			handledToPlugin++
		}
	}
	if handledToPlugin == 0 {
		t.Errorf("weighted fill never routed to the plugin in 8 attempts")
	}

	println("STEP 4")
	// 4. Auth Identifier
	res, err = p.HandleMethod(pluginabi.MethodAuthIdentifier, nil)
	if err != nil {
		t.Fatalf("auth.identifier failed: %v", err)
	}
	idResp, ok := res.(rpcIdentifierResponse)
	if !ok || len(idResp.Entries) != 1 || idResp.Entries[0].Identifier != OAuthProviderID || idResp.Entries[0].Name != "Step Studio" {
		t.Fatalf("unexpected auth.identifier entries: %#v", res)
	}

	println("STEP 5")
	// 5. Auth Parse
	parseReq := pluginapi.AuthParseRequest{
		RawJSON: []byte(`{"oasis_token": "sample_access...sample_refresh", "account_id": "test-user"}`),
	}
	rawParse, _ := json.Marshal(parseReq)
	res, err = p.HandleMethod(pluginabi.MethodAuthParse, rawParse)
	if err != nil {
		t.Fatalf("auth.parse failed: %v", err)
	}
	pResp, ok := res.(pluginapi.AuthParseResponse)
	if !ok || !pResp.Handled || pResp.Auth.ID != "test-user" {
		t.Errorf("unexpected auth.parse result: %v", res)
	}
	if pResp.Auth.Provider != ProviderID || pResp.Auth.Metadata["oauth_provider"] != OAuthProviderID || pResp.Auth.Attributes["oauth_provider"] != OAuthProviderID {
		t.Errorf("oauth_provider metadata missing: metadata=%v attributes=%v", pResp.Auth.Metadata, pResp.Auth.Attributes)
	}

	println("STEP 6")
	// 6. Quota Identifier & Describe
	res, err = p.HandleMethod(pluginabi.MethodQuotaIdentifier, nil)
	if err != nil {
		t.Fatalf("quota.identifier failed: %v", err)
	}
	qId, ok := res.(rpcIdentifierResponse)
	if !ok || qId.Identifier != ProviderID {
		t.Errorf("unexpected quota identifier response: %v", res)
	}

	res, err = p.HandleMethod(pluginabi.MethodQuotaDescribe, nil)
	if err != nil {
		t.Fatalf("quota.describe failed: %v", err)
	}
	qDesc, ok := res.(pluginapi.QuotaDescribeResponse)
	if !ok || len(qDesc.SupportedProviders) == 0 {
		t.Errorf("unexpected quota describe response: %v", res)
	}

	println("STEP 7")
	// 7. Quota Fetch fallback
	fetchReq := pluginapi.QuotaFetchRequest{
		AuthID:   "test-user",
		Provider: ProviderID,
		Metadata: map[string]any{
			"oasis_token": "sample_access...sample_refresh",
		},
	}
	rawFetch, _ := json.Marshal(fetchReq)
	res, err = p.HandleMethod(pluginabi.MethodQuotaFetch, rawFetch)
	if err != nil {
		t.Fatalf("quota.fetch failed: %v", err)
	}
	qFetch, ok := res.(pluginapi.QuotaFetchResponse)
	if !ok || len(qFetch.Groups) == 0 {
		t.Errorf("unexpected quota fetch response: %v", res)
	}
}
