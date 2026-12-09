package stepstudio

import "testing"

func TestPlaygroundCatalogUsesStudioModelIDs(t *testing.T) {
	id, mode := ParseModel("step-3.5-flash-playground")
	m, ok := FindModel(FallbackModels(mode), id)
	if !ok || m.ID != "step-3.5-flash-2603" || m.SupportsVision || m.MaxTokens != 64000 {
		t.Fatalf("legacy alias did not resolve to the actual Playground model: %#v", m)
	}
}

func TestTaskCatalogDoesNotAdvertisePlaygroundParameters(t *testing.T) {
	id, mode := ParseModel("step-5-task")
	m, ok := FindModel(FallbackModels(mode), id)
	if !ok || mode != Task || m.SupportsTools || m.SupportsWebSearch || len(m.Parameters) != 0 {
		t.Fatalf("unexpected Task capability: %#v", m)
	}
	if len(m.AllowedEfforts) != 5 || m.DefaultEffort != "high" {
		t.Fatalf("unexpected Step 5 reasoning tiers: %#v", m)
	}
}
