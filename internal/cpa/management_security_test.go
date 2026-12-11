package cpa

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginabi"
	"github.com/WenPaul/cpa-plugin-step2api/internal/pluginapi"
)

func TestLegacyResourceDoesNotExposeAnAccountPage(t *testing.T) {
	p := NewPlugin(nil)
	t.Cleanup(p.cancel)
	for _, resourcePath := range []string{"/accounts", "/", "/v0/resource/plugins/Step-Studio/accounts"} {
		raw, err := json.Marshal(pluginapi.ManagementRequest{Method: http.MethodGet, Path: resourcePath})
		if err != nil {
			t.Fatal(err)
		}
		result, err := p.HandleMethod(pluginabi.MethodManagementHandle, raw)
		if err != nil {
			t.Fatal(err)
		}
		if response := result.(pluginapi.ManagementResponse); response.StatusCode != http.StatusNotFound {
			t.Errorf("%s returned HTTP %d", resourcePath, response.StatusCode)
		}
	}
}

func TestManagementRegistrationRouteBoundaries(t *testing.T) {
	p := NewPlugin(nil)

	res, err := p.HandleMethod(pluginabi.MethodManagementRegister, nil)
	if err != nil {
		t.Fatalf("management.register failed: %v", err)
	}

	reg, ok := res.(pluginapi.ManagementRegistrationResponse)
	if !ok {
		t.Fatalf("unexpected registration response type: %T", res)
	}

	// All API routes must be protected under /v0/management/
	for _, route := range reg.Routes {
		if !strings.HasPrefix(route.Path, "/v0/management/") {
			t.Errorf("management route %s is not under /v0/management/ prefix", route.Path)
		}
	}

	if len(reg.Resources) != 0 {
		t.Errorf("separate Step2API resources are still listed: %#v", reg.Resources)
	}
}

func TestAccountFilenameUsesOnePortableComponent(t *testing.T) {
	for _, id := range []string{"team-01", "Test Account", "工作账号", "example.test"} {
		got, err := accountFilename(id)
		if err != nil || got != "step-studio-"+id+".json" {
			t.Errorf("valid account ID %q: filename=%q, err=%v", id, got, err)
		}
	}
	for _, id := range []string{"", " padded ", "first/second", "first\\second", "two:parts", "control\ncharacter"} {
		if got, err := accountFilename(id); err != errInvalidAccountID || got != "" {
			t.Errorf("invalid account ID %q: filename=%q, err=%v", id, got, err)
		}
	}
}

func TestStudioCredentialFilenameKeepsStableAccountID(t *testing.T) {
	accountID := "step-example"
	name, err := accountFilename(accountID)
	if err != nil || name != "step-studio-example.json" {
		t.Fatalf("canonical filename = %q, %v", name, err)
	}
	if studioCredentialFileID("step2api-"+accountID+".json") != accountID {
		t.Fatal("legacy credential filename is not recognized")
	}
}
